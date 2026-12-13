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
}
