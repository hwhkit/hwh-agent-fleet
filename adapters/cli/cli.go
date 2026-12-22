// Package cli is the command line template driver (V0.8 design §4.4): it
// runs agents that only have a one-shot mode, such as Aider, once per turn.
//
// Output is plain text: the whole stdout becomes the assistant's reply; there
// are no tool calls, plans or usage. Such agents cannot pause for approvals,
// so they only run full_auto. Follow-ups use the template's "resume"
// arguments when the agent can continue on its own (e.g. Aider's
// --restore-chat-history); otherwise the driver keeps a short transcript in
// the session's state directory and puts it in front of the next prompt.
//
// Placeholders in the template: {prompt}, {prompt_file}, {workdir}, {model}
// (agent profile or agent_options; "--model {model}" is dropped when unset),
// {state_dir} (the session's directory under the daemon, for the agent's
// own history files, so they do not land in the project).
package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"agentfleet/adapters"
	"agentfleet/adapters/proc"
	"agentfleet/proto"
)

func init() { adapters.RegisterDriver(proto.DriverCLI, New) }

const (
	maxText      = 16 << 10 // reply shown in the console
	maxSummary   = 2000
	maxContext   = 12 << 10 // transcript carried into the next prompt
	contextFile  = "cli-context.txt"
	promptFile   = "cli-prompt.txt"
	outputLimit  = 4 << 20 // stdout kept per run
	stderrLimit  = 16 << 10
	versionLimit = 10 * time.Second
)

// Adapter runs one CLI template.
type Adapter struct {
	spec    adapters.AgentSpec
	tpl     adapters.CLITemplate
	loginRE *regexp.Regexp
}

// New is the "cli" driver.
func New(spec adapters.AgentSpec) (adapters.Adapter, error) {
	if spec.Command == "" {
		return nil, errors.New("the cli driver needs a command")
	}
	if spec.CLI == nil || len(spec.CLI.First) == 0 {
		return nil, errors.New(`the cli driver needs "cli": {"first": [...]}`)
	}
	switch spec.CLI.PromptVia {
	case "", "arg", "stdin", "file":
	default:
		return nil, fmt.Errorf("cli.prompt_via must be arg, stdin or file, not %q", spec.CLI.PromptVia)
	}
	if spec.CLI.Output != "" && spec.CLI.Output != "text" {
		return nil, fmt.Errorf("cli.output %q is not supported (only text)", spec.CLI.Output)
	}
	a := &Adapter{spec: spec, tpl: *spec.CLI}
	if spec.CLI.LoginRequired != "" {
		re, err := regexp.Compile(spec.CLI.LoginRequired)
		if err != nil {
			return nil, fmt.Errorf("cli.login_required: %w", err)
		}
		a.loginRE = re
	}
	return a, nil
}

func (a *Adapter) Kind() proto.AgentKind { return a.spec.Kind }

// Capabilities: follow-ups always work (natively or with the carried
// transcript); interrupt kills the run; no approvals, so full_auto only.
func (a *Adapter) Capabilities() adapters.Capabilities {
	return adapters.Capabilities{Resume: true, Interrupt: true, Approvals: adapters.ApprovalsNone, FullAutoOnly: true}
}

func (a *Adapter) Discover(context.Context) ([]proto.ObservedSession, error) {
	return nil, adapters.ErrUnsupported
}

func (a *Adapter) Detect(ctx context.Context) (*proto.AgentInstall, error) {
	path, err := exec.LookPath(a.spec.Command)
	if err != nil {
		return nil, adapters.ErrUnsupported
	}
	inst := &proto.AgentInstall{Kind: a.spec.Kind, Path: path}
	if len(a.spec.Version) > 0 {
		vctx, cancel := context.WithTimeout(ctx, versionLimit)
		out, err := exec.CommandContext(vctx, path, a.spec.Version...).Output()
		cancel()
		if err != nil {
			return nil, fmt.Errorf("%s %s: %v", a.spec.Command, strings.Join(a.spec.Version, " "), err)
		}
		inst.Version = versionOf(string(out))
	}
	if len(a.spec.Status) > 0 {
		err := exec.CommandContext(ctx, path, a.spec.Status...).Run()
		var exit *exec.ExitError
		if err == nil || errors.As(err, &exit) {
			in := err == nil
			inst.LoggedIn = &in
		}
	}
	return inst, nil
}

var versionRE = regexp.MustCompile(`\d+\.\d+(\.\d+)?[\w.+-]*`)

// versionOf finds the first version-looking word: "aider 0.86.1" -> "0.86.1".
func versionOf(out string) string {
	if v := versionRE.FindString(out); v != "" {
		return v
	}
	return strings.TrimSpace(strings.SplitN(out, "\n", 2)[0])
}

// Args builds the argv for one turn (exported for tests). resume selects
// the template's resume arguments.
func Args(tpl adapters.CLITemplate, resume, inRepo bool, prompt, promptPath, workdir, stateDir string) []string {
	src := tpl.First
	if resume && len(tpl.Resume) > 0 {
		src = tpl.Resume
	}
	if !inRepo {
		src = append(append([]string{}, src...), tpl.NonRepo...)
	}
	out := make([]string, 0, len(src))
	for _, a := range src {
		a = strings.ReplaceAll(a, "{prompt_file}", promptPath)
		a = strings.ReplaceAll(a, "{workdir}", workdir)
		a = strings.ReplaceAll(a, "{state_dir}", stateDir)
		a = strings.ReplaceAll(a, "{prompt}", prompt) // last: the prompt may contain braces
		out = append(out, a)
	}
	return out
}

// withModel fills {model}; an argument pair like "--model {model}" is
// dropped when no model is set.
func withModel(args []string, model string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.Contains(a, "{model}") {
			out = append(out, a)
			continue
		}
		if model == "" {
			if a == "{model}" && len(out) > 0 && strings.HasPrefix(out[len(out)-1], "-") {
				out = out[:len(out)-1] // the flag before it
			}
			continue
		}
		out = append(out, strings.ReplaceAll(a, "{model}", model))
	}
	return out
}

// inGitRepo reports whether dir or a parent holds .git.
func inGitRepo(dir string) bool {
	for d := filepath.Clean(dir); ; {
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			return true
		}
		parent := filepath.Dir(d)
		if parent == d {
			return false
		}
		d = parent
	}
}

