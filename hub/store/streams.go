package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"agentfleet/proto"
)

// SeqCommand is one entry of the hub->node command stream.
type SeqCommand struct {
	Seq     uint64
	Payload proto.CommandPayload
}

// OutstandingCommands returns every command with seq > afterSeq, in order.
// Canceled / expired commands are replaced by noop so the stream stays
// gap-free (protocol.md §4.2).
func (s *SQLite) OutstandingCommands(ctx context.Context, nodeID string, afterSeq uint64, limit int) ([]SeqCommand, error) {
	if limit <= 0 {
		limit = proto.OutboxBatchMax
	}
	rows, err := s.db.QueryContext(ctx, `SELECT seq, id, session_id, kind, body, state, deadline FROM commands
		WHERE node_id = ? AND seq > ? ORDER BY seq LIMIT ?`, nodeID, afterSeq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SeqCommand
	for rows.Next() {
		var sc SeqCommand
		var sid, deadline sql.NullString
		var body string
		var state proto.CommandState
		if err := rows.Scan(&sc.Seq, &sc.Payload.CommandID, &sid, &sc.Payload.Kind, &body, &state, &deadline); err != nil {
			return nil, err
		}
		sc.Payload.SessionID = sid.String
		sc.Payload.Deadline = parseTimePtr(deadline)
		sc.Payload.Body = json.RawMessage(body)
		if state == proto.CommandCanceled || state == proto.CommandExpired {
			sc.Payload.Kind = proto.CmdNoop
			sc.Payload.SessionID = ""
			sc.Payload.Body, _ = json.Marshal(proto.NoopBody{Reason: string(state)})
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

// AckCommands marks queued commands up to seq as delivered.
func (s *SQLite) AckCommands(ctx context.Context, nodeID string, upTo uint64) error {
	return s.tx(ctx, func(t *txn) error {
		var acked uint64
		if err := t.row(`SELECT acked_cseq FROM nodes WHERE id = ?`, nodeID).Scan(&acked); err != nil {
			return err
		}
		if upTo <= acked {
			return nil
		}
		ids, err := t.commandIDs(`SELECT id FROM commands WHERE node_id = ? AND seq > ? AND seq <= ? AND state = ?`,
			nodeID, acked, upTo, proto.CommandQueued)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if err := t.advanceCommand(id, proto.CommandDelivered, ""); err != nil {
				return err
			}
		}
		_, err = t.exec(`UPDATE nodes SET acked_cseq = ? WHERE id = ?`, upTo, nodeID)
		return err
	})
}

func (t *txn) commandIDs(q string, args ...any) ([]string, error) {
	rows, err := t.query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// advanceCommand moves a command forward. An application event implies
// delivery, so queued -> X first passes through delivered.
func (t *txn) advanceCommand(id string, to proto.CommandState, errMsg string) error {
	var cur proto.CommandState
	var sid sql.NullString
	if err := t.row(`SELECT state, session_id FROM commands WHERE id = ?`, id).Scan(&cur, &sid); err != nil {
		if isNoRows(err) {
			return notFound("command", id)
		}
		return err
	}
	if cur == to {
		return nil
	}
	ts := now()
	if cur == proto.CommandQueued && to != proto.CommandDelivered && to != proto.CommandCanceled && to != proto.CommandExpired {
		if _, err := t.exec(`UPDATE commands SET state = ?, delivered_at = ? WHERE id = ?`, proto.CommandDelivered, ts, id); err != nil {
			return err
		}
		cur = proto.CommandDelivered
	}
	if err := proto.CommandMachine.Check(cur, to); err != nil {
		return err
	}
	q := `UPDATE commands SET state = ?, error = ?`
	switch to {
	case proto.CommandDelivered:
		q += `, delivered_at = '` + ts + `'`
	case proto.CommandCompleted, proto.CommandFailed, proto.CommandRejected, proto.CommandExpired, proto.CommandCanceled:
		q += `, finished_at = '` + ts + `'`
	}
	_, err := t.exec(q+` WHERE id = ?`, to, nullStr(errMsg), id)
	return err
}

func (s *SQLite) LastEseq(ctx context.Context, nodeID string) (uint64, error) {
	var v uint64
	err := s.db.QueryRowContext(ctx, `SELECT last_eseq FROM nodes WHERE id = ?`, nodeID).Scan(&v)
	if isNoRows(err) {
		return 0, notFound("node", nodeID)
	}
	return v, err
}

// IngestEvent stores one node event and applies its side effects atomically.
// It returns the node's highest contiguous stored eseq, which is the ack.
// Duplicates (seq or event_id) and gaps are not errors: the returned ack
// tells the daemon where to resume.
func (s *SQLite) IngestEvent(ctx context.Context, nodeID string, seq uint64, ev proto.EventPayload) (uint64, error) {
	var last uint64
	err := s.tx(ctx, func(t *txn) error {
		if err := t.row(`SELECT last_eseq FROM nodes WHERE id = ?`, nodeID).Scan(&last); err != nil {
			return err
		}
		if seq != last+1 {
			return nil // duplicate (<=) or gap (>): ack current position
		}
		res, err := t.exec(`INSERT OR IGNORE INTO events(id, node_id, seq, kind, session_id, command_id, at, body)
			VALUES (?,?,?,?,?,?,?,?)`, ev.EventID, nodeID, seq, ev.Kind, nullStr(ev.SessionID), nullStr(ev.CommandID),
			ev.At.UTC().Format(time.RFC3339Nano), bodyOrEmpty(ev.Body))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 1 {
			if aerr := t.applyEvent(nodeID, ev); aerr != nil {
				// Never block the stream on a bad event: audit and move on.
				_ = t.audit("node:"+nodeID, "event.anomaly", proto.EntityType("event"), ev.EventID,
					map[string]string{"kind": string(ev.Kind), "error": aerr.Error()})
			}
		}
		last = seq
		_, err = t.exec(`UPDATE nodes SET last_eseq = ?, last_seen_at = ? WHERE id = ?`, seq, now(), nodeID)
		return err
	})
	return last, err
}

func bodyOrEmpty(b json.RawMessage) string {
	if len(b) == 0 {
		return "{}"
	}
	return string(b)
}

func (t *txn) applyEvent(nodeID string, ev proto.EventPayload) error {
	body, err := ev.DecodeBody()
	if err != nil {
		return err
	}
	// Session-scoped events must reference a session on this node.
	var sess proto.Session
	if ev.SessionID != "" {
		if sess, err = t.session(ev.SessionID); err != nil {
			return err
		}
		if sess.NodeID != nodeID {
			return fmt.Errorf("session %s belongs to another node", ev.SessionID)
		}
	}

	switch b := body.(type) {
	case *proto.EmptyBody: // command.accepted
		return t.advanceCommand(ev.CommandID, proto.CommandAccepted, "")

	case *proto.CommandCompletedBody:
		return t.advanceCommand(ev.CommandID, proto.CommandCompleted, "")

	case *proto.CommandErrorBody:
		to := proto.CommandFailed
		if ev.Kind == proto.EvtCommandRejected {
			to = proto.CommandRejected
		}
		if err := t.advanceCommand(ev.CommandID, to, string(b.Code)+": "+b.Message); err != nil {
			return err
		}
		if ev.SessionID != "" && sess.State == proto.SessionPending {
			return t.hubTransition(&sess, proto.SessionFailed, "节点拒绝："+b.Message)
		}
		return nil

	case *proto.SessionStateBody:
		if b.Version <= sess.StateVersion {
			return nil // stale or replayed
		}
		if sess.State != b.State && !proto.SessionMachine.Can(sess.State, b.State) {
			_ = t.audit("node:"+nodeID, "session.anomaly", proto.EntitySession, sess.ID,
				map[string]any{"from": sess.State, "to": b.State, "reported_prev": b.Prev})
		}
		sess.State, sess.StateVersion = b.State, b.Version
		if b.Outcome != "" {
			sess.LastTurnOutcome = b.Outcome
		}
		switch b.State {
		case proto.SessionIdle, proto.SessionFailed, proto.SessionLost, proto.SessionStopped,
			proto.SessionAwaitingApproval, proto.SessionAwaitingInput:
			sess.Unread = true
		}
		if b.Reason != "" && (b.State == proto.SessionFailed || b.State == proto.SessionLost) {
			sess.Summary = b.Reason
		}
		// Leaving awaiting_approval for anything but running cancels open approvals.
		switch b.State {
		case proto.SessionIdle, proto.SessionStopping, proto.SessionStopped, proto.SessionLost, proto.SessionFailed:
			if err := t.cancelPendingApprovals(sess.ID); err != nil {
				return err
			}
		}
		return t.saveSession(&sess)

	case *proto.TurnStartedBody:
		tr, err := t.turn(b.TurnID)
		if err != nil { // node-initiated turn (e.g. resume)
			idx, ierr := t.nextTurnIndex(sess.ID)
			if ierr != nil {
				return ierr
			}
			tr = proto.Turn{ID: b.TurnID, SessionID: sess.ID, Index: idx}
			if err := t.insertTurn(tr); err != nil {
				return err
			}
		}
		at := ev.At.UTC()
		tr.StartedAt = &at
		if _, err := t.exec(`UPDATE turns SET started_at = ? WHERE id = ?`, at.Format(time.RFC3339Nano), tr.ID); err != nil {
			return err
		}
		return t.change(proto.EntityTurn, tr.ID, proto.OpUpsert, tr)

	case *proto.TurnCompletedBody:
		tr, err := t.turn(b.TurnID)
		if err != nil {
			return err
		}
		at := ev.At.UTC()
		tr.EndedAt, tr.Outcome, tr.Summary = &at, b.Outcome, b.Summary
		if _, err := t.exec(`UPDATE turns SET ended_at = ?, outcome = ?, summary = ? WHERE id = ?`,
			at.Format(time.RFC3339Nano), b.Outcome, b.Summary, tr.ID); err != nil {
			return err
		}
		if err := t.change(proto.EntityTurn, tr.ID, proto.OpUpsert, tr); err != nil {
			return err
		}
		sess.LastTurnOutcome, sess.Summary, sess.Unread = b.Outcome, b.Summary, true
		if b.NativeSessionID != "" {
			sess.NativeSessionID = b.NativeSessionID
		}
		if b.Usage != nil {
			if sess.Usage == nil {
				sess.Usage = &proto.Usage{}
			}
			sess.Usage.InputTokens += b.Usage.InputTokens
			sess.Usage.OutputTokens += b.Usage.OutputTokens
			sess.Usage.CostUSD += b.Usage.CostUSD
		}
		return t.saveSession(&sess)

	case *proto.ApprovalRequestedBody:
		a := proto.Approval{ID: b.ApprovalID, SessionID: sess.ID, TurnID: b.TurnID, Tool: b.Tool, Summary: b.Summary,
			Detail: b.Detail, State: proto.ApprovalPending, CreatedAt: ev.At.UTC()}
		if _, err := t.exec(`INSERT OR IGNORE INTO approvals(id, session_id, turn_id, tool, summary, detail, state, created_at)
			VALUES (?,?,?,?,?,?,?,?)`, a.ID, a.SessionID, nullStr(a.TurnID), a.Tool, a.Summary, a.Detail, a.State,
			a.CreatedAt.Format(time.RFC3339Nano)); err != nil {
			return err
		}
		return t.change(proto.EntityApproval, a.ID, proto.OpUpsert, a)

	case *proto.ApprovalResolvedBody:
		a, err := t.approval(b.ApprovalID)
		if err != nil {
			return err
		}
		if a.State != proto.ApprovalPending {
			return nil // hub already decided (first writer wins)
		}
		return t.resolveApproval(&a, b.State, b.DecidedBy)

	case *proto.InventoryBody:
		if _, err := t.exec(`UPDATE nodes SET inventory = ? WHERE id = ?`, mustJSON(b), nodeID); err != nil {
			return err
		}
		n, err := t.node(nodeID)
		if err != nil {
			return err
		}
		return t.change(proto.EntityNode, nodeID, proto.OpUpsert, n)

	case *proto.GitSummaryBody:
		if ev.SessionID == "" {
			return nil
		}
		sess.GitSummary = b
		return t.saveSession(&sess)

	case *proto.ObservedSession:
		return t.observeSession(nodeID, b)

	default:
		// session.message, plan.update, node.upgrade, outbox.dropped:
		// archived in events only.
		return nil
	}
}

func (t *txn) cancelPendingApprovals(sessionID string) error {
	rows, err := t.query(`SELECT `+approvalCols+` FROM approvals WHERE session_id = ? AND state = 'pending'`, sessionID)
	if err != nil {
		return err
	}
	var list []proto.Approval
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			rows.Close()
			return err
		}
		list = append(list, a)
	}
	rows.Close()
	for i := range list {
		if err := t.resolveApproval(&list[i], proto.ApprovalCanceled, proto.DecidedByPolicy); err != nil {
			return err
		}
	}
	return nil
}

// SweepExpired expires queued commands past their deadline and fails the
// pending sessions they would have started.
func (s *SQLite) SweepExpired(ctx context.Context) (int, error) {
	n := 0
	err := s.tx(ctx, func(t *txn) error {
		rows, err := t.query(`SELECT id, node_id, session_id, kind FROM commands WHERE state = ? AND deadline IS NOT NULL AND deadline < ?`,
			proto.CommandQueued, now())
		if err != nil {
			return err
		}
		type exp struct{ id, node, sess, kind string }
		var list []exp
		for rows.Next() {
			var e exp
			var sid sql.NullString
			if err := rows.Scan(&e.id, &e.node, &sid, &e.kind); err != nil {
				rows.Close()
				return err
			}
			e.sess = sid.String
			list = append(list, e)
		}
		rows.Close()
		for _, e := range list {
			if err := t.advanceCommand(e.id, proto.CommandExpired, "deadline passed"); err != nil {
				return err
			}
			t.wakeNode(e.node)
			n++
			if e.sess != "" && proto.CommandKind(e.kind) == proto.CmdSessionStart {
				sess, err := t.session(e.sess)
				if err == nil && sess.State == proto.SessionPending {
					if err := t.hubTransition(&sess, proto.SessionFailed, "节点在截止时间前未上线，指令已过期"); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
	return n, err
}
