// Package claude adapts Claude Code through its headless stream-json interface
// (verified against Claude Code 2.1.x):
//
//	claude -p --output-format stream-json --verbose
//	       (--session-id <uuid> | --resume <uuid>) --permission-mode <mode>
//
// The prompt is written to stdin (avoids Windows command-line length limits).
//
// Autonomy mapping (overridable per node in policy.json agent_options):
//
//	full_auto -> --permission-mode auto     (option "full_auto_mode"; Claude's
//	             classifier still blocks clearly dangerous actions. Set it to
//	             "bypassPermissions" on sandboxed nodes for zero friction.)
//	gated     -> --permission-mode manual   (option "gated_mode")
//
// Both add --permission-prompts none: denied tool calls are reported in the
// turn summary instead of hanging the turn.
package claude

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/google/uuid"

	"agentfleet/adapters"
	"agentfleet/adapters/proc"
	"agentfleet/proto"
)

func init() { adapters.Register(&Adapter{}) }

type Adapter struct{}

func (*Adapter) Kind() proto.AgentKind { return proto.AgentClaudeCode }

func (*Adapter) Info() adapters.Info {
	return adapters.Info{Name: "Claude Code", Login: []string{"auth", "login"}}
}

func (*Adapter) Capabilities() adapters.Capabilities {
	return adapters.Capabilities{Resume: true, Interrupt: true, Approvals: adapters.ApprovalsNative,
		StructuredOutput: true, PlanUpdates: true, Usage: true, Observe: true, Interactive: true}
}

// Detect finds `claude` on PATH and reads its version and login state. The
// login state is the CLI's own report from `claude auth status`; we never
// inspect credential files ourselves.
func (*Adapter) Detect(ctx context.Context) (*proto.AgentInstall, error) {
	path, err := exec.LookPath("claude")
	if err != nil {
		return nil, adapters.ErrUnsupported
	}
	out, err := exec.CommandContext(ctx, path, "--version").Output()
	if err != nil {
		return nil, err
	}
	v := strings.TrimSpace(string(out))
	if f := strings.Fields(v); len(f) > 0 {
		v = f[0]
	}
	inst := &proto.AgentInstall{Kind: proto.AgentClaudeCode, Version: v, Path: path}
	// `auth status` prints JSON and exits 1 when logged out, so stdout is
	// parsed whatever the exit code. CLIs without the subcommand print no
	// JSON and the state stays unknown.
	out, _ = exec.CommandContext(ctx, path, "auth", "status").Output()
	inst.LoggedIn = parseAuthStatus(out)
	return inst, nil
}

// parseAuthStatus reads `claude auth status` output; nil means unknown.
func parseAuthStatus(out []byte) *bool {
	var st struct {
		LoggedIn *bool `json:"loggedIn"`
	}
	if json.Unmarshal(out, &st) != nil {
		return nil
	}
	return st.LoggedIn
}

// TurnArgs builds the CLI arguments for one turn. nativeID is always set: on
// the first turn it is pre-assigned with --session-id so resume works even if
// the process dies before printing its init line. A non-empty mcpConfig
// routes gated permission prompts to the agent-fleet approval bridge;
// otherwise nothing may prompt (review U-13).
func TurnArgs(spec adapters.TurnSpec, nativeID string, firstTurn bool, mcpConfig string) []string {
	args := []string{"-p", "--output-format", "stream-json", "--verbose"}
	if firstTurn {
		args = append(args, "--session-id", nativeID)
	} else {
		args = append(args, "--resume", nativeID)
	}
	switch spec.Autonomy {
	case proto.AutonomyFullAuto:
		args = append(args, "--permission-mode", opt(spec, "full_auto_mode", "auto"))
	default:
		args = append(args, "--permission-mode", opt(spec, "gated_mode", "manual"))
	}
	// MCP servers: the approval bridge and the profile's servers go in one
	// --mcp-config (it takes several configs).
	var mcps []string
	if mcpConfig != "" {
		mcps = append(mcps, mcpConfig)
	}
	if c := adapters.ClaudeMCPConfig(spec.Profile); c != "" {
		mcps = append(mcps, c)
	}
	if len(mcps) > 0 {
		args = append(args, "--mcp-config")
		args = append(args, mcps...)
	}
	if mcpConfig != "" {
		args = append(args, "--permission-prompts", "host", "--permission-prompt-tool", PromptTool)
	} else {
		args = append(args, "--permission-prompts", "none")
	}
	if tools := opt(spec, "allowed_tools", ""); tools != "" {
		args = append(args, "--allowedTools", tools)
	}
	return append(args, profileArgs(spec)...)
}

