package hub

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"agentfleet/hub/store"
	"agentfleet/proto"
)

// handleLogin trades an operator username and password for an expiring
// bearer token (V0.5). Rate limited per source IP like enrollment.
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if ok, wait := s.login.allow(clientIP(r)); !ok {
		secs := int(wait.Seconds()) + 1
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeError(w, &proto.APIError{Code: proto.ErrRateLimited, Message: "too many login attempts",
			Details: map[string]any{"retry_after_sec": secs}})
		return
	}
	var req proto.LoginRequest
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	v, err := s.store.Login(r.Context(), strings.TrimSpace(req.Username), req.Password, clientIP(r))
	if errors.Is(err, store.ErrBadLogin) {
		s.log.Warn("login failed", "user", req.Username, "from", clientIP(r))
		writeError(w, &proto.APIError{Code: proto.ErrUnauthorized, Message: "用户名或密码错误"})
		return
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
