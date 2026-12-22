// Package acp is the Agent Client Protocol driver (V0.8 design §4.2): one
// adapter drives any agent that speaks ACP over stdio, such as Gemini CLI,
// OpenCode, Goose or Qwen Code.
//
// One agent process serves one session and lives in the runner across
// turns. When the runner restarts, the next turn starts a new process and
// resumes with session/load (if the agent supports it). The driver offers
// the agent no file system or terminal: it reads, writes and runs commands
// itself, as it would in a terminal. Permission requests go through the
// operator (gated) or are allowed by node policy (full_auto).
package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"agentfleet/adapters"
	"agentfleet/adapters/proc"
	"agentfleet/proto"
)

func init() {
	adapters.RegisterDriver(proto.DriverACP, New)
	adapters.AddCatalog(Catalog()...)
}

// ClientVersion is reported in initialize.clientInfo (set by the daemon).
var ClientVersion = "dev"

const (
	maxText      = 8 << 10
	maxSummary   = 2000
	probeTimeout = 15 * time.Second
	startTimeout = 60 * time.Second // initialize on a cold start (npm shims can be slow)
	cancelGrace  = 10 * time.Second // after session/cancel, kill an agent that keeps going
)

// Adapter drives one ACP agent definition.
type Adapter struct {
	spec adapters.AgentSpec

	mu       sync.Mutex
	probe    *probeResult // Detect cache, keyed by the executable's identity
	probeKey string
	agent    *agentProc // runner only: the live process of this session
}

type probeResult struct {
	init    InitializeResponse
	version string
	err     error
}

// New is the "acp" driver.
func New(spec adapters.AgentSpec) (adapters.Adapter, error) {
	if spec.Command == "" {
		return nil, errors.New("the acp driver needs a command")
	}
	return &Adapter{spec: spec}, nil
}

func (a *Adapter) Kind() proto.AgentKind { return a.spec.Kind }

// Capabilities: resume depends on the agent's loadSession, known after the
// handshake in Detect.
func (a *Adapter) Capabilities() adapters.Capabilities {
	c := adapters.Capabilities{Interrupt: true, Approvals: adapters.ApprovalsNative, StructuredOutput: true, PlanUpdates: true}
	a.mu.Lock()
	if p := a.probe; p != nil && p.err == nil {
		c.Resume = p.init.AgentCapabilities.LoadSession
	}
	a.mu.Unlock()
	return c
}

func (a *Adapter) Discover(context.Context) ([]proto.ObservedSession, error) {
	return nil, adapters.ErrUnsupported
}

