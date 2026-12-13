package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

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
	if _, err := st.Login(ctx, "admin", "wrong", "test"); !errors.Is(err, ErrBadLogin) {
		t.Fatalf("wrong password: %v", err)
	}
	if _, err := st.Login(ctx, "nobody", "first password", "test"); !errors.Is(err, ErrBadLogin) {
		t.Fatalf("unknown user: %v", err)
	}
	lr, err := st.Login(ctx, "admin", "first password", "test")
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
	if _, err := st.Login(ctx, "admin", "second password", "test"); err != nil {
		t.Fatal(err)
	}
	// Expired login tokens stop working.
	if _, err := st.db.ExecContext(ctx, `UPDATE api_tokens SET expires_at = '2000-01-01T00:00:00Z' WHERE name = 'user:admin'`); err != nil {
		t.Fatal(err)
	}
	lr2, _ := st.Login(ctx, "admin", "second password", "test")
	if _, err := st.db.ExecContext(ctx, `UPDATE api_tokens SET expires_at = '2000-01-01T00:00:00Z' WHERE token_sha256 = ?`, HashToken(lr2.Token)); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.CheckAPIToken(ctx, lr2.Token); ok {
		t.Fatal("expired token must be refused")
	}
}