// profileArgs applies the agent profile (V0.8 design §5.2) as launch
// arguments; the user's own Claude configuration is left untouched.
func profileArgs(spec adapters.TurnSpec) []string {
	var args []string
	if m := adapters.ProfileModel(spec); m != "" {
		args = append(args, "--model", m)
	}
	p := spec.Profile
	if p == nil {
		return args
	}
	if s := p.Body.Instructions; s != "" {
		args = append(args, "--append-system-prompt", s)
	}
	for _, dir := range p.Body.Plugins {
		args = append(args, "--plugin-dir", dir)
	}
	if p.Body.IsolateUserConfig {
		// Ignore ~/.claude settings and MCP servers: every machine runs
		// with the profile and the project's own configuration only.
		args = append(args, "--setting-sources", "project,local", "--strict-mcp-config")
	}
	return args
}

func opt(spec adapters.TurnSpec, k, def string) string {
	if v := spec.Options[k]; v != "" {
		return v
	}
	return def
}

// approvalsEnabled: gated turns use two-phase approvals unless the node sets
// agent_options.claude_code.approvals = "none" or the runner gave no address.
func approvalsEnabled(spec adapters.TurnSpec) bool {
	return spec.Autonomy == proto.AutonomyGated && spec.ApprovalAddr != "" && opt(spec, "approvals", "bridge") != "none"
}

// approvalWindow is the hot window before a pending approval suspends the
// turn (agent_options.claude_code.approval_window, Go duration; default 5m).
func approvalWindow(spec adapters.TurnSpec) time.Duration {
	if d, err := time.ParseDuration(opt(spec, "approval_window", "")); err == nil && d > 0 {
		return d
	}
	return 5 * time.Minute
}

// waitDelay bounds how long Wait waits for I/O after the process exits or
// the turn is canceled.
const waitDelay = 10 * time.Second

func (*Adapter) RunTurn(ctx context.Context, spec adapters.TurnSpec, sink adapters.EventSink, ctl <-chan adapters.Control) (adapters.TurnResult, error) {
	path, err := exec.LookPath("claude")
	if err != nil {
		return adapters.TurnResult{}, fmt.Errorf("claude not found on PATH")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	gate := adapters.NewGate(ctx, sink, spec.TurnID, approvalWindow(spec), ctl)

	var br *bridge
	mcp := ""
	if approvalsEnabled(spec) {
		exe, err := os.Executable()
		if err != nil {
			return adapters.TurnResult{}, err
		}
		if br, err = startBridge(spec.ApprovalAddr, gate); err != nil {
			return adapters.TurnResult{}, fmt.Errorf("approval bridge: %w", err)
		}
		defer br.close(spec.ApprovalAddr)
		mcp = MCPConfig(exe, spec.ApprovalAddr)
	}

	first := spec.NativeSessionID == ""
	native := spec.NativeSessionID
	if first {
		native = uuid.NewString()
	}
	prompt := spec.Prompt
	var total *proto.Usage
	for {
		res, err := runProcess(ctx, path, spec, TurnArgs(spec, native, first, mcp), prompt, sink, gate, br)
		if err != nil {
			return res, err
		}
		total = addUsage(total, res.Usage)
		res.Usage = total
		if res.NativeSessionID != "" {
			native = res.NativeSessionID
		}
		var sus *suspendedAsk
		if br != nil {
			sus = br.takeSuspended()
		}
		if sus == nil || res.Outcome == proto.OutcomeInterrupted {
			return res, nil
		}
		// Phase two: no claude process while the operator decides.
		v := gate.Await(ctx, sus.id)
		if v.Interrupted {
			res.Outcome, res.Summary = proto.OutcomeInterrupted, "interrupted while awaiting approval"
			return res, nil
		}
		if v.Decision == proto.DecisionApprove {
			br.preapprove(sus.key)
		}
		prompt = adapters.ResumePrompt(v, sus.tool, sus.summary)
		first = false
		_ = sink.Emit(proto.EvtSessionMessage, proto.SessionMessageBody{TurnID: spec.TurnID, Role: proto.RoleSystem,
			Tool: "approval", Text: "已收到审批结果（" + string(v.Decision) + "），正在用原生会话续跑。"})
	}
}

// runProcess runs one claude invocation to completion.
func runProcess(ctx context.Context, path string, spec adapters.TurnSpec, args []string, prompt string,
	sink adapters.EventSink, gate *adapters.Gate, br *bridge) (adapters.TurnResult, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = spec.Workdir
	cmd.Env = append(os.Environ(), spec.Env...)
	cmd.Stdin = strings.NewReader(prompt)
	cmd.WaitDelay = waitDelay // a grandchild holding the pipes cannot hang Wait
	proc.Prepare(cmd, true)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return adapters.TurnResult{}, err
	}
	var stderr strings.Builder
	cmd.Stderr = &limitWriter{w: &stderr, n: 16 << 10}
	if err := cmd.Start(); err != nil {
		return adapters.TurnResult{}, err
	}
	kill := func() { _ = proc.KillTree(cmd) }
	gate.OnInterrupt(kill)
	defer gate.OnInterrupt(nil)
	if br != nil {
		br.setOnSuspend(kill)
		defer br.setOnSuspend(nil)
	}

	p := newParser(spec.TurnID, sink)
	p.native = args[slicesIndex(args, "--session-id", "--resume")+1]
	_ = p.consume(stdout)
	_, _ = io.Copy(io.Discard, stdout) // never leave claude blocked on a full pipe
	waitErr := cmd.Wait()

	res := p.result()
	select {
	case <-gate.Interrupted():
		res.Outcome, res.Summary = proto.OutcomeInterrupted, "interrupted by operator"
		return res, nil
	default:
	}
	if br != nil && br.suspendedPending() {
		return res, nil // killed on purpose; the caller resumes after the decision
	}
	if !p.gotResult {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" && waitErr != nil {
			msg = waitErr.Error()
		}
		res.Outcome, res.Summary = proto.OutcomeError, "claude exited without a result: "+msg
	}
	return res, nil
}

// slicesIndex returns the index of the first of keys present in args.
func slicesIndex(args []string, keys ...string) int {
	for i, a := range args {
		for _, k := range keys {
			if a == k {
				return i
			}
		}
	}
	return -1
}

func addUsage(total, u *proto.Usage) *proto.Usage {
	if u == nil {
		return total
	}
	if total == nil {
		c := *u
		return &c
	}
	total.InputTokens += u.InputTokens
	total.OutputTokens += u.OutputTokens
	total.CostUSD += u.CostUSD
	return total
}

// ---------------------------------------------------------------------------
// stream-json parsing

const (
	maxText    = 8 << 10
	maxSummary = 2000
)

type parser struct {
	turnID    string
	sink      adapters.EventSink
	native    string
	gotResult bool
	isError   bool
	text      string
	usage     *proto.Usage
	denials   int
}

func newParser(turnID string, sink adapters.EventSink) *parser {
	return &parser{turnID: turnID, sink: sink}
}

type contentItem struct {
	Type    string          `json:"type"`
	Text    string          `json:"text"`
	Name    string          `json:"name"`
	Input   json.RawMessage `json:"input"`
	Content json.RawMessage `json:"content"`
}

type streamLine struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype"`
	SessionID string `json:"session_id"`
	Message   *struct {
		Content []contentItem `json:"content"`
	} `json:"message"`
	IsError           bool              `json:"is_error"`
	Result            string            `json:"result"`
	TotalCostUSD      float64           `json:"total_cost_usd"`
	PermissionDenials []json.RawMessage `json:"permission_denials"`
	Usage             *struct {
		InputTokens  int64 `json:"input_tokens"`
		OutputTokens int64 `json:"output_tokens"`
	} `json:"usage"`
}

