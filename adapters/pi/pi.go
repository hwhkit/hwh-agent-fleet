// Package pi is the native driver for the pi coding agent (V0.8 design
// §4.3), over its RPC mode: `pi --mode rpc` reads JSON commands on stdin
// and writes responses and events on stdout, one object per line.
//
// Checked against pi 1.11.0 (@earendil-works/pi-coding-agent) on
// 2026-12-22: prompt / abort / clear_queue / get_state commands, a run ends
// with agent_settled (aborted when interrupted), assistant message_end
// carries the final content, usage and, on failure, stopReason "error" with
// errorMessage; `--session <id>` reopens a session; a prompt without any
// credentials is refused with "No API key found".
//
// pi has no permission prompts, so it only runs full_auto. One pi process
// serves one session in the runner across turns.
package pi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"agentfleet/adapters"
	"agentfleet/adapters/proc"
	"agentfleet/proto"
)

// Driver is the driver name pi definitions use.
const Driver = "pi"

func init() {
	adapters.RegisterDriver(Driver, New)
	// pi has no login subcommand: its interactive mode takes /login.
	adapters.AddCatalog(adapters.AgentSpec{Kind: "pi", Name: "pi", Driver: Driver, Command: "pi",
		Version: []string{"--version"}, MaxAutonomy: proto.AutonomyFullAuto})
}

const (
	maxText     = 8 << 10
	maxSummary  = 2000
	maxLine     = 16 << 20
	startWait   = 60 * time.Second
	abortGrace  = 15 * time.Second
	detectLimit = 20 * time.Second
)

// Adapter drives pi.
type Adapter struct {
	spec adapters.AgentSpec

	mu         sync.Mutex
	agent      *piProc
	versionKey string // executable identity the cached version belongs to
	version    string
}

// New is the "pi" driver.
func New(spec adapters.AgentSpec) (adapters.Adapter, error) {
	if spec.Command == "" {
		spec.Command = "pi"
	}
	return &Adapter{spec: spec}, nil
}

func (a *Adapter) Kind() proto.AgentKind { return a.spec.Kind }

func (a *Adapter) Capabilities() adapters.Capabilities {
	return adapters.Capabilities{Resume: true, Interrupt: true, Approvals: adapters.ApprovalsNone,
		StructuredOutput: true, Usage: true, FullAutoOnly: true}
}

func (a *Adapter) Discover(context.Context) ([]proto.ObservedSession, error) {
	return nil, adapters.ErrUnsupported
}

var versionRE = regexp.MustCompile(`\d+\.\d+(\.\d+)?[\w.+-]*`)

// Detect reads the version and whether pi has any usable model: without
// credentials `pi --list-models` says "No models available".
func (a *Adapter) Detect(ctx context.Context) (*proto.AgentInstall, error) {
	path, err := exec.LookPath(a.spec.Command)
	if err != nil {
		return nil, adapters.ErrUnsupported
	}
	ctx, cancel := context.WithTimeout(ctx, detectLimit)
	defer cancel()
	inst := &proto.AgentInstall{Kind: a.spec.Kind, Path: path}
	key := path
	if fi, err := os.Stat(path); err == nil {
		key = fmt.Sprintf("%s|%d|%d", path, fi.Size(), fi.ModTime().UnixNano())
	}
	a.mu.Lock()
	cached, v := a.versionKey == key, a.version
	a.mu.Unlock()
	if len(a.spec.Version) > 0 && !cached { // node start-up costs ~2s: once per install
		out, err := exec.CommandContext(ctx, path, append(append([]string{}, a.spec.Args...), a.spec.Version...)...).Output()
		if err != nil {
			return nil, fmt.Errorf("%s --version: %v", a.spec.Command, err)
		}
		v = versionRE.FindString(string(out))
		a.mu.Lock()
		a.versionKey, a.version = key, v
		a.mu.Unlock()
	}
	inst.Version = v
	if out, err := exec.CommandContext(ctx, path, append(append([]string{}, a.spec.Args...), "--list-models")...).CombinedOutput(); err == nil {
		in := !strings.Contains(string(out), "No models available")
		inst.LoggedIn = &in
	}
	return inst, nil
}

// Close stops the pi process (the runner calls it on exit).
func (a *Adapter) Close() error {
	a.mu.Lock()
	p := a.agent
	a.agent = nil
	a.mu.Unlock()
	if p != nil {
		p.kill()
	}
	return nil
}

