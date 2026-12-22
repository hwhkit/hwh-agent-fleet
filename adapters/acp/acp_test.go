package acp_test

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"agentfleet/adapters"
	"agentfleet/adapters/acp"
	"agentfleet/adapters/acp/acptest"
	"agentfleet/proto"
)

// The test binary doubles as the ACP agent.
func TestMain(m *testing.M) {
	if os.Getenv("ACPFAKE_SERVE") == "1" {
		os.Exit(acptest.Main())
	}
	os.Exit(m.Run())
}

type event struct {
	kind proto.EventKind
	body any
}

type sink struct {
	mu   sync.Mutex
	evs  []event
	apvs chan proto.ApprovalRequestedBody
}

func newSink() *sink { return &sink{apvs: make(chan proto.ApprovalRequestedBody, 4)} }

func (s *sink) Emit(kind proto.EventKind, body any) error {
	s.mu.Lock()
	s.evs = append(s.evs, event{kind, body})
	s.mu.Unlock()
	if b, ok := body.(proto.ApprovalRequestedBody); ok {
		s.apvs <- b
	}
	return nil
}

func (s *sink) messages() []proto.SessionMessageBody {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []proto.SessionMessageBody
	for _, e := range s.evs {
		if m, ok := e.body.(proto.SessionMessageBody); ok {
			out = append(out, m)
		}
	}
	return out
}

var workdirs sync.Map // *testing.T -> one working directory per test

func workdir(t *testing.T) string {
	if d, ok := workdirs.Load(t); ok {
		return d.(string)
	}
	d := t.TempDir()
	workdirs.Store(t, d)
	return d
}

func fakeAdapter(t *testing.T, args ...string) adapters.Adapter {
	t.Helper()
	return fakeAdapterSpec(t, adapters.AgentSpec{Args: args})
}

func fakeAdapterSpec(t *testing.T, spec adapters.AgentSpec) adapters.Adapter {
	t.Helper()
	workdir(t) // created first, so it is removed after the agent is closed
	t.Setenv("ACPFAKE_SERVE", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	spec.Kind, spec.Name, spec.Driver, spec.Command = "acp_fake", "ACP Fake", proto.DriverACP, exe
	a, err := adapters.FromSpec(spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.(adapters.Closer).Close() })
	return a
}

