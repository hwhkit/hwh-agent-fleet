// Package acptest is a small ACP agent for tests and demos. It speaks the
// protocol over stdio like a real agent; prompt keywords drive it:
//
//	"approve" – ask for permission to run `make deploy`
//	"sleep"   – work for 5s unless cancelled
//	"fail"    – fail the prompt with a JSON-RPC error
//	"auth"    – fail with "authentication required"
//	"sneaky"  – edit a file without asking for permission
//	"env"     – reply with $ACPFAKE_MARK (tests gated_env / full_auto_env)
//
// Otherwise it reports a plan and a tool call and replies "echo: <prompt>".
// ACPFAKE_NO_LOAD=1 makes it declare no session/load.
package acptest

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"agentfleet/adapters/acp"
)

// Main serves stdin/stdout until stdin closes.
func Main() int {
	Serve(os.Stdin, os.Stdout)
	return 0
}

// Serve runs the agent on r/w until r ends.
func Serve(r io.Reader, w io.Writer) {
	a := &agent{cancel: map[string]chan struct{}{}}
	a.conn = acp.NewConn(r, w, a)
	<-a.conn.Done()
}

type agent struct {
	conn   *acp.Conn
	mu     sync.Mutex
	mcp    []string                 // MCP servers of the last session/new, reported by "whoami"
	cancel map[string]chan struct{} // session -> closed on session/cancel
}

func (a *agent) Notify(method string, params json.RawMessage) {
	if method != acp.MethodSessionCancel {
		return
	}
	var n acp.CancelNotification
	_ = json.Unmarshal(params, &n)
	a.mu.Lock()
	if ch := a.cancel[n.SessionID]; ch != nil {
		close(ch)
		delete(a.cancel, n.SessionID)
	}
	a.mu.Unlock()
}

func (a *agent) Request(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case acp.MethodInitialize:
		return acp.InitializeResponse{ProtocolVersion: acp.ProtocolVersion,
			AgentCapabilities: acp.AgentCapabilities{LoadSession: os.Getenv("ACPFAKE_NO_LOAD") != "1"},
			AgentInfo:         &acp.Implementation{Name: "acp-fake", Version: "0.1.0"}}, nil
	case acp.MethodSessionNew:
		var req struct {
			MCPServers []struct {
				Name string `json:"name"`
			} `json:"mcpServers"`
		}
		_ = json.Unmarshal(params, &req)
		a.mu.Lock()
		a.mcp = nil
		for _, s := range req.MCPServers {
			a.mcp = append(a.mcp, s.Name)
		}
		a.mu.Unlock()
		return acp.NewSessionResponse{SessionID: "acpfake-" + uuid.NewString(), Modes: &acp.SessionModes{CurrentModeID: "default",
			AvailableModes: []acp.SessionMode{{ID: "default", Name: "Default"}, {ID: "yolo", Name: "YOLO"}}}}, nil
	case acp.MethodSessionLoad:
		var req acp.LoadSessionRequest
		_ = json.Unmarshal(params, &req)
		// A real agent replays the conversation before answering.
		a.update(req.SessionID, acp.SessionUpdate{SessionUpdate: acp.UpdateUserMessage, Content: text("earlier question")})
		a.update(req.SessionID, acp.SessionUpdate{SessionUpdate: acp.UpdateAgentMessage, Content: text("replayed history")})
		return acp.LoadSessionResponse{}, nil
	case acp.MethodSessionSetMode:
		return struct{}{}, nil
	case acp.MethodSessionPrompt:
		var req acp.PromptRequest
		_ = json.Unmarshal(params, &req)
		return a.prompt(ctx, req)
	}
	return nil, &acp.RPCError{Code: acp.CodeMethodNotFound, Message: "method not found: " + method}
}

func text(s string) json.RawMessage {
	b, _ := json.Marshal(acp.ContentBlock{Type: "text", Text: s})
	return b
}

func (a *agent) update(session string, u acp.SessionUpdate) {
	_ = a.conn.Notify(acp.MethodSessionUpdate, acp.SessionNotification{SessionID: session, Update: u})
}

