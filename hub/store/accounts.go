package store

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"agentfleet/proto"
)

// Operator accounts (V0.5). An operator signs in to the web console with a
// username and password and receives a login token: an ordinary API token
// with an expiry, named "user:<username>". Long-lived admin tokens keep
// working for scripts.

const (
	pbkdf2Iter    = 600_000
	loginTokenTTL = 7 * 24 * time.Hour
	minPassword   = 8
)

// ErrBadLogin is returned for an unknown user or a wrong password alike.
var ErrBadLogin = errors.New("invalid username or password")

func hashPassword(pw string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	dk, err := pbkdf2.Key(sha256.New, pw, salt, pbkdf2Iter, 32)
	if err != nil {
		return "", err
	}
	enc := base64.RawStdEncoding
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", pbkdf2Iter, enc.EncodeToString(salt), enc.EncodeToString(dk)), nil
}

func checkPassword(stored, pw string) bool {
	p := strings.Split(stored, "$")
	if len(p) != 4 || p[0] != "pbkdf2-sha256" {
		return false
	}
	iter, err := strconv.Atoi(p[1])
	enc := base64.RawStdEncoding
	salt, err1 := enc.DecodeString(p[2])
	want, err2 := enc.DecodeString(p[3])
	if err != nil || err1 != nil || err2 != nil || iter < 1 {
		return false
	}
	dk, err := pbkdf2.Key(sha256.New, pw, salt, iter, len(want))
	return err == nil && subtle.ConstantTimeCompare(dk, want) == 1
}

// dummyHash equalises timing between unknown users and wrong passwords.
var dummyHash, _ = hashPassword("agent-fleet-dummy")

func validUsername(u string) bool {
	if u == "" || len(u) > 64 {
		return false
	}
	for _, r := range u {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-@", r)) {
			return false
		}
	}
	return true
}

// SetOperatorPassword creates the operator or replaces its password. A
// password change revokes that operator's outstanding login tokens.
func (s *SQLite) SetOperatorPassword(ctx context.Context, username, password string) error {
	if !validUsername(username) {
		return badRequest("username must be 1-64 characters of letters, digits and ._-@")
	}
	if len(password) < minPassword {
		return badRequest(fmt.Sprintf("password must be at least %d characters", minPassword))
	}
	h, err := hashPassword(password)
	if err != nil {
		return err
	}
	return s.tx(ctx, func(t *txn) error {
		ts := now()
		if _, err := t.exec(`INSERT INTO operators(username, password_hash, created_at, updated_at) VALUES (?,?,?,?)
			ON CONFLICT(username) DO UPDATE SET password_hash = excluded.password_hash, updated_at = excluded.updated_at`,
			username, h, ts, ts); err != nil {
			return err
		}
		if _, err := t.exec(`UPDATE api_tokens SET revoked = 1 WHERE name = ?`, "user:"+username); err != nil {
			return err
		}
		return t.audit("system", "operator.password_set", "", username, nil)
	})
}

// HasOperators reports whether any operator account exists.
func (s *SQLite) HasOperators(ctx context.Context) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM operators`).Scan(&n)
	return n > 0, err
}

// Login verifies a username and password and issues a login token.
func (s *SQLite) Login(ctx context.Context, username, password, from string) (proto.LoginResponse, error) {
	var stored string
	err := s.db.QueryRowContext(ctx, `SELECT password_hash FROM operators WHERE username = ?`, username).Scan(&stored)
	if err != nil {
		checkPassword(dummyHash, password)
		if isNoRows(err) {
			return proto.LoginResponse{}, ErrBadLogin
		}
		return proto.LoginResponse{}, err
	}
	if !checkPassword(stored, password) {
		return proto.LoginResponse{}, ErrBadLogin
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return proto.LoginResponse{}, err
	}
	tok := base64.RawURLEncoding.EncodeToString(b)
	exp := time.Now().UTC().Add(loginTokenTTL)
	err = s.tx(ctx, func(t *txn) error {
		if _, err := t.exec(`INSERT INTO api_tokens(id, name, token_sha256, created_at, expires_at) VALUES (?,?,?,?,?)`,
			proto.NewID(proto.PrefixAPIToken), "user:"+username, HashToken(tok), now(), exp.Format(time.RFC3339Nano)); err != nil {
			return err
		}
		return t.audit("operator:user:"+username, "operator.login", "", username, map[string]string{"from": from})
	})
	if err != nil {
		return proto.LoginResponse{}, err
	}
	return proto.LoginResponse{Token: tok, Username: username, ExpiresAt: exp}, nil
}

// RevokeAPIToken revokes one token (logout).
func (s *SQLite) RevokeAPIToken(ctx context.Context, plain string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE api_tokens SET revoked = 1 WHERE token_sha256 = ?`, HashToken(plain))
	return err
}