// ensure returns a pi process on the turn's session: the live one, or a
// new one (reopening the session with --session after a runner restart).
func (a *Adapter) ensure(spec adapters.TurnSpec) (*piProc, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if p := a.agent; p != nil && !p.dead() && p.cwd == spec.Workdir && (spec.NativeSessionID == "" || p.sessionID == spec.NativeSessionID) &&
		p.profileSHA == adapters.ProfileSHA(spec) {
		return p, nil
	}
	if a.agent != nil {
		a.agent.kill()
		a.agent = nil
	}
	path, err := exec.LookPath(a.spec.Command)
	if err != nil {
		return nil, fmt.Errorf("%s not found on PATH", a.spec.Command)
	}
	args := append(append([]string{}, a.spec.Args...), "--mode", "rpc")
	if spec.NativeSessionID != "" {
		args = append(args, "--session", spec.NativeSessionID)
	}
	if m := adapters.ProfileModel(spec); m != "" { // node option, else the agent profile (V0.8)
		args = append(args, "--model", m)
	}
	if spec.Profile != nil && spec.Profile.Body.Instructions != "" {
		args = append(args, "--append-system-prompt", spec.Profile.Body.Instructions)
	}
	if t := spec.Options["thinking"]; t != "" {
		args = append(args, "--thinking", t)
	}
	env := append(append(os.Environ(), spec.Env...), a.spec.FullAutoEnv...)
	p, err := startPi(path, args, spec.Workdir, env)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), startWait)
	defer cancel()
	var st struct {
		SessionID string `json:"sessionId"`
	}
	if err := p.call(ctx, map[string]any{"type": "get_state"}, &st); err != nil {
		p.kill()
		return nil, fmt.Errorf("pi did not answer get_state: %v%s", err, p.stderrNote())
	}
	if st.SessionID == "" {
		p.kill()
		return nil, errors.New("pi reported no session id")
	}
	p.sessionID, p.profileSHA = st.SessionID, adapters.ProfileSHA(spec)
	a.agent = p
	return p, nil
}

func (a *Adapter) RunTurn(ctx context.Context, spec adapters.TurnSpec, sink adapters.EventSink, ctl <-chan adapters.Control) (adapters.TurnResult, error) {
	res := adapters.TurnResult{NativeSessionID: spec.NativeSessionID}
	fail := func(msg string) (adapters.TurnResult, error) {
		res.Outcome, res.Summary = proto.OutcomeError, truncate(msg, maxSummary)
		return res, nil
	}
	if spec.Autonomy == proto.AutonomyGated {
		return fail("pi cannot pause for approvals: it only runs full_auto") // the hub and node refuse this first
	}
	p, err := a.ensure(spec)
	if err != nil {
		return fail(err.Error())
	}
	res.NativeSessionID = p.sessionID
	t := &turn{spec: spec, sink: sink, settled: make(chan bool, 1)}
	p.setTurn(t)
	defer p.setTurn(nil)

	var interrupted atomic.Bool
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case c, ok := <-ctl:
				if !ok {
					return
				}
				if c.Interrupt && interrupted.CompareAndSwap(false, true) {
					p.send(map[string]any{"type": "clear_queue"})
					p.send(map[string]any{"type": "abort"})
					go func() { // pi that does not settle is stopped the hard way
						select {
						case <-time.After(abortGrace):
							p.kill()
						case <-stop:
						}
					}()
				}
			case <-stop:
				return
			}
		}
	}()

	var pr struct {
		Disposition string `json:"disposition"`
	}
	if err := p.call(ctx, map[string]any{"type": "prompt", "message": spec.Prompt}, &pr); err != nil {
		var re *rpcError
		if errors.As(err, &re) && strings.Contains(re.msg, "No API key") {
			return fail("pi is not logged in (no API key found): run `pi` on this machine and use /login, " +
				"or set the provider's API key for the node, then start a new task")
		}
		return fail("pi refused the prompt: " + err.Error() + p.stderrNote())
	}
	aborted := false
	if pr.Disposition != "handled" { // "handled" starts no run
		select {
		case aborted = <-t.settled:
		case <-p.done:
			if !interrupted.Load() {
				return fail("pi exited during the turn" + p.stderrNote())
			}
		case <-ctx.Done():
			p.kill()
			return res, ctx.Err()
		}
	}
	res.Usage = t.usage()
	last, errMsg := t.result()
	switch {
	case aborted || interrupted.Load():
		res.Outcome, res.Summary = proto.OutcomeInterrupted, "interrupted"
	case errMsg != "":
		return fail(strings.TrimSpace(errMsg + "\n\n" + last))
	default:
		res.Outcome, res.Summary = proto.OutcomeSuccess, truncate(strings.TrimSpace(last), maxSummary)
	}
	return res, nil
}

// ---------------------------------------------------------------- process

type piProc struct {
	cmd        *exec.Cmd
	stdin      io.WriteCloser
	cwd        string
	sessionID  string
	profileSHA string // model, instructions and env are fixed at start
	stderr     *tailBuffer
	done       chan struct{} // stdout ended
	exited     chan struct{}

	wmu     sync.Mutex
	next    atomic.Int64
	mu      sync.Mutex
	pending map[string]chan response
	turn    *turn
}

type response struct {
	Success bool            `json:"success"`
	Error   string          `json:"error"`
	Data    json.RawMessage `json:"data"`
}

type rpcError struct{ msg string }

func (e *rpcError) Error() string { return e.msg }

func startPi(path string, args []string, dir string, env []string) (*piProc, error) {
	cmd := exec.Command(path, args...)
	cmd.Dir, cmd.Env = dir, env
	cmd.WaitDelay = 5 * time.Second
	proc.Prepare(cmd, false)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	p := &piProc{cmd: cmd, stdin: stdin, cwd: dir, stderr: &tailBuffer{max: 8 << 10}, done: make(chan struct{}),
		exited: make(chan struct{}), pending: map[string]chan response{}}
	cmd.Stderr = p.stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", path, err)
	}
	go func() {
		_ = cmd.Wait()
		close(p.exited)
	}()
	go p.read(stdout)
	return p, nil
}

// read dispatches stdout records. Records end at LF only (pi's framing).
func (p *piProc) read(r io.Reader) {
	_ = adapters.ReadLines(r, maxLine, func(line []byte) {
		var head struct {
			Type string          `json:"type"`
			ID   json.RawMessage `json:"id"`
		}
		if json.Unmarshal(line, &head) != nil {
			return
		}
		if head.Type == "response" {
			var id string
			_ = json.Unmarshal(head.ID, &id)
			var r response
			_ = json.Unmarshal(line, &r)
			p.mu.Lock()
			ch := p.pending[id]
			delete(p.pending, id)
			p.mu.Unlock()
			if ch != nil {
				ch <- r
			}
			return
		}
		p.mu.Lock()
		t := p.turn
		p.mu.Unlock()
		if t != nil {
			t.event(head.Type, line)
		}
	}, nil)
	p.mu.Lock()
	for id, ch := range p.pending {
		close(ch)
		delete(p.pending, id)
	}
	p.mu.Unlock()
	close(p.done)
}

func (p *piProc) send(cmd map[string]any) {
	b, _ := json.Marshal(cmd)
	p.wmu.Lock()
	defer p.wmu.Unlock()
	_, _ = p.stdin.Write(append(b, '\n'))
}

// call sends a command and waits for its response; data may be nil.
func (p *piProc) call(ctx context.Context, cmd map[string]any, data any) error {
	id := "fleet-" + strconv.FormatInt(p.next.Add(1), 10)
	ch := make(chan response, 1)
	p.mu.Lock()
	p.pending[id] = ch
	p.mu.Unlock()
	cmd["id"] = id
	p.send(cmd)
	select {
	case r, ok := <-ch:
		if !ok {
			return errors.New("pi exited")
		}
		if !r.Success {
			return &rpcError{msg: r.Error}
		}
		if data != nil && len(r.Data) > 0 {
			return json.Unmarshal(r.Data, data)
		}
		return nil
	case <-ctx.Done():
		p.mu.Lock()
		delete(p.pending, id)
		p.mu.Unlock()
		return ctx.Err()
	}
}

func (p *piProc) setTurn(t *turn) {
	p.mu.Lock()
	p.turn = t
	p.mu.Unlock()
}

func (p *piProc) dead() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

func (p *piProc) kill() {
	_ = p.stdin.Close()
	if p.cmd.Process != nil {
		_ = proc.KillTree(p.cmd)
	}
	select {
	case <-p.exited:
	case <-time.After(5 * time.Second):
	}
}

func (p *piProc) stderrNote() string {
	if s := strings.TrimSpace(p.stderr.String()); s != "" {
		return ": " + truncate(s, 1000)
	}
	return ""
}

// ---------------------------------------------------------------- turn

