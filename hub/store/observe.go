package store

import (
	"context"
	"path"
	"strings"
	"time"

	"agentfleet/proto"
)

// Passive observation (V0.3, review U-16): nodes report native agent
// sessions they did not start. They become read-only sessions with
// origin=observed, attached to the project whose location contains their
// workdir, or to a project discovered from the directory name.

// normPath compares node paths across OSes: forward slashes, no trailing
// slash, case-folded for Windows drive paths.
func normPath(p string) string {
	p = strings.TrimRight(strings.ReplaceAll(p, `\`, "/"), "/")
	if len(p) >= 2 && p[1] == ':' {
		p = strings.ToLower(p)
	}
	return p
}

func within(dir, root string) bool {
	d, r := normPath(dir), normPath(root)
	return d == r || strings.HasPrefix(d, r+"/")
}

// projectForWorkdir returns the project whose location on nodeID contains
// workdir (deepest match wins), creating a discovered project if none does.
func (t *txn) projectForWorkdir(nodeID, workdir string) (string, error) {
	rows, err := t.query(`SELECT project_id, path FROM project_locations WHERE node_id = ?`, nodeID)
	if err != nil {
		return "", err
	}
	best, bestLen := "", -1
	for rows.Next() {
		var pid, p string
		if err := rows.Scan(&pid, &p); err != nil {
			rows.Close()
			return "", err
		}
		if within(workdir, p) && len(p) > bestLen {
			best, bestLen = pid, len(p)
		}
	}
	rows.Close()
	if best != "" {
		return best, nil
	}
	name := path.Base(normPath(workdir))
	if name == "" || name == "." || name == "/" {
		name = workdir
	}
	id := proto.NewID(proto.PrefixProject)
	if _, err := t.exec(`INSERT INTO projects(id, name) VALUES (?,?)`, id, name); err != nil {
		return "", err
	}
	if _, err := t.exec(`INSERT INTO project_locations(project_id, node_id, path, discovered) VALUES (?,?,?,1)`,
		id, nodeID, workdir); err != nil {
		return "", err
	}
	p, err := t.project(id)
	if err != nil {
		return "", err
	}
	return id, t.change(proto.EntityProject, id, proto.OpUpsert, p)
}

// observeSession upserts an observed session keyed by (node, agent, native id).
func (t *txn) observeSession(nodeID string, o *proto.ObservedSession) error {
	if o.NativeSessionID == "" || o.AgentKind == "" {
		return badRequest("observed session needs native_session_id and agent_kind")
	}
	var id string
	err := t.row(`SELECT id FROM sessions WHERE node_id = ? AND agent_kind = ? AND native_session_id = ?`,
		nodeID, o.AgentKind, o.NativeSessionID).Scan(&id)
	switch {
	case err == nil:
		sess, err := t.session(id)
		if err != nil {
			return err
		}
		if sess.Origin != proto.OriginObserved {
			return nil // a managed session's own transcript: nothing to learn
		}
		if o.Title != "" {
			sess.Title = titleOf(o.Title)
		} else if sess.Title == untitledObserved {
			if p := firstPrompt(o.Messages); p != "" {
				sess.Title = titleOf(p)
			}
		}
		sess.Summary = observedSummary(o)
		at := o.UpdatedAt
		if at.IsZero() {
			at = time.Now()
		}
		if err := t.saveSessionAt(&sess, at); err != nil {
			return err
		}
		return t.observedMessages(id, o.Messages)
	case !isNoRows(err):
		return err
	}
	pid, err := t.projectForWorkdir(nodeID, o.Workdir)
	if err != nil {
		return err
	}
	at := o.UpdatedAt.UTC()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	title := o.Title
	if title == "" {
		title = firstPrompt(o.Messages)
	}
	if title == "" {
		title = untitledObserved
	}
	id = proto.NewID(proto.PrefixSession)
	if err := t.insertSession(proto.Session{ID: id, NodeID: nodeID, ProjectID: pid,
		AgentKind: o.AgentKind, Origin: proto.OriginObserved, Title: titleOf(title), State: proto.SessionIdle,
		Autonomy: proto.AutonomyGated, NativeSessionID: o.NativeSessionID, Workdir: o.Workdir,
		Summary: observedSummary(o), CreatedAt: at, UpdatedAt: at}); err != nil {
		return err
	}
	return t.observedMessages(id, o.Messages)
}

// maxObservedText bounds one stored line; nodes already truncate.
const maxObservedText = 16 << 10

// observedMessages stores conversation lines; re-sent offsets are ignored.
// The session row was just saved, so the GUI's change feed already moved.
func (t *txn) observedMessages(sessionID string, msgs []proto.ObservedMessage) error {
	for _, m := range msgs {
		text := m.Text
		if len(text) > maxObservedText {
			text = text[:maxObservedText]
		}
		var at any
		if m.At != nil {
			at = m.At.UTC().Format(time.RFC3339Nano)
		}
		if _, err := t.exec(`INSERT OR IGNORE INTO observed_messages(session_id, pos, role, tool, text, at) VALUES (?,?,?,?,?,?)`,
			sessionID, m.Offset, m.Role, m.Tool, text, at); err != nil {
			return err
		}
	}
	return nil
}

// ObservedTranscript returns an observed session's conversation lines after
// the given offset, oldest first. With after < 0 it returns the newest
// limit lines, so long conversations open at their end (V0.6).
func (s *SQLite) ObservedTranscript(ctx context.Context, sessionID string, after int64, limit int) ([]proto.ObservedMessage, error) {
	if limit <= 0 || limit > 2000 {
		limit = 2000
	}
	q := `SELECT pos, role, tool, text, at FROM observed_messages WHERE session_id = ? AND pos > ? ORDER BY pos LIMIT ?`
	if after < 0 {
		q = `SELECT * FROM (SELECT pos, role, tool, text, at FROM observed_messages WHERE session_id = ? AND pos > ?
			ORDER BY pos DESC LIMIT ?) ORDER BY pos`
	}
	rows, err := s.db.QueryContext(ctx, q, sessionID, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []proto.ObservedMessage{}
	for rows.Next() {
		var m proto.ObservedMessage
		var at *string
		if err := rows.Scan(&m.Offset, &m.Role, &m.Tool, &m.Text, &at); err != nil {
			return nil, err
		}
		if at != nil {
			ts := parseTime(*at)
			m.At = &ts
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

const untitledObserved = "（本机会话）"

// firstPrompt is the first typed user message, a title of last resort.
func firstPrompt(msgs []proto.ObservedMessage) string {
	for _, m := range msgs {
		if m.Role == proto.RoleUser && m.Text != "" {
			return m.Text
		}
	}
	return ""
}

func observedSummary(o *proto.ObservedSession) string {
	return "本机观测到的会话，最后活动于 " + o.UpdatedAt.Local().Format("2006-01-02 15:04")
}
