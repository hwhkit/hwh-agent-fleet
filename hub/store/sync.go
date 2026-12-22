package store

import (
	"context"
	"encoding/json"

	"agentfleet/proto"
)

// ChangesAfter returns the change feed after a cursor.
func (s *SQLite) ChangesAfter(ctx context.Context, after uint64, limit int) (proto.SyncResponse, error) {
	if limit <= 0 || limit > 2000 {
		limit = 500
	}
	resp := proto.SyncResponse{Changes: []proto.Change{}, Next: after, HubID: s.hubID}
	rows, err := s.db.QueryContext(ctx, `SELECT hub_seq, entity, entity_id, op, data, ts FROM changes
		WHERE hub_seq > ? ORDER BY hub_seq LIMIT ?`, after, limit+1)
	if err != nil {
		return resp, err
	}
	defer rows.Close()
	for rows.Next() {
		var c proto.Change
		var data *string
		var ts string
		if err := rows.Scan(&c.HubSeq, &c.Entity, &c.EntityID, &c.Op, &data, &ts); err != nil {
			return resp, err
		}
		if data != nil {
			c.Data = json.RawMessage(*data)
		}
		c.TS = parseTime(ts)
		if len(resp.Changes) == limit {
			resp.HasMore = true
			break
		}
		resp.Changes = append(resp.Changes, c)
		resp.Next = c.HubSeq
	}
	return resp, rows.Err()
}

// HubSeq returns the current head of the change feed.
func (s *SQLite) HubSeq(ctx context.Context) (uint64, error) {
	var v uint64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(hub_seq), 0) FROM changes`).Scan(&v)
	return v, err
}

// Snapshot returns the full state plus the cursor it corresponds to. The
// cursor is read first, so replaying changes after it may repeat (idempotent
// upserts) but never miss anything.
func (s *SQLite) Snapshot(ctx context.Context) (proto.Snapshot, error) {
	snap := proto.Snapshot{HubID: s.hubID}
	var err error
	if snap.HubSeq, err = s.HubSeq(ctx); err != nil {
		return snap, err
	}
	if snap.Nodes, err = s.ListNodes(ctx); err != nil {
		return snap, err
	}
	if snap.MachineGroups, err = s.ListMachineGroups(ctx); err != nil {
		return snap, err
	}
	if snap.GoalGroups, err = s.ListGoalGroups(ctx); err != nil {
		return snap, err
	}
	if snap.Profiles, err = s.ListProfiles(ctx); err != nil {
		return snap, err
	}
	if snap.Secrets, err = s.ListSecrets(ctx); err != nil {
		return snap, err
	}
	if snap.Projects, err = s.ListProjects(ctx); err != nil {
		return snap, err
	}
	if snap.Sessions, err = s.ListSessions(ctx, proto.SessionFilter{}); err != nil {
		return snap, err
	}
	if snap.Approvals, err = s.PendingApprovals(ctx); err != nil {
		return snap, err
	}
	snap.Emergency, err = s.Emergency(ctx)
	return snap, err
}

// Inbox groups sessions by attention bucket. Stopped sessions only appear
// while unread.
func (s *SQLite) Inbox(ctx context.Context, f proto.SessionFilter) (proto.InboxResponse, error) {
	resp := proto.InboxResponse{Counts: map[proto.Attention]int{}, Sessions: []proto.Session{}}
	all, err := s.ListSessions(ctx, f)
	if err != nil {
		return resp, err
	}
	for _, sess := range all {
		if sess.State == proto.SessionStopped && !sess.Unread {
			continue
		}
		resp.Counts[sess.Attention()]++
		resp.Sessions = append(resp.Sessions, sess)
	}
	return resp, nil
}
