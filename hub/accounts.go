package hub

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"agentfleet/hub/store"
	"agentfleet/proto"
)

// Operator login is SCRAM-SHA-256 over two requests (V0.6; see
// proto/scram.go). Challenges live only in memory: single use, short-lived,
// bounded in number. Both requests share the per-IP login rate limit.

const maxChallenges = 4096

type loginChallenge struct {
	username    string
	authMessage string
	verifier    *store.Verifier // nil for an unknown username
	expires     time.Time
}

type challenges struct {
	mu   sync.Mutex
	m    map[string]*loginChallenge
	fake []byte // keys decoy salts for unknown usernames
}

func newChallenges() *challenges {
	k := make([]byte, 32)
	rand.Read(k)
	return &challenges{m: map[string]*loginChallenge{}, fake: k}
}

func (c *challenges) put(id string, ch *loginChallenge) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.m) >= maxChallenges {
		now := time.Now()
		for k, v := range c.m {
			if now.After(v.expires) {
				delete(c.m, k)
			}
		}
		if len(c.m) >= maxChallenges {
			return false
		}
	}
	c.m[id] = ch
	return true
}

// take removes and returns a live challenge: each one is usable once.
func (c *challenges) take(id string) *loginChallenge {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := c.m[id]
	delete(c.m, id)
	if ch == nil || time.Now().After(ch.expires) {
		return nil
	}
	return ch
}

// decoySalt is stable per username for the life of the process, so asking
// twice does not reveal that an account is missing.
func (c *challenges) decoySalt(username string) []byte {
	m := hmac.New(sha256.New, c.fake)
	m.Write([]byte(username))
	return m.Sum(nil)[:16]
}

func randToken(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func (s *Server) loginLimited(w http.ResponseWriter, r *http.Request) bool {
	if ok, wait := s.login.allow(clientIP(r)); !ok {
		secs := int(wait.Seconds()) + 1
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeError(w, &proto.APIError{Code: proto.ErrRateLimited, Message: "too many login attempts",
			Details: map[string]any{"retry_after_sec": secs}})
		return true
	}
	return false
}

func (s *Server) handleLoginChallenge(w http.ResponseWriter, r *http.Request) {
	if s.loginLimited(w, r) {
		return
	}
	var req proto.LoginChallengeRequest
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	user := strings.TrimSpace(req.Username)
	if user == "" || len(user) > 64 || !proto.ValidScramNonce(req.ClientNonce) {
		writeError(w, &proto.APIError{Code: proto.ErrBadRequest, Message: "username and a 16-64 character client_nonce are required"})
		return
	}
	ch := &loginChallenge{username: user, expires: time.Now().Add(proto.LoginChallengeTTL)}
	salt, iter := []byte(nil), proto.ScramIterations
	switch v, err := s.store.OperatorVerifier(r.Context(), user); {
	case err == nil:
		ch.verifier, salt, iter = &v, v.Salt, v.Iterations
	case errors.Is(err, store.ErrBadLogin):
		salt = s.challenges.decoySalt(user)
	default:
		writeError(w, err)
		return
	}
	out := proto.LoginChallenge{Mechanism: proto.ScramMechanism, ChallengeID: randToken(18),
		Nonce: req.ClientNonce + randToken(18), Salt: proto.ScramB64.EncodeToString(salt),
		Iterations: iter, ExpiresAt: ch.expires.UTC()}
	ch.authMessage = proto.ScramAuthMessage(user, out.Nonce, out.Salt, out.Iterations)
	if !s.challenges.put(out.ChallengeID, ch) {
		writeError(w, &proto.APIError{Code: proto.ErrRateLimited, Message: "too many pending logins"})
		return
	}
	respond(w, http.StatusOK, out, nil)
}

// handleLogin verifies a SCRAM proof and trades it for an expiring bearer
// token. The response carries the server signature for mutual auth.
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if s.loginLimited(w, r) {
		return
	}
	var req proto.LoginRequest
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	user := strings.TrimSpace(req.Username)
	ch := s.challenges.take(req.ChallengeID)
	proof, err := proto.ScramB64.DecodeString(req.ClientProof)
	if ch == nil || ch.username != user || err != nil || ch.verifier == nil ||
		!proto.ScramVerifyProof(ch.verifier.StoredKey, ch.authMessage, proof) {
		s.log.Warn("login failed", "user", user, "from", clientIP(r))
		writeError(w, &proto.APIError{Code: proto.ErrUnauthorized, Message: "用户名或密码错误"})
		return
	}
	v, err := s.store.IssueLoginToken(r.Context(), user, clientIP(r))
	if err == nil {
		v.ServerSignature = proto.ScramB64.EncodeToString(proto.ScramServerSignature(ch.verifier.ServerKey, ch.authMessage))
		s.log.Info("login", "user", user, "from", clientIP(r))
	}
	respond(w, http.StatusOK, v, err)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	err := s.store.RevokeAPIToken(r.Context(), tok)
	respond(w, http.StatusOK, map[string]bool{"ok": true}, err)
}

// handleTranscript returns an observed session's conversation (V0.5).
func (s *Server) handleTranscript(w http.ResponseWriter, r *http.Request) {
	after := int64(-1) // offsets start at 0
	if v := r.URL.Query().Get("after"); v != "" {
		after, _ = strconv.ParseInt(v, 10, 64)
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	v, err := s.store.ObservedTranscript(r.Context(), r.PathValue("id"), after, limit)
	respond(w, http.StatusOK, v, err)
}
