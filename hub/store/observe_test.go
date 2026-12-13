package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"agentfleet/proto"
)

func TestWithin(t *testing.T) {
	cases := []struct {
		dir, root string
		want      bool
	}{
		{`C:\Work\api\sub`, `c:/work/api`, true},
		{`C:\work\api`, `C:\work\api\`, true},
		{`C:\work\apix`, `C:\work\api`, false},
		{"/srv/a/b", "/srv/a", true},
		{"/srv/A", "/srv/a", false}, // POSIX paths stay case-sensitive
	}
	for _, c := range cases {
		if got := within(c.dir, c.root); got != c.want {
			t.Errorf("within(%q, %q) = %v", c.dir, c.root, got)
		}
	}
}

func TestObserveSession(t *testing.T) {
	ctx := context.Background()
	st, err := OpenSQLite(ctx, filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	nodeID := proto.NewID(proto.PrefixNode)
	if _, err := st.db.ExecContext(ctx, `INSERT INTO nodes(id, name, hostname, os, arch, public_key, admin_state, enrolled_at)
		VALUES (?, 'n', 'n', 'linux', 'amd64', 'k', 'active', ?)`, nodeID, now()); err != nil {
		t.Fatal(err)
	}
	p, err := st.CreateProject(ctx, proto.CreateProjectRequest{Name: "api",
		Locations: []proto.ProjectLocation{{NodeID: nodeID, Path: "/srv/api"}}})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	observe := func(native, workdir string) {
		t.Helper()
		if err := st.tx(ctx, func(tx *txn) error {
			return tx.observeSession(nodeID, &proto.ObservedSession{NativeSessionID: native, AgentKind: proto.AgentClaudeCode,
				Workdir: workdir, Title: "t-" + native, UpdatedAt: at})
		}); err != nil {
			t.Fatal(err)
		}
	}
	observe("a", "/srv/api/pkg")
	observe("a", "/srv/api/pkg") // re-report: still one session
	observe("b", "/home/me/scratch")

	list, err := st.ListSessions(ctx, proto.SessionFilter{Origin: proto.OriginObserved})
	if err != nil || len(list) != 2 {
		t.Fatalf("sessions: %+v %v", list, err)
	}
	projects, _ := st.ListProjects(ctx)
	if len(projects) != 2 {
		t.Fatalf("want the registered project plus one discovered, got %+v", projects)
	}
	for _, s := range list {
		switch s.NativeSessionID {
		case "a":
			if s.ProjectID != p.ID {
				t.Fatalf("a should attach to %s: %+v", p.ID, s)
			}
		case "b":
			pr, _ := st.tx2project(ctx, s.ProjectID)
			if pr.Name != "scratch" || len(pr.Locations) != 1 || !pr.Locations[0].Discovered {
				t.Fatalf("discovered project: %+v", pr)
			}
		}
	}
	// Transcript: the first page is the newest lines, later pages follow on.
	sess := list[0]
	if err := st.tx(ctx, func(tx *txn) error {
		var msgs []proto.ObservedMessage
		for i := 0; i < 5; i++ {
			msgs = append(msgs, proto.ObservedMessage{Offset: int64(i * 10), Role: "user", Text: "m"})
		}
		return tx.observedMessages(sess.ID, msgs)
	}); err != nil {
		t.Fatal(err)
	}
	tail, err := st.ObservedTranscript(ctx, sess.ID, -1, 2)
	if err != nil || len(tail) != 2 || tail[0].Offset != 30 || tail[1].Offset != 40 {
		t.Fatalf("newest page: %+v %v", tail, err)
	}
	next, _ := st.ObservedTranscript(ctx, sess.ID, 20, 10)
	if len(next) != 2 || next[0].Offset != 30 {
		t.Fatalf("incremental page: %+v", next)
	}
}

func (s *SQLite) tx2project(ctx context.Context, id string) (proto.Project, error) {
	var p proto.Project
	err := s.tx(ctx, func(t *txn) (err error) { p, err = t.project(id); return })
	return p, err

}