// Detect finds the command and shakes hands once per installed version
// (the daemon re-detects every few minutes; agents are not restarted for it).
func (a *Adapter) Detect(ctx context.Context) (*proto.AgentInstall, error) {
	path, err := exec.LookPath(a.spec.Command)
	if err != nil {
		return nil, adapters.ErrUnsupported
	}
	key := path
	if fi, err := os.Stat(path); err == nil {
		key = fmt.Sprintf("%s|%d|%d", path, fi.Size(), fi.ModTime().UnixNano())
	}
	a.mu.Lock()
	p := a.probe
	if a.probeKey != key {
		p = nil
	}
	a.mu.Unlock()
	if p == nil {
		p = a.handshake(ctx, path)
		if ctx.Err() != nil {
			return nil, ctx.Err() // not the agent's fault: try again next time
		}
		a.mu.Lock()
		a.probe, a.probeKey = p, key
		a.mu.Unlock()
	}
	if p.err != nil {
		return nil, p.err
	}
	inst := &proto.AgentInstall{Kind: a.spec.Kind, Version: p.version, Path: path}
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

func (a *Adapter) handshake(ctx context.Context, path string) *probeResult {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	res := &probeResult{}
	if len(a.spec.Version) > 0 {
		if out, err := exec.CommandContext(ctx, path, a.spec.Version...).Output(); err == nil {
			res.version = versionOf(string(out))
		}
	}
	p, err := startAgent(path, a.spec.Args, os.TempDir(), os.Environ())
	if err != nil {
		res.err = err
		return res
	}
	defer p.kill()
	if res.init, err = p.initialize(ctx); err != nil {
		res.err = fmt.Errorf("%s does not answer the ACP handshake (%v)%s", a.spec.Command, err, p.stderrNote())
		return res
	}
	if res.version == "" && res.init.AgentInfo != nil {
		res.version = res.init.AgentInfo.Version
	}
	return res
}

// versionOf takes the last word of the first line: "gemini 0.9.0" -> "0.9.0".
func versionOf(out string) string {
	line := strings.TrimSpace(strings.SplitN(strings.TrimSpace(out), "\n", 2)[0])
	if f := strings.Fields(line); len(f) > 0 {
		return strings.TrimPrefix(f[len(f)-1], "v")
	}
	return ""
}

// Close stops the agent process (the runner calls it on exit).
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

func (a *Adapter) ensureAgent(spec adapters.TurnSpec) (*agentProc, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if p := a.agent; p != nil && !p.dead() && p.cwd == spec.Workdir && p.autonomy == spec.Autonomy && p.profileSHA == adapters.ProfileSHA(spec) {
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
	env := append(os.Environ(), spec.Env...)
	if spec.Autonomy == proto.AutonomyFullAuto {
		env = append(env, a.spec.FullAutoEnv...)
	} else {
		env = append(env, a.spec.GatedEnv...)
	}
	p, err := startAgent(path, a.spec.Args, spec.Workdir, env)
	if err != nil {
		return nil, err
	}
	p.autonomy, p.profileSHA = spec.Autonomy, adapters.ProfileSHA(spec)
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()
	if p.init, err = p.initialize(ctx); err != nil {
		p.kill()
		return nil, fmt.Errorf("ACP handshake failed: %v%s", err, p.stderrNote())
	}
	a.agent = p
	return p, nil
}

func (a *Adapter) RunTurn(ctx context.Context, spec adapters.TurnSpec, sink adapters.EventSink, ctl <-chan adapters.Control) (adapters.TurnResult, error) {
	res := adapters.TurnResult{NativeSessionID: spec.NativeSessionID}
	fail := func(err error) (adapters.TurnResult, error) {
		res.Outcome, res.Summary = proto.OutcomeError, a.describe(err)
		return res, nil
	}
	p, err := a.ensureAgent(spec)
	if err != nil {
		return fail(err)
	}
	t := &turn{ctx: ctx, spec: spec, sink: sink, tools: map[string]*toolState{}, agentName: a.name()}
	t.gate = adapters.NewGate(ctx, sink, spec.TurnID, 0, ctl) // ACP agents wait in-process: never suspend
	created, err := p.ensureSession(ctx, spec, t)
	if err != nil {
		return fail(err)
	}
	prompt := spec.Prompt
	if created { // a fresh ACP session: the profile's instructions open it (V0.8)
		prompt = adapters.WithInstructions(spec.Profile, prompt)
	}
	res.NativeSessionID = p.session()
	p.setTurn(t)
	defer p.setTurn(nil)

	done := make(chan struct{})
	defer close(done)
	t.gate.OnInterrupt(func() {
		t.interrupted.Store(true)
		_ = p.conn.Notify(MethodSessionCancel, CancelNotification{SessionID: p.session()})
		go func() { // an agent that ignores cancel is stopped the hard way
			select {
			case <-time.After(cancelGrace):
				p.kill()
			case <-done:
			}
		}()
	})

	var pr PromptResponse
	err = p.conn.Call(ctx, MethodSessionPrompt, PromptRequest{SessionID: p.session(),
		Prompt: []ContentBlock{{Type: "text", Text: prompt}}}, &pr)
	t.flush()
	if err == nil && pr.Usage != nil {
		res.Usage = &proto.Usage{InputTokens: pr.Usage.InputTokens, OutputTokens: pr.Usage.OutputTokens}
	}
	last := truncate(strings.TrimSpace(t.lastText()), maxSummary)
	switch {
	case t.interrupted.Load() || (err == nil && pr.StopReason == StopCancelled):
		res.Outcome, res.Summary = proto.OutcomeInterrupted, "interrupted"
	case err != nil:
		return fail(err)
	case pr.StopReason == StopRefusal:
		res.Outcome, res.Summary = proto.OutcomeError, strings.TrimSpace("the agent refused to continue\n\n"+last)
	case pr.StopReason == StopMaxTokens || pr.StopReason == StopMaxTurnRequests:
		res.Outcome, res.Summary = proto.OutcomeError, strings.TrimSpace("the agent stopped early ("+pr.StopReason+")\n\n"+last)
	default:
		res.Outcome, res.Summary = proto.OutcomeSuccess, last
	}
	return res, nil
}

func (a *Adapter) name() string {
	if a.spec.Name != "" {
		return a.spec.Name
	}
	return string(a.spec.Kind)
}

// describe turns driver errors into a summary the operator can act on.
func (a *Adapter) describe(err error) string {
	var re *RPCError
	if errors.As(err, &re) && re.Code == CodeAuthRequired {
		s := fmt.Sprintf("%s is not logged in (authentication required): log in on this machine", a.spec.Command)
		if len(a.spec.Login) > 0 {
			s += " with `" + strings.Join(append([]string{a.spec.Command}, a.spec.Login...), " ") + "`"
		}
		return s + ", then start a new task"
	}
	a.mu.Lock()
	p := a.agent
	a.mu.Unlock()
	if errors.Is(err, ErrClosed) && p != nil {
		return "the agent exited" + p.stderrNote()
	}
	return truncate(err.Error(), maxSummary)
}

// ---------------------------------------------------------------- process

type agentProc struct {
	cmd        *exec.Cmd
	exited     chan struct{}
	conn       *Conn
	stderr     *tailBuffer
	cwd        string
	autonomy   proto.Autonomy
	profileSHA string // env and MCP servers are fixed at start: a new profile restarts
	init       InitializeResponse

	mu        sync.Mutex
	sessionID string
	turn      *turn
	replaying bool // session/load replays history: not news for the console
}

func startAgent(path string, args []string, dir string, env []string) (*agentProc, error) {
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
	p := &agentProc{cmd: cmd, stderr: &tailBuffer{max: 8 << 10}, cwd: dir, exited: make(chan struct{})}
	cmd.Stderr = p.stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", path, err)
	}
	p.conn = NewConn(stdout, stdin, p)
	go func() {
		_ = cmd.Wait()
		close(p.exited)
	}()
	return p, nil
}

func (p *agentProc) initialize(ctx context.Context) (InitializeResponse, error) {
	var r InitializeResponse
	err := p.conn.Call(ctx, MethodInitialize, InitializeRequest{ProtocolVersion: ProtocolVersion,
		ClientInfo: &Implementation{Name: "agent-fleet", Version: ClientVersion}}, &r)
	if err == nil && r.ProtocolVersion != 0 && r.ProtocolVersion != ProtocolVersion {
		err = fmt.Errorf("unsupported ACP protocol version %d", r.ProtocolVersion)
	}
	return r, err
}

func (p *agentProc) dead() bool {
	select {
	case <-p.conn.Done():
		return true
	default:
		return false
	}
}

// kill stops the agent tree and waits (briefly) until it is gone, so its
// working directory is free again (Windows locks a process's cwd).
func (p *agentProc) kill() {
	if p.cmd.Process != nil {
		_ = proc.KillTree(p.cmd)
	}
	select {
	case <-p.exited:
	case <-time.After(5 * time.Second):
	}
}

func (p *agentProc) stderrNote() string {
	if s := strings.TrimSpace(p.stderr.String()); s != "" {
		return ": " + truncate(s, 1000)
	}
	return ""
}

func (p *agentProc) setTurn(t *turn) {
	p.mu.Lock()
	p.turn = t
	p.mu.Unlock()
}

// ensureSession opens the turn's ACP session: new on the first turn, the
// live one on follow-ups, session/load after the runner restarted. created
// reports a brand-new session (the agent knows nothing of this task yet).
func (p *agentProc) ensureSession(ctx context.Context, spec adapters.TurnSpec, t *turn) (created bool, err error) {
	want := spec.NativeSessionID
	p.mu.Lock()
	cur := p.sessionID
	p.mu.Unlock()
	if want != "" && cur == want {
		return false, nil
	}
	mcps := mcpServers(spec.Profile)
	var modes *SessionModes
	switch {
	case want != "" && p.init.AgentCapabilities.LoadSession:
		p.mu.Lock()
		p.replaying = true
		p.mu.Unlock()
		var r LoadSessionResponse
		err := p.conn.Call(ctx, MethodSessionLoad, LoadSessionRequest{SessionID: want, Cwd: spec.Workdir, MCPServers: mcps}, &r)
		p.mu.Lock()
		p.replaying = false
		p.mu.Unlock()
		if err != nil {
			return false, fmt.Errorf("resume session %s: %w", want, err)
		}
		p.setSession(want)
		modes = r.Modes
	default:
		var r NewSessionResponse
		if err := p.conn.Call(ctx, MethodSessionNew, NewSessionRequest{Cwd: spec.Workdir, MCPServers: mcps}, &r); err != nil {
			return false, err
		}
		if r.SessionID == "" {
			return false, errors.New("the agent returned no session id")
		}
		created = true
		p.setSession(r.SessionID)
		modes = r.Modes
		if want != "" {
			t.emit(proto.RoleSystem, "", "这个智能体不能恢复之前的会话，已开新会话继续；之前的上下文它看不到。")
		}
	}
	// Optional per-node mode, e.g. a "yolo" mode for full_auto.
	key := "gated_mode"
	if spec.Autonomy == proto.AutonomyFullAuto {
		key = "full_auto_mode"
	}
	if m := spec.Options[key]; m != "" && modes != nil && modes.CurrentModeID != m {
		if err := p.conn.Call(ctx, MethodSessionSetMode, SetModeRequest{SessionID: p.session(), ModeID: m}, nil); err != nil {
			t.emit(proto.RoleSystem, "", fmt.Sprintf("无法切换到模式 %s：%v", m, err))
		}
	}
	return created, nil
}

// mcpServers renders the profile's MCP servers as ACP stdio servers.
func mcpServers(p *proto.EffectiveProfile) []any {
	out := []any{}
	for _, name := range adapters.MCPServerNames(p) {
		s := p.Body.MCPServers[name]
		env := []EnvVariable{}
		keys := make([]string, 0, len(s.Env))
		for k := range s.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			env = append(env, EnvVariable{Name: k, Value: s.Env[k]})
		}
		args := s.Args
		if args == nil {
			args = []string{}
		}
		out = append(out, StdioMCPServer{Name: name, Command: s.Command, Args: args, Env: env})
	}
	return out
}

