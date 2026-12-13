package store

import (
	"context"
	"path/filepath"
	"testing"

	"agentfleet/proto"
)

// V0.7: a repository discovered on several machines ends up as several
// projects; the operator merges them and adds checkouts in bulk.
func TestProjectBatchRenameMerge(t *testing.T) {
	ctx := context.Background()
	st, err := OpenSQLite(ctx, filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var nodes []string
	for i := 0; i < 3; i++ {
		id := proto.NewID(proto.PrefixNode)
		if _, err := st.db.ExecContext(ctx, `INSERT INTO nodes(id, name, hostname, os, arch, public_key, admin_state, enrolled_at)
			VALUES (?, ?, 'h', 'linux', 'amd64', ?, 'active', ?)`, id, "n"+id[len(id)-4:], "k"+id, now()); err != nil {
			t.Fatal(err)
		}
		nodes = append(nodes, id)
	}
	// Two machines discover the same checkout as two projects.
	for _, n := range nodes[:2] {
		if err := st.tx(ctx, func(tx *txn) error {
			return tx.observeSession(n, &proto.ObservedSession{NativeSessionID: "s-" + n, AgentKind: proto.AgentClaudeCode, Workdir: "/srv/web", Title: "t"})
		}); err != nil {
			t.Fatal(err)
		}
	}
	ps, _ := st.ListProjects(ctx)
	if len(ps) != 2 || ps[0].Name != "web" || ps[1].Name != "web" {
		t.Fatalf("want two discovered projects named web, got %+v", ps)
	}
	before, _ := st.HubSeq(ctx)

	merged, err := st.MergeProjects(ctx, ps[0].ID, []string{ps[1].ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(merged.Locations) != 2 {
		t.Fatalf("merged locations: %+v", merged.Locations)
	}
	if ps, _ = st.ListProjects(ctx); len(ps) != 1 {
		t.Fatalf("after merge: %+v", ps)
	}
	sessions, _ := st.ListSessions(ctx, proto.SessionFilter{Origin: proto.OriginObserved})
	for _, s := range sessions {
		if s.ProjectID != merged.ID {
			t.Fatalf("session %s still on %s", s.ID, s.ProjectID)
		}
	}
	feed, _ := st.ChangesAfter(ctx, before, 100)
	var deleted, movedSessions int
	for _, c := range feed.Changes {
		if c.Entity == proto.EntityProject && c.Op == proto.OpDelete {
			deleted++
		}
		if c.Entity == proto.EntitySession {
			movedSessions++
		}
	}
	if deleted != 1 || movedSessions != 1 {
		t.Fatalf("change feed: %d project deletes, %d session upserts", deleted, movedSessions)
	}
	if _, err := st.MergeProjects(ctx, merged.ID, []string{merged.ID}); err == nil {
		t.Fatal("merging into itself must fail")
	}

	// Batch checkouts, then a rename.
	p, err := st.AddProjectLocation(ctx, merged.ID, proto.AddProjectLocationRequest{Locations: []proto.ProjectLocation{
		{NodeID: nodes[2], Path: "/srv/web"}, {NodeID: nodes[0], Path: "/srv/web"}}})
	if err != nil || len(p.Locations) != 3 {
		t.Fatalf("batch locations: %+v %v", p.Locations, err)
	}
	name := "web-app"
	if p, err = st.UpdateProject(ctx, p.ID, proto.UpdateProjectRequest{Name: &name}); err != nil || p.Name != "web-app" {
		t.Fatalf("rename: %+v %v", p, err)
	}
	empty := " "
	if _, err := st.UpdateProject(ctx, p.ID, proto.UpdateProjectRequest{Name: &empty}); err == nil {
		t.Fatal("empty name must be refused")
	}
}
