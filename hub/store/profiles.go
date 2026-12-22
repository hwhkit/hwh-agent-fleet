package store

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"agentfleet/proto"
)

// ---------------------------------------------------------------------------
// agent profiles (V0.8 design §5.2)

const profileCols = `id, name, agent_kind, version, body, archived, created_at, updated_at`

func scanProfile(r scanner) (proto.AgentProfile, error) {
	var p proto.AgentProfile
	var body, created, updated string
	if err := r.Scan(&p.ID, &p.Name, &p.AgentKind, &p.Version, &body, &p.Archived, &created, &updated); err != nil {
		return p, err
	}
	_ = json.Unmarshal([]byte(body), &p.Body)
	p.CreatedAt, p.UpdatedAt = parseTime(created), parseTime(updated)
	p.Assignments = []proto.ProfileAssignment{}
	return p, nil
}

func (t *txn) profile(id string) (proto.AgentProfile, error) {
	p, err := scanProfile(t.row(`SELECT `+profileCols+` FROM agent_profiles WHERE id = ?`, id))
	if isNoRows(err) {
		return p, notFound("profile", id)
	} else if err != nil {
		return p, err
	}
	p.Assignments, err = t.assignments(id)
	return p, err
}

func (t *txn) assignments(id string) ([]proto.ProfileAssignment, error) {
	rows, err := t.query(`SELECT scope, scope_id FROM profile_assignments WHERE profile_id = ? ORDER BY scope, scope_id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []proto.ProfileAssignment{}
	for rows.Next() {
		var a proto.ProfileAssignment
		if err := rows.Scan(&a.Scope, &a.ScopeID); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// checkAssignments validates scopes and that the scope ids exist.
func (t *txn) checkAssignments(list []proto.ProfileAssignment) ([]proto.ProfileAssignment, error) {
	seen := map[proto.ProfileAssignment]bool{}
	out := []proto.ProfileAssignment{}
	for _, a := range list {
		a.ScopeID = strings.TrimSpace(a.ScopeID)
		var table string
		switch a.Scope {
		case proto.ScopeDefault:
			a.ScopeID = ""
		case proto.ScopeMachineGroup:
			table = "machine_groups"
		case proto.ScopeProject:
			table = "projects"
		case proto.ScopeGoalGroup:
			table = "goal_groups"
		default:
			return nil, badRequest("assignment scope must be default, machine_group, project or goal_group")
		}
		if table != "" {
			var x string
			if err := t.row(`SELECT id FROM `+table+` WHERE id = ?`, a.ScopeID).Scan(&x); err != nil {
				if isNoRows(err) {
					return nil, badRequest(fmt.Sprintf("%s %q does not exist", a.Scope, a.ScopeID))
				}
				return nil, err
			}
		}
		if !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	return out, nil
}

func (t *txn) setAssignments(id string, list []proto.ProfileAssignment) error {
	if _, err := t.exec(`DELETE FROM profile_assignments WHERE profile_id = ?`, id); err != nil {
		return err
	}
	for _, a := range list {
		if _, err := t.exec(`INSERT INTO profile_assignments(profile_id, scope, scope_id) VALUES (?,?,?)`, id, a.Scope, a.ScopeID); err != nil {
			return err
		}
	}
	return nil
}

func checkProfile(name string, kind proto.AgentKind, body proto.ProfileBody) error {
	if strings.TrimSpace(name) == "" {
		return badRequest("name is required")
	}
	if kind != "" && !proto.ValidAgentKind(kind) {
		return badRequest("agent_kind must be lowercase letters, digits and underscores")
	}
	if err := body.Validate(); err != nil {
		return badRequest(err.Error())
	}
	return nil
}

// CreateProfile stores version 1 of a new profile.
func (s *SQLite) CreateProfile(ctx context.Context, req proto.CreateProfileRequest, actor string) (proto.AgentProfile, error) {
	var p proto.AgentProfile
	if err := checkProfile(req.Name, req.AgentKind, req.Body); err != nil {
		return p, err
	}
	err := s.tx(ctx, func(t *txn) error {
		list, err := t.checkAssignments(req.Assignments)
		if err != nil {
			return err
		}
		nowT := time.Now().UTC()
		p = proto.AgentProfile{ID: proto.NewID(proto.PrefixProfile), Name: strings.TrimSpace(req.Name), AgentKind: req.AgentKind,
			Version: 1, Body: req.Body, Assignments: list, CreatedAt: nowT, UpdatedAt: nowT}
		if _, err := t.exec(`INSERT INTO agent_profiles(`+profileCols+`) VALUES (?,?,?,?,?,?,?,?)`, p.ID, p.Name, p.AgentKind,
			p.Version, mustJSON(p.Body), false, nowT.Format(time.RFC3339Nano), nowT.Format(time.RFC3339Nano)); err != nil {
			return err
		}
		if err := t.setAssignments(p.ID, list); err != nil {
			return err
		}
		if err := t.change(proto.EntityProfile, p.ID, proto.OpUpsert, p); err != nil {
			return err
		}
		return t.audit(actor, "profile.created", proto.EntityProfile, p.ID, map[string]any{"name": p.Name})
	})
	return p, err
}

// UpdateProfile edits a profile. A changed body bumps the version: the next
// turn of each session it applies to runs with it.
func (s *SQLite) UpdateProfile(ctx context.Context, id string, req proto.UpdateProfileRequest, actor string) (proto.AgentProfile, error) {
	var p proto.AgentProfile
	err := s.tx(ctx, func(t *txn) (err error) {
		if p, err = t.profile(id); err != nil {
			return err
		}
		if req.Name != nil {
			p.Name = strings.TrimSpace(*req.Name)
		}
		if req.AgentKind != nil {
			p.AgentKind = *req.AgentKind
		}
		if req.Body != nil && mustJSON(*req.Body) != mustJSON(p.Body) {
			p.Body = *req.Body
			p.Version++
		}
		if req.Archived != nil {
			p.Archived = *req.Archived
		}
		if err := checkProfile(p.Name, p.AgentKind, p.Body); err != nil {
			return err
		}
		if req.Assignments != nil {
			if p.Assignments, err = t.checkAssignments(*req.Assignments); err != nil {
				return err
			}
			if err := t.setAssignments(id, p.Assignments); err != nil {
				return err
			}
		}
		p.UpdatedAt = time.Now().UTC()
		if _, err := t.exec(`UPDATE agent_profiles SET name = ?, agent_kind = ?, version = ?, body = ?, archived = ?, updated_at = ? WHERE id = ?`,
			p.Name, p.AgentKind, p.Version, mustJSON(p.Body), p.Archived, p.UpdatedAt.Format(time.RFC3339Nano), id); err != nil {
			return err
		}
		if err := t.change(proto.EntityProfile, id, proto.OpUpsert, p); err != nil {
			return err
		}
		return t.audit(actor, "profile.updated", proto.EntityProfile, id, map[string]any{"version": p.Version})
	})
	return p, err
}

// ListProfiles returns every profile, archived ones included.
func (s *SQLite) ListProfiles(ctx context.Context) ([]proto.AgentProfile, error) {
	out := []proto.AgentProfile{}
	err := s.tx(ctx, func(t *txn) error {
		rows, err := t.query(`SELECT ` + profileCols + ` FROM agent_profiles ORDER BY name, id`)
		if err != nil {
			return err
		}
		for rows.Next() {
			p, err := scanProfile(rows)
			if err != nil {
				rows.Close()
				return err
			}
			out = append(out, p)
		}
		rows.Close()
		for i := range out {
			if out[i].Assignments, err = t.assignments(out[i].ID); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

// scopeRank orders layers from the least to the most specific
// (default › machine group › project › goal › dispatch, design §5.2).
var scopeRank = map[string]int{proto.ScopeDefault: 0, proto.ScopeMachineGroup: 1, proto.ScopeProject: 2, proto.ScopeGoalGroup: 3}

// profileInput is what a turn's effective profile depends on.
type profileInput struct {
	kind              proto.AgentKind
	nodeID            string
	project           proto.Project
	goal              proto.GoalGroup // zero when the session has none
	dispatchProfileID string
}

// effectiveProfile merges every applicable profile with the project and
// goal instructions (§7.1). Nil when nothing applies.
func (t *txn) effectiveProfile(in profileInput) (*proto.EffectiveProfile, error) {
	rows, err := t.query(`SELECT p.id, p.name, p.version, p.body, a.scope
		FROM profile_assignments a JOIN agent_profiles p ON p.id = a.profile_id
		WHERE p.archived = 0 AND (p.agent_kind = '' OR p.agent_kind = ?) AND (
			a.scope = 'default'
			OR (a.scope = 'machine_group' AND a.scope_id IN (SELECT group_id FROM machine_group_members WHERE node_id = ?))
			OR (a.scope = 'project' AND a.scope_id = ?)
			OR (a.scope = 'goal_group' AND a.scope_id = ?))`,
		in.kind, in.nodeID, in.project.ID, in.goal.ID)
	if err != nil {
		return nil, err
	}
	type hit struct {
		id, name string
		version  int
		body     proto.ProfileBody
		rank     int
	}
	best := map[string]hit{} // a profile assigned at several scopes counts once, at its most specific
	for rows.Next() {
		var h hit
		var body, scope string
		if err := rows.Scan(&h.id, &h.name, &h.version, &body, &scope); err != nil {
			rows.Close()
			return nil, err
		}
		_ = json.Unmarshal([]byte(body), &h.body)
		h.rank = scopeRank[scope]
		if prev, ok := best[h.id]; !ok || h.rank > prev.rank {
			best[h.id] = h
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if in.dispatchProfileID != "" {
		p, err := t.profile(in.dispatchProfileID)
		if err != nil {
			return nil, err
		}
		if !p.Archived && (p.AgentKind == "" || p.AgentKind == in.kind) {
			best[p.ID] = hit{id: p.ID, name: p.Name, version: p.Version, body: p.Body, rank: 9}
		}
	}
	hits := make([]hit, 0, len(best))
	for _, h := range best {
		hits = append(hits, h)
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].rank != hits[j].rank {
			return hits[i].rank < hits[j].rank
		}
		return hits[i].name < hits[j].name
	})
	var layers []proto.ProfileLayer
	add := func(rank int) {
		for _, h := range hits {
			if h.rank == rank {
				layers = append(layers, proto.ProfileLayer{Source: fmt.Sprintf("%s v%d", h.name, h.version), Body: h.body})
			}
		}
	}
	add(0)
	add(1)
	add(2)
	if s := strings.TrimSpace(in.project.Instructions); s != "" {
		layers = append(layers, proto.ProfileLayer{Source: "项目说明", Body: proto.ProfileBody{Instructions: s}})
	}
	add(3)
	if s := strings.TrimSpace(in.goal.Instructions); s != "" {
		layers = append(layers, proto.ProfileLayer{Source: "目标说明", Body: proto.ProfileBody{Instructions: s}})
	}
	add(9)
	return proto.MergeProfiles(layers), nil
}

// nodeHasCap reports whether a node declared a capability.
func nodeHasCap(n proto.Node, c proto.Capability) bool {
	for _, x := range n.Capabilities {
		if x == c {
			return true
		}
	}
	return false
}

// profileFor returns the profile a turn on node n carries, and the label
// recorded on the session. A node whose daemon predates profiles gets none
// (note says why) rather than a profile it would silently ignore.
func (t *txn) profileFor(n proto.Node, in profileInput) (ep *proto.EffectiveProfile, note string, err error) {
	in.nodeID = n.ID
	if ep, err = t.effectiveProfile(in); err != nil || ep == nil {
		return nil, "", err
	}
	if !nodeHasCap(n, proto.CapProfile) {
		return nil, "这台机器的 daemon 版本过旧，配置档不会生效（" + ep.Label() + "）", nil
	}
	if len(ep.Body.Secrets) > 0 && !nodeHasCap(n, proto.CapRPCSecret) {
		return ep, "这台机器没有开启 accept_secrets：配置档需要的凭据（" + strings.Join(ep.Body.Secrets, "、") + "）不会下发，任务会被拒绝", nil
	}
	return ep, "", nil
}

// sessionProfile is the profile for a follow-up turn of sess.
func (t *txn) sessionProfile(sess proto.Session) (*proto.EffectiveProfile, error) {
	n, err := t.node(sess.NodeID)
	if err != nil {
		return nil, err
	}
	in := profileInput{kind: sess.AgentKind}
	if sess.ProjectID != "" {
		if in.project, err = t.project(sess.ProjectID); err != nil && !isNotFound(err) {
			return nil, err
		}
	}
	if sess.GoalGroupID != "" {
		if in.goal, err = t.goalGroup(sess.GoalGroupID); err != nil && !isNotFound(err) {
			return nil, err
		}
	}
	if sess.DispatchID != "" {
		_ = t.row(`SELECT profile_id FROM dispatches WHERE id = ?`, sess.DispatchID).Scan(&in.dispatchProfileID)
	}
	ep, _, err := t.profileFor(n, in)
	return ep, err
}
