package claude

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"agentfleet/adapters"
	"agentfleet/daemon/ipc"
	"agentfleet/proto"
)

// Approval bridge (V0.4, review U-04). In gated mode Claude Code is started
// with --permission-prompt-tool mcp__fleet__approve and an inline
// --mcp-config whose only server is this binary in "approval-mcp" mode. The
// MCP server forwards each permission question over the local ipc channel
// to the adapter, which runs it through the two-phase adapters.Gate.
//
//	claude ──stdio MCP──▶ fleet-daemon approval-mcp ──ipc──▶ adapter (Gate) ──▶ hub
//
// Not yet verified against a live Claude login on the reference machine;
// the MCP server and bridge are covered by unit tests.

const (
	mcpServerName = "fleet"
	mcpToolName   = "approve"
	PromptTool    = "mcp__" + mcpServerName + "__" + mcpToolName
)

// permRequest is what the MCP server forwards for one permission prompt.
type permRequest struct {
	ToolName string          `json:"tool_name"`
	Input    json.RawMessage `json:"input"`
}

// permResponse is the permission-prompt-tool result Claude Code expects.
type permResponse struct {
	Behavior     string          `json:"behavior"` // allow | deny
	UpdatedInput json.RawMessage `json:"updatedInput,omitempty"`
	Message      string          `json:"message,omitempty"`
}

// MCPConfig is the inline --mcp-config JSON that points Claude at exe.
func MCPConfig(exe, addr string) string {
	cfg := map[string]any{"mcpServers": map[string]any{mcpServerName: map[string]any{
		"type": "stdio", "command": exe, "args": []string{"approval-mcp", "--addr", addr}}}}
	b, _ := json.Marshal(cfg)
	return string(b)
}

// bridge serves permission questions for one turn.
type bridge struct {
	gate *Gate
	ln   net.Listener

	mu          sync.Mutex
	preapproved map[string]bool // tool keys approved while suspended
	suspended   *suspendedAsk   // set when the hot window passed
	onSuspend   func()          // kills the current claude process
}

type Gate = adapters.Gate

type suspendedAsk struct {
	id, tool, summary, key string
}

func toolKey(tool string, input json.RawMessage) string {
	h := sha256.Sum256(append([]byte(tool+"\x00"), input...))
	return hex.EncodeToString(h[:8])
}

func startBridge(addr string, gate *Gate) (*bridge, error) {
	ln, err := ipc.Listen(addr)
	if err != nil {
		return nil, err
	}
	b := &bridge{gate: gate, ln: ln, preapproved: map[string]bool{}}
	go b.serve()
	return b, nil
}

func (b *bridge) close(addr string) { b.ln.Close(); ipc.Cleanup(addr) }

func (b *bridge) serve() {
	for {
		c, err := b.ln.Accept()
		if err != nil {
			return
		}
		go b.handle(c)
	}
}

func (b *bridge) handle(c net.Conn) {
	defer c.Close()
	sc := bufio.NewScanner(c)
	sc.Buffer(make([]byte, 64*1024), proto.MaxFrameBytes)
	if !sc.Scan() {
		return
	}
	var req permRequest
	if json.Unmarshal(sc.Bytes(), &req) != nil {
		return
	}
	resp := b.decide(req)
	out, _ := json.Marshal(resp)
	_, _ = c.Write(append(out, '\n'))
}

func (b *bridge) decide(req permRequest) permResponse {
	key := toolKey(req.ToolName, req.Input)
	b.mu.Lock()
	if b.preapproved[key] {
		delete(b.preapproved, key)
		b.mu.Unlock()
		return permResponse{Behavior: "allow", UpdatedInput: req.Input}
	}
	b.mu.Unlock()
	summary := summarizeInput(req.Input)
	v := b.gate.Ask(context.Background(), req.ToolName, summary, truncate(string(req.Input), 4000))
	switch {
	case v.Suspended:
		b.mu.Lock()
		b.suspended = &suspendedAsk{id: v.ApprovalID, tool: req.ToolName, summary: summary, key: key}
		kill := b.onSuspend
		b.mu.Unlock()
		if kill != nil {
			go func() { time.Sleep(200 * time.Millisecond); kill() }() // let the reply reach claude first
		}
		return permResponse{Behavior: "deny", Message: "Waiting for operator approval; this turn is suspended and will resume after a decision."}
	case v.Interrupted:
		return permResponse{Behavior: "deny", Message: "Interrupted by operator."}
	case v.Decision == proto.DecisionApprove:
		return permResponse{Behavior: "allow", UpdatedInput: req.Input}
	default:
		msg := "Denied by operator."
		if v.Note != "" {
			msg += " " + v.Note
		}
		return permResponse{Behavior: "deny", Message: msg}
	}
}

