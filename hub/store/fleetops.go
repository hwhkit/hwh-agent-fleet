package store

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"agentfleet/proto"
)

// Fleet-scale operations (V0.2): dispatch preview / stop, the emergency stop
// switch, retention and hot backup.

// ---------------------------------------------------------------------------
// dispatch planning

type dispatchPlan struct {
	project proto.Project
	goal    proto.GoalGroup
	preview proto.DispatchPreview
}

// planDispatch resolves a dispatch request into concrete targets without
// writing anything. CreateDispatch and PreviewDispatch share it so the
// preview is exactly what a dispatch would do.
func (t *txn) planDispatch(req proto.CreateDispatchRequest) (dispatchPlan, error) {
	var dp dispatchPlan
	project, err := t.project(req.Target.ProjectID)
	if err != nil {
		return dp, err
	}
	var goal proto.GoalGroup
	if req.GoalGroupID != "" {
		if goal, err = t.goalGroup(req.GoalGroupID); err != nil {
			return dp, err
		}
	}
	nodes, err := t.resolveTargets(req.Target)
	if err != nil {
		return dp, err
	}
	locs := map[string]string{}
	for _, l := range project.Locations {
		if _, ok := locs[l.NodeID]; !ok {
			locs[l.NodeID] = l.Path
		}
	}
	dp.project, dp.goal = project, goal
	if req.ProfileID != "" {
		p, err := t.profile(req.ProfileID)
		if err != nil {
			return dp, err
		}
		if p.Archived || (p.AgentKind != "" && p.AgentKind != req.Target.AgentKind) {
			return dp, badRequest("profile " + p.Name + " does not apply to " + string(req.Target.AgentKind))
		}
	}
	dp.preview = proto.DispatchPreview{Targets: []proto.DispatchTarget{},
		Autonomy: proto.ResolveAutonomy(req.Autonomy, goal.DefaultAutonomy, project.DefaultAutonomy, "")}
	for _, n := range nodes {
		skip := func(code proto.ErrorCode, reason string) {
			dp.preview.Skipped = append(dp.preview.Skipped, proto.SkippedTarget{NodeID: n.ID, Code: code, Reason: reason})
		}
		switch {
		case n.AdminState != proto.NodeActive:
			skip(proto.ErrForbidden, "node is "+string(n.AdminState))
		case n.Agents != nil && !hasAgent(n.Agents, req.Target.AgentKind):
			skip(proto.ErrUnsupported, string(req.Target.AgentKind)+" not installed")
		case dp.preview.Autonomy == proto.AutonomyGated && fullAutoOnly(n.Agents, req.Target.AgentKind):
			// Refuse rather than silently run it unguarded (V0.8 §4.3).
			skip(proto.ErrUnsupported, string(req.Target.AgentKind)+" cannot pause for approvals; dispatch it as full_auto")
		case locs[n.ID] == "":
			skip(proto.ErrUnsupported, "project has no location on this node")
		default:
			ep, note, err := t.profileFor(n, profileInput{kind: req.Target.AgentKind, project: project, goal: goal, dispatchProfileID: req.ProfileID})
			if err != nil {
				return dp, err
			}
			dp.preview.Targets = append(dp.preview.Targets, proto.DispatchTarget{NodeID: n.ID, NodeName: n.Name,
				Presence: n.Presence, Workdir: locs[n.ID], Profile: ep.Label(), ProfileNote: note})
		}
	}
	if m := req.Target.MaxNodes; m > 0 && len(dp.preview.Targets) > m {
		dp.preview.Truncated = len(dp.preview.Targets) - m
		dp.preview.Targets = dp.preview.Targets[:m]
	}
	return dp, nil
}

// PreviewDispatch is the dry run behind the GUI's confirm step (review U-15).
func (s *SQLite) PreviewDispatch(ctx context.Context, req proto.CreateDispatchRequest) (proto.DispatchPreview, error) {
	var out proto.DispatchPreview
	if err := checkTarget(req.Target); err != nil {
		return out, err
	}
	err := s.tx(ctx, func(t *txn) error {
		dp, err := t.planDispatch(req)
		out = dp.preview
		return err
	})
	return out, err
}

// StopDispatch issues a stop for every session of a dispatch that is not
// already stopped. Pending sessions are canceled at the hub.
func (s *SQLite) StopDispatch(ctx context.Context, id, actor string) (proto.StopDispatchResponse, error) {
	resp := proto.StopDispatchResponse{DispatchID: id, Stopping: []string{}}
	err := s.tx(ctx, func(t *txn) error {
		var x string
		if err := t.row(`SELECT id FROM dispatches WHERE id = ?`, id).Scan(&x); err != nil {
			if isNoRows(err) {
				return notFound("dispatch", id)
			}
			return err
		}
		ids, err := t.sessionIDs(`SELECT id FROM sessions WHERE dispatch_id = ? AND state NOT IN (?,?) ORDER BY id`,
			id, proto.SessionStopped, proto.SessionStopping)
		if err != nil {
			return err
		}
		for _, sid := range ids {
			if _, err := t.sessionAction(sid, "stop", actor); err != nil {
				return fmt.Errorf("stop %s: %w", sid, err)
			}
			resp.Stopping = append(resp.Stopping, sid)
		}
		return t.audit(actor, "dispatch.stop", proto.EntityDispatch, id, map[string]any{"sessions": len(ids)})
	})
	return resp, err
}

