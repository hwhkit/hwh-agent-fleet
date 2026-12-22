package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"agentfleet/proto"
)

const sessionCols = `id, node_id, project_id, agent_kind, goal_group_id, dispatch_id, origin, title, state,
	state_version, autonomy, native_session_id, workdir, worktree, last_turn_outcome, summary, unread, usage,
	created_at, updated_at, git_summary, archived, profile, handoff_from`

func scanSession(r scanner) (proto.Session, error) {
	var s proto.Session
	var goal, dsp, native, wt, usage, git sql.NullString
	var created, updated string
	err := r.Scan(&s.ID, &s.NodeID, &s.ProjectID, &s.AgentKind, &goal, &dsp, &s.Origin, &s.Title, &s.State,
		&s.StateVersion, &s.Autonomy, &native, &s.Workdir, &wt, &s.LastTurnOutcome, &s.Summary, &s.Unread, &usage,
		&created, &updated, &git, &s.Archived, &s.Profile, &s.HandoffFrom)
	if err != nil {
		return s, err
	}
	s.GoalGroupID, s.DispatchID, s.NativeSessionID = goal.String, dsp.String, native.String
	if wt.Valid {
		s.Worktree = &proto.Worktree{}
		_ = json.Unmarshal([]byte(wt.String), s.Worktree)
	}
	if usage.Valid {
		s.Usage = &proto.Usage{}
		_ = json.Unmarshal([]byte(usage.String), s.Usage)
	}
	if git.Valid {
		s.GitSummary = &proto.GitSummaryBody{}
		_ = json.Unmarshal([]byte(git.String), s.GitSummary)
	}
	s.CreatedAt, s.UpdatedAt = parseTime(created), parseTime(updated)
	return s, nil
}

func (t *txn) session(id string) (proto.Session, error) {
	s, err := scanSession(t.row(`SELECT `+sessionCols+` FROM sessions WHERE id = ?`, id))
	if isNoRows(err) {
		return s, notFound("session", id)
	}
	return s, err
}

func (t *txn) insertSession(s proto.Session) error {
	_, err := t.exec(`INSERT INTO sessions(`+sessionCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		s.ID, s.NodeID, s.ProjectID, s.AgentKind, nullStr(s.GoalGroupID), nullStr(s.DispatchID), s.Origin, s.Title,
		s.State, s.StateVersion, s.Autonomy, nullStr(s.NativeSessionID), s.Workdir, nil, s.LastTurnOutcome,
		s.Summary, s.Unread, nil, s.CreatedAt.Format(time.RFC3339Nano), s.UpdatedAt.Format(time.RFC3339Nano), nil, s.Archived, s.Profile, s.HandoffFrom)
	if err != nil {
		return err
	}
	return t.change(proto.EntitySession, s.ID, proto.OpUpsert, s)
}

// saveSession writes all mutable fields and emits a change.
func (t *txn) saveSession(s *proto.Session) error {
	return t.saveSessionAt(s, time.Now())
}

// saveSessionAt is saveSession with an explicit updated_at: observed sessions
// keep the native session's last activity, not the time it was synced.
func (t *txn) saveSessionAt(s *proto.Session, at time.Time) error {
	if at.After(s.UpdatedAt) {
		s.Archived = false // new activity brings an archived session back
	}
	s.UpdatedAt = at.UTC()
	var wt, usage, git any
	if s.GitSummary != nil {
		git = mustJSON(s.GitSummary)
	}
	if s.Worktree != nil {
		wt = mustJSON(s.Worktree)
	}
	if s.Usage != nil {
		usage = mustJSON(s.Usage)
	}
	_, err := t.exec(`UPDATE sessions SET state = ?, state_version = ?, native_session_id = ?, workdir = ?, worktree = ?,
		last_turn_outcome = ?, summary = ?, unread = ?, usage = ?, title = ?, updated_at = ?, git_summary = ?, archived = ?, profile = ?, handoff_from = ? WHERE id = ?`,
		s.State, s.StateVersion, nullStr(s.NativeSessionID), s.Workdir, wt, s.LastTurnOutcome, s.Summary, s.Unread,
		usage, s.Title, s.UpdatedAt.Format(time.RFC3339Nano), git, s.Archived, s.Profile, s.HandoffFrom, s.ID)
	if err != nil {
		return err
	}
	return t.change(proto.EntitySession, s.ID, proto.OpUpsert, s)
}

// hubTransition is a hub-authoritative session transition (pending / cancel).
func (t *txn) hubTransition(s *proto.Session, to proto.SessionState, reason string) error {
	if err := proto.SessionMachine.Check(s.State, to); err != nil {
		return err
	}
	s.State = to
	if to == proto.SessionFailed || to == proto.SessionStopped {
		s.Unread = true
	}
	if reason != "" {
		s.Summary = reason
	}
	return t.saveSession(s)
}

// ---------------------------------------------------------------------------
// commands (hub side)

