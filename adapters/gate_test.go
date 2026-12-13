package adapters

import (
	"context"
	"sync"
	"testing"
	"time"

	"agentfleet/proto"
)

type sinkRec struct {
	mu   sync.Mutex
	evts []any
	ids  chan string
}

func (s *sinkRec) Emit(k proto.EventKind, b any) error {
	s.mu.Lock()
	s.evts = append(s.evts, b)
	s.mu.Unlock()
	if r, ok := b.(proto.ApprovalRequestedBody); ok && s.ids != nil {
		s.ids <- r.ApprovalID
	}
	return nil
}

func TestGateHotDecision(t *testing.T) {
	ctl := make(chan Control, 4)
	sink := &sinkRec{ids: make(chan string, 1)}
	g := NewGate(context.Background(), sink, "turn_1", time.Minute, ctl)
	go func() { id := <-sink.ids; ctl <- Control{ApprovalID: id, Decision: proto.DecisionDeny, Note: "no"} }()
	v := g.Ask(context.Background(), "Bash", "rm -rf build", "")
	if v.Suspended || v.Interrupted || v.Decision != proto.DecisionDeny || v.Note != "no" {
		t.Fatalf("%+v", v)
	}
}

func TestGateSuspendThenAwait(t *testing.T) {
	ctl := make(chan Control, 4)
	sink := &sinkRec{ids: make(chan string, 1)}
	g := NewGate(context.Background(), sink, "turn_1", 50*time.Millisecond, ctl)
	v := g.Ask(context.Background(), "Bash", "make deploy", "")
	if !v.Suspended || v.ApprovalID == "" {
		t.Fatalf("want suspension, got %+v", v)
	}
	if m, ok := sink.evts[len(sink.evts)-1].(proto.SessionMessageBody); !ok || m.Role != proto.RoleSystem {
		t.Fatalf("suspension must be announced: %+v", sink.evts)
	}
	ctl <- Control{ApprovalID: v.ApprovalID, Decision: proto.DecisionApprove}
	if w := g.Await(context.Background(), v.ApprovalID); w.Decision != proto.DecisionApprove {
		t.Fatalf("await: %+v", w)
	}
}

func TestGateInterrupt(t *testing.T) {
	ctl := make(chan Control, 4)
	g := NewGate(context.Background(), &sinkRec{}, "turn_1", 0, ctl)
	killed := make(chan struct{})
	g.OnInterrupt(func() { close(killed) })
	ctl <- Control{Interrupt: true}
	select {
	case <-killed:
	case <-time.After(2 * time.Second):
		t.Fatal("OnInterrupt not called")
	}
	if v := g.Ask(context.Background(), "Bash", "x", ""); !v.Interrupted {
		t.Fatalf("ask after interrupt: %+v", v)
	}
}