func (b *bridge) suspendedPending() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.suspended != nil
}

// takeSuspended returns and clears the suspended ask, if any.
func (b *bridge) takeSuspended() *suspendedAsk {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.suspended
	b.suspended = nil
	return s
}

func (b *bridge) preapprove(key string) {
	b.mu.Lock()
	b.preapproved[key] = true
	b.mu.Unlock()
}

func (b *bridge) setOnSuspend(f func()) {
	b.mu.Lock()
	b.onSuspend = f
	b.mu.Unlock()
}

// ---------------------------------------------------------------------------
// MCP server: `fleet-daemon approval-mcp --addr <ipc addr>`

type rpcMsg struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// ServeApprovalMCP speaks the minimal MCP subset Claude needs for a
// permission prompt tool: initialize, tools/list and tools/call, over
// newline-delimited JSON-RPC on in/out.
func ServeApprovalMCP(in io.Reader, out io.Writer, addr string) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64*1024), proto.MaxFrameBytes)
	enc := json.NewEncoder(out)
	for sc.Scan() {
		var m rpcMsg
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		if len(m.ID) == 0 {
			continue // notification (e.g. notifications/initialized)
		}
		reply := rpcMsg{JSONRPC: "2.0", ID: m.ID}
		switch m.Method {
		case "initialize":
			var p struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			_ = json.Unmarshal(m.Params, &p)
			if p.ProtocolVersion == "" {
				p.ProtocolVersion = "2024-11-05"
			}
			reply.Result = map[string]any{"protocolVersion": p.ProtocolVersion,
				"capabilities": map[string]any{"tools": map[string]any{}},
				"serverInfo":   map[string]any{"name": "agent-fleet-approval", "version": "1"}}
		case "ping":
			reply.Result = map[string]any{}
		case "tools/list":
			reply.Result = map[string]any{"tools": []any{map[string]any{
				"name":        mcpToolName,
				"description": "Ask the agent-fleet operator to approve a tool call.",
				"inputSchema": map[string]any{"type": "object", "properties": map[string]any{
					"tool_name":   map[string]any{"type": "string"},
					"input":       map[string]any{"type": "object"},
					"tool_use_id": map[string]any{"type": "string"},
				}, "required": []string{"tool_name", "input"}},
			}}}
		case "tools/call":
			var p struct {
				Name      string      `json:"name"`
				Arguments permRequest `json:"arguments"`
			}
			if err := json.Unmarshal(m.Params, &p); err != nil || p.Name != mcpToolName {
				reply.Error = &rpcError{Code: -32602, Message: "unknown tool"}
				break
			}
			resp, err := askAdapter(addr, p.Arguments)
			if err != nil {
				resp = permResponse{Behavior: "deny", Message: "agent-fleet approval bridge unavailable: " + err.Error()}
			}
			text, _ := json.Marshal(resp)
			reply.Result = map[string]any{"content": []any{map[string]any{"type": "text", "text": string(text)}}}
		default:
			reply.Error = &rpcError{Code: -32601, Message: "method not found: " + m.Method}
		}
		if err := enc.Encode(reply); err != nil {
			return err
		}
	}
	return sc.Err()
}

// askAdapter blocks until the adapter answers (possibly after the operator's
// hot-window decision).
func askAdapter(addr string, req permRequest) (permResponse, error) {
	var resp permResponse
	c, err := ipc.Dial(addr, 5*time.Second)
	if err != nil {
		return resp, err
	}
	defer c.Close()
	b, _ := json.Marshal(req)
	if _, err := c.Write(append(b, '\n')); err != nil {
		return resp, err
	}
	sc := bufio.NewScanner(c)
	sc.Buffer(make([]byte, 64*1024), proto.MaxFrameBytes)
	if !sc.Scan() {
		if sc.Err() != nil {
			return resp, sc.Err()
		}
		return resp, errors.New("bridge closed the connection")
	}
	if err := json.Unmarshal(sc.Bytes(), &resp); err != nil {
		return resp, fmt.Errorf("bad bridge reply: %w", err)
	}
	return resp, nil
}