func (p *agentProc) session() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sessionID
}

func (p *agentProc) setSession(id string) {
	p.mu.Lock()
	p.sessionID = id
	p.mu.Unlock()
}

// current returns the turn that owns updates for sessionID.
func (p *agentProc) current(sessionID string) *turn {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.replaying || p.turn == nil || sessionID != p.sessionID {
		return nil
	}
	return p.turn
}

// Notify handles session/update (Handler).
func (p *agentProc) Notify(method string, params json.RawMessage) {
	if method != MethodSessionUpdate {
		return
	}
	var n SessionNotification
	if json.Unmarshal(params, &n) != nil {
		return
	}
	if t := p.current(n.SessionID); t != nil {
		t.update(n.Update)
	}
}

// Request handles the agent's requests (Handler). Only permission requests
// are served: the client declared no file system and no terminal.
func (p *agentProc) Request(_ context.Context, method string, params json.RawMessage) (any, error) {
	if method != MethodRequestPermission {
		return nil, &RPCError{Code: CodeMethodNotFound, Message: "agent-fleet does not provide " + method}
	}
	var req RequestPermissionRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, &RPCError{Code: -32602, Message: err.Error()}
	}
	t := p.current(req.SessionID)
	if t == nil {
		return cancelled(), nil
	}
	return t.permission(req), nil
}

