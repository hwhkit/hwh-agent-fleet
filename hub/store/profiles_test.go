package store

import (
	"context"
	"path/filepath"
	"testing"

	"agentfleet/proto"
)

// V0.8 design §5.2: default › machine group › project › goal › dispatch,
// later layers win, instructions join in order, a profile assigned at two
// scopes counts once (at the more specific one), other agents' and
// archived profiles do not apply, and nodes without cmd.profile get none.
func TestEffectiveProfile(t *testing.T) {
	ctx := context.Background()
	st, err := OpenSQLite(ctx, filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	node := proto.NewID(proto.PrefixNode)
	if _, err := st.db.ExecContext(ctx, `INSERT INTO nodes(id, name, hostname, os, arch, public_key, admin_state, enrolled_at, capabilities)
		VALUES (?, 'n1', 'h', 'linux', 'amd64', 'k', 'active', ?, ?)`, node, now(), `["cmd.profile"]`); err != nil {
		t.Fatal(err)
	}
	grp, err := st.CreateMachineGroup(ctx, proto.CreateMachineGroupRequest{Name: "build", NodeIDs: []string{node}})
	if err != nil {
		t.Fatal(err)
	}
	proj, err := st.CreateProject(ctx, proto.CreateProjectRequest{Name: "web"})
	if err != nil {
		t.Fatal(err)
	}
	instr := "project note"
	if _, err := st.UpdateProject(ctx, proj.ID, proto.UpdateProjectRequest{Instructions: &instr}); err != nil {
		t.Fatal(err)
	}
	goal, err := st.CreateGoalGroup(ctx, proto.CreateGoalGroupRequest{Name: "q1", Instructions: "goal note"})
	if err != nil {
		t.Fatal(err)
	}
	mk := func(name string, kind proto.AgentKind, body proto.ProfileBody, as ...proto.ProfileAssignment) proto.AgentProfile {
		p, err := st.CreateProfile(ctx, proto.CreateProfileRequest{Name: name, AgentKind: kind, Body: body, Assignments: as}, "test")
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	mk("a-default", "", proto.ProfileBody{Model: "m0", Instructions: "default", Env: map[string]string{"A": "0", "B": "0"}},
		proto.ProfileAssignment{Scope: proto.ScopeDefault})
	// Assigned twice: counts once, at the project layer.
	mk("b-build", "", proto.ProfileBody{Model: "m1", Instructions: "build", Env: map[string]string{"B": "1"}},
		proto.ProfileAssignment{Scope: proto.ScopeMachineGroup, ScopeID: grp.ID}, proto.ProfileAssignment{Scope: proto.ScopeProject, ScopeID: proj.ID})
	mk("c-codex-only", proto.AgentCodex, proto.ProfileBody{Model: "codex-model"}, proto.ProfileAssignment{Scope: proto.ScopeDefault})
	g := mk("d-goal", "", proto.ProfileBody{Instructions: "goal profile"}, proto.ProfileAssignment{Scope: proto.ScopeGoalGroup, ScopeID: goal.ID})
	old := mk("e-archived", "", proto.ProfileBody{Model: "never"}, proto.ProfileAssignment{Scope: proto.ScopeDefault})
	yes := true
	if _, err := st.UpdateProfile(ctx, old.ID, proto.UpdateProfileRequest{Archived: &yes}, "test"); err != nil {
		t.Fatal(err)
	}
	extra := mk("f-dispatch", proto.AgentClaudeCode, proto.ProfileBody{Model: "m-dispatch"})

	var ep *proto.EffectiveProfile
	err = st.tx(ctx, func(tx *txn) error {
		n, err := tx.node(node)
		if err != nil {
			return err
		}
		p, _ := tx.project(proj.ID)
		gg, _ := tx.goalGroup(goal.ID)
		ep, _, err = tx.profileFor(n, profileInput{kind: proto.AgentClaudeCode, project: p, goal: gg})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := ep.Label(); got != "a-default v1 + b-build v1 + 项目说明 + d-goal v1 + 目标说明" {
		t.Fatalf("layers: %s", got)
	}
	b := ep.Body
	if b.Model != "m1" || b.Env["A"] != "0" || b.Env["B"] != "1" || b.Instructions != "default\n\nbuild\n\nproject note\n\ngoal profile\n\ngoal note" {
		t.Fatalf("merged: %+v", b)
	}

	// The dispatch layer is the most specific; an edit bumps the version.
	nb := proto.ProfileBody{Instructions: "goal profile v2"}
	if p, err := st.UpdateProfile(ctx, g.ID, proto.UpdateProfileRequest{Body: &nb}, "test"); err != nil || p.Version != 2 {
		t.Fatalf("update: %+v %v", p, err)
	}
	_ = st.tx(ctx, func(tx *txn) error {
		n, _ := tx.node(node)
		p, _ := tx.project(proj.ID)
		gg, _ := tx.goalGroup(goal.ID)
		ep, _, err = tx.profileFor(n, profileInput{kind: proto.AgentClaudeCode, project: p, goal: gg, dispatchProfileID: extra.ID})
		return err
	})
	if ep.Body.Model != "m-dispatch" || ep.Label() != "a-default v1 + b-build v1 + 项目说明 + d-goal v2 + 目标说明 + f-dispatch v1" {
		t.Fatalf("with dispatch layer: %s %+v", ep.Label(), ep.Body)
	}

	// A daemon without cmd.profile gets nothing, and the preview says why.
	if _, err := st.db.ExecContext(ctx, `UPDATE nodes SET capabilities = '[]' WHERE id = ?`, node); err != nil {
		t.Fatal(err)
	}
	var note string
	_ = st.tx(ctx, func(tx *txn) error {
		n, _ := tx.node(node)
		p, _ := tx.project(proj.ID)
		ep, note, err = tx.profileFor(n, profileInput{kind: proto.AgentClaudeCode, project: p})
		return err
	})
	if ep != nil || note == "" {
		t.Fatalf("old daemon: %+v %q", ep, note)
	}

	// Assignments must point at something that exists.
	if _, err := st.CreateProfile(ctx, proto.CreateProfileRequest{Name: "x",
		Assignments: []proto.ProfileAssignment{{Scope: proto.ScopeProject, ScopeID: "proj_missing"}}}, "test"); err == nil {
		t.Fatal("unknown scope id must be rejected")
	}
}