func (t *txn) enqueueCommand(nodeID string, c proto.CommandPayload) (uint64, error) {
	var seq uint64
	if err := t.row(`SELECT next_cseq FROM nodes WHERE id = ?`, nodeID).Scan(&seq); err != nil {
		return 0, err
	}
	if _, err := t.exec(`UPDATE nodes SET next_cseq = ? WHERE id = ?`, seq+1, nodeID); err != nil {
		return 0, err
	}
	var deadline any
	if c.Deadline != nil {
		deadline = c.Deadline.UTC().Format(time.RFC3339Nano)
	}
	body := string(c.Body)
	if body == "" {
		body = "{}"
	}
	if _, err := t.exec(`INSERT INTO commands(id, node_id, seq, session_id, kind, body, state, deadline, created_at)
		VALUES (?,?,?,?,?,?,?,?,?)`, c.CommandID, nodeID, seq, nullStr(c.SessionID), c.Kind, body,
		proto.CommandQueued, deadline, now()); err != nil {
		return 0, err
	}
	t.wakeNode(nodeID)
	return seq, nil
}

// ---------------------------------------------------------------------------
// dispatch

// CreateDispatch resolves the target selector and fans out sessions + start
// commands in one transaction. Re-posting the same dispatch id is idempotent.
func (s *SQLite) CreateDispatch(ctx context.Context, req proto.CreateDispatchRequest, actor string) (proto.CreateDispatchResponse, error) {
	var resp proto.CreateDispatchResponse
	if strings.TrimSpace(req.Instruction) == "" {
		return resp, badRequest("instruction is required")
	}
	if err := checkTarget(req.Target); err != nil {
		return resp, err
	}
	if req.WorkdirMode == "" {
		req.WorkdirMode = proto.WorkdirInPlace
	}
	if req.WorkdirMode != proto.WorkdirInPlace {
		return resp, &proto.APIError{Code: proto.ErrUnsupported, Message: "workdir_mode worktree arrives in M3"}
	}
	if req.ID == "" {
		req.ID = proto.NewID(proto.PrefixDispatch)
	} else if err := proto.ParseID(req.ID, proto.PrefixDispatch); err != nil {
		return resp, badRequest(err.Error())
	}

	err := s.tx(ctx, func(t *txn) error {
		// Idempotency: same id returns the original result.
		var existing string
		if err := t.row(`SELECT id FROM dispatches WHERE id = ?`, req.ID).Scan(&existing); err == nil {
			return t.loadDispatchResponse(req.ID, &resp)
		}
		if err := t.checkEmergency(); err != nil {
			return err
		}
		dp, err := t.planDispatch(req)
		if err != nil {
			return err
		}
		plans := dp.preview.Targets
		resp.Skipped = dp.preview.Skipped
		nowT := time.Now().UTC()
		var deadline *time.Time
		if req.TTLSec > 0 {
			d := nowT.Add(time.Duration(req.TTLSec) * time.Second)
			deadline = &d
		}
		d := proto.Dispatch{ID: req.ID, Instruction: req.Instruction, Target: req.Target, Autonomy: req.Autonomy,
			WorkdirMode: req.WorkdirMode, GoalGroupID: req.GoalGroupID, CreatedBy: actor, CreatedAt: nowT, ProfileID: req.ProfileID}

		if len(plans) == 0 {
			return &proto.APIError{Code: proto.ErrUnsupported, Message: noTargetMessage("no node matched the target", resp.Skipped),
				Details: map[string]any{"skipped": resp.Skipped}}
		}

		if _, err := t.exec(`INSERT INTO dispatches(id, instruction, target, autonomy, workdir_mode, goal_group_id, created_by, created_at, profile_id)
			VALUES (?,?,?,?,?,?,?,?,?)`, d.ID, d.Instruction, mustJSON(d.Target), d.Autonomy, d.WorkdirMode,
			nullStr(d.GoalGroupID), d.CreatedBy, d.CreatedAt.Format(time.RFC3339Nano), d.ProfileID); err != nil {
			return err
		}
		if err := t.change(proto.EntityDispatch, d.ID, proto.OpUpsert, d); err != nil {
			return err
		}
		resp.Dispatch = d
		if resp.Sessions, err = t.startSessions(d, req, dp, plans, deadline); err != nil {
			return err
		}
		return t.audit(actor, "dispatch.created", proto.EntityDispatch, d.ID, map[string]any{"sessions": len(resp.Sessions)})
	})
	return resp, err
}