// maxLine bounds one stream-json line; longer lines (huge tool output) are
// skipped instead of ending the turn.
const maxLine = 16 << 20

func (p *parser) consume(r io.Reader) error {
	return adapters.ReadLines(r, maxLine, p.line, nil)
}

func (p *parser) line(b []byte) {
	var l streamLine
	if json.Unmarshal(b, &l) != nil {
		return
	}
	if l.SessionID != "" {
		p.native = l.SessionID
	}
	switch l.Type {
	case "assistant":
		if l.Message == nil {
			return
		}
		for _, c := range l.Message.Content {
			switch c.Type {
			case "text":
				if strings.TrimSpace(c.Text) != "" {
					p.emitMsg(proto.RoleAssistant, "", c.Text)
				}
			case "tool_use":
				if c.Name == "TodoWrite" {
					p.emitPlan(c.Input)
					continue
				}
				p.emitMsg(proto.RoleTool, c.Name, summarizeInput(c.Input))
			}
		}
	case "user":
		if l.Message == nil {
			return
		}
		for _, c := range l.Message.Content {
			if c.Type == "tool_result" {
				p.emitMsg(proto.RoleTool, "result", toolResultText(c.Content))
			}
		}
	case "result":
		p.gotResult, p.isError, p.text = true, l.IsError, l.Result
		p.denials = len(l.PermissionDenials)
		if l.Usage != nil {
			p.usage = &proto.Usage{InputTokens: l.Usage.InputTokens, OutputTokens: l.Usage.OutputTokens, CostUSD: l.TotalCostUSD}
		}
	}
}

func (p *parser) result() adapters.TurnResult {
	res := adapters.TurnResult{NativeSessionID: p.native, Usage: p.usage, Outcome: proto.OutcomeSuccess}
	if p.isError {
		res.Outcome = proto.OutcomeError
	}
	summary := strings.TrimSpace(p.text)
	if p.denials > 0 {
		summary += fmt.Sprintf("\n\n（%d 个工具调用因权限被拒绝；如需放行请使用 full_auto 或在节点 policy 中配置 allowed_tools）", p.denials)
	}
	res.Summary = truncate(summary, maxSummary)
	return res
}

func (p *parser) emitMsg(role proto.MessageRole, tool, text string) {
	t := truncate(text, maxText)
	_ = p.sink.Emit(proto.EvtSessionMessage, proto.SessionMessageBody{TurnID: p.turnID, Role: role, Tool: tool,
		Text: t, Truncated: len(t) < len(text)})
}

func (p *parser) emitPlan(input json.RawMessage) {
	var in struct {
		Todos []struct {
			Content string `json:"content"`
			Status  string `json:"status"`
		} `json:"todos"`
	}
	if json.Unmarshal(input, &in) != nil {
		return
	}
	body := proto.PlanUpdateBody{Items: []proto.PlanItem{}}
	for _, t := range in.Todos {
		st := proto.PlanPending
		switch t.Status {
		case "in_progress":
			st = proto.PlanInProgress
		case "completed":
			st = proto.PlanDone
		}
		body.Items = append(body.Items, proto.PlanItem{Text: t.Content, Status: st})
	}
	_ = p.sink.Emit(proto.EvtPlanUpdate, body)
}

// summarizeInput renders the most telling field of a tool call.
func summarizeInput(in json.RawMessage) string {
	var m map[string]any
	if json.Unmarshal(in, &m) != nil {
		return truncate(string(in), 500)
	}
	for _, k := range []string{"command", "file_path", "path", "pattern", "url", "description", "prompt"} {
		if v, ok := m[k].(string); ok && v != "" {
			return truncate(v, 500)
		}
	}
	return truncate(string(in), 500)
}

func toolResultText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return truncate(s, 2000)
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		var b strings.Builder
		for _, p := range parts {
			if p.Type == "text" {
				b.WriteString(p.Text)
			}
		}
		return truncate(b.String(), 2000)
	}
	return ""
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

type limitWriter struct {
	w io.Writer
	n int
}

func (l *limitWriter) Write(b []byte) (int, error) {
	if l.n > 0 {
		k := min(len(b), l.n)
		l.w.Write(b[:k])
		l.n -= k
	}
	return len(b), nil
}
