// Package codex adapts OpenAI Codex CLI through its headless JSONL mode:
//
//	codex exec --json --skip-git-repo-check [sandbox flags] -            (first turn)
//	codex exec --json --skip-git-repo-check [sandbox flags] resume <id> - (later turns)
//
// The prompt is written to stdin ("-"), never to argv. The native session
// id is the thread id reported by the first "thread.started" event.
//
// Autonomy mapping (overridable per node in policy.json agent_options.codex):
//
//	full_auto -> --full-auto                (workspace-write sandbox)
//	gated     -> --sandbox read-only        (option "gated_sandbox"); Codex exec
//	             has no approval round trip, so gated sessions can read and
//	             plan but every write is refused and shows up in the summary.
//
// Other options: "model" (-m), "profile" (-p).
//
// Not yet verified against a live Codex install; the event parser follows
// the documented `codex exec --json` schema and is covered by unit tests.
package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"agentfleet/adapters"
	"agentfleet/adapters/proc"
	"agentfleet/proto"
)

func init() { adapters.Register(&Adapter{}) }

type Adapter struct{}

func (*Adapter) Kind() proto.AgentKind { return proto.AgentCodex }

func (*Adapter) Info() adapters.Info { return adapters.Info{Name: "Codex", Login: []string{"login"}} }

func (*Adapter) Capabilities() adapters.Capabilities {
	return adapters.Capabilities{Resume: true, Interrupt: true, Approvals: adapters.ApprovalsNone,
		StructuredOutput: true, PlanUpdates: true, Usage: true, Interactive: true}
}

func (*Adapter) Detect(ctx context.Context) (*proto.AgentInstall, error) {
	path, err := exec.LookPath("codex")
	if err != nil {
		return nil, adapters.ErrUnsupported
	}
	out, err := exec.CommandContext(ctx, path, "--version").Output()
	if err != nil {
		return nil, err
	}
	v := strings.TrimSpace(string(out)) // "codex-cli 0.x.y"
	if f := strings.Fields(v); len(f) > 0 {
		v = f[len(f)-1]
	}
	return &proto.AgentInstall{Kind: proto.AgentCodex, Version: v, Path: path}, nil
}

// TurnArgs builds the argv for one turn (exported for tests).
func TurnArgs(spec adapters.TurnSpec) []string {
	args := []string{"exec", "--json", "--skip-git-repo-check"}
	switch spec.Autonomy {
	case proto.AutonomyFullAuto:
		args = append(args, "--full-auto")
	default:
		args = append(args, "--sandbox", opt(spec, "gated_sandbox", "read-only"))
	}
	if m := adapters.ProfileModel(spec); m != "" { // node option, else the agent profile (V0.8)
		args = append(args, "-m", m)
	}
	if p := opt(spec, "profile", ""); p != "" {
		args = append(args, "-p", p)
	}
	if spec.NativeSessionID != "" {
		args = append(args, "resume", spec.NativeSessionID)
	}
	return append(args, "-")
}

func opt(spec adapters.TurnSpec, k, def string) string {
	if v := spec.Options[k]; v != "" {
		return v
	}
	return def
}

func (*Adapter) RunTurn(ctx context.Context, spec adapters.TurnSpec, sink adapters.EventSink, ctl <-chan adapters.Control) (adapters.TurnResult, error) {
	path, err := exec.LookPath("codex")
	if err != nil {
		return adapters.TurnResult{}, fmt.Errorf("codex not found on PATH")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, TurnArgs(spec)...)
	cmd.Dir = spec.Workdir
	cmd.Env = append(os.Environ(), spec.Env...)
	prompt := spec.Prompt
	if spec.NativeSessionID == "" { // profile instructions open the conversation (V0.8)
		prompt = adapters.WithInstructions(spec.Profile, prompt)
	}
	cmd.Stdin = strings.NewReader(prompt)
	cmd.WaitDelay = 10 * time.Second // a grandchild holding the pipes cannot hang Wait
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

	p := NewParser(spec.TurnID, sink)
	p.Native = spec.NativeSessionID
	_ = p.Consume(stdout)
	_, _ = io.Copy(io.Discard, stdout) // never leave codex blocked on a full pipe
	waitErr := cmd.Wait()
	res := p.Result()
	select {
	case <-interrupted:
		res.Outcome, res.Summary = proto.OutcomeInterrupted, "interrupted by operator"
		return res, nil
	default:
	}
	if !p.Done {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" && waitErr != nil {
			msg = waitErr.Error()
		}
		res.Outcome, res.Summary = proto.OutcomeError, "codex exited without completing the turn: "+msg
	}
	return res, nil
}

// Discover: passive observation of ~/.codex/sessions arrives later.
func (*Adapter) Discover(context.Context) ([]proto.ObservedSession, error) {
	return nil, adapters.ErrUnsupported
}

// ---------------------------------------------------------------------------
// JSONL parsing

const (
	maxText    = 8 << 10
	maxSummary = 2000
)

// Parser turns `codex exec --json` lines into normalized events.
type Parser struct {
	turnID  string
	sink    adapters.EventSink
	Native  string
	Done    bool // turn.completed or turn.failed seen
	failed  string
	last    string // last agent message = turn summary
	usage   *proto.Usage
	refused int // commands that failed under a read-only sandbox
}