func cancelled() RequestPermissionResponse {
	return RequestPermissionResponse{Outcome: PermissionOutcome{Outcome: "cancelled"}}
}

// ---------------------------------------------------------------- turn

type toolState struct {
	title, kind string
	reported    bool // result already shown
	asked       bool // a permission request was made for it
}

type turn struct {
	ctx         context.Context
	spec        adapters.TurnSpec
	sink        adapters.EventSink
	gate        *adapters.Gate
	interrupted atomic.Bool

	agentName string

	mu     sync.Mutex
	text   strings.Builder // assistant chunks not yet reported
	last   string
	tools  map[string]*toolState
	warned bool // unapproved-change warning shown this turn
}

func (t *turn) emit(role proto.MessageRole, tool, text string) {
	s := truncate(text, maxText)
	_ = t.sink.Emit(proto.EvtSessionMessage, proto.SessionMessageBody{TurnID: t.spec.TurnID, Role: role, Tool: tool,
		Text: s, Truncated: len(s) < len(text)})
}

// flush reports the merged assistant chunks as one message.
func (t *turn) flush() {
	t.mu.Lock()
	s := t.text.String()
	t.text.Reset()
	if strings.TrimSpace(s) != "" {
		t.last = s
	}
	t.mu.Unlock()
	if strings.TrimSpace(s) != "" {
		t.emit(proto.RoleAssistant, "", s)
	}
}

