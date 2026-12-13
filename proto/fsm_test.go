package proto

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestSessionHappyPath(t *testing.T) {
	path := []SessionState{SessionPending, SessionStarting, SessionRunning, SessionAwaitingApproval,
		SessionRunning, SessionIdle, SessionRunning, SessionIdle, SessionStopping, SessionStopped}
	for i := 1; i < len(path); i++ {
		if err := SessionMachine.Check(path[i-1], path[i]); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSessionInvalid(t *testing.T) {
	cases := [][2]SessionState{
		{SessionStopped, SessionRunning}, // terminal
		{SessionPending, SessionRunning}, // must pass through starting
		{SessionIdle, SessionAwaitingApproval},
		{SessionRunning, SessionRunning}, // self transition
	}
	for _, c := range cases {
		err := SessionMachine.Check(c[0], c[1])
		var te *TransitionError
		if !errors.As(err, &te) {
			t.Errorf("%s -> %s: want TransitionError, got %v", c[0], c[1], err)
		}
	}
}

func TestLostIsRecoverable(t *testing.T) {
	if !SessionMachine.Can(SessionLost, SessionStarting) {
		t.Fatal("lost sessions must be resumable")
	}
}

func TestCommandLifecycle(t *testing.T) {
	ok := [][2]CommandState{
		{CommandQueued, CommandDelivered}, {CommandDelivered, CommandAccepted},
		{CommandAccepted, CommandCompleted}, {CommandQueued, CommandExpired},
	}
	for _, c := range ok {
		if !CommandMachine.Can(c[0], c[1]) {
			t.Errorf("%s -> %s should be allowed", c[0], c[1])
		}
	}
	// Once delivered, a command cannot be canceled; stopping is done via session.stop.
	if CommandMachine.Can(CommandDelivered, CommandCanceled) {
		t.Error("delivered commands must not be cancelable")
	}
}

// Every non-terminal state must be able to reach some terminal state (or, for
// machines without terminals, its initial state) — no dead ends.
func TestNoDeadEnds(t *testing.T) {
	checkReach(t, SessionMachine)
	checkReach(t, CommandMachine)
	checkReach(t, ApprovalMachine)
	checkReach(t, NodeAdminMachine)
	checkReach(t, ConnMachine)
	checkReach(t, EnrollTokenMachine)
	checkReach(t, UpgradeMachine)
}

func checkReach[S ~string](t *testing.T, m *Machine[S]) {
	t.Helper()
	goal := func(s S) bool { return m.IsTerminal(s) }
	if len(m.terminal) == 0 {
		goal = m.IsInitial
	}
	for _, s := range m.States() {
		if goal(s) {
			continue
		}
		seen := map[S]bool{s: true}
		queue := []S{s}
		found := false
		for len(queue) > 0 && !found {
			cur := queue[0]
			queue = queue[1:]
			for _, n := range m.Next(cur) {
				if goal(n) {
					found = true
					break
				}
				if !seen[n] {
					seen[n] = true
					queue = append(queue, n)
				}
			}
		}
		if !found {
			t.Errorf("%s: state %q cannot reach a goal state", m.Name(), s)
		}
	}
}

func TestEveryStateReachable(t *testing.T) {
	for _, s := range SessionMachine.States() {
		if SessionMachine.IsInitial(s) {
			continue
		}
		reached := false
		for _, tr := range SessionMachine.Transitions() {
			if tr.To == s {
				reached = true
			}
		}
		if !reached {
			t.Errorf("session state %q is unreachable", s)
		}
	}
}

func TestAttentionCoversAllStates(t *testing.T) {
	for _, s := range SessionMachine.States() {
		if AttentionOf(s) == "" {
			t.Errorf("no attention bucket for %q", s)
		}
	}
	if AttentionOf(SessionAwaitingInput) != AttentionWaiting || AttentionOf(SessionLost) != AttentionError {
		t.Error("unexpected attention mapping")
	}
}

func TestFollowUpStatesAreValid(t *testing.T) {
	for _, s := range SessionMachine.States() {
		if AcceptsFollowUp(s) && !SessionMachine.Can(s, SessionRunning) {
			t.Errorf("%q accepts follow-up but cannot go to running", s)
		}
	}
}

func TestResolveAutonomy(t *testing.T) {
	if got := ResolveAutonomy("", "", "", ""); got != AutonomyGated {
		t.Errorf("default: %s", got)
	}
	if got := ResolveAutonomy("", AutonomyFullAuto, AutonomyGated, ""); got != AutonomyFullAuto {
		t.Errorf("goal overrides project: %s", got)
	}
	if got := ResolveAutonomy(AutonomyFullAuto, "", "", AutonomyGated); got != AutonomyGated {
		t.Errorf("node policy caps: %s", got)
	}
}

func TestStateMachineDocsInSync(t *testing.T) {
	path, err := LatestStateMachineDoc("../docs")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want, err := SpliceGenerated(string(b), RenderStateMachineDocs())
	if err != nil {
		t.Fatal(err)
	}
	if normalize(string(b)) != normalize(want) {
		t.Fatalf("%s is stale: run `go run ./cmd/fsmdoc`", path)
	}
}

func normalize(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }
