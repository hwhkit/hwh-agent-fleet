package cli_test

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"agentfleet/adapters"
	"agentfleet/adapters/cli"
	"agentfleet/adapters/cli/clitest"
	"agentfleet/proto"
)

// The test binary doubles as a one-shot CLI agent (see clitest).
func TestMain(m *testing.M) {
	if os.Getenv("CLIFAKE") == "1" {
		os.Exit(clitest.Main(os.Args[1:]))
	}
	os.Exit(m.Run())
}

type sink struct{ msgs []proto.SessionMessageBody }

func (s *sink) Emit(_ proto.EventKind, body any) error {
	if m, ok := body.(proto.SessionMessageBody); ok {
		s.msgs = append(s.msgs, m)
	}
	return nil
}

func fakeCLI(t *testing.T, tpl adapters.CLITemplate) adapters.Adapter {
	t.Helper()
	t.Setenv("CLIFAKE", "1")
	exe, _ := os.Executable()
	a, err := adapters.FromSpec(adapters.AgentSpec{Kind: "cli_fake", Driver: proto.DriverCLI, Command: exe,
		Version: []string{"--version"}, CLI: &tpl, MaxAutonomy: proto.AutonomyFullAuto})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func run(t *testing.T, a adapters.Adapter, state, prompt, native string, ctl chan adapters.Control) (adapters.TurnResult, *sink) {
	t.Helper()
	if ctl == nil {
		ctl = make(chan adapters.Control, 1)
	}
	s := &sink{}
	res, err := a.RunTurn(context.Background(), adapters.TurnSpec{TurnID: "turn_x", Workdir: t.TempDir(), Prompt: prompt,
		Autonomy: proto.AutonomyFullAuto, NativeSessionID: native, StateDir: state}, s, ctl)
	if err != nil {
		t.Fatal(err)
	}
	return res, s
}

func TestArgs(t *testing.T) {
	tpl := adapters.CLITemplate{First: []string{"--yes", "-m", "{prompt}", "--in", "{workdir}"}, Resume: []string{"--again", "{prompt_file}"}}
	tpl.NonRepo = []string{"--no-git", "--hist", "{state_dir}/h.md"}
	if got := cli.Args(tpl, false, true, "do {workdir} it", "/s/p.txt", "/w", "/st"); !reflect.DeepEqual(got, []string{"--yes", "-m", "do {workdir} it", "--in", "/w"}) {
		t.Fatal(got) // the prompt itself is never expanded
	}
	if got := cli.Args(tpl, true, false, "do it", "/s/p.txt", "/w", "/st"); !reflect.DeepEqual(got, []string{"--again", "/s/p.txt", "--no-git", "--hist", "/st/h.md"}) {
		t.Fatal(got)
	}
}

func TestBadTemplates(t *testing.T) {
	for _, spec := range []adapters.AgentSpec{
		{Kind: "x", Driver: proto.DriverCLI, Command: "x"},
		{Kind: "x", Driver: proto.DriverCLI, Command: "x", CLI: &adapters.CLITemplate{First: []string{"{prompt}"}, PromptVia: "pipe"}},
		{Kind: "x", Driver: proto.DriverCLI, Command: "x", CLI: &adapters.CLITemplate{First: []string{"{prompt}"}, Output: "json"}},
	} {
		if _, err := adapters.FromSpec(spec); err == nil {
			t.Errorf("%+v: want an error", spec.CLI)
		}
	}
}

func TestDetectAndCaps(t *testing.T) {
	a := fakeCLI(t, adapters.CLITemplate{First: []string{"--msg", "{prompt}"}})
	inst, err := a.Detect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	adapters.Describe(a, inst)
	if inst.Version != "2.3.4" || inst.Driver != proto.DriverCLI || inst.MaxAutonomy != proto.AutonomyFullAuto ||
		inst.Lacks(proto.AgentCapResume) || inst.Lacks(proto.AgentCapInterrupt) || !inst.Lacks(proto.AgentCapApprovals) {
		t.Fatalf("%+v", inst)
	}
}

func TestTurnAndCarriedContext(t *testing.T) {
	for _, via := range []struct {
		name string
		tpl  adapters.CLITemplate
	}{
		{"arg", adapters.CLITemplate{First: []string{"--msg", "{prompt}"}}},
		{"file", adapters.CLITemplate{First: []string{"--file", "{prompt_file}"}, PromptVia: "file"}},
		{"stdin", adapters.CLITemplate{First: []string{"--stdin"}, PromptVia: "stdin"}},
	} {
		t.Run(via.name, func(t *testing.T) {
			a := fakeCLI(t, via.tpl)
			state := t.TempDir()
			res, s := run(t, a, state, "hello there", "", nil)
			if res.Outcome != proto.OutcomeSuccess || res.Summary != "echo: hello there" || !strings.HasPrefix(res.NativeSessionID, "cli-") {
				t.Fatalf("first: %+v", res)
			}
			if len(s.msgs) != 1 || s.msgs[0].Role != proto.RoleAssistant || s.msgs[0].Text != "echo: hello there" {
				t.Fatalf("messages (ANSI must be stripped): %+v", s.msgs)
			}
			// No native resume: the follow-up carries the transcript.
			res2, _ := run(t, a, state, "and then?", res.NativeSessionID, nil)
			if res2.NativeSessionID != res.NativeSessionID || !strings.Contains(res2.Summary, "User: hello there") ||
				!strings.Contains(res2.Summary, "Agent: echo: hello there") || !strings.HasSuffix(res2.Summary, "New instruction:\nand then?") {
				t.Fatalf("follow-up: %+v", res2)
			}
			if _, err := os.Stat(state + "/cli-prompt.txt"); !os.IsNotExist(err) {
				t.Fatal("prompt file must be removed after the run")
			}
		})
	}
}

func TestNativeResume(t *testing.T) {
	a := fakeCLI(t, adapters.CLITemplate{First: []string{"--msg", "{prompt}"}, Resume: []string{"--resumed", "--msg", "{prompt}"}})
	state := t.TempDir()
	res, _ := run(t, a, state, "one", "", nil)
	res2, _ := run(t, a, state, "two", res.NativeSessionID, nil)
	if res2.Summary != "resumed echo: two" {
		t.Fatalf("native resume must not carry the transcript: %+v", res2)
	}
}

func TestNonRepoAndStateDir(t *testing.T) {
	a := fakeCLI(t, adapters.CLITemplate{First: []string{"--where", "{state_dir}", "--msg", "{prompt}"}, NonRepo: []string{"--no-git"}})
	state := t.TempDir()
	res, _ := run(t, a, state, "hi", "", nil) // workdir is a fresh temp dir: not a repository
	if res.Summary != "where="+state+" no-git echo: hi" {
		t.Fatalf("outside a repo: %q", res.Summary)
	}
	repo := t.TempDir()
	os.Mkdir(repo+"/.git", 0o755)
	os.Mkdir(repo+"/sub", 0o755)
	s := &sink{}
	res, err := a.RunTurn(context.Background(), adapters.TurnSpec{TurnID: "t", Workdir: repo + "/sub", Prompt: "hi",
		Autonomy: proto.AutonomyFullAuto, StateDir: state}, s, make(chan adapters.Control))
	if err != nil || res.Summary != "where="+state+" echo: hi" {
		t.Fatalf("inside a repo: %q %v", res.Summary, err)
	}
}

func TestLoginRequired(t *testing.T) {
	t.Setenv("CLIFAKE", "1")
	exe, _ := os.Executable()
	a, err := adapters.FromSpec(adapters.AgentSpec{Kind: "cli_fake", Driver: proto.DriverCLI, Command: exe, Login: []string{"login"},
		CLI: &adapters.CLITemplate{First: []string{"--msg", "{prompt}"}, LoginRequired: `no API keys were provided`}})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	res, s := run(t, a, t.TempDir(), "nologin", "", nil)
	if res.Outcome != proto.OutcomeError || !strings.Contains(res.Summary, "not logged in") || !strings.Contains(res.Summary, "login`") ||
		time.Since(start) > 10*time.Second || len(s.msgs) != 0 {
		t.Fatalf("login required: %+v after %s, msgs %+v", res, time.Since(start), s.msgs)
	}
	if _, err := adapters.FromSpec(adapters.AgentSpec{Kind: "x", Driver: proto.DriverCLI, Command: "x",
		CLI: &adapters.CLITemplate{First: []string{"a"}, LoginRequired: "("}}); err == nil {
		t.Fatal("a bad login_required pattern must be rejected")
	}
}

func TestFailAndInterrupt(t *testing.T) {
	a := fakeCLI(t, adapters.CLITemplate{First: []string{"--msg", "{prompt}"}})
	if res, _ := run(t, a, t.TempDir(), "fail please", "", nil); res.Outcome != proto.OutcomeError || !strings.Contains(res.Summary, "boom") {
		t.Fatalf("fail: %+v", res)
	}
	ctl := make(chan adapters.Control, 1)
	go func() {
		time.Sleep(500 * time.Millisecond)
		ctl <- adapters.Control{Interrupt: true}
	}()
	start := time.Now()
	if res, _ := run(t, a, t.TempDir(), "sleep", "", ctl); res.Outcome != proto.OutcomeInterrupted || time.Since(start) > 8*time.Second {
		t.Fatalf("interrupt: %+v after %s", res, time.Since(start))
	}
}
