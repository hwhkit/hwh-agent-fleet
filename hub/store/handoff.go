package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"agentfleet/proto"
)

// Handoff (V0.8 design §7.3): continue a session on another machine and/or
// with another agent. Native session files are never copied (formats
// differ, and they may hold sensitive content); the new session gets a
// handoff package instead: the original task, each turn's summary, the
// recent conversation and the last git state, clearly delimited, in front
// of the new instruction. Both sessions stay linked and in the same goal.

const (
	handoffMessages  = 16
	handoffMsgChars  = 800
	handoffMaxChars  = 12000
	handoffTurnChars = 400
)

// Handoff creates the new session and returns the dispatch response.
func (s *SQLite) Handoff(ctx context.Context, sessionID string, req proto.HandoffRequest, actor string) (proto.CreateDispatchResponse, error) {
	var resp proto.CreateDispatchResponse
	if strings.TrimSpace(req.Instruction) == "" {
		return resp, badRequest("instruction is required")
	}
	src, err := s.GetSession(ctx, sessionID)
	if err != nil {
		return resp, err
	}
	if src.ProjectID == "" {
		return resp, badRequest("this session belongs to no project, so there is nowhere to continue it")
	}
	pkg, err := s.handoffPackage(ctx, src)
	if err != nil {
		return resp, err
	}
	node, agent := req.NodeID, req.AgentKind
	if node == "" {
		node = src.NodeID
	}
	if agent == "" {
		agent = src.AgentKind
	}
	if node == src.NodeID && agent == src.AgentKind {
		return resp, badRequest("choose another machine or another agent to hand off to")
	}
	resp, err = s.CreateDispatch(ctx, proto.CreateDispatchRequest{Instruction: pkg + "\n\nNew instruction:\n" + strings.TrimSpace(req.Instruction),
		Autonomy: req.Autonomy, GoalGroupID: src.GoalGroupID,
		Target: proto.TargetSelector{NodeIDs: []string{node}, AgentKind: agent, ProjectID: src.ProjectID}}, actor)
	if err != nil {
		return resp, err
	}
	err = s.tx(ctx, func(t *txn) error {
		for i := range resp.Sessions {
			sess, err := t.session(resp.Sessions[i].ID)
			if err != nil {
				return err
			}
			sess.HandoffFrom = src.ID
			sess.Title = titleOf("交接：" + firstNonEmpty(src.Title, strings.TrimSpace(req.Instruction)))
			if err := t.saveSessionAt(&sess, sess.UpdatedAt); err != nil {
				return err
			}
			resp.Sessions[i] = sess
		}
		return t.audit(actor, "session.handoff", proto.EntitySession, src.ID, map[string]any{"to_node": node, "to_agent": agent})
	})
	return resp, err
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// handoffPackage renders what the next agent needs to know.
func (s *SQLite) handoffPackage(ctx context.Context, src proto.Session) (string, error) {
	var b strings.Builder
	nodeName := src.NodeID
	if n, err := s.GetNode(ctx, src.NodeID); err == nil {
		nodeName = n.Name
	}
	fmt.Fprintf(&b, "=== HANDOFF PACKAGE (from session %s on machine %s, agent %s) ===\n", src.ID, nodeName, src.AgentKind)
	b.WriteString("Another agent worked on this task before you. You do not have its memory; this is the record. " +
		"Changes it made exist on that machine only unless they were committed and pushed.\n")

	turns, err := s.ListTurns(ctx, src.ID)
	if err != nil {
		return "", err
	}
	if len(turns) > 0 {
		fmt.Fprintf(&b, "\nOriginal task:\n%s\n", clip(turns[0].Input, 2000))
		b.WriteString("\nTurns:\n")
		for _, t := range turns {
			fmt.Fprintf(&b, "%d. asked: %s\n   result (%s): %s\n", t.Index, clip(t.Input, 200), firstNonEmpty(string(t.Outcome), "running"),
				clip(firstNonEmpty(t.Summary, "—"), handoffTurnChars))
		}
	} else if src.Title != "" {
		fmt.Fprintf(&b, "\nTask: %s\n", clip(src.Title, 500))
	}

	var msgs []string
	if src.Origin == proto.OriginObserved {
		obs, err := s.ObservedTranscript(ctx, src.ID, 0, 2000)
		if err == nil {
			for _, m := range obs {
				msgs = append(msgs, fmt.Sprintf("%s: %s", m.Role, clip(m.Text, handoffMsgChars)))
			}
		}
	} else if evs, err := s.SessionEvents(ctx, src.ID, "", 400); err == nil {
		for _, e := range evs {
			if e.Kind != proto.EvtSessionMessage {
				continue
			}
			var m proto.SessionMessageBody
			if json.Unmarshal(e.Body, &m) != nil || strings.TrimSpace(m.Text) == "" {
				continue
			}
			role := string(m.Role)
			if m.Tool != "" {
				role += " (" + m.Tool + ")"
			}
			msgs = append(msgs, fmt.Sprintf("%s: %s", role, clip(m.Text, handoffMsgChars)))
		}
	}
	if len(msgs) > handoffMessages {
		msgs = msgs[len(msgs)-handoffMessages:]
	}
	if len(msgs) > 0 {
		b.WriteString("\nRecent conversation (oldest first):\n")
		for _, m := range msgs {
			b.WriteString(m + "\n")
		}
	}
	if g := src.GitSummary; g != nil {
		fmt.Fprintf(&b, "\nGit on that machine: branch %s, HEAD %s", firstNonEmpty(g.Branch, "?"), firstNonEmpty(g.Head, "?"))
		if len(g.DirtyFiles) > 0 {
			fmt.Fprintf(&b, ", uncommitted changes in %s", strings.Join(g.DirtyFiles, ", "))
		}
		if g.Ahead > 0 {
			fmt.Fprintf(&b, ", %d commit(s) not pushed", g.Ahead)
		}
		b.WriteString("\n")
	}
	b.WriteString("=== END OF HANDOFF PACKAGE ===")
	out := b.String()
	if r := []rune(out); len(r) > handoffMaxChars { // keep the head (task) and the tail (latest state)
		out = string(r[:handoffMaxChars/2]) + "\n…(trimmed)…\n" + string(r[len(r)-handoffMaxChars/2:])
	}
	return out, nil
}
