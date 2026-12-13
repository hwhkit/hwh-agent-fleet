package adapters

import (
	"context"
	"fmt"
	"sync"
	"time"

	"agentfleet/proto"
)

// Gate implements two-phase approvals for one turn (review U-04):
//
//  1. Hot: Ask emits approval.requested and keeps the agent waiting for up
//     to Window. A decision inside the window is returned right away.
//  2. Suspended: when the window passes, Ask returns Suspended. The adapter
//     stops the agent process (freeing the machine) and calls Await, which
//     blocks — with no agent running — until the operator decides, maybe
//     hours later. The adapter then resumes the agent's native session.
//
// The session stays awaiting_approval throughout, so the hub, the GUI and
// daemon restarts see one continuous turn. Gate owns the Control channel: it
// routes decisions to waiters and turns Interrupt into Interrupted().
type Gate struct {
	sink   EventSink
	turnID string
	Window time.Duration // 0 = wait forever, never suspend

	mu          sync.Mutex
	waiters     map[string]chan Control
	intr        chan struct{}
	intrOnce    sync.Once
	onInterrupt func()
}

// Verdict is the outcome of Ask or Await.
type Verdict struct {
	ApprovalID  string
	Decision    proto.Decision
	Note        string
	Suspended   bool // hot window passed without a decision
	Interrupted bool
}

// NewGate starts routing ctl until ctx ends.
func NewGate(ctx context.Context, sink EventSink, turnID string, window time.Duration, ctl <-chan Control) *Gate {
	g := &Gate{sink: sink, turnID: turnID, Window: window, waiters: map[string]chan Control{}, intr: make(chan struct{})}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case c, ok := <-ctl:
				if !ok {
					return
				}
				if c.Interrupt {
					g.interrupt()
					continue
				}
				g.mu.Lock()
				w := g.waiters[c.ApprovalID]
				delete(g.waiters, c.ApprovalID)
				g.mu.Unlock()
				if w != nil {
					w <- c
				}
			}
		}
	}()
	return g
}

func (g *Gate) interrupt() {
	g.intrOnce.Do(func() {
		close(g.intr)
		g.mu.Lock()
		f := g.onInterrupt
		g.mu.Unlock()
		if f != nil {
			f()
		}
	})
}

// Interrupted is closed once the operator interrupts or stops the turn.
func (g *Gate) Interrupted() <-chan struct{} { return g.intr }

// OnInterrupt sets what to do on interrupt (typically: kill the agent tree).
// If the turn was already interrupted, f runs immediately.
func (g *Gate) OnInterrupt(f func()) {
	g.mu.Lock()
	g.onInterrupt = f
	g.mu.Unlock()
	select {
	case <-g.intr:
		if f != nil {
			f()
		}
	default:
	}
}

// Ask requests approval for one tool call and waits through the hot window.
func (g *Gate) Ask(ctx context.Context, tool, summary, detail string) Verdict {
	id := proto.NewID(proto.PrefixApproval)
	w := make(chan Control, 1)
	g.mu.Lock()
	g.waiters[id] = w
	g.mu.Unlock()
	_ = g.sink.Emit(proto.EvtApprovalRequested, proto.ApprovalRequestedBody{ApprovalID: id, TurnID: g.turnID,
		Tool: tool, Summary: summary, Detail: detail})
	var timeout <-chan time.Time
	if g.Window > 0 {
		t := time.NewTimer(g.Window)
		defer t.Stop()
		timeout = t.C
	}
	select {
	case c := <-w:
		return Verdict{ApprovalID: id, Decision: c.Decision, Note: c.Note}
	case <-g.intr:
		return Verdict{ApprovalID: id, Interrupted: true}
	case <-ctx.Done():
		return Verdict{ApprovalID: id, Interrupted: true}
	case <-timeout:
		_ = g.sink.Emit(proto.EvtSessionMessage, proto.SessionMessageBody{TurnID: g.turnID, Role: proto.RoleSystem,
			Tool: "approval", Text: fmt.Sprintf("审批等待超过 %s，已挂起 Agent 进程以释放资源；批准或拒绝后会自动续跑。", g.Window)})
		return Verdict{ApprovalID: id, Suspended: true}
	}
}

// Await blocks until the suspended approval id is decided or the turn is
// interrupted.
func (g *Gate) Await(ctx context.Context, id string) Verdict {
	g.mu.Lock()
	w := g.waiters[id]
	g.mu.Unlock()
	if w == nil {
		return Verdict{ApprovalID: id, Interrupted: true}
	}
	select {
	case c := <-w:
		return Verdict{ApprovalID: id, Decision: c.Decision, Note: c.Note}
	case <-g.intr:
		return Verdict{ApprovalID: id, Interrupted: true}
	case <-ctx.Done():
		return Verdict{ApprovalID: id, Interrupted: true}
	}
}

// ResumePrompt tells a resumed agent what the operator decided.
func ResumePrompt(v Verdict, tool, summary string) string {
	if v.Decision == proto.DecisionApprove {
		s := fmt.Sprintf("操作员已批准你之前请求的操作（%s：%s）。请重新执行该操作并继续完成任务。", tool, summary)
		if v.Note != "" {
			s += "\n操作员备注：" + v.Note
		}
		return s
	}
	s := fmt.Sprintf("操作员拒绝了你之前请求的操作（%s：%s）。请不要执行它，改用其他方式继续；如果无法继续，请总结当前进展后结束。", tool, summary)
	if v.Note != "" {
		s += "\n拒绝原因：" + v.Note
	}
	return s
}
