package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"agentfleet/adapters"
	"agentfleet/daemon/ipc"
	"agentfleet/proto"
)

type idSink struct{ ids chan string }

func (s *idSink) Emit(_ proto.EventKind, b any) error {
	if r, ok := b.(proto.ApprovalRequestedBody); ok {
		s.ids <- r.ApprovalID
	}
	return nil
}

// mcpClient drives ServeApprovalMCP like Claude Code would.
type mcpClient struct {
	t   *testing.T
	in  *io.PipeWriter
	out *bufio.Scanner
	id  int
}

func (c *mcpClient) call(method string, params any) map[string]any {
	c.t.Helper()
	c.id++
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": c.id, "method": method, "params": params})
	if _, err := c.in.Write(append(b, '\n')); err != nil {
		c.t.Fatal(err)
	}
	if !c.out.Scan() {
		c.t.Fatalf("no reply to %s", method)
	}
	var m map[string]any
	if err := json.Unmarshal(c.out.Bytes(), &m); err != nil {
		c.t.Fatal(err)
	}
	return m
}

// permission extracts the permission-prompt-tool JSON from a tools/call reply.
func permission(t *testing.T, m map[string]any) permResponse {
	t.Helper()
	res, _ := m["result"].(map[string]any)
	content, _ := res["content"].([]any)
	if len(content) != 1 {
		t.Fatalf("tools/call reply: %v", m)
	}
	var p permResponse
	_ = json.Unmarshal([]byte(content[0].(map[string]any)["text"].(string)), &p)
	return p
}

func TestApprovalBridgeOverMCP(t *testing.T) {
	addr := ipc.Address(t.TempDir(), "sess_test") + "-apv"
	ctl := make(chan adapters.Control, 4)
	sink := &idSink{ids: make(chan string, 4)}
	gate := adapters.NewGate(context.Background(), sink, "turn_1", 300*time.Millisecond, ctl)
	br, err := startBridge(addr, gate)
	if err != nil {
		t.Fatal(err)
	}
	defer br.close(addr)
	var killed sync.WaitGroup
	killed.Add(1)
	br.setOnSuspend(func() { killed.Done() })

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	go ServeApprovalMCP(inR, outW, addr)
	defer inW.Close()
	c := &mcpClient{t: t, in: inW, out: bufio.NewScanner(outR)}

	if init := c.call("initialize", map[string]any{"protocolVersion": "2025-06-18"}); init["result"].(map[string]any)["protocolVersion"] != "2025-06-18" {
		t.Fatalf("initialize: %v", init)
	}
	tools := c.call("tools/list", map[string]any{})
	if !strings.Contains(mustJSON(tools), `"name":"approve"`) {
		t.Fatalf("tools/list: %v", tools)
	}
	args := map[string]any{"name": "approve", "arguments": map[string]any{"tool_name": "Bash", "input": map[string]any{"command": "make deploy"}}}

	// 1. Hot window: the operator approves in time.
	go func() { id := <-sink.ids; ctl <- adapters.Control{ApprovalID: id, Decision: proto.DecisionApprove} }()
	if p := permission(t, c.call("tools/call", args)); p.Behavior != "allow" || !strings.Contains(string(p.UpdatedInput), "make deploy") {
		t.Fatalf("hot approve: %+v", p)
	}

	// 2. Nobody answers: suspended, the agent is killed, and the deny says why.
	if p := permission(t, c.call("tools/call", args)); p.Behavior != "deny" || !strings.Contains(p.Message, "suspended") {
		t.Fatalf("suspension: %+v", p)
	}
	<-sink.ids
	killed.Wait()
	sus := br.takeSuspended()
	if sus == nil || sus.tool != "Bash" || sus.summary != "make deploy" {
		t.Fatalf("suspended ask: %+v", sus)
	}

	// 3. After a late approval the resumed agent's identical call passes
	// without asking again — exactly once.
	br.preapprove(sus.key)
	if p := permission(t, c.call("tools/call", args)); p.Behavior != "allow" {
		t.Fatalf("pre-approved call: %+v", p)
	}
	select {
	case id := <-sink.ids:
		t.Fatalf("pre-approved call must not ask again (%s)", id)
	default:
	}

	if m := c.call("resources/list", nil); m["error"] == nil {
		t.Fatalf("unknown methods must error: %v", m)
	}
}

func TestMCPConfig(t *testing.T) {
	var cfg struct {
		MCPServers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(MCPConfig(`C:\fleet\fleet-daemon.exe`, `\\.\pipe\x-apv`)), &cfg); err != nil {
		t.Fatal(err)
	}
	s := cfg.MCPServers["fleet"]
	if s.Command != `C:\fleet\fleet-daemon.exe` || strings.Join(s.Args, " ") != `approval-mcp --addr \\.\pipe\x-apv` {
		t.Fatalf("%+v", cfg)
	}
}

func mustJSON(v any) string { b, _ := json.Marshal(v); return string(b) }