func (t *turn) lastText() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.last
}

func (t *turn) update(u SessionUpdate) {
	switch u.SessionUpdate {
	case UpdateAgentMessage:
		var c ContentBlock
		if json.Unmarshal(u.Content, &c) == nil && c.Type == "text" {
			t.mu.Lock()
			t.text.WriteString(c.Text)
			t.mu.Unlock()
		}
	case UpdateToolCall:
		t.flush()
		t.mu.Lock()
		ts := &toolState{title: u.Title, kind: u.Kind}
		t.tools[u.ToolCallID] = ts
		t.mu.Unlock()
		t.emit(proto.RoleTool, toolName(u.Kind), u.Title)
		t.toolResult(ts, u)
	case UpdateToolCallUpdate:
		t.mu.Lock()
		ts := t.tools[u.ToolCallID]
		if ts == nil {
			ts = &toolState{title: u.Title, kind: u.Kind}
			t.tools[u.ToolCallID] = ts
		}
		t.mu.Unlock()
		t.toolResult(ts, u)
	case UpdatePlan:
		body := proto.PlanUpdateBody{Items: []proto.PlanItem{}}
		for _, e := range u.Entries {
			st := proto.PlanPending
			switch e.Status {
			case "completed":
				st = proto.PlanDone
			case "in_progress":
				st = proto.PlanInProgress
			}
			body.Items = append(body.Items, proto.PlanItem{Text: e.Content, Status: st})
		}
		_ = t.sink.Emit(proto.EvtPlanUpdate, body)
	}
	// Thoughts, echoed user chunks, commands and modes are not shown;
	// unknown kinds are skipped so newer agents keep working.
}