func (a *Adapter) RunTurn(ctx context.Context, spec adapters.TurnSpec, sink adapters.EventSink, ctl <-chan adapters.Control) (adapters.TurnResult, error) {
	res := adapters.TurnResult{NativeSessionID: spec.NativeSessionID}
	if res.NativeSessionID == "" {
		res.NativeSessionID = "cli-" + uuid.NewString() // the conversation is ours, not the tool's
	}
	fail := func(msg string) (adapters.TurnResult, error) {
		res.Outcome, res.Summary = proto.OutcomeError, truncate(msg, maxSummary)
		return res, nil
	}
	path, err := exec.LookPath(a.spec.Command)
	if err != nil {
		return fail(a.spec.Command + " not found on PATH")
	}
	followUp := spec.NativeSessionID != ""
	native := followUp && len(a.tpl.Resume) > 0
	prompt := spec.Prompt
	if followUp && !native {
		prompt = withContext(readContext(spec.StateDir), spec.Prompt)
	}
	if !native { // a fresh run knows nothing: the profile's instructions come first (V0.8)
		prompt = adapters.WithInstructions(spec.Profile, prompt)
	}

	var stdin []byte
	promptPath := ""
	switch a.tpl.PromptVia {
	case "stdin":
		stdin = []byte(prompt)
	case "file":
		if spec.StateDir == "" {
			return fail("cli driver: no state directory for the prompt file")
		}
		promptPath = filepath.Join(spec.StateDir, promptFile)
		if err := os.WriteFile(promptPath, []byte(prompt), 0o600); err != nil {
			return fail("cli driver: " + err.Error())
		}
		defer os.Remove(promptPath)
	}
	args := append(append([]string{}, a.spec.Args...), Args(a.tpl, native, inGitRepo(spec.Workdir), prompt, promptPath, spec.Workdir, spec.StateDir)...)
	args = withModel(args, adapters.ProfileModel(spec))

	cmd := exec.Command(path, args...)
	cmd.Dir = spec.Workdir
	cmd.Env = append(append(os.Environ(), spec.Env...), a.spec.FullAutoEnv...)
	cmd.Stdin = bytes.NewReader(stdin) // empty unless prompt_via is stdin: never wait on a terminal
	cmd.WaitDelay = 10 * time.Second
	proc.Prepare(cmd, false)
	needLogin := make(chan struct{})
	var loginOnce sync.Once
	watch := func(text string) {
		if a.loginRE != nil && a.loginRE.MatchString(text) {
			loginOnce.Do(func() { close(needLogin) })
		}
	}
	stdout := &capWriter{max: outputLimit, watch: watch}
	stderr := &capWriter{max: stderrLimit, tail: true, watch: watch}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Start(); err != nil {
		return fail(fmt.Sprintf("start %s: %v", a.spec.Command, err))
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	interrupted, noLogin := false, false
	var waitErr error
wait:
	for {
		select {
		case waitErr = <-done:
			break wait
		case <-needLogin:
			if !noLogin { // it may be waiting for a browser login: stop it
				noLogin = true
				_ = proc.KillTree(cmd)
			}
		case c, ok := <-ctl:
			if ok && c.Interrupt && !interrupted {
				interrupted = true
				_ = proc.KillTree(cmd)
			}
		case <-ctx.Done():
			_ = proc.KillTree(cmd)
			waitErr = <-done
			break wait
		}
	}

	out := strings.TrimSpace(stripANSI(stdout.String()))
	if out != "" && !noLogin { // a login prompt (URLs, "waiting for browser") is not a reply
		t := truncate(out, maxText)
		_ = sink.Emit(proto.EvtSessionMessage, proto.SessionMessageBody{TurnID: spec.TurnID, Role: proto.RoleAssistant,
			Text: t, Truncated: len(t) < len(out)})
	}
	switch {
	case noLogin:
		msg := fmt.Sprintf("%s is not logged in (no API key or model configured): set it up on this machine", a.spec.Command)
		if len(a.spec.Login) > 0 {
			msg += " with `" + strings.Join(append([]string{a.spec.Command}, a.spec.Login...), " ") + "`"
		}
		return fail(msg + ", then start a new task")
	case interrupted:
		res.Outcome, res.Summary = proto.OutcomeInterrupted, "interrupted"
	case waitErr != nil:
		msg := fmt.Sprintf("%s exited with an error (%v)", a.spec.Command, waitErr)
		if e := strings.TrimSpace(stripANSI(stderr.String())); e != "" {
			msg += ":\n" + tail(e, 1500)
		} else if out != "" {
			msg += ":\n" + tail(out, 1500)
		}
		return fail(msg)
	default:
		res.Outcome, res.Summary = proto.OutcomeSuccess, tail(out, maxSummary)
	}
	if !native {
		appendContext(spec.StateDir, spec.Prompt, out)
	}
	return res, nil
}

// ---------------------------------------------------------------- context

// withContext puts the carried transcript in front of a follow-up (the
// same shape the handoff package will use, design §7.3).
func withContext(prev, prompt string) string {
	if strings.TrimSpace(prev) == "" {
		return prompt
	}
	return "Earlier in this task (you do not remember it; this is the transcript):\n\n" + prev +
		"\n\nNew instruction:\n" + prompt
}

func readContext(dir string) string {
	if dir == "" {
		return ""
	}
	b, _ := os.ReadFile(filepath.Join(dir, contextFile))
	return string(b)
}

var ctxMu sync.Mutex

// appendContext records one exchange, keeping the newest maxContext bytes.
func appendContext(dir, prompt, reply string) {
	if dir == "" {
		return
	}
	ctxMu.Lock()
	defer ctxMu.Unlock()
	entry := "User: " + truncate(prompt, 2000) + "\nAgent: " + tail(reply, 3000) + "\n\n"
	s := readContext(dir) + entry
	if len(s) > maxContext {
		s = s[len(s)-maxContext:]
		if i := strings.Index(s, "\nUser: "); i >= 0 {
			s = s[i+1:] // start at an exchange boundary
		}
	}
	_ = os.WriteFile(filepath.Join(dir, contextFile), []byte(s), 0o600)
}

// ---------------------------------------------------------------- helpers

var ansiRE = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07]*\x07`)

func stripANSI(s string) string { return ansiRE.ReplaceAllString(s, "") }

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func tail(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return "…" + string(r[len(r)-n:])
}

// capWriter keeps the first (or, with tail, the last) max bytes. watch,
// if set, sees the recent output after each write.
type capWriter struct {
	mu     sync.Mutex
	max    int
	tail   bool
	b      []byte
	recent []byte
	watch  func(string)
}

func (w *capWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.watch != nil {
		w.recent = append(w.recent, p...)
		if len(w.recent) > 4<<10 {
			w.recent = append([]byte(nil), w.recent[len(w.recent)-(4<<10):]...)
		}
		w.watch(string(w.recent))
	}
	switch {
	case w.tail:
		w.b = append(w.b, p...)
		if len(w.b) > w.max {
			w.b = append([]byte(nil), w.b[len(w.b)-w.max:]...)
		}
	case len(w.b) < w.max:
		n := min(len(p), w.max-len(w.b))
		w.b = append(w.b, p[:n]...)
	}
	return len(p), nil
}

func (w *capWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return string(w.b)
}
