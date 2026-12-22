package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"agentfleet/proto"
)

const nodeCols = `id, name, hostname, os, arch, public_key, daemon_version, proto_version, labels,
	admin_state, presence, last_seen_at, inventory, capabilities, enrolled_at`

type scanner interface{ Scan(dest ...any) error }

func scanNode(r scanner) (proto.Node, error) {
	var n proto.Node
	var labels, inv, caps, enrolled string
	var seen sql.NullString
	err := r.Scan(&n.ID, &n.Name, &n.Hostname, &n.OS, &n.Arch, &n.PublicKey, &n.DaemonVersion, &n.ProtoVersion,
		&labels, &n.AdminState, &n.Presence, &seen, &inv, &caps, &enrolled)
	if err != nil {
		return n, err
	}
	_ = json.Unmarshal([]byte(labels), &n.Labels)
	_ = json.Unmarshal([]byte(caps), &n.Capabilities)
	var ib proto.InventoryBody
	if json.Unmarshal([]byte(inv), &ib) == nil {
		n.Agents, n.Resources = ib.Agents, ib.Resources
	}
	n.LastSeenAt = parseTimePtr(seen)
	n.EnrolledAt = parseTime(enrolled)
	return n, nil
}

func (t *txn) node(id string) (proto.Node, error) {
	n, err := scanNode(t.row(`SELECT `+nodeCols+` FROM nodes WHERE id = ?`, id))
	if isNoRows(err) {
		return n, notFound("node", id)
	}
	return n, err
}

// CreateEnrollToken returns the plaintext token (shown once).
func (s *SQLite) CreateEnrollToken(ctx context.Context, req proto.CreateEnrollTokenRequest) (string, time.Time, error) {
	ttl := req.TTLSec
	if ttl <= 0 {
		ttl = proto.DefaultEnrollTTLSec
	}
	uses := req.MaxUses
	if uses < 1 {
		uses = 1
	}
	if uses > proto.MaxEnrollUses {
		return "", time.Time{}, badRequest(fmt.Sprintf("max_uses is at most %d", proto.MaxEnrollUses))
	}
	tok := randomToken()
	exp := time.Now().UTC().Add(time.Duration(ttl) * time.Second)
	err := s.tx(ctx, func(t *txn) error {
		for _, g := range req.MachineGroupIDs {
			var x string
			if err := t.row(`SELECT id FROM machine_groups WHERE id = ?`, g).Scan(&x); err != nil {
				return notFound("machine group", g)
			}
		}
		_, err := t.exec(`INSERT INTO enroll_tokens(id, token_sha256, machine_group_ids, labels, state, expires_at, created_at, max_uses)
			VALUES (?,?,?,?,?,?,?,?)`, proto.NewID(proto.PrefixEnrollToken), HashToken(tok),
			mustJSON(orEmpty(req.MachineGroupIDs)), mustJSON(orEmptyMap(req.Labels)), proto.EnrollActive,
			exp.Format(time.RFC3339Nano), now(), uses)
		return err
	})
	return tok, exp, err
}