// toolResult reports a finished tool call once: its text output, the files
// it changed, or that it failed.
func (t *turn) toolResult(ts *toolState, u SessionUpdate) {
	if u.Status != ToolCompleted && u.Status != ToolFailed {
		return
	}
	t.mu.Lock()
	if ts.reported {
		t.mu.Unlock()
		return
	}
	ts.reported = true
	unguarded := t.spec.Autonomy == proto.AutonomyGated && u.Status == ToolCompleted && !ts.asked &&
		(riskyKinds[ts.kind] || riskyKinds[u.Kind]) && !t.warned
	if unguarded {
		t.warned = true
	}
	t.mu.Unlock()
	if unguarded {
		// The agent changed something without asking: its own permission
		// settings allow it. Say so rather than pretend the session is gated.
		t.emit(proto.RoleSystem, "approval", fmt.Sprintf("注意：%s 未经审批就执行了「%s」。它自己的权限设置允许这样做，"+
			"「关键节点暂停审批」对它没有完全生效；请在节点 policy.json 里为它配置 gated_env，让它执行前先请求许可。", t.agentName, ts.title))
	}
	var items []ToolCallContent
	_ = json.Unmarshal(u.Content, &items)
	var text, paths []string
	for _, c := range items {
		switch {
		case c.Type == "content" && c.Content != nil && c.Content.Text != "":
			text = append(text, c.Content.Text)
		case c.Type == "diff" && c.Path != "":
			paths = append(paths, c.Path)
		}
	}
	if len(paths) > 0 {
		t.emit(proto.RoleTool, "edit", strings.Join(paths, "\n"))
	}
	switch {
	case u.Status == ToolFailed:
		t.emit(proto.RoleTool, "result", strings.TrimSpace("failed: "+ts.title+"\n"+strings.Join(text, "\n")))
	case len(text) > 0:
		t.emit(proto.RoleTool, "result", strings.Join(text, "\n"))
	}
}

func toolName(kind string) string {
	if kind == "" {
		return "tool"
	}
	return kind
}

// permission answers session/request_permission: by node policy in
// full_auto, by the operator (two-phase gate) in gated.
func (t *turn) permission(req RequestPermissionRequest) RequestPermissionResponse {
	pick := func(kinds ...string) RequestPermissionResponse {
		for _, k := range kinds {
			for _, o := range req.Options {
				if o.Kind == k {
					return RequestPermissionResponse{Outcome: PermissionOutcome{Outcome: "selected", OptionID: o.OptionID}}
				}
			}
		}
		return cancelled()
	}
	if t.spec.Autonomy == proto.AutonomyFullAuto {
		return pick("allow_once", "allow_always")
	}
	t.flush()
	title := req.ToolCall.Title
	t.mu.Lock()
	ts := t.tools[req.ToolCall.ToolCallID]
	if ts == nil {
		ts = &toolState{title: title, kind: req.ToolCall.Kind}
		t.tools[req.ToolCall.ToolCallID] = ts
	}
	ts.asked = true
	if title == "" {
		title = ts.title
	}
	t.mu.Unlock()
	if title == "" {
		title = "run a tool"
	}
	detail := ""
	if len(req.ToolCall.RawInput) > 0 && string(req.ToolCall.RawInput) != "null" {
		detail = truncate(string(req.ToolCall.RawInput), 2000)
	}
	v := t.gate.Ask(t.ctx, toolName(req.ToolCall.Kind), title, detail)
	switch {
	case v.Interrupted:
		return cancelled()
	case v.Decision == proto.DecisionApprove:
		return pick("allow_once", "allow_always")
	default:
		if v.Note != "" {
			t.emit(proto.RoleSystem, "approval", "操作员拒绝："+v.Note)
		}
		return pick("reject_once", "reject_always")
	}
}

// ---------------------------------------------------------------- helpers

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// tailBuffer keeps the last max bytes written (agent stderr).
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
