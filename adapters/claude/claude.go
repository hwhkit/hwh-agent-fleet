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
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/google/uuid"

	"agentfleet/adapters"
	"agentfleet/adapters/proc"
	"agentfleet/proto"
)

func init() { adapters.Register(&Adapter{}) }

type Adapter struct{}

func (*Adapter) Kind() proto.AgentKind { return proto.AgentClaudeCode }

func (*Adapter) Capabilities() adapters.Capabilities {
	return adapters.Capabilities{Resume: true, Interrupt: true, Approvals: adapters.ApprovalsNone,
		StructuredOutput: true, PlanUpdates: true, Usage: true, Observe: false, Interactive: true}
}

// Detect finds `claude` on PATH and reads its version. Login state is left
// unknown: we never inspect credential files.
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
	return &proto.AgentInstall{Kind: proto.AgentClaudeCode, Version: v, Path: path}, nil
}

// TurnArgs builds the CLI arguments for one turn. nativeID is always set: on
// the first turn it is pre-assigned with --session-id so resume works even if
// the process dies before printing its init line.
func TurnArgs(spec adapters.TurnSpec, nativeID string, firstTurn bool) []string {
	args := []string{"-p", "--output-format", "stream-json", "--verbose"}
	if firstTurn {
		args = append(args, "--session-id", nativeID)
	} else {
		args = append(args, "--resume", nativeID)
	}
	// Headless turns must never block on a prompt nobody will answer, so
	// both modes pass --permission-prompts none (review U-13).
	switch spec.Autonomy {
	case proto.AutonomyFullAuto:
		args = append(args, "--permission-mode", opt(spec, "full_auto_mode", "auto"))
	default:
		args = append(args, "--permission-mode", opt(spec, "gated_mode", "manual"))
	}
	args = append(args, "--permission-prompts", "none")
	if tools := opt(spec, "allowed_tools", ""); tools != "" {
		args = append(args, "--allowedTools", tools)
	}
	return args
}

func opt(spec adapters.TurnSpec, k, def string) string {
	if v := spec.Options[k]; v != "" {
		return v
	}
	return def
}

func (*Adapter) RunTurn(ctx context.Context, spec adapters.TurnSpec, sink adapters.EventSink, ctl <-chan adapters.Control) (adapters.TurnResult, error) {
	path, err := exec.LookPath("claude")
	if err != nil {
		return adapters.TurnResult{}, fmt.Errorf("claude not found on PATH")
	}
	first := spec.NativeSessionID == ""
	native := spec.NativeSessionID
	if first {
		native = uuid.NewString()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, TurnArgs(spec, native, first)...)
	cmd.Dir = spec.Workdir
	cmd.Env = append(os.Environ(), spec.Env...)
	cmd.Stdin = strings.NewReader(spec.Prompt)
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

	interrupted := make(chan struct{})
	go func() {
		for {
			select {
			case c, ok := <-ctl:
				if !ok {
					return
				}
				if c.Interrupt {
					close(interrupted)
					_ = proc.KillTree(cmd)
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}()

	p := newParser(spec.TurnID, sink)
	p.native = native
	_ = p.consume(stdout)
	waitErr := cmd.Wait()

	res := p.result()
	select {
	case <-interrupted:
		res.Outcome, res.Summary = proto.OutcomeInterrupted, "interrupted by operator"
		return res, nil
	default:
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

// Discover: M2 reads ~/.claude/projects/*/*.jsonl (read-only).
func (*Adapter) Discover(context.Context) ([]proto.ObservedSession, error) {
	return nil, adapters.ErrUnsupported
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

func (p *parser) consume(r io.Reader) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 16<<20)
	for sc.Scan() {
		p.line(sc.Bytes())
	}
	return sc.Err()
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