func (t *txn) sessionIDs(q string, args ...any) ([]string, error) {
	rows, err := t.query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// emergency stop

func (t *txn) emergency() (proto.EmergencyState, error) {
	var st proto.EmergencyState
	var v string
	err := t.row(`SELECT value FROM hub_settings WHERE key = ?`, proto.SettingEmergencyStop).Scan(&v)
	if isNoRows(err) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	return st, json.Unmarshal([]byte(v), &st)
}

func (t *txn) checkEmergency() error {
	st, err := t.emergency()
	if err != nil {
		return err
	}
	if st.Engaged {
		return &proto.APIError{Code: proto.ErrForbidden, Message: "emergency stop is engaged: " + st.Reason,
			Details: map[string]any{"reason": "emergency_stop"}}
	}
	return nil
}

// Emergency returns the current kill-switch state.
func (s *SQLite) Emergency(ctx context.Context) (proto.EmergencyState, error) {
	var st proto.EmergencyState
	err := s.tx(ctx, func(t *txn) (err error) {
		st, err = t.emergency()
		return err
	})
	return st, err
}

// SetEmergency engages or releases the fleet-wide kill switch. Engaging stops
// every active managed session in the same transaction.
func (s *SQLite) SetEmergency(ctx context.Context, req proto.EmergencyStopRequest, actor string) (proto.EmergencyState, error) {
	st := proto.EmergencyState{Engaged: req.Engaged, Reason: strings.TrimSpace(req.Reason), By: actor, At: time.Now().UTC()}
	err := s.tx(ctx, func(t *txn) error {
		if req.Engaged {
			ids, err := t.sessionIDs(`SELECT id FROM sessions WHERE origin = ? AND state IN (?,?,?,?,?,?)`,
				proto.OriginManaged, proto.SessionPending, proto.SessionStarting, proto.SessionRunning,
				proto.SessionAwaitingApproval, proto.SessionAwaitingInput, proto.SessionIdle)
			if err != nil {
				return err
			}
			for _, id := range ids {
				if _, err := t.sessionAction(id, "stop", actor); err != nil {
					return fmt.Errorf("stop %s: %w", id, err)
				}
			}
			st.Stopped = len(ids)
		}
		if _, err := t.exec(`INSERT INTO hub_settings(key, value, updated_at) VALUES (?,?,?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
			proto.SettingEmergencyStop, mustJSON(st), now()); err != nil {
			return err
		}
		if err := t.change(proto.EntitySetting, proto.SettingEmergencyStop, proto.OpUpsert, st); err != nil {
			return err
		}
		action := "emergency.released"
		if req.Engaged {
			action = "emergency.engaged"
		}
		return t.audit(actor, action, proto.EntitySetting, proto.SettingEmergencyStop, st)
	})
	return st, err
}

// ---------------------------------------------------------------------------
// retention & backup

// PruneResult reports what Prune deleted.
type PruneResult struct {
	Events          int64
	IdempotencyKeys int64
	EnrollTokens    int64
	APITokens       int64
	Terminals       int64 // V0.8 terminal sessions and recordings past their retention
}

// pruneBatch bounds how long one prune statement holds the (single)
// connection, so the API and node gateway keep running during a large
// first prune (V0.6).
const pruneBatch = 5000

// Prune deletes archived events older than eventsBefore (skipped when it is
// zero), idempotency keys older than 24h, enroll tokens that expired more
// than a week ago, and revoked or expired API/login tokens. The change feed
// is left alone: GUIs rely on it as their cursor. None of these rows are
// GUI-visible entities, so no change rows are written.
func (s *SQLite) Prune(ctx context.Context, eventsBefore time.Time) (PruneResult, error) {
	var r PruneResult
	if !eventsBefore.IsZero() {
		cut := eventsBefore.UTC().Format(time.RFC3339Nano)
		for {
			res, err := s.db.ExecContext(ctx, `DELETE FROM events WHERE rowid IN
				(SELECT rowid FROM events WHERE at < ? LIMIT ?)`, cut, pruneBatch)
			if err != nil {
				return r, err
			}
			n, _ := res.RowsAffected()
			r.Events += n
			if n < pruneBatch || ctx.Err() != nil {
				break
			}
		}
	}
	day := time.Now().Add(-24 * time.Hour).UTC().Format(time.RFC3339Nano)
	for _, q := range []struct {
		sql  string
		arg  string
		into *int64
	}{
		{`DELETE FROM idempotency_keys WHERE created_at < ?`, day, &r.IdempotencyKeys},
		{`DELETE FROM enroll_tokens WHERE expires_at < ?`, time.Now().Add(-7 * 24 * time.Hour).UTC().Format(time.RFC3339Nano), &r.EnrollTokens},
		{`DELETE FROM api_tokens WHERE revoked = 1 OR (expires_at IS NOT NULL AND expires_at < ?)`, day, &r.APITokens},
		{`DELETE FROM terminal_sessions WHERE started_at < ?`, time.Now().Add(-proto.TermRetentionDays * 24 * time.Hour).UTC().Format(time.RFC3339Nano), &r.Terminals},
	} {
		res, err := s.db.ExecContext(ctx, q.sql, q.arg)
		if err != nil {
			return r, err
		}
		*q.into, _ = res.RowsAffected()
	}
	return r, nil
}

// Backup writes a consistent copy of the live database to path using
// VACUUM INTO; the hub keeps serving while it runs.
func (s *SQLite) Backup(ctx context.Context, path string) error {
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("backup target %s already exists", path)
	}
	_, err := s.db.ExecContext(ctx, `VACUUM INTO ?`, path)
	return err
}