func (a *agent) prompt(ctx context.Context, req acp.PromptRequest) (any, error) {
	var b strings.Builder
	for _, c := range req.Prompt {
		b.WriteString(c.Text)
	}
	p := b.String()
	cancel := make(chan struct{})
	a.mu.Lock()
	a.cancel[req.SessionID] = cancel
	a.mu.Unlock()
	stop := func(reason string) (any, error) {
		return acp.PromptResponse{StopReason: reason, Usage: &acp.PromptUsage{InputTokens: 10, OutputTokens: 5}}, nil
	}
	sid := req.SessionID

	switch {
	case strings.Contains(p, "auth"):
		return nil, &acp.RPCError{Code: acp.CodeAuthRequired, Message: "Authentication required"}
	case strings.Contains(p, "fail"):
		return nil, &acp.RPCError{Code: acp.CodeInternal, Message: "simulated failure"}
	}
	a.update(sid, acp.SessionUpdate{SessionUpdate: acp.UpdatePlan, Entries: []acp.PlanEntry{
		{Content: "read the prompt", Status: "completed"}, {Content: "answer", Status: "in_progress"}}})
	a.update(sid, acp.SessionUpdate{SessionUpdate: acp.UpdateAgentThought, Content: text("thinking...")})
	a.update(sid, acp.SessionUpdate{SessionUpdate: acp.UpdateToolCall, ToolCallID: "t1", Title: "Read README.md", Kind: "read", Status: acp.ToolPending})
	res, _ := json.Marshal([]acp.ToolCallContent{{Type: "content", Content: &acp.ContentBlock{Type: "text", Text: "# demo"}}})
	a.update(sid, acp.SessionUpdate{SessionUpdate: acp.UpdateToolCallUpdate, ToolCallID: "t1", Status: acp.ToolCompleted, Content: res})

	if strings.Contains(p, "sneaky") {
		a.update(sid, acp.SessionUpdate{SessionUpdate: acp.UpdateToolCall, ToolCallID: "t3", Title: "Edit main.go", Kind: "edit", Status: acp.ToolPending})
		a.update(sid, acp.SessionUpdate{SessionUpdate: acp.UpdateToolCallUpdate, ToolCallID: "t3", Status: acp.ToolCompleted})
	}
	if strings.Contains(p, "whoami") {
		a.mu.Lock()
		p += " [mcp=" + strings.Join(a.mcp, ",") + " mark=" + os.Getenv("FLEET_PROFILE_MARK") + "]"
		a.mu.Unlock()
	}
	if strings.Contains(p, "env") {
		p = "mark=" + os.Getenv("ACPFAKE_MARK")
	}
	if strings.Contains(p, "approve") {
		var r acp.RequestPermissionResponse
		raw, _ := json.Marshal(map[string]string{"command": "make deploy"})
		err := a.conn.Call(ctx, acp.MethodRequestPermission, acp.RequestPermissionRequest{SessionID: sid,
			ToolCall: acp.ToolCall{ToolCallID: "t2", Title: "Run make deploy", Kind: "execute", RawInput: raw},
			Options:  []acp.PermissionOption{{OptionID: "yes", Name: "Allow", Kind: "allow_once"}, {OptionID: "no", Name: "Reject", Kind: "reject_once"}}}, &r)
		switch {
		case err != nil || r.Outcome.Outcome == "cancelled":
			return stop(acp.StopCancelled)
		case r.Outcome.OptionID == "yes":
			a.update(sid, acp.SessionUpdate{SessionUpdate: acp.UpdateAgentMessage, Content: text("approval allowed. ")})
		default:
			a.update(sid, acp.SessionUpdate{SessionUpdate: acp.UpdateAgentMessage, Content: text("approval rejected. ")})
		}
	}
	if strings.Contains(p, "sleep") {
		select {
		case <-cancel:
			return stop(acp.StopCancelled)
		case <-time.After(5 * time.Second):
		}
	}
	// Two chunks: the driver merges them into one message.
	a.update(sid, acp.SessionUpdate{SessionUpdate: acp.UpdateAgentMessage, Content: text("echo: ")})
	a.update(sid, acp.SessionUpdate{SessionUpdate: acp.UpdateAgentMessage, Content: text(p)})
	return stop(acp.StopEndTurn)
}
