package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"agentfleet/proto"
)

// Operator accounts (V0.5; SCRAM since V0.6). An operator signs in to the
// web console with a username and password (see proto/scram.go: the password
// itself never reaches the hub) and receives a login token: an ordinary API token
// with an expiry, named "user:<username>". Long-lived admin tokens keep
// working for scripts.

const (
	loginTokenTTL = 7 * 24 * time.Hour
	minPassword   = 8
	scramPrefix   = "scram-sha-256"
)

// ErrBadLogin is returned for an unknown user or a wrong password alike.
var ErrBadLogin = errors.New("invalid username or password")

// Verifier is what the hub keeps per operator: SCRAM-SHA-256 salt,
// iteration count, StoredKey and ServerKey. It is not password-equivalent:
// neither the password nor SaltedPassword can be recovered from it, and it
// cannot be used to compute a client proof (V0.6).
type Verifier struct {
	Salt       []byte
	Iterations int
	StoredKey  []byte
	ServerKey  []byte
}

func newVerifier(password string) (Verifier, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return Verifier{}, err
	}
	_, stored, server, err := proto.ScramKeys(password, salt, proto.ScramIterations)
	return Verifier{Salt: salt, Iterations: proto.ScramIterations, StoredKey: stored, ServerKey: server}, err
}

func (v Verifier) encode() string {
	enc := base64.RawStdEncoding
	return fmt.Sprintf("%s$%d$%s$%s$%s", scramPrefix, v.Iterations,
		enc.EncodeToString(v.Salt), enc.EncodeToString(v.StoredKey), enc.EncodeToString(v.ServerKey))
}

func parseVerifier(stored string) (Verifier, bool) {
	p := strings.Split(stored, "$")
	if len(p) != 5 || p[0] != scramPrefix {
		return Verifier{}, false
	}
	enc := base64.RawStdEncoding
	iter, err := strconv.Atoi(p[1])
	salt, err1 := enc.DecodeString(p[2])
	sk, err2 := enc.DecodeString(p[3])
	srv, err3 := enc.DecodeString(p[4])
	if err != nil || err1 != nil || err2 != nil || err3 != nil || iter < 1 || len(sk) != sha256.Size || len(srv) != sha256.Size {
		return Verifier{}, false
	}
	return Verifier{Salt: salt, Iterations: iter, StoredKey: sk, ServerKey: srv}, true
}

// upgradeLegacyHash converts a V0.5 "pbkdf2-sha256$iter$salt$dk" hash. Its
// dk is exactly SCRAM's SaltedPassword, so the verifier can be derived
// without the password and the old, password-equivalent value is dropped.
func upgradeLegacyHash(stored string) (string, bool) {
	p := strings.Split(stored, "$")
	if len(p) != 4 || p[0] != "pbkdf2-sha256" {
		return "", false
	}
	enc := base64.RawStdEncoding
	iter, err := strconv.Atoi(p[1])
	salt, err1 := enc.DecodeString(p[2])
	dk, err2 := enc.DecodeString(p[3])
	if err != nil || err1 != nil || err2 != nil || iter < 1 || len(dk) != sha256.Size {
		return "", false
	}
	_, sk, srv := proto.ScramKeysFromSalted(dk)
	return Verifier{Salt: salt, Iterations: iter, StoredKey: sk, ServerKey: srv}.encode(), true
}

// upgradeOperatorHashes runs at open; idempotent.
func upgradeOperatorHashes(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, `SELECT username, password_hash FROM operators WHERE password_hash LIKE 'pbkdf2-sha256$%'`)
	if err != nil {
		return err
	}
	type up struct{ user, hash string }
	var ups []up
	for rows.Next() {
		var u, h string
		if err := rows.Scan(&u, &h); err != nil {
			rows.Close()
			return err
		}
		if nh, ok := upgradeLegacyHash(h); ok {
			ups = append(ups, up{u, nh})
		}
	}
	rows.Close()
	for _, u := range ups {
		if _, err := db.ExecContext(ctx, `UPDATE operators SET password_hash = ? WHERE username = ?`, u.hash, u.user); err != nil {
			return err
		}
	}
	return rows.Err()
}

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
	v, err := newVerifier(password)
	if err != nil {
		return err
	}
	h := v.encode()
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

// OperatorVerifier returns the SCRAM verifier of an operator, or
// ErrBadLogin when there is no such operator.
func (s *SQLite) OperatorVerifier(ctx context.Context, username string) (Verifier, error) {
	var stored string
	err := s.db.QueryRowContext(ctx, `SELECT password_hash FROM operators WHERE username = ?`, username).Scan(&stored)
	if isNoRows(err) {
		return Verifier{}, ErrBadLogin
	}
	if err != nil {
		return Verifier{}, err
	}
	v, ok := parseVerifier(stored)
	if !ok {
		return Verifier{}, ErrBadLogin
	}
	return v, nil
}

// IssueLoginToken creates a login token for an operator whose proof the
// caller has verified, and audits the sign-in.
func (s *SQLite) IssueLoginToken(ctx context.Context, username, from string) (proto.LoginResponse, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return proto.LoginResponse{}, err
	}
	tok := base64.RawURLEncoding.EncodeToString(b)
	exp := time.Now().UTC().Add(loginTokenTTL)
	err := s.tx(ctx, func(t *txn) error {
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