// Enroll consumes one use of a token and registers a node. A multi-use
// token (V0.7) stays active until its last use.
func (s *SQLite) Enroll(ctx context.Context, req proto.EnrollRequest) (proto.Node, error) {
	var node proto.Node
	err := s.tx(ctx, func(t *txn) error {
		var id, groups, labels, state, exp string
		var uses, maxUses int
		err := t.row(`SELECT id, machine_group_ids, labels, state, expires_at, uses, max_uses FROM enroll_tokens WHERE token_sha256 = ?`,
			HashToken(req.Token)).Scan(&id, &groups, &labels, &state, &exp, &uses, &maxUses)
		if isNoRows(err) {
			return &proto.APIError{Code: proto.ErrUnauthorized, Message: "invalid enroll token"}
		} else if err != nil {
			return err
		}
		if proto.EnrollTokenState(state) == proto.EnrollActive && time.Now().After(parseTime(exp)) {
			_, _ = t.exec(`UPDATE enroll_tokens SET state = ? WHERE id = ?`, proto.EnrollExpired, id)
			state = string(proto.EnrollExpired)
		}
		if err := proto.EnrollTokenMachine.Check(proto.EnrollTokenState(state), proto.EnrollUsed); err != nil {
			return &proto.APIError{Code: proto.ErrUnauthorized, Message: "enroll token is " + state}
		}
		if req.PublicKey == "" || req.Hostname == "" {
			return badRequest("public_key and hostname are required")
		}
		node = proto.Node{ID: proto.NewID(proto.PrefixNode), Name: req.Hostname, Hostname: req.Hostname,
			OS: req.OS, Arch: req.Arch, PublicKey: req.PublicKey, DaemonVersion: req.DaemonVersion,
			AdminState: proto.NodeActive, Presence: proto.PresenceOffline, EnrolledAt: time.Now().UTC()}
		_ = json.Unmarshal([]byte(labels), &node.Labels)
		if _, err := t.exec(`INSERT INTO nodes(id, name, hostname, os, arch, public_key, daemon_version, labels, admin_state, presence, enrolled_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,?)`, node.ID, node.Name, node.Hostname, node.OS, node.Arch, node.PublicKey,
			node.DaemonVersion, mustJSON(orEmptyMap(node.Labels)), node.AdminState, node.Presence,
			node.EnrolledAt.Format(time.RFC3339Nano)); err != nil {
			return err
		}
		// The last use moves the token to used (checked above); earlier
		// uses of a multi-use token only count.
		next := proto.EnrollTokenState(state)
		if uses+1 >= maxUses {
			next = proto.EnrollUsed
		}
		if _, err := t.exec(`UPDATE enroll_tokens SET state = ?, uses = uses + 1, used_by_node = ? WHERE id = ?`, next, node.ID, id); err != nil {
			return err
		}
		var gids []string
		_ = json.Unmarshal([]byte(groups), &gids)
		for _, g := range gids {
			if _, err := t.exec(`INSERT OR IGNORE INTO machine_group_members(group_id, node_id) VALUES (?,?)`, g, node.ID); err != nil {
				return err
			}
			if err := t.changeMachineGroup(g); err != nil {
				return err
			}
		}
		_ = t.audit("enroll", "node.enrolled", proto.EntityNode, node.ID, map[string]string{"hostname": node.Hostname})
		return t.change(proto.EntityNode, node.ID, proto.OpUpsert, node)
	})
	return node, err
}

func (s *SQLite) GetNode(ctx context.Context, id string) (proto.Node, error) {
	n, err := scanNode(s.db.QueryRowContext(ctx, `SELECT `+nodeCols+` FROM nodes WHERE id = ?`, id))
	if isNoRows(err) {
		return n, notFound("node", id)
	}
	return n, err
}

