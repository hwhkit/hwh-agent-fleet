package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"agentfleet/proto"
)

func TestBackupAndPrune(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := OpenSQLite(ctx, filepath.Join(dir, "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.EnsureAPIToken(ctx, "admin", "tok"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateGoalGroup(ctx, proto.CreateGoalGroupRequest{Name: "g"}); err != nil {
		t.Fatal(err)
	}

	// Backup is a consistent, openable copy and refuses to overwrite.
	bk := filepath.Join(dir, "backup.db")
	if err := st.Backup(ctx, bk); err != nil {
		t.Fatal(err)
	}
	if err := st.Backup(ctx, bk); err == nil {
		t.Fatal("backup must not overwrite an existing file")
	}
	cp, err := OpenSQLite(ctx, bk)
	if err != nil {
		t.Fatal(err)
	}
	gs, err := cp.ListGoalGroups(ctx)
	cp.Close()
	if err != nil || len(gs) != 1 || gs[0].Name != "g" {
		t.Fatalf("backup content: %+v %v", gs, err)
	}

	// Prune keeps recent rows and drops old ones.
	if _, err := st.db.ExecContext(ctx, `INSERT INTO idempotency_keys(key, response, status, created_at) VALUES
		('old', '{}', 200, '2000-01-01T00:00:00Z'), ('new', '{}', 200, ?)`, now()); err != nil {
		t.Fatal(err)
	}
	r, err := st.Prune(ctx, time.Now().AddDate(0, 0, -30))
	if err != nil || r.IdempotencyKeys != 1 {
		t.Fatalf("prune: %+v %v", r, err)
	}
	if _, _, ok := st.GetIdempotent(ctx, "new"); !ok {
		t.Fatal("recent idempotency key was pruned")
	}
	// Revoked and expired tokens go; the live admin token stays.
	if _, err := st.db.ExecContext(ctx, `INSERT INTO api_tokens(id, name, token_sha256, created_at, revoked, expires_at) VALUES
		('t1', 'user:x', 'h1', ?, 1, NULL), ('t2', 'user:y', 'h2', ?, 0, '2000-01-01T00:00:00Z')`, now(), now()); err != nil {
		t.Fatal(err)
	}
	if r, err = st.Prune(ctx, time.Time{}); err != nil || r.APITokens != 2 || r.Events != 0 {
		t.Fatalf("token prune: %+v %v", r, err)
	}
	if _, ok := st.CheckAPIToken(ctx, "tok"); !ok {
		t.Fatal("live admin token was pruned")
	}
}

// A hub restart must not leave nodes looking online (V0.6).
func TestResetPresence(t *testing.T) {
	ctx := context.Background()
	st, err := OpenSQLite(ctx, filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	id := proto.NewID(proto.PrefixNode)
	if _, err := st.db.ExecContext(ctx, `INSERT INTO nodes(id, name, hostname, os, arch, public_key, admin_state, enrolled_at, presence)
		VALUES (?, 'n', 'n', 'linux', 'amd64', 'k', 'active', ?, 'online')`, id, now()); err != nil {
		t.Fatal(err)
	}
	if n, err := st.ResetPresence(ctx); err != nil || n != 1 {
		t.Fatalf("reset: %d %v", n, err)
	}
	var p string
	var changes int
	st.db.QueryRowContext(ctx, `SELECT presence FROM nodes WHERE id = ?`, id).Scan(&p)
	st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM changes WHERE entity_id = ?`, id).Scan(&changes)
	if p != string(proto.PresenceOffline) || changes != 1 {
		t.Fatalf("presence %q, change rows %d", p, changes)
	}
}

// The hub_id survives restarts: it is what lets a client trust its cursor.
func TestHubIDStable(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "hub.db")
	st, err := OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	id := st.HubID()
	snap, _ := st.Snapshot(ctx)
	st.Close()
	if st, err = OpenSQLite(ctx, path); err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if id == "" || st.HubID() != id || snap.HubID != id {
		t.Fatalf("hub id %q, after reopen %q, snapshot %q", id, st.HubID(), snap.HubID)
	}
	other, _ := OpenSQLite(ctx, filepath.Join(t.TempDir(), "other.db"))
	defer other.Close()
	if other.HubID() == id {
		t.Fatal("two databases share a hub id")
	}
}