// startSessions creates one pending session per planned node with its first
// turn and queues the start command.
func (t *txn) startSessions(d proto.Dispatch, req proto.CreateDispatchRequest, dp dispatchPlan,
	plans []proto.DispatchTarget, deadline *time.Time) ([]proto.Session, error) {
	var out []proto.Session
	project, autonomy := dp.project, dp.preview.Autonomy
	nowT := time.Now().UTC()
	for _, p := range plans {
		n, err := t.node(p.NodeID)
		if err != nil {
			return nil, err
		}
		ep, _, err := t.profileFor(n, profileInput{kind: req.Target.AgentKind, project: project, goal: dp.goal, dispatchProfileID: req.ProfileID})
		if err != nil {
			return nil, err
		}
		sess := proto.Session{ID: proto.NewID(proto.PrefixSession), NodeID: p.NodeID, ProjectID: project.ID,
			AgentKind: req.Target.AgentKind, GoalGroupID: req.GoalGroupID, DispatchID: d.ID,
			Origin: proto.OriginManaged, Title: titleOf(req.Instruction), State: proto.SessionPending,
			Autonomy: autonomy, Workdir: p.Workdir, CreatedAt: nowT, UpdatedAt: nowT, Profile: ep.Label()}
		if err := t.insertSession(sess); err != nil {
			return nil, err
		}
		turnID := proto.NewID(proto.PrefixTurn)
		cmd, err := proto.NewCommand(proto.CmdSessionStart, sess.ID, proto.SessionStartBody{
			AgentKind: sess.AgentKind, Project: proto.ProjectRef{ID: project.ID, VCSRemote: project.VCSRemote, Path: p.Workdir},
			WorkdirMode: req.WorkdirMode, TurnID: turnID, Instruction: req.Instruction, Autonomy: autonomy, Profile: ep})
		if err != nil {
			return nil, err
		}
		cmd.Deadline = deadline
		if err := t.insertTurn(proto.Turn{ID: turnID, SessionID: sess.ID, Index: 1, CommandID: cmd.CommandID, Input: req.Instruction}); err != nil {
			return nil, err
		}
		if _, err := t.enqueueCommand(p.NodeID, cmd); err != nil {
			return nil, err
		}
		out = append(out, sess)
	}
	return out, nil
}

// RetryDispatch runs a dispatch's instruction again (V0.7, see
// proto.RetryDispatchRequest). The new sessions join the same dispatch.
func (s *SQLite) RetryDispatch(ctx context.Context, id string, nodeIDs []string, actor string) (proto.CreateDispatchResponse, error) {
	var resp proto.CreateDispatchResponse
	err := s.tx(ctx, func(t *txn) error {
		if err := t.checkEmergency(); err != nil {
			return err
		}
		var prev proto.CreateDispatchResponse
		if err := t.loadDispatchResponse(id, &prev); err != nil {
			if isNoRows(err) {
				return notFound("dispatch", id)
			}
			return err
		}
		// The latest session per node tells what happened there last.
		latest := map[string]proto.Session{}
		for _, sess := range prev.Sessions {
			if l, ok := latest[sess.NodeID]; !ok || sess.CreatedAt.After(l.CreatedAt) {
				latest[sess.NodeID] = sess
			}
		}
		if len(nodeIDs) == 0 {
			for n, sess := range latest {
				if sess.State == proto.SessionFailed || sess.State == proto.SessionLost {
					nodeIDs = append(nodeIDs, n)
				}
			}
			sort.Strings(nodeIDs)
		}
		if len(nodeIDs) == 0 {
			return &proto.APIError{Code: proto.ErrConflict, Message: "nothing to retry: no failed or lost session in this dispatch"}
		}
		projectID := prev.Dispatch.Target.ProjectID
		for _, n := range nodeIDs {
			if l, ok := latest[n]; ok && l.ProjectID != "" {
				projectID = l.ProjectID // follows a merge of the project
			}
		}
		d := prev.Dispatch
		req := proto.CreateDispatchRequest{ID: d.ID, Instruction: d.Instruction, Autonomy: d.Autonomy, WorkdirMode: d.WorkdirMode,
			GoalGroupID: d.GoalGroupID, ProfileID: d.ProfileID, Target: proto.TargetSelector{NodeIDs: nodeIDs, AgentKind: d.Target.AgentKind, ProjectID: projectID}}
		if req.WorkdirMode == "" {
			req.WorkdirMode = proto.WorkdirInPlace
		}
		dp, err := t.planDispatch(req)
		if err != nil {
			return err
		}
		resp.Dispatch, resp.Skipped = d, dp.preview.Skipped
		if len(dp.preview.Targets) == 0 {
			return &proto.APIError{Code: proto.ErrUnsupported, Message: noTargetMessage("no node can run the retry", resp.Skipped),
				Details: map[string]any{"skipped": resp.Skipped}}
		}
		if resp.Sessions, err = t.startSessions(d, req, dp, dp.preview.Targets, nil); err != nil {
			return err
		}
		return t.audit(actor, "dispatch.retry", proto.EntityDispatch, d.ID, map[string]any{"sessions": len(resp.Sessions)})
	})
	return resp, err
}

// ArchiveSessions hides (or restores) sessions in bulk (V0.7). Running
// managed sessions are skipped: archiving must never hide live work.
func (s *SQLite) ArchiveSessions(ctx context.Context, ids []string, archived bool) (proto.ArchiveSessionsResponse, error) {
	resp := proto.ArchiveSessionsResponse{Changed: []string{}}
	if len(ids) > 2000 {
		return resp, badRequest("at most 2000 sessions per request")
	}
	err := s.tx(ctx, func(t *txn) error {
		for _, id := range ids {
			sess, err := t.session(id)
			if err != nil {
				resp.Skipped = append(resp.Skipped, id)
				continue
			}
			live := sess.Origin == proto.OriginManaged && !proto.SessionMachine.IsTerminal(sess.State) &&
				sess.State != proto.SessionIdle && sess.State != proto.SessionFailed && sess.State != proto.SessionLost
			if archived && live {
				resp.Skipped = append(resp.Skipped, id)
				continue
			}
			if sess.Archived == archived {
				continue
			}
			sess.Archived = archived
			if err := t.saveSessionAt(&sess, sess.UpdatedAt); err != nil {
				return err
			}
			resp.Changed = append(resp.Changed, id)
		}
		return nil
	})
	return resp, err
}