func (s *SQLite) ListNodes(ctx context.Context) ([]proto.Node, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+nodeCols+` FROM nodes ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []proto.Node{}
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// NodeConnected records a successful handshake.
func (s *SQLite) NodeConnected(ctx context.Context, id string, h proto.HelloAuth) error {
	return s.tx(ctx, func(t *txn) error {
		inv := "{}"
		if h.Inventory != nil {
			inv = mustJSON(h.Inventory)
		}
		if _, err := t.exec(`UPDATE nodes SET daemon_version = ?, proto_version = ?, capabilities = ?,
			inventory = CASE WHEN ? = '{}' THEN inventory ELSE ? END, presence = ?, last_seen_at = ? WHERE id = ?`,
			h.DaemonVersion, h.Proto, mustJSON(orEmptyCaps(h.Capabilities)), inv, inv, proto.PresenceOnline, now(), id); err != nil {
			return err
		}
		n, err := t.node(id)
		if err != nil {
			return err
		}
		return t.change(proto.EntityNode, id, proto.OpUpsert, n)
	})
}

// SetPresence updates online/offline.
func (s *SQLite) SetPresence(ctx context.Context, id string, p proto.NodePresence) error {
	return s.tx(ctx, func(t *txn) error {
		if _, err := t.exec(`UPDATE nodes SET presence = ?, last_seen_at = ? WHERE id = ?`, p, now(), id); err != nil {
			return err
		}
		n, err := t.node(id)
		if err != nil {
			return err
		}
		return t.change(proto.EntityNode, id, proto.OpUpsert, n)
	})
}

// ResetPresence marks every node offline. The hub calls it at start: no node
// can be connected yet, and a previous process may have died before its
// connection handlers recorded the disconnect (V0.6).
func (s *SQLite) ResetPresence(ctx context.Context) (int, error) {
	var n int
	err := s.tx(ctx, func(t *txn) error {
		rows, err := t.query(`SELECT id FROM nodes WHERE presence != ?`, proto.PresenceOffline)
		if err != nil {
			return err
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		rows.Close()
		for _, id := range ids {
			if _, err := t.exec(`UPDATE nodes SET presence = ? WHERE id = ?`, proto.PresenceOffline, id); err != nil {
				return err
			}
			nd, err := t.node(id)
			if err != nil {
				return err
			}
			if err := t.change(proto.EntityNode, id, proto.OpUpsert, nd); err != nil {
				return err
			}
		}
		n = len(ids)
		return nil
	})
	return n, err
}

// UpdateNode applies operator edits; admin_state goes through NodeAdminMachine.
func (s *SQLite) UpdateNode(ctx context.Context, id, actor string, req proto.UpdateNodeRequest) (proto.Node, error) {
	var n proto.Node
	err := s.tx(ctx, func(t *txn) error {
		var err error
		if n, err = t.node(id); err != nil {
			return err
		}
		if req.Name != nil {
			n.Name = *req.Name
		}
		if req.Labels != nil {
			n.Labels = req.Labels
		}
		if req.AdminState != nil && *req.AdminState != n.AdminState {
			if err := proto.NodeAdminMachine.Check(n.AdminState, *req.AdminState); err != nil {
				return err
			}
			n.AdminState = *req.AdminState
			_ = t.audit(actor, "node.admin_state", proto.EntityNode, id, n.AdminState)
		}
		if _, err := t.exec(`UPDATE nodes SET name = ?, labels = ?, admin_state = ? WHERE id = ?`,
			n.Name, mustJSON(orEmptyMap(n.Labels)), n.AdminState, id); err != nil {
			return err
		}
		return t.change(proto.EntityNode, id, proto.OpUpsert, n)
	})
	return n, err
}

// NodeAuth returns what the gateway needs to authenticate a node.
func (s *SQLite) NodeAuth(ctx context.Context, id string) (pubKey string, state proto.NodeAdminState, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT public_key, admin_state FROM nodes WHERE id = ?`, id).Scan(&pubKey, &state)
	if isNoRows(err) {
		err = notFound("node", id)
	}
	return
}

// ---------------------------------------------------------------------------
// machine groups / goal groups

func (t *txn) machineGroup(id string) (proto.MachineGroup, error) {
	var g proto.MachineGroup
	if err := t.row(`SELECT id, name, description FROM machine_groups WHERE id = ?`, id).Scan(&g.ID, &g.Name, &g.Description); err != nil {
		if isNoRows(err) {
			return g, notFound("machine group", id)
		}
		return g, err
	}
	rows, err := t.query(`SELECT node_id FROM machine_group_members WHERE group_id = ? ORDER BY node_id`, id)
	if err != nil {
		return g, err
	}
	defer rows.Close()
	g.NodeIDs = []string{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return g, err
		}
		g.NodeIDs = append(g.NodeIDs, n)
	}
	return g, rows.Err()
}

func (t *txn) changeMachineGroup(id string) error {
	g, err := t.machineGroup(id)
	if err != nil {
		return err
	}
	return t.change(proto.EntityMachineGroup, id, proto.OpUpsert, g)
}

func (s *SQLite) CreateMachineGroup(ctx context.Context, req proto.CreateMachineGroupRequest) (proto.MachineGroup, error) {
	var g proto.MachineGroup
	if req.Name == "" {
		return g, badRequest("name is required")
	}
	err := s.tx(ctx, func(t *txn) error {
		id := proto.NewID(proto.PrefixMachineGroup)
		if _, err := t.exec(`INSERT INTO machine_groups(id, name, description) VALUES (?,?,?)`, id, req.Name, req.Description); err != nil {
			return conflict("machine group name already exists")
		}
		for _, n := range req.NodeIDs {
			if _, err := t.node(n); err != nil {
				return err
			}
			if _, err := t.exec(`INSERT INTO machine_group_members(group_id, node_id) VALUES (?,?)`, id, n); err != nil {
				return err
			}
		}
		var err error
		if g, err = t.machineGroup(id); err != nil {
			return err
		}
		return t.change(proto.EntityMachineGroup, id, proto.OpUpsert, g)
	})
	return g, err
}

// SetMachineGroupMembers replaces the member list.
func (s *SQLite) SetMachineGroupMembers(ctx context.Context, id string, nodeIDs []string) (proto.MachineGroup, error) {
	var g proto.MachineGroup
	err := s.tx(ctx, func(t *txn) error {
		if _, err := t.machineGroup(id); err != nil {
			return err
		}
		if _, err := t.exec(`DELETE FROM machine_group_members WHERE group_id = ?`, id); err != nil {
			return err
		}
		for _, n := range nodeIDs {
			if _, err := t.node(n); err != nil {
				return err
			}
			if _, err := t.exec(`INSERT INTO machine_group_members(group_id, node_id) VALUES (?,?)`, id, n); err != nil {
				return err
			}
		}
		var err error
		if g, err = t.machineGroup(id); err != nil {
			return err
		}
		return t.change(proto.EntityMachineGroup, id, proto.OpUpsert, g)
	})
	return g, err
}

func (s *SQLite) ListMachineGroups(ctx context.Context) ([]proto.MachineGroup, error) {
	out := []proto.MachineGroup{}
	err := s.tx(ctx, func(t *txn) error {
		rows, err := t.query(`SELECT id FROM machine_groups ORDER BY name`)
		if err != nil {
			return err
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		rows.Close()
		for _, id := range ids {
			g, err := t.machineGroup(id)
			if err != nil {
				return err
			}
			out = append(out, g)
		}
		return nil
	})
	return out, err
}

func (s *SQLite) CreateGoalGroup(ctx context.Context, req proto.CreateGoalGroupRequest) (proto.GoalGroup, error) {
	g := proto.GoalGroup{ID: proto.NewID(proto.PrefixGoalGroup), Name: req.Name, Description: req.Description,
		DefaultAutonomy: req.DefaultAutonomy, Instructions: req.Instructions, CreatedAt: time.Now().UTC()}
	if req.Name == "" {
		return g, badRequest("name is required")
	}
	err := s.tx(ctx, func(t *txn) error {
		if _, err := t.exec(`INSERT INTO goal_groups(id, name, description, default_autonomy, created_at, instructions) VALUES (?,?,?,?,?,?)`,
			g.ID, g.Name, g.Description, g.DefaultAutonomy, g.CreatedAt.Format(time.RFC3339Nano), g.Instructions); err != nil {
			return err
		}
		return t.change(proto.EntityGoalGroup, g.ID, proto.OpUpsert, g)
	})
	return g, err
}

// UpdateGoalGroup edits or archives a goal group (V0.7).
func (s *SQLite) UpdateGoalGroup(ctx context.Context, id string, req proto.UpdateGoalGroupRequest) (proto.GoalGroup, error) {
	var g proto.GoalGroup
	err := s.tx(ctx, func(t *txn) (err error) {
		if g, err = t.goalGroup(id); err != nil {
			return err
		}
		if req.Name != nil {
			if g.Name = strings.TrimSpace(*req.Name); g.Name == "" {
				return badRequest("name cannot be empty")
			}
		}
		if req.Description != nil {
			g.Description = *req.Description
		}
		if req.DefaultAutonomy != nil {
			g.DefaultAutonomy = *req.DefaultAutonomy
		}
		if req.Archived != nil {
			g.Archived = *req.Archived
		}
		if req.Instructions != nil {
			g.Instructions = strings.TrimSpace(*req.Instructions)
		}
		if _, err := t.exec(`UPDATE goal_groups SET name = ?, description = ?, default_autonomy = ?, archived = ?, instructions = ? WHERE id = ?`,
			g.Name, g.Description, g.DefaultAutonomy, g.Archived, g.Instructions, id); err != nil {
			return err
		}
		return t.change(proto.EntityGoalGroup, id, proto.OpUpsert, g)
	})
	return g, err
}

func (s *SQLite) ListGoalGroups(ctx context.Context) ([]proto.GoalGroup, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, description, default_autonomy, archived, created_at, instructions FROM goal_groups ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []proto.GoalGroup{}
	for rows.Next() {
		var g proto.GoalGroup
		var created string
		if err := rows.Scan(&g.ID, &g.Name, &g.Description, &g.DefaultAutonomy, &g.Archived, &created, &g.Instructions); err != nil {
			return nil, err
		}
		g.CreatedAt = parseTime(created)
		out = append(out, g)
	}
	return out, rows.Err()
}

func (t *txn) goalGroup(id string) (proto.GoalGroup, error) {
	var g proto.GoalGroup
	var created string
	err := t.row(`SELECT id, name, description, default_autonomy, archived, created_at, instructions FROM goal_groups WHERE id = ?`, id).
		Scan(&g.ID, &g.Name, &g.Description, &g.DefaultAutonomy, &g.Archived, &created, &g.Instructions)
	if isNoRows(err) {
		return g, notFound("goal group", id)
	}
	g.CreatedAt = parseTime(created)
	return g, err
}

// ---------------------------------------------------------------------------
// projects

func (t *txn) project(id string) (proto.Project, error) {
	var p proto.Project
	var remote sql.NullString
	err := t.row(`SELECT id, name, vcs_remote, default_branch, default_autonomy, instructions FROM projects WHERE id = ?`, id).
		Scan(&p.ID, &p.Name, &remote, &p.DefaultBranch, &p.DefaultAutonomy, &p.Instructions)
	if isNoRows(err) {
		return p, notFound("project", id)
	} else if err != nil {
		return p, err
	}
	p.VCSRemote = remote.String
	rows, err := t.query(`SELECT node_id, path, discovered FROM project_locations WHERE project_id = ? ORDER BY node_id`, id)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	p.Locations = []proto.ProjectLocation{}
	for rows.Next() {
		l := proto.ProjectLocation{ProjectID: id}
		if err := rows.Scan(&l.NodeID, &l.Path, &l.Discovered); err != nil {
			return p, err
		}
		p.Locations = append(p.Locations, l)
	}
	return p, rows.Err()
}

func (s *SQLite) CreateProject(ctx context.Context, req proto.CreateProjectRequest) (proto.Project, error) {
	var p proto.Project
	if req.Name == "" {
		return p, badRequest("name is required")
	}
	err := s.tx(ctx, func(t *txn) error {
		id := proto.NewID(proto.PrefixProject)
		if _, err := t.exec(`INSERT INTO projects(id, name, vcs_remote, default_branch, default_autonomy) VALUES (?,?,?,?,?)`,
			id, req.Name, nullStr(req.VCSRemote), req.DefaultBranch, req.DefaultAutonomy); err != nil {
			return conflict("project with this vcs_remote already exists")
		}
		for _, l := range req.Locations {
			if err := t.addLocation(id, l.NodeID, l.Path); err != nil {
				return err
			}
		}
		var err error
		if p, err = t.project(id); err != nil {
			return err
		}
		return t.change(proto.EntityProject, id, proto.OpUpsert, p)
	})
	return p, err
}

func (t *txn) addLocation(projectID, nodeID, path string) error {
	if nodeID == "" || path == "" {
		return badRequest("location needs node_id and path")
	}
	if _, err := t.node(nodeID); err != nil {
		return err
	}
	_, err := t.exec(`INSERT OR IGNORE INTO project_locations(project_id, node_id, path) VALUES (?,?,?)`, projectID, nodeID, path)
	return err
}

func (s *SQLite) AddProjectLocation(ctx context.Context, projectID string, req proto.AddProjectLocationRequest) (proto.Project, error) {
	var p proto.Project
	locs := req.Locations
	if req.NodeID != "" || req.Path != "" || len(locs) == 0 {
		locs = append([]proto.ProjectLocation{{NodeID: req.NodeID, Path: req.Path}}, locs...)
	}
	err := s.tx(ctx, func(t *txn) error {
		if _, err := t.project(projectID); err != nil {
			return err
		}
		for _, l := range locs {
			if err := t.addLocation(projectID, l.NodeID, l.Path); err != nil {
				return err
			}
		}
		var err error
		if p, err = t.project(projectID); err != nil {
			return err
		}
		return t.change(proto.EntityProject, projectID, proto.OpUpsert, p)
	})
	return p, err
}

// UpdateProject renames a project or sets its git remote (V0.7).
func (s *SQLite) UpdateProject(ctx context.Context, id string, req proto.UpdateProjectRequest) (proto.Project, error) {
	var p proto.Project
	err := s.tx(ctx, func(t *txn) error {
		if _, err := t.project(id); err != nil {
			return err
		}
		if req.Name != nil {
			name := strings.TrimSpace(*req.Name)
			if name == "" {
				return badRequest("name cannot be empty")
			}
			if _, err := t.exec(`UPDATE projects SET name = ? WHERE id = ?`, name, id); err != nil {
				return err
			}
		}
		if req.VCSRemote != nil {
			if _, err := t.exec(`UPDATE projects SET vcs_remote = ? WHERE id = ?`, nullStr(strings.TrimSpace(*req.VCSRemote)), id); err != nil {
				return conflict("another project already has this vcs_remote")
			}
		}
		if req.Instructions != nil {
			if _, err := t.exec(`UPDATE projects SET instructions = ? WHERE id = ?`, strings.TrimSpace(*req.Instructions), id); err != nil {
				return err
			}
		}
		var err error
		if p, err = t.project(id); err != nil {
			return err
		}
		return t.change(proto.EntityProject, id, proto.OpUpsert, p)
	})
	return p, err
}

// MergeProjects folds others into id: checkouts and sessions move over and
// the others are deleted, all in one transaction with a change row for
// everything the GUI shows (V0.7). Dispatches keep their original target as
// history.
func (s *SQLite) MergeProjects(ctx context.Context, id string, others []string) (proto.Project, error) {
	var p proto.Project
	err := s.tx(ctx, func(t *txn) error {
		if _, err := t.project(id); err != nil {
			return err
		}
		for _, o := range others {
			if o == id {
				return badRequest("a project cannot be merged into itself")
			}
			if _, err := t.project(o); err != nil {
				return err
			}
			if _, err := t.exec(`INSERT OR IGNORE INTO project_locations(project_id, node_id, path, discovered)
				SELECT ?, node_id, path, discovered FROM project_locations WHERE project_id = ?`, id, o); err != nil {
				return err
			}
			rows, err := t.query(`SELECT id FROM sessions WHERE project_id = ?`, o)
			if err != nil {
				return err
			}
			var moved []string
			for rows.Next() {
				var sid string
				if err := rows.Scan(&sid); err != nil {
					rows.Close()
					return err
				}
				moved = append(moved, sid)
			}
			rows.Close()
			if _, err := t.exec(`UPDATE sessions SET project_id = ? WHERE project_id = ?`, id, o); err != nil {
				return err
			}
			for _, sid := range moved {
				sess, err := t.session(sid)
				if err != nil {
					return err
				}
				if err := t.change(proto.EntitySession, sid, proto.OpUpsert, sess); err != nil {
					return err
				}
			}
			if _, err := t.exec(`DELETE FROM projects WHERE id = ?`, o); err != nil {
				return err
			}
			if err := t.change(proto.EntityProject, o, proto.OpDelete, nil); err != nil {
				return err
			}
		}
		var err error
		if p, err = t.project(id); err != nil {
			return err
		}
		return t.change(proto.EntityProject, id, proto.OpUpsert, p)
	})
	return p, err
}

func (s *SQLite) ListProjects(ctx context.Context) ([]proto.Project, error) {
	out := []proto.Project{}
	err := s.tx(ctx, func(t *txn) error {
		rows, err := t.query(`SELECT id FROM projects ORDER BY name`)
		if err != nil {
			return err
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		rows.Close()
		for _, id := range ids {
			p, err := t.project(id)
			if err != nil {
				return err
			}
			out = append(out, p)
		}
		return nil
	})
	return out, err
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func orEmptyMap(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

func orEmptyCaps(c []proto.Capability) []proto.Capability {
	if c == nil {
		return []proto.Capability{}
	}
	return c
}
