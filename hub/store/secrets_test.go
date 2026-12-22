package store

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"agentfleet/proto"
)

// V0.8 design §5.3: secrets are encrypted at rest with a key outside the
// database, and released only to the node running a session whose profile
// names them.
func TestSecrets(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := OpenSQLite(ctx, filepath.Join(dir, "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	value := "sk-unit-" + proto.NewMsgID()
	if _, err := st.SetSecret(ctx, "API_KEY", value, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetSecret(ctx, "OTHER", "x", "test"); err != nil {
		t.Fatal(err)
	}
	if list, _ := st.ListSecrets(ctx); len(list) != 2 || list[0].Name != "API_KEY" {
		t.Fatalf("list: %+v", list)
	}
	if fi, err := os.Stat(filepath.Join(dir, "secrets.key")); err != nil || fi.Size() != 32 {
		t.Fatalf("key file: %v %v", fi, err)
	}

	// A node, a project, a session there, and a profile naming API_KEY.
	node, other := proto.NewID(proto.PrefixNode), proto.NewID(proto.PrefixNode)
	for _, id := range []string{node, other} {
		if _, err := st.db.ExecContext(ctx, `INSERT INTO nodes(id, name, hostname, os, arch, public_key, admin_state, enrolled_at, capabilities)
			VALUES (?, ?, 'h', 'linux', 'amd64', ?, 'active', ?, '["cmd.profile","rpc.secret"]')`, id, "n"+id[len(id)-4:], "k"+id, now()); err != nil {
			t.Fatal(err)
		}
	}
	proj, _ := st.CreateProject(ctx, proto.CreateProjectRequest{Name: "p"})
	if _, err := st.CreateProfile(ctx, proto.CreateProfileRequest{Name: "keys", Body: proto.ProfileBody{Secrets: []string{"API_KEY"}},
		Assignments: []proto.ProfileAssignment{{Scope: proto.ScopeProject, ScopeID: proj.ID}}}, "test"); err != nil {
		t.Fatal(err)
	}
	sess := proto.Session{ID: proto.NewID(proto.PrefixSession), NodeID: node, ProjectID: proj.ID, AgentKind: proto.AgentClaudeCode,
		Origin: proto.OriginManaged, State: proto.SessionIdle, Autonomy: proto.AutonomyFullAuto, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := st.tx(ctx, func(tx *txn) error { return tx.insertSession(sess) }); err != nil {
		t.Fatal(err)
	}

	got, err := st.FetchSecrets(ctx, node, sess.ID, []string{"API_KEY"})
	if err != nil || got["API_KEY"] != value {
		t.Fatalf("fetch: %v %v", got, err)
	}
	if _, err := st.FetchSecrets(ctx, node, sess.ID, []string{"OTHER"}); !isForbidden(err) {
		t.Fatalf("a secret the profile does not name: %v", err)
	}
	if _, err := st.FetchSecrets(ctx, other, sess.ID, []string{"API_KEY"}); !isForbidden(err) {
		t.Fatalf("another node: %v", err)
	}

	// The database files never hold the value.
	st.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	for _, f := range []string{"hub.db", "hub.db-wal"} {
		if b, err := os.ReadFile(filepath.Join(dir, f)); err == nil && bytes.Contains(b, []byte(value)) {
			t.Fatalf("%s holds the secret in clear", f)
		}
	}

	// A broken key file fails loudly instead of inventing a new key.
	os.WriteFile(filepath.Join(dir, "secrets.key"), []byte("short"), 0o600)
	if _, err := st.FetchSecrets(ctx, node, sess.ID, []string{"API_KEY"}); err == nil {
		t.Fatal("a corrupt key file must be an error")
	}
}

func isForbidden(err error) bool {
	ae, ok := err.(*proto.APIError)
	return ok && ae.Code == proto.ErrForbidden
}