type turn struct {
	spec    adapters.TurnSpec
	sink    adapters.EventSink
	settled chan bool // aborted?

	mu        sync.Mutex
	last      string
	errMsg    string
	in, out   int64
	hasUsage  bool
	settledAt bool
}

type piMessage struct {
	Role         string          `json:"role"`
	Content      json.RawMessage `json:"content"`
	StopReason   string          `json:"stopReason"`
	ErrorMessage string          `json:"errorMessage"`
	Usage        *struct {
		Input  int64 `json:"input"`
		Output int64 `json:"output"`
	} `json:"usage"`
}

type contentPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// texts joins the text parts of a content field (a string or a list).
func texts(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []contentPart
	_ = json.Unmarshal(raw, &parts)
	var b []string
	for _, c := range parts {
		if c.Type == "text" && c.Text != "" {
			b = append(b, c.Text)
		}
	}
	return strings.Join(b, "\n")
}

func (t *turn) emit(role proto.MessageRole, tool, text string) {
	s := truncate(text, maxText)
	_ = t.sink.Emit(proto.EvtSessionMessage, proto.SessionMessageBody{TurnID: t.spec.TurnID, Role: role, Tool: tool,
		Text: s, Truncated: len(s) < len(text)})
}

func (t *turn) event(kind string, line []byte) {
	switch kind {
	case "message_end":
		var e struct {
			Message piMessage `json:"message"`
		}
		if json.Unmarshal(line, &e) != nil || e.Message.Role != "assistant" {
			return
		}
		m := e.Message
		text := strings.TrimSpace(texts(m.Content))
		t.mu.Lock()
		if text != "" {
			t.last = text
		}
		if m.StopReason == "error" && m.ErrorMessage != "" {
			t.errMsg = m.ErrorMessage
		}
		if m.Usage != nil {
			t.in += m.Usage.Input
			t.out += m.Usage.Output
			t.hasUsage = true
		}
		t.mu.Unlock()
		if text != "" {
			t.emit(proto.RoleAssistant, "", text)
		}
	case "tool_execution_start":
		var e struct {
			ToolName string          `json:"toolName"`
			Args     json.RawMessage `json:"args"`
		}
		if json.Unmarshal(line, &e) == nil {
			t.emit(proto.RoleTool, e.ToolName, describeArgs(e.Args))
		}
	case "tool_execution_end":
		var e struct {
			ToolName string `json:"toolName"`
			Result   struct {
				Content json.RawMessage `json:"content"`
			} `json:"result"`
			IsError bool `json:"isError"`
		}
		if json.Unmarshal(line, &e) != nil {
			return
		}
		out := strings.TrimSpace(texts(e.Result.Content))
		if e.IsError {
			out = strings.TrimSpace("failed: " + e.ToolName + "\n" + out)
		}
		if out != "" {
			t.emit(proto.RoleTool, "result", out)
		}
	case "auto_retry_end":
		var e struct {
			FinalError string `json:"finalError"`
		}
		if json.Unmarshal(line, &e) == nil && e.FinalError != "" {
			t.mu.Lock()
			t.errMsg = e.FinalError
			t.mu.Unlock()
		}
	case "agent_settled":
		var e struct {
			Aborted bool `json:"aborted"`
		}
		_ = json.Unmarshal(line, &e)
		t.mu.Lock()
		first := !t.settledAt
		t.settledAt = true
		t.mu.Unlock()
		if first {
			t.settled <- e.Aborted
		}
	}
	// Deltas, thinking, queue, compaction and session events are not shown:
	// message_end carries the final text.
}

func (t *turn) result() (last, errMsg string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.last, t.errMsg
}

func (t *turn) usage() *proto.Usage {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.hasUsage {
		return nil
	}
	return &proto.Usage{InputTokens: t.in, OutputTokens: t.out}
}

// describeArgs shows a tool call the way an operator reads it: the command
// for bash, the path for file tools, else compact JSON.
func describeArgs(raw json.RawMessage) string {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return string(raw)
	}
	for _, k := range []string{"command", "path", "file_path", "pattern", "url"} {
		if v, ok := m[k].(string); ok && v != "" {
			return v
		}
	}
	return truncate(string(raw), 500)
}

// ---------------------------------------------------------------- helpers

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

type tailBuffer struct {
	mu  sync.Mutex
	max int
	b   []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = append([]byte(nil), t.b[len(t.b)-t.max:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.b)
}
