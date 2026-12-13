package store

import (
	"context"
	"crypto/pbkdf2"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"path/filepath"
	"testing"

	"agentfleet/proto"
)

// scramLogin plays both sides of a SCRAM exchange against the store.
func scramLogin(st *SQLite, user, pw string) (proto.LoginResponse, error) {
	ctx := context.Background()
	v, err := st.OperatorVerifier(ctx, user)
	if err != nil {
		return proto.LoginResponse{}, err
	}
	ch := proto.LoginChallenge{Nonce: "testclientnonce0000-servernonce", Salt: proto.ScramB64.EncodeToString(v.Salt), Iterations: v.Iterations}
	proof, _, err := proto.ScramProve(user, pw, ch)
	if err != nil {
		return proto.LoginResponse{}, err
	}
	if !proto.ScramVerifyProof(v.StoredKey, proto.ScramAuthMessage(user, ch.Nonce, ch.Salt, ch.Iterations), proof) {
		return proto.LoginResponse{}, ErrBadLogin
	}
	return st.IssueLoginToken(ctx, user, "test")
}

func TestOperatorLogin(t *testing.T) {
	ctx := context.Background()
	st, err := OpenSQLite(ctx, filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.SetOperatorPassword(ctx, "admin", "short"); err == nil {
		t.Fatal("short password must be refused")
	}
	if err := st.SetOperatorPassword(ctx, "bad name", "long enough pw"); err == nil {
		t.Fatal("username with a space must be refused")
	}
	if err := st.SetOperatorPassword(ctx, "admin", "first password"); err != nil {
		t.Fatal(err)
	}
	if _, err := scramLogin(st, "admin", "wrong"); !errors.Is(err, ErrBadLogin) {
		t.Fatalf("wrong password: %v", err)
	}
	if _, err := scramLogin(st, "nobody", "first password"); !errors.Is(err, ErrBadLogin) {
		t.Fatalf("unknown user: %v", err)
	}
	lr, err := scramLogin(st, "admin", "first password")
	if err != nil || lr.Token == "" {
		t.Fatalf("login: %+v %v", lr, err)
	}
	if name, ok := st.CheckAPIToken(ctx, lr.Token); !ok || name != "user:admin" {
		t.Fatalf("login token: %q %v", name, ok)
	}
	// A password reset signs the operator out everywhere.
	if err := st.SetOperatorPassword(ctx, "admin", "second password"); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.CheckAPIToken(ctx, lr.Token); ok {
		t.Fatal("token must be revoked by a password change")
	}
	if _, err := scramLogin(st, "admin", "second password"); err != nil {
		t.Fatal(err)
	}
	// Expired login tokens stop working.
	if _, err := st.db.ExecContext(ctx, `UPDATE api_tokens SET expires_at = '2000-01-01T00:00:00Z' WHERE name = 'user:admin'`); err != nil {
		t.Fatal(err)
	}
	lr2, _ := scramLogin(st, "admin", "second password")
	if _, err := st.db.ExecContext(ctx, `UPDATE api_tokens SET expires_at = '2000-01-01T00:00:00Z' WHERE token_sha256 = ?`, HashToken(lr2.Token)); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.CheckAPIToken(ctx, lr2.Token); ok {
		t.Fatal("expired token must be refused")
	}

	// The stored value is a SCRAM verifier, never the password.
	var stored string
	st.db.QueryRowContext(ctx, `SELECT password_hash FROM operators WHERE username = 'admin'`).Scan(&stored)
	if _, ok := parseVerifier(stored); !ok {
		t.Fatalf("stored hash is not a SCRAM verifier: %s", stored)
	}
}

// V0.5 stored PBKDF2 hashes; opening the database upgrades them in place and
// the same password keeps working.
func TestLegacyHashUpgrade(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "hub.db")
	st, err := OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	salt := []byte("legacy-salt-0001")
	dk, _ := pbkdf2.Key(sha256.New, "old password 1", salt, 1000, 32)
	enc := base64.RawStdEncoding
	legacy := "pbkdf2-sha256$1000$" + enc.EncodeToString(salt) + "$" + enc.EncodeToString(dk)
	if _, err := st.db.ExecContext(ctx, `INSERT INTO operators VALUES ('old', ?, '', '')`, legacy); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if st, err = OpenSQLite(ctx, path); err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := scramLogin(st, "old", "old password 1"); err != nil {
		t.Fatalf("legacy password after upgrade: %v", err)
	}
	if _, err := scramLogin(st, "old", "wrong"); !errors.Is(err, ErrBadLogin) {
		t.Fatalf("wrong password after upgrade: %v", err)
	}
}

// A V0.4 database has api_tokens without expires_at; opening it with this
// version must add the column before anything indexes it.
func TestOpenV04Database(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "hub.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE api_tokens (id TEXT PRIMARY KEY, name TEXT NOT NULL,
		token_sha256 TEXT NOT NULL UNIQUE, created_at TEXT NOT NULL, last_used_at TEXT, revoked INTEGER NOT NULL DEFAULT 0)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	st, err := OpenSQLite(ctx, path)
	if err != nil {
		t.Fatalf("open V0.4 database: %v", err)
	}
	st.Close()
}
