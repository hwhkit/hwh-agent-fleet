package pi_test

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"agentfleet/adapters"
	_ "agentfleet/adapters/pi"
	"agentfleet/adapters/pi/pitest"
	"agentfleet/proto"
)

// The test binary doubles as pi when PIFAKE=1.
func TestMain(m *testing.M) {
	if os.Getenv("PIFAKE") == "1" {
		os.Exit(pitest.Main(os.Args[1:]))
	}
	os.Exit(m.Run())
}

type sink struct {
	mu   sync.Mutex
	msgs []proto.SessionMessageBody
}

func (s *sink) Emit(_ proto.EventKind, body any) error {
	if m, ok := body.(proto.SessionMessageBody); ok {
		s.mu.Lock()
		s.msgs = append(s.msgs, m)
		s.mu.Unlock()
	}
	return nil
}

func fakePi(t *testing.T) adapters.Adapter {
	t.Helper()
	t.Setenv("PIFAKE", "1")
	exe, _ := os.Executable()
	a, err := adapters.FromSpec(adapters.AgentSpec{Kind: "pi_fake", Name: "pi", Driver: "pi", Command: exe,
		Version: []string{"--version"}, MaxAutonomy: proto.AutonomyFullAuto})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.(adapters.Closer).Close() })
	return a
}

func run(t *testing.T, a adapters.Adapter, dir, prompt, native string, ctl chan adapters.Control) (adapters.TurnResult, *sink) {
	t.Helper()
	if ctl == nil {
		ctl = make(chan adapters.Control, 1)
	}
	s := &sink{}
	res, err := a.RunTurn(context.Background(), adapters.TurnSpec{TurnID: "turn_x", Workdir: dir, Prompt: prompt,
		Autonomy: proto.AutonomyFullAuto, NativeSessionID: native}, s, ctl)
	if err != nil {
		t.Fatal(err)
	}
	return res, s
}

func TestDetect(t *testing.T) {
	a := fakePi(t)
	inst, err := a.Detect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	adapters.Describe(a, inst)
	if inst.Version != "1.11.0" || inst.Driver != "pi" || inst.MaxAutonomy != proto.AutonomyFullAuto ||
		inst.LoggedIn == nil || !*inst.LoggedIn || inst.Lacks(proto.AgentCapResume) || inst.Lacks(proto.AgentCapUsage) ||
		!inst.Lacks(proto.AgentCapApprovals) {
		t.Fatalf("%+v", inst)
	}
	t.Setenv("PIFAKE_NO_MODELS", "1")
	if inst, _ := a.Detect(context.Background()); inst.LoggedIn == nil || *inst.LoggedIn {
		t.Fatalf("no models means not logged in: %+v", inst)
	}
}

func TestTurnsAndResume(t *testing.T) {
	dir := t.TempDir()
	a := fakePi(t)
	res, s := run(t, a, dir, "hello", "", nil)
	if res.Outcome != proto.OutcomeSuccess || res.Summary != "echo: hello" || res.NativeSessionID == "" ||
		res.Usage == nil || res.Usage.InputTokens != 10 || res.Usage.OutputTokens != 5 {
		t.Fatalf("first: %+v", res)
	}
	var got []string
	for _, m := range s.msgs {
		got = append(got, string(m.Role)+"/"+m.Tool+":"+m.Text)
	}
	if want := "tool/bash:echo hi|tool/result:hi|assistant/:echo: hello"; strings.Join(got, "|") != want {
		t.Fatalf("messages:\n got %s\nwant %s", strings.Join(got, "|"), want)
	}
	if res2, _ := run(t, a, dir, "again", res.NativeSessionID, nil); res2.NativeSessionID != res.NativeSessionID || res2.Summary != "echo: again" {
		t.Fatalf("follow-up: %+v", res2)
	}
	// A new runner reopens the session with --session.
	b := fakePi(t)
	if res3, _ := run(t, b, dir, "after restart", res.NativeSessionID, nil); res3.NativeSessionID != res.NativeSessionID || res3.Summary != "echo: after restart" {
		t.Fatalf("resumed: %+v", res3)
	}
}

// V0.8: model and instructions are launch arguments; a new profile
// restarts pi on the same session.
func TestProfile(t *testing.T) {
	dir := t.TempDir()
	a := fakePi(t)
	turnWith := func(native string, p *proto.EffectiveProfile) adapters.TurnResult {
		r, err := a.RunTurn(context.Background(), adapters.TurnSpec{TurnID: "t", Workdir: dir, Prompt: "whoami", Autonomy: proto.AutonomyFullAuto,
			NativeSessionID: native, Profile: p, Env: []string{"FLEET_PROFILE_MARK=" + p.SHA256}}, &sink{}, make(chan adapters.Control, 1))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	p1 := &proto.EffectiveProfile{SHA256: "v1", Body: proto.ProfileBody{Model: "anthropic/claude-sonnet-5-5", Instructions: "Be brief."}}
	r1 := turnWith("", p1)
	if !strings.Contains(r1.Summary, "[model=anthropic/claude-sonnet-5-5 system=Be brief. mark=v1]") {
		t.Fatalf("v1: %+v", r1)
	}
	p2 := &proto.EffectiveProfile{SHA256: "v2", Body: proto.ProfileBody{Model: "openai/gpt-5"}}
	if r2 := turnWith(r1.NativeSessionID, p2); r2.NativeSessionID != r1.NativeSessionID || !strings.Contains(r2.Summary, "[model=openai/gpt-5 system= mark=v2]") {
		t.Fatalf("v2: %+v", r2)
	}
}

func TestErrorsAndInterrupt(t *testing.T) {
	dir := t.TempDir()
	a := fakePi(t)
	if res, _ := run(t, a, dir, "nokey", "", nil); res.Outcome != proto.OutcomeError || !strings.Contains(res.Summary, "not logged in") {
		t.Fatalf("nokey: %+v", res)
	}
	if res, _ := run(t, a, dir, "fail", "", nil); res.Outcome != proto.OutcomeError || !strings.Contains(res.Summary, "FreeUsageLimitError") {
		t.Fatalf("fail: %+v", res)
	}
	ctl := make(chan adapters.Control, 1)
	go func() {
		time.Sleep(500 * time.Millisecond)
		ctl <- adapters.Control{Interrupt: true}
	}()
	start := time.Now()
	res, _ := run(t, a, dir, "sleep", "", ctl)
	if res.Outcome != proto.OutcomeInterrupted || time.Since(start) > 4*time.Second {
		t.Fatalf("interrupt: %+v after %s", res, time.Since(start))
	}
	if res, _ := run(t, a, dir, "next", res.NativeSessionID, nil); res.Summary != "echo: next" {
		t.Fatalf("after interrupt: %+v", res)
	}
	// gated never runs pi unguarded
	s := &sink{}
	r, _ := a.RunTurn(context.Background(), adapters.TurnSpec{TurnID: "t", Workdir: dir, Prompt: "x", Autonomy: proto.AutonomyGated}, s, make(chan adapters.Control))
	if r.Outcome != proto.OutcomeError || !strings.Contains(r.Summary, "full_auto") {
		t.Fatalf("gated: %+v", r)
	}
}
