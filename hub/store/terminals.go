package store

import (
	"context"
	"database/sql"
	"time"

	"agentfleet/proto"
)

// SaveTerminal records a finished terminal or login wizard run, and its
// audit entry, in one transaction (V0.8 design §5.4). cast is the asciicast
// recording ("" when not recorded).
func (s *SQLite) SaveTerminal(ctx context.Context, ts proto.TerminalSession, cast string) error {
	return s.tx(ctx, func(t *txn) error {
		var c, code any
		if cast != "" {
			c = cast
		}
		if ts.ExitCode != nil {
			code = *ts.ExitCode
		}
		if _, err := t.exec(`INSERT INTO terminal_sessions(id, node_id, operator, kind, agent_kind, started_at, ended_at, reason, exit_code, recording)
			VALUES (?,?,?,?,?,?,?,?,?,?)`, ts.ID, ts.NodeID, ts.Operator, ts.Kind, ts.AgentKind,
			ts.StartedAt.UTC().Format(time.RFC3339Nano), ts.EndedAt.UTC().Format(time.RFC3339Nano), ts.Reason, code, c); err != nil {
			return err
		}
		return t.audit(ts.Operator, "terminal.closed", proto.EntityNode, ts.NodeID, map[string]any{"term_id": ts.ID,
			"kind": ts.Kind, "agent": ts.AgentKind, "reason": ts.Reason, "exit_code": ts.ExitCode, "recorded": cast != ""})
	})
}

// AuditTerminalOpened writes the audit entry when a terminal starts.
func (s *SQLite) AuditTerminalOpened(ctx context.Context, actor, nodeID, termID string, kind proto.TermKind, agent proto.AgentKind) error {
	return s.tx(ctx, func(t *txn) error {
		return t.audit(actor, "terminal.opened", proto.EntityNode, nodeID, map[string]any{"term_id": termID, "kind": kind, "agent": agent})
	})
}

// AuditFileWrite records a file panel write (path and size, not content).
func (s *SQLite) AuditFileWrite(ctx context.Context, actor, nodeID, path string, size int) error {
	return s.tx(ctx, func(t *txn) error {
		return t.audit(actor, "file.written", proto.EntityNode, nodeID, map[string]any{"path": path, "bytes": size})
	})
}

// AuditStepUp records a successful second login.
func (s *SQLite) AuditStepUp(ctx context.Context, actor string) error {
	return s.tx(ctx, func(t *txn) error { return t.audit(actor, "operator.step_up", "", "", nil) })
}

// ListTerminals returns recent terminal runs, newest first (nodeID "" = all).
func (s *SQLite) ListTerminals(ctx context.Context, nodeID string, limit int) ([]proto.TerminalSession, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := `SELECT id, node_id, operator, kind, agent_kind, started_at, ended_at, reason, exit_code, recording IS NOT NULL FROM terminal_sessions`
	args := []any{}
	if nodeID != "" {
		q += ` WHERE node_id = ?`
		args = append(args, nodeID)
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY started_at DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []proto.TerminalSession{}
	for rows.Next() {
		var ts proto.TerminalSession
		var started, ended string
		var code sql.NullInt64
		if err := rows.Scan(&ts.ID, &ts.NodeID, &ts.Operator, &ts.Kind, &ts.AgentKind, &started, &ended, &ts.Reason, &code, &ts.Recorded); err != nil {
			return nil, err
		}
		ts.StartedAt, ts.EndedAt = parseTime(started), parseTime(ended)
		if code.Valid {
			c := int(code.Int64)
			ts.ExitCode = &c
		}
		out = append(out, ts)
	}
	return out, rows.Err()
}

// TerminalCast returns a recording.
func (s *SQLite) TerminalCast(ctx context.Context, id string) (string, error) {
	var c sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT recording FROM terminal_sessions WHERE id = ?`, id).Scan(&c)
	if isNoRows(err) || (err == nil && !c.Valid) {
		return "", notFound("recording", id)
	}
	return c.String, err
}