func NewParser(turnID string, sink adapters.EventSink) *Parser {
	return &Parser{turnID: turnID, sink: sink}
}

type item struct {
	ID               string `json:"id"`
	Type             string `json:"type"`
	Text             string `json:"text"`
	Command          string `json:"command"`
	AggregatedOutput string `json:"aggregated_output"`
	ExitCode         *int   `json:"exit_code"`
	Status           string `json:"status"`
	Changes          []struct {
		Path string `json:"path"`
		Kind string `json:"kind"`
	} `json:"changes"`
	Server  string `json:"server"`
	Tool    string `json:"tool"`
	Query   string `json:"query"`
	Message string `json:"message"`
	Items   []struct {
		Text      string `json:"text"`
		Completed bool   `json:"completed"`
	} `json:"items"`
}

type line struct {
	Type     string `json:"type"`
	ThreadID string `json:"thread_id"`
	Item     *item  `json:"item"`
	Usage    *struct {
		InputTokens       int64 `json:"input_tokens"`
		CachedInputTokens int64 `json:"cached_input_tokens"`
		OutputTokens      int64 `json:"output_tokens"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
	Message string `json:"message"`
}

// maxLine bounds one JSONL line; longer lines (huge command output) are
// skipped instead of ending the turn.
const maxLine = 16 << 20

func (p *Parser) Consume(r io.Reader) error {
	return adapters.ReadLines(r, maxLine, p.Line, nil)
}

func (p *Parser) Line(b []byte) {
	var l line
	if json.Unmarshal(b, &l) != nil {
		return
	}
	switch l.Type {
	case "thread.started":
		if l.ThreadID != "" {
			p.Native = l.ThreadID
		}
	case "item.completed":
		if l.Item != nil {
			p.item(*l.Item)
		}
	case "item.updated", "item.started":
		if l.Item != nil && l.Item.Type == "todo_list" {
			p.plan(*l.Item)
		}
	case "turn.completed":
		p.Done = true
		if l.Usage != nil {
			p.usage = &proto.Usage{InputTokens: l.Usage.InputTokens + l.Usage.CachedInputTokens, OutputTokens: l.Usage.OutputTokens}
		}
	case "turn.failed":
		p.Done = true
		p.failed = "turn failed"
		if l.Error != nil && l.Error.Message != "" {
			p.failed = l.Error.Message
		}
	case "error":
		if l.Message != "" {
			p.emit(proto.RoleSystem, "error", l.Message)
		}
	}
}

func (p *Parser) item(it item) {
	switch it.Type {
	case "agent_message":
		if strings.TrimSpace(it.Text) != "" {
			p.last = it.Text
			p.emit(proto.RoleAssistant, "", it.Text)
		}
	case "command_execution":
		p.emit(proto.RoleTool, "shell", it.Command)
		out := it.AggregatedOutput
		if it.ExitCode != nil && *it.ExitCode != 0 {
			out = fmt.Sprintf("(exit %d) %s", *it.ExitCode, out)
			if it.Status == "declined" || strings.Contains(out, "read-only") {
				p.refused++
			}
		}
		if strings.TrimSpace(out) != "" {
			p.emit(proto.RoleTool, "result", out)
		}
	case "file_change":
		var parts []string
		for _, c := range it.Changes {
			parts = append(parts, c.Kind+" "+c.Path)
		}
		p.emit(proto.RoleTool, "edit", strings.Join(parts, "\n"))
	case "mcp_tool_call":
		p.emit(proto.RoleTool, it.Server+"."+it.Tool, it.Status)
	case "web_search":
		p.emit(proto.RoleTool, "web_search", it.Query)
	case "todo_list":
		p.plan(it)
	case "error":
		p.emit(proto.RoleSystem, "error", it.Message)
	}
}

func (p *Parser) plan(it item) {
	body := proto.PlanUpdateBody{Items: []proto.PlanItem{}}
	inProgress := false
	for _, t := range it.Items {
		st := proto.PlanPending
		if t.Completed {
			st = proto.PlanDone
		} else if !inProgress {
			st, inProgress = proto.PlanInProgress, true // first open item is the current one
		}
		body.Items = append(body.Items, proto.PlanItem{Text: t.Text, Status: st})
	}
	_ = p.sink.Emit(proto.EvtPlanUpdate, body)
}

func (p *Parser) emit(role proto.MessageRole, tool, text string) {
	t := truncate(text, maxText)
	_ = p.sink.Emit(proto.EvtSessionMessage, proto.SessionMessageBody{TurnID: p.turnID, Role: role, Tool: tool, Text: t,
		Truncated: len(t) < len(text)})
}

func (p *Parser) Result() adapters.TurnResult {
	res := adapters.TurnResult{NativeSessionID: p.Native, Usage: p.usage, Outcome: proto.OutcomeSuccess}
	summary := strings.TrimSpace(p.last)
	if p.failed != "" {
		res.Outcome = proto.OutcomeError
		summary = strings.TrimSpace(p.failed + "\n\n" + summary)
	}
	if p.refused > 0 {
		summary += fmt.Sprintf("\n\n（%d 条命令被只读沙箱拒绝；如需写入请使用 full_auto）", p.refused)
	}
	res.Summary = truncate(summary, maxSummary)
	return res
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