func turn(t *testing.T, a adapters.Adapter, prompt, native string, autonomy proto.Autonomy, ctl chan adapters.Control, s *sink) adapters.TurnResult {
	t.Helper()
	if ctl == nil {
		ctl = make(chan adapters.Control, 4)
	}
	res, err := a.RunTurn(context.Background(), adapters.TurnSpec{SessionID: "sess_x", TurnID: proto.NewID(proto.PrefixTurn),
		Workdir: workdir(t), Prompt: prompt, Autonomy: autonomy, NativeSessionID: native}, s, ctl)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestDetect(t *testing.T) {
	a := fakeAdapter(t)
	inst, err := a.Detect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	adapters.Describe(a, inst)
	if inst.Version != "0.1.0" || inst.Driver != proto.DriverACP || inst.Name != "ACP Fake" ||
		inst.Lacks(proto.AgentCapResume) || inst.Lacks(proto.AgentCapApprovals) || inst.Lacks(proto.AgentCapInterrupt) || inst.MaxAutonomy != "" {
		t.Fatalf("install: %+v", inst)
	}

	t.Setenv("ACPFAKE_NO_LOAD", "1")
	b := fakeAdapter(t)
	inst, _ = b.Detect(context.Background())
	adapters.Describe(b, inst)
	if !inst.Lacks(proto.AgentCapResume) {
		t.Fatalf("an agent without session/load cannot resume: %+v", inst.Caps)
	}
}

func TestDetectNotACP(t *testing.T) {
	// The test binary without ACPFAKE_SERVE runs no test and exits at once.
	exe, _ := os.Executable()
	a, err := adapters.FromSpec(adapters.AgentSpec{Kind: "not_acp", Driver: proto.DriverACP, Command: exe, Args: []string{"-test.run=^$"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Detect(context.Background()); err == nil || !strings.Contains(err.Error(), "ACP handshake") {
		t.Fatalf("want a handshake error, got %v", err)
	}
}

func TestTurnsResumeAndReplay(t *testing.T) {
	a := fakeAdapter(t)
	s := newSink()
	res := turn(t, a, "hello", "", proto.AutonomyFullAuto, nil, s)
	if res.Outcome != proto.OutcomeSuccess || res.Summary != "echo: hello" || !strings.HasPrefix(res.NativeSessionID, "acpfake-") {
		t.Fatalf("first turn: %+v", res)
	}
	msgs := s.messages()
	var got []string
	for _, m := range msgs {
		got = append(got, string(m.Role)+"/"+m.Tool+":"+m.Text)
	}
	want := []string{"tool/read:Read README.md", "tool/result:# demo", "assistant/:echo: hello"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("messages:\n got %q\nwant %q", got, want)
	}

	// Follow-up on the live process keeps the session.
	res2 := turn(t, a, "again", res.NativeSessionID, proto.AutonomyFullAuto, nil, newSink())
	if res2.NativeSessionID != res.NativeSessionID || res2.Summary != "echo: again" {
		t.Fatalf("follow-up: %+v", res2)
	}

	// A new runner (fresh process) resumes with session/load; the replayed
	// history is not reported again.
	b := fakeAdapter(t)
	s3 := newSink()
	res3 := turn(t, b, "after restart", res.NativeSessionID, proto.AutonomyFullAuto, nil, s3)
	if res3.NativeSessionID != res.NativeSessionID || res3.Summary != "echo: after restart" {
		t.Fatalf("resumed: %+v", res3)
	}
	for _, m := range s3.messages() {
		if strings.Contains(m.Text, "replayed") || strings.Contains(m.Text, "earlier question") {
			t.Fatalf("replayed history leaked: %+v", m)
		}
	}
}

func TestGatedApproval(t *testing.T) {
	a := fakeAdapter(t)
	for _, tc := range []struct {
		decision proto.Decision
		want     string
	}{{proto.DecisionApprove, "approval allowed"}, {proto.DecisionDeny, "approval rejected"}} {
		s := newSink()
		ctl := make(chan adapters.Control, 4)
		done := make(chan adapters.TurnResult, 1)
		go func() { done <- turn(t, a, "please approve", "", proto.AutonomyGated, ctl, s) }()
		select {
		case apv := <-s.apvs:
			if apv.Tool != "execute" || apv.Summary != "Run make deploy" || !strings.Contains(apv.Detail, "make deploy") {
				t.Fatalf("approval: %+v", apv)
			}
			ctl <- adapters.Control{ApprovalID: apv.ApprovalID, Decision: tc.decision}
		case <-time.After(20 * time.Second):
			t.Fatal("no approval requested")
		}
		res := <-done
		if res.Outcome != proto.OutcomeSuccess || !strings.Contains(res.Summary, tc.want) {
			t.Fatalf("%s: %+v", tc.decision, res)
		}
	}
	// full_auto: allowed by policy, nobody is asked.
	s := newSink()
	res := turn(t, a, "please approve", "", proto.AutonomyFullAuto, nil, s)
	if !strings.Contains(res.Summary, "approval allowed") || len(s.apvs) != 0 {
		t.Fatalf("full_auto approval: %+v", res)
	}
}

func TestInterrupt(t *testing.T) {
	a := fakeAdapter(t)
	ctl := make(chan adapters.Control, 4)
	go func() {
		time.Sleep(500 * time.Millisecond)
		ctl <- adapters.Control{Interrupt: true}
	}()
	start := time.Now()
	res := turn(t, a, "sleep", "", proto.AutonomyFullAuto, ctl, newSink())
	if res.Outcome != proto.OutcomeInterrupted || time.Since(start) > 4*time.Second {
		t.Fatalf("interrupt: %+v after %s", res, time.Since(start))
	}
	// The process survives the cancel and takes the next turn.
	if res := turn(t, a, "next", res.NativeSessionID, proto.AutonomyFullAuto, nil, newSink()); res.Summary != "echo: next" {
		t.Fatalf("after interrupt: %+v", res)
	}
}

func TestEnvByAutonomyAndUsage(t *testing.T) {
	a := fakeAdapterSpec(t, adapters.AgentSpec{GatedEnv: []string{"ACPFAKE_MARK=gated"}, FullAutoEnv: []string{"ACPFAKE_MARK=auto"}})
	res := turn(t, a, "env", "", proto.AutonomyGated, nil, newSink())
	if res.Summary != "echo: mark=gated" || res.Usage == nil || res.Usage.InputTokens != 10 {
		t.Fatalf("gated: %+v", res)
	}
	// Another autonomy needs another process (the env is set at start).
	if res := turn(t, a, "env", "", proto.AutonomyFullAuto, nil, newSink()); res.Summary != "echo: mark=auto" {
		t.Fatalf("full_auto: %+v", res)
	}
}

// An agent whose own settings let it edit without asking: a gated session
// says so instead of pretending to be guarded.
func TestUnguardedChangeWarning(t *testing.T) {
	a := fakeAdapter(t)
	s := newSink()
	turn(t, a, "sneaky", "", proto.AutonomyGated, nil, s)
	warned := 0
	for _, m := range s.messages() {
		if m.Role == proto.RoleSystem && strings.Contains(m.Text, "未经审批") && strings.Contains(m.Text, "Edit main.go") {
			warned++
		}
	}
	if warned != 1 {
		t.Fatalf("want one warning, got %d: %+v", warned, s.messages())
	}
	// Not in full_auto, and not for approved calls.
	s = newSink()
	turn(t, a, "sneaky", "", proto.AutonomyFullAuto, nil, s)
	for _, m := range s.messages() {
		if strings.Contains(m.Text, "未经审批") {
			t.Fatalf("full_auto must not warn: %+v", m)
		}
	}
}

// V0.8: profile instructions open a new session, its MCP servers go to
// session/new, its env reaches the agent; a changed profile restarts the
// agent and the session is loaded again.
func TestProfile(t *testing.T) {
	a := fakeAdapter(t)
	prof := &proto.EffectiveProfile{SHA256: "v1", Body: proto.ProfileBody{Instructions: "Be brief.",
		MCPServers: map[string]proto.MCPServer{"issues": {Command: "issues-mcp"}}}}
	spec := func(prompt, native string, p *proto.EffectiveProfile) adapters.TurnSpec {
		return adapters.TurnSpec{SessionID: "s", TurnID: proto.NewID(proto.PrefixTurn), Workdir: workdir(t), Prompt: prompt,
			Autonomy: proto.AutonomyFullAuto, NativeSessionID: native, Profile: p, Env: []string{"FLEET_PROFILE_MARK=" + p.SHA256}}
	}
	res, err := a.RunTurn(context.Background(), spec("whoami", "", prof), newSink(), make(chan adapters.Control, 1))
	if err != nil || !strings.Contains(res.Summary, "Be brief.") || !strings.Contains(res.Summary, "[mcp=issues mark=v1]") {
		t.Fatalf("first turn: %+v %v", res, err)
	}
	res2, _ := a.RunTurn(context.Background(), spec("whoami", res.NativeSessionID, prof), newSink(), make(chan adapters.Control, 1))
	if strings.Contains(res2.Summary, "Be brief.") || res2.NativeSessionID != res.NativeSessionID {
		t.Fatalf("follow-up must not repeat the instructions: %+v", res2)
	}
	v2 := *prof
	v2.SHA256 = "v2"
	res3, _ := a.RunTurn(context.Background(), spec("whoami", res.NativeSessionID, &v2), newSink(), make(chan adapters.Control, 1))
	if res3.NativeSessionID != res.NativeSessionID || !strings.Contains(res3.Summary, "mark=v2") {
		t.Fatalf("new profile restarts the agent on the same session: %+v", res3)
	}
}

func TestErrors(t *testing.T) {
	a := fakeAdapter(t)
	if res := turn(t, a, "fail", "", proto.AutonomyFullAuto, nil, newSink()); res.Outcome != proto.OutcomeError || !strings.Contains(res.Summary, "simulated failure") {
		t.Fatalf("fail: %+v", res)
	}
	if res := turn(t, a, "auth", "", proto.AutonomyFullAuto, nil, newSink()); res.Outcome != proto.OutcomeError || !strings.Contains(res.Summary, "not logged in") {
		t.Fatalf("auth: %+v", res)
	}
}

func TestRPCUnknownRequest(t *testing.T) {
	// A peer without a handler refuses requests with "method not found".
	cr, aw := io.Pipe()
	ar, cw := io.Pipe()
	_ = acp.NewConn(cr, cw, nil)
	agent := acp.NewConn(ar, aw, nil)
	defer cw.Close()
	defer aw.Close()
	err := agent.Call(context.Background(), "fs/read_text_file", map[string]string{"path": "x"}, nil)
	var re *acp.RPCError
	if !errors.As(err, &re) || re.Code != acp.CodeMethodNotFound {
		t.Fatalf("got %v", err)
	}
}