// Search finds sessions whose title, input, replies or observed
// conversation contain q (V0.7). Plain LIKE matching, newest first, one
// hit per session.
func (s *SQLite) Search(ctx context.Context, q string, limit int) ([]proto.SearchHit, error) {
	q = strings.TrimSpace(q)
	out := []proto.SearchHit{}
	if len([]rune(q)) < 2 {
		return out, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	pat := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(q) + "%"
	seen := map[string]bool{}
	n := limit * 4 // rows scanned per source; several rows may share a session
	sources := []struct {
		where, sql string
		args       []any
	}{
		{"title", `SELECT id, title || ' ' || summary FROM sessions WHERE title LIKE ? ESCAPE '\' OR summary LIKE ? ESCAPE '\'
			ORDER BY updated_at DESC LIMIT ?`, []any{pat, pat, n}},
		{"input", `SELECT t.session_id, t.input FROM turns t JOIN sessions s ON s.id = t.session_id WHERE t.input LIKE ? ESCAPE '\'
			ORDER BY s.updated_at DESC LIMIT ?`, []any{pat, n}},
		{"reply", `SELECT e.session_id, e.body FROM events e JOIN sessions s ON s.id = e.session_id
			WHERE e.kind = 'session.message' AND e.body LIKE ? ESCAPE '\' ORDER BY s.updated_at DESC LIMIT ?`, []any{pat, n}},
		{"transcript", `SELECT m.session_id, m.text FROM observed_messages m JOIN sessions s ON s.id = m.session_id
			WHERE m.text LIKE ? ESCAPE '\' ORDER BY s.updated_at DESC LIMIT ?`, []any{pat, n}},
	}
	for _, src := range sources {
		if len(out) >= limit {
			break
		}
		rows, err := s.db.QueryContext(ctx, src.sql, src.args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, text string
			if err := rows.Scan(&id, &text); err != nil {
				rows.Close()
				return nil, err
			}
			if seen[id] || len(out) >= limit {
				continue
			}
			if src.where == "reply" {
				var b proto.SessionMessageBody
				if json.Unmarshal([]byte(text), &b) == nil {
					text = b.Text
				}
				if !strings.Contains(strings.ToLower(text), strings.ToLower(q)) {
					continue // matched JSON keys or escapes, not the reply itself
				}
			}
			seen[id] = true
			out = append(out, proto.SearchHit{SessionID: id, Where: src.where, Snippet: snippet(text, q)})
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// snippet cuts about 40 characters either side of the first match.
func snippet(text, q string) string {
	r := []rune(strings.Join(strings.Fields(text), " "))
	lower := []rune(strings.ToLower(string(r)))
	needle := []rune(strings.ToLower(q))
	at := -1
	for i := 0; i+len(needle) <= len(lower); i++ {
		if string(lower[i:i+len(needle)]) == string(needle) {
			at = i
			break
		}
	}
	if at < 0 {
		at = 0
	}
	from, to := max(0, at-40), min(len(r), at+len(needle)+40)
	out := string(r[from:to])
	if from > 0 {
		out = "…" + out
	}
	if to < len(r) {
		out += "…"
	}
	return out
}

// UpdateSession files a session under a goal or renames it (V0.7). Neither
// is activity, so updated_at stays. Observed sessions take their title from
// the native session, so only managed ones can be renamed.
func (s *SQLite) UpdateSession(ctx context.Context, id string, req proto.UpdateSessionRequest) (proto.Session, error) {
	var sess proto.Session
	err := s.tx(ctx, func(t *txn) (err error) {
		if sess, err = t.session(id); err != nil {
			return err
		}
		if req.Title != nil {
			if sess.Origin != proto.OriginManaged {
				return &proto.APIError{Code: proto.ErrConflict, Message: "observed sessions take their title from the agent"}
			}
			title := strings.TrimSpace(*req.Title)
			if title == "" {
				return badRequest("title cannot be empty")
			}
			sess.Title = titleOf(title)
		}
		if req.GoalGroupID != nil {
			if *req.GoalGroupID != "" {
				if _, err := t.goalGroup(*req.GoalGroupID); err != nil {
					return err
				}
			}
			if _, err := t.exec(`UPDATE sessions SET goal_group_id = ? WHERE id = ?`, nullStr(*req.GoalGroupID), id); err != nil {
				return err
			}
			sess.GoalGroupID = *req.GoalGroupID
		}
		return t.saveSessionAt(&sess, sess.UpdatedAt)
	})
	return sess, err
}

func (t *txn) loadDispatchResponse(id string, resp *proto.CreateDispatchResponse) error {
	var target, created string
	var goal sql.NullString
	d := &resp.Dispatch
	if err := t.row(`SELECT id, instruction, target, autonomy, workdir_mode, goal_group_id, created_by, created_at, profile_id FROM dispatches WHERE id = ?`, id).
		Scan(&d.ID, &d.Instruction, &target, &d.Autonomy, &d.WorkdirMode, &goal, &d.CreatedBy, &created, &d.ProfileID); err != nil {
		return err
	}
	_ = json.Unmarshal([]byte(target), &d.Target)
	d.GoalGroupID, d.CreatedAt = goal.String, parseTime(created)
	rows, err := t.query(`SELECT `+sessionCols+` FROM sessions WHERE dispatch_id = ? ORDER BY id`, id)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		s, err := scanSession(rows)
		if err != nil {
			return err
		}
		resp.Sessions = append(resp.Sessions, s)
	}
	return rows.Err()
}

// resolveTargets: union within each list, intersection across non-empty fields.
func (t *txn) resolveTargets(sel proto.TargetSelector) ([]proto.Node, error) {
	rows, err := t.query(`SELECT ` + nodeCols + ` FROM nodes ORDER BY name`)
	if err != nil {
		return nil, err
	}
	var all []proto.Node
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, n)
	}
	rows.Close()

	var inGroups map[string]bool
	if len(sel.MachineGroupIDs) > 0 {
		inGroups = map[string]bool{}
		for _, g := range sel.MachineGroupIDs {
			mg, err := t.machineGroup(g)
			if err != nil {
				return nil, err
			}
			for _, n := range mg.NodeIDs {
				inGroups[n] = true
			}
		}
	}
	var inIDs map[string]bool
	if len(sel.NodeIDs) > 0 {
		inIDs = map[string]bool{}
		for _, n := range sel.NodeIDs {
			inIDs[n] = true
		}
	}
	var out []proto.Node
	for _, n := range all {
		if n.AdminState == proto.NodeRevoked {
			continue
		}
		if inGroups != nil && !inGroups[n.ID] || inIDs != nil && !inIDs[n.ID] {
			continue
		}
		match := true
		for k, v := range sel.Labels {
			if n.Labels[k] != v {
				match = false
			}
		}
		if match {
			out = append(out, n)
		}
	}
	return out, nil
}

func hasAgent(agents []proto.AgentInstall, k proto.AgentKind) bool {
	_, ok := proto.FindAgent(agents, k)
	return ok
}

func fullAutoOnly(agents []proto.AgentInstall, k proto.AgentKind) bool {
	a, _ := proto.FindAgent(agents, k)
	return a.MaxAutonomy == proto.AutonomyFullAuto
}

func checkTarget(tg proto.TargetSelector) error {
	if tg.AgentKind == "" || tg.ProjectID == "" {
		return badRequest("target.agent_kind and target.project_id are required")
	}
	if !proto.ValidAgentKind(tg.AgentKind) {
		return badRequest("target.agent_kind must be lowercase letters, digits and underscores")
	}
	return nil
}

// noTargetMessage appends the skip reason when every node was skipped for
// the same one, so the operator sees why without opening the details.
func noTargetMessage(msg string, skipped []proto.SkippedTarget) string {
	if len(skipped) == 0 {
		return msg
	}
	for _, s := range skipped[1:] {
		if s.Reason != skipped[0].Reason {
			return msg
		}
	}
	return msg + ": " + skipped[0].Reason
}

// agentLacks reports whether the session's agent declared its capabilities
// on its node and cap is not among them (V0.8). Unknown means allowed.
func (t *txn) agentLacks(sess proto.Session, cap string) (bool, error) {
	n, err := scanNode(t.row(`SELECT `+nodeCols+` FROM nodes WHERE id = ?`, sess.NodeID))
	if isNoRows(err) {
		return false, nil // the node is gone; the command will just never run
	} else if err != nil {
		return false, err
	}
	a, ok := proto.FindAgent(n.Agents, sess.AgentKind)
	return ok && a.Lacks(cap), nil
}

func titleOf(instr string) string {
	line := strings.TrimSpace(strings.SplitN(strings.TrimSpace(instr), "\n", 2)[0])
	r := []rune(line)
	if len(r) > 80 {
		return string(r[:79]) + "…"
	}
	return line
}

// ---------------------------------------------------------------------------
// turns

const turnCols = `id, session_id, idx, command_id, input, started_at, ended_at, outcome, summary`

func scanTurn(r scanner) (proto.Turn, error) {
	var tr proto.Turn
	var cmd, started, ended sql.NullString
	err := r.Scan(&tr.ID, &tr.SessionID, &tr.Index, &cmd, &tr.Input, &started, &ended, &tr.Outcome, &tr.Summary)
	tr.CommandID, tr.StartedAt, tr.EndedAt = cmd.String, parseTimePtr(started), parseTimePtr(ended)
	return tr, err
}

func (t *txn) insertTurn(tr proto.Turn) error {
	if _, err := t.exec(`INSERT INTO turns(id, session_id, idx, command_id, input) VALUES (?,?,?,?,?)`,
		tr.ID, tr.SessionID, tr.Index, nullStr(tr.CommandID), tr.Input); err != nil {
		return err
	}
	return t.change(proto.EntityTurn, tr.ID, proto.OpUpsert, tr)
}

func (t *txn) turn(id string) (proto.Turn, error) {
	tr, err := scanTurn(t.row(`SELECT `+turnCols+` FROM turns WHERE id = ?`, id))
	if isNoRows(err) {
		return tr, notFound("turn", id)
	}
	return tr, err
}

func (t *txn) nextTurnIndex(sessionID string) (int, error) {
	var n int
	err := t.row(`SELECT COALESCE(MAX(idx), 0) + 1 FROM turns WHERE session_id = ?`, sessionID).Scan(&n)
	return n, err
}

func (s *SQLite) ListTurns(ctx context.Context, sessionID string) ([]proto.Turn, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+turnCols+` FROM turns WHERE session_id = ? ORDER BY idx`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []proto.Turn{}
	for rows.Next() {
		tr, err := scanTurn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, tr)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// session operations

// FollowUp appends a turn and enqueues session.send.
func (s *SQLite) FollowUp(ctx context.Context, sessionID, text, actor string) (proto.Turn, error) {
	var tr proto.Turn
	if strings.TrimSpace(text) == "" {
		return tr, badRequest("text is required")
	}
	err := s.tx(ctx, func(t *txn) error {
		sess, err := t.session(sessionID)
		if err != nil {
			return err
		}
		if sess.Origin != proto.OriginManaged {
			return &proto.APIError{Code: proto.ErrConflict, Message: "observed sessions are read-only; adopt first"}
		}
		if err := t.checkEmergency(); err != nil {
			return err
		}
		if !proto.AcceptsFollowUp(sess.State) {
			return &proto.TransitionError{Machine: "Session", From: string(sess.State), To: string(proto.SessionRunning)}
		}
		if lacks, err := t.agentLacks(sess, proto.AgentCapResume); err != nil {
			return err
		} else if lacks {
			return &proto.APIError{Code: proto.ErrUnsupported, Message: string(sess.AgentKind) + " cannot continue a conversation; start a new task",
				Details: map[string]any{"reason": "no_resume"}}
		}
		// One turn at a time (review U-12): the node would reject a second
		// session.send, leaving that turn stuck in "waiting for node" forever.
		var inflight string
		// A turn counts while the node has not finished applying its command;
		// a running turn is already excluded by AcceptsFollowUp above.
		err = t.row(`SELECT t.id FROM turns t JOIN commands c ON c.id = t.command_id
			WHERE t.session_id = ? AND t.ended_at IS NULL AND c.state IN (?,?,?) LIMIT 1`, sessionID,
			proto.CommandQueued, proto.CommandDelivered, proto.CommandAccepted).Scan(&inflight)
		if err == nil {
			return &proto.APIError{Code: proto.ErrConflict, Message: "a turn is already queued or running for this session",
				Details: map[string]any{"reason": "turn_in_flight", "turn_id": inflight}}
		} else if !isNoRows(err) {
			return err
		}
		idx, err := t.nextTurnIndex(sessionID)
		if err != nil {
			return err
		}
		tr = proto.Turn{ID: proto.NewID(proto.PrefixTurn), SessionID: sessionID, Index: idx, Input: text}
		// The profile is resolved again: an edit applies from the next turn.
		ep, err := t.sessionProfile(sess)
		if err != nil {
			return err
		}
		if label := ep.Label(); label != sess.Profile {
			sess.Profile = label
			if err := t.saveSessionAt(&sess, sess.UpdatedAt); err != nil {
				return err
			}
		}
		cmd, err := proto.NewCommand(proto.CmdSessionSend, sessionID, proto.SessionSendBody{TurnID: tr.ID, Text: text, Profile: ep})
		if err != nil {
			return err
		}
		tr.CommandID = cmd.CommandID
		if err := t.insertTurn(tr); err != nil {
			return err
		}
		if _, err := t.enqueueCommand(sess.NodeID, cmd); err != nil {
			return err
		}
		return t.audit(actor, "session.send", proto.EntitySession, sessionID, nil)
	})
	return tr, err
}

// SessionAction handles interrupt | stop | resume | read.
func (s *SQLite) SessionAction(ctx context.Context, sessionID, action, actor string) (proto.Session, error) {
	var sess proto.Session
	err := s.tx(ctx, func(t *txn) (err error) {
		sess, err = t.sessionAction(sessionID, action, actor)
		return err
	})
	return sess, err
}

func (t *txn) sessionAction(sessionID, action, actor string) (proto.Session, error) {
	var sess proto.Session
	err := func() error {
		var err error
		if sess, err = t.session(sessionID); err != nil {
			return err
		}
		if action == "read" {
			sess.Unread = false
			if sess.Origin != proto.OriginManaged {
				// Keep the native activity time: reading is not activity.
				return t.saveSessionAt(&sess, sess.UpdatedAt)
			}
			return t.saveSession(&sess)
		}
		if sess.Origin != proto.OriginManaged {
			return &proto.APIError{Code: proto.ErrConflict, Message: "observed sessions are read-only; adopt first"}
		}
		var kind proto.CommandKind
		switch action {
		case "interrupt":
			if !proto.SessionMachine.Can(sess.State, proto.SessionIdle) || sess.State == proto.SessionPending {
				return &proto.TransitionError{Machine: "Session", From: string(sess.State), To: string(proto.SessionIdle)}
			}
			if lacks, err := t.agentLacks(sess, proto.AgentCapInterrupt); err != nil {
				return err
			} else if lacks {
				return &proto.APIError{Code: proto.ErrUnsupported, Message: string(sess.AgentKind) + " cannot interrupt a turn; stop the session instead",
					Details: map[string]any{"reason": "no_interrupt"}}
			}
			kind = proto.CmdSessionInterrupt
		case "stop":
			if sess.State == proto.SessionPending {
				// Hub-authoritative: cancel the undelivered start command if still queued.
				res, err := t.exec(`UPDATE commands SET state = ?, finished_at = ? WHERE session_id = ? AND state = ?`,
					proto.CommandCanceled, now(), sessionID, proto.CommandQueued)
				if err != nil {
					return err
				}
				if n, _ := res.RowsAffected(); n > 0 {
					t.wakeNode(sess.NodeID) // replaced by noop on the wire
					_ = t.audit(actor, "session.stop", proto.EntitySession, sessionID, "canceled before delivery")
					return t.hubTransition(&sess, proto.SessionStopped, "已在送达前取消")
				}
			}
			if sess.State == proto.SessionStopped || sess.State == proto.SessionStopping {
				return nil
			}
			kind = proto.CmdSessionStop
		case "resume":
			if sess.State != proto.SessionLost {
				return &proto.TransitionError{Machine: "Session", From: string(sess.State), To: string(proto.SessionStarting)}
			}
			kind = proto.CmdSessionResume
		default:
			return badRequest("unknown action " + action)
		}
		cmd, err := proto.NewCommand(kind, sessionID, proto.EmptyBody{})
		if err != nil {
			return err
		}
		if _, err := t.enqueueCommand(sess.NodeID, cmd); err != nil {
			return err
		}
		return t.audit(actor, "session."+action, proto.EntitySession, sessionID, nil)
	}()
	return sess, err
}

func (s *SQLite) GetSession(ctx context.Context, id string) (proto.Session, error) {
	sess, err := scanSession(s.db.QueryRowContext(ctx, `SELECT `+sessionCols+` FROM sessions WHERE id = ?`, id))
	if isNoRows(err) {
		return sess, notFound("session", id)
	}
	return sess, err
}

func statesFor(a proto.Attention) []proto.SessionState {
	var out []proto.SessionState
	for _, st := range proto.SessionMachine.States() {
		if proto.AttentionOf(st) == a {
			out = append(out, st)
		}
	}
	return out
}

func (s *SQLite) ListSessions(ctx context.Context, f proto.SessionFilter) ([]proto.Session, error) {
	var where []string
	var args []any
	add := func(cond string, v ...any) { where = append(where, cond); args = append(args, v...) }
	if f.GoalGroupID != "" {
		add("goal_group_id = ?", f.GoalGroupID)
	}
	if f.MachineGroupID != "" {
		add("node_id IN (SELECT node_id FROM machine_group_members WHERE group_id = ?)", f.MachineGroupID)
	}
	if f.NodeID != "" {
		add("node_id = ?", f.NodeID)
	}
	if f.AgentKind != "" {
		add("agent_kind = ?", f.AgentKind)
	}
	if f.ProjectID != "" {
		add("project_id = ?", f.ProjectID)
	}
	if f.State != "" {
		add("state = ?", f.State)
	}
	if f.Origin != "" {
		add("origin = ?", f.Origin)
	}
	if f.Unread != nil {
		add("unread = ?", *f.Unread)
	}
	if f.Attention != "" {
		sts := statesFor(f.Attention)
		ph := strings.TrimSuffix(strings.Repeat("?,", len(sts)), ",")
		cond := fmt.Sprintf("state IN (%s)", ph)
		for _, st := range sts {
			args = append(args, st)
		}
		where = append(where, cond)
	}
	q := `SELECT ` + sessionCols + ` FROM sessions`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	// Managed sessions first so a flood of observed ones never pushes
	// live work out of the window (V0.6).
	q += " ORDER BY origin = 'managed' DESC, updated_at DESC LIMIT 2000"
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []proto.Session{}
	for rows.Next() {
		sess, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}

// SessionEvents returns the archived transcript-ish events for the detail drawer.
func (s *SQLite) SessionEvents(ctx context.Context, sessionID, turnID string, limit int) ([]proto.EventPayload, error) {
	return s.SessionEventsAfter(ctx, sessionID, turnID, "", limit)
}

// SessionEventsAfter is SessionEvents for a client that already holds
// everything up to afterEvent (V0.6): it returns the events that follow it,
// oldest first. An unknown afterEvent (pruned, or from another hub) is
// ErrCursorExpired, so the client reloads in full.
func (s *SQLite) SessionEventsAfter(ctx context.Context, sessionID, turnID, afterEvent string, limit int) ([]proto.EventPayload, error) {
	if limit <= 0 || limit > 2000 {
		limit = 500
	}
	q := `SELECT id, kind, session_id, command_id, at, body FROM events WHERE session_id = ?
		AND kind IN ('session.message','plan.update','git.summary','approval.requested','turn.started','turn.completed')`
	args := []any{sessionID}
	if afterEvent != "" {
		var seq int64
		err := s.db.QueryRowContext(ctx, `SELECT seq FROM events WHERE id = ? AND session_id = ?`, afterEvent, sessionID).Scan(&seq)
		if isNoRows(err) {
			return nil, &proto.APIError{Code: proto.ErrCursorExpired, Message: "after_event is no longer known; reload the conversation"}
		}
		if err != nil {
			return nil, err
		}
		q += ` AND seq > ?`
		args = append(args, seq)
	}
	if turnID != "" {
		q += ` AND json_extract(body, '$.turn_id') = ?`
		args = append(args, turnID)
	}
	// Without a cursor: the newest limit events. With one: the next limit
	// events after it, so a client pages forward until it gets fewer.
	if afterEvent != "" {
		q += ` ORDER BY seq ASC LIMIT ?`
	} else {
		q += ` ORDER BY seq DESC LIMIT ?`
	}
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []proto.EventPayload{}
	for rows.Next() {
		var e proto.EventPayload
		var sid, cid sql.NullString
		var at, body string
		if err := rows.Scan(&e.EventID, &e.Kind, &sid, &cid, &at, &body); err != nil {
			return nil, err
		}
		e.SessionID, e.CommandID, e.At, e.Body = sid.String, cid.String, parseTime(at), json.RawMessage(body)
		out = append(out, e)
	}
	if afterEvent == "" { // newest-first query, oldest-first result
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// approvals

const approvalCols = `id, session_id, turn_id, tool, summary, detail, state, decided_by, decided_at, created_at`

func scanApproval(r scanner) (proto.Approval, error) {
	var a proto.Approval
	var turn, by, at sql.NullString
	var created string
	err := r.Scan(&a.ID, &a.SessionID, &turn, &a.Tool, &a.Summary, &a.Detail, &a.State, &by, &at, &created)
	a.TurnID, a.DecidedBy, a.DecidedAt, a.CreatedAt = turn.String, proto.DecisionSource(by.String), parseTimePtr(at), parseTime(created)
	return a, err
}

func (t *txn) approval(id string) (proto.Approval, error) {
	a, err := scanApproval(t.row(`SELECT `+approvalCols+` FROM approvals WHERE id = ?`, id))
	if isNoRows(err) {
		return a, notFound("approval", id)
	}
	return a, err
}

func (t *txn) resolveApproval(a *proto.Approval, to proto.ApprovalState, by proto.DecisionSource) error {
	if err := proto.ApprovalMachine.Check(a.State, to); err != nil {
		return err
	}
	nowT := time.Now().UTC()
	a.State, a.DecidedBy, a.DecidedAt = to, by, &nowT
	if _, err := t.exec(`UPDATE approvals SET state = ?, decided_by = ?, decided_at = ? WHERE id = ?`,
		to, by, nowT.Format(time.RFC3339Nano), a.ID); err != nil {
		return err
	}
	return t.change(proto.EntityApproval, a.ID, proto.OpUpsert, a)
}

// DecideApproval: first writer wins; a late decision returns 409.
func (s *SQLite) DecideApproval(ctx context.Context, id string, req proto.ApprovalDecisionRequest, actor string) (proto.Approval, error) {
	var a proto.Approval
	err := s.tx(ctx, func(t *txn) error {
		var err error
		if a, err = t.approval(id); err != nil {
			return err
		}
		if a.State != proto.ApprovalPending {
			return conflict("approval already " + string(a.State))
		}
		to := proto.ApprovalApproved
		switch req.Decision {
		case proto.DecisionApprove:
		case proto.DecisionDeny:
			to = proto.ApprovalDenied
		default:
			return badRequest("decision must be approve or deny")
		}
		if err := t.resolveApproval(&a, to, proto.DecidedByUser); err != nil {
			return err
		}
		sess, err := t.session(a.SessionID)
		if err != nil {
			return err
		}
		cmd, err := proto.NewCommand(proto.CmdApprovalDecide, a.SessionID,
			proto.ApprovalDecideBody{ApprovalID: id, Decision: req.Decision, Note: req.Note})
		if err != nil {
			return err
		}
		if _, err := t.enqueueCommand(sess.NodeID, cmd); err != nil {
			return err
		}
		return t.audit(actor, "approval."+string(req.Decision), proto.EntityApproval, id, req.Note)
	})
	return a, err
}

func (s *SQLite) PendingApprovals(ctx context.Context) ([]proto.Approval, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+approvalCols+` FROM approvals WHERE state = 'pending' ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []proto.Approval{}
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
