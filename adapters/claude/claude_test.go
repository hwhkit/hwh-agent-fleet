package claude

import (
	"strings"
	"testing"

	"agentfleet/adapters"
	"agentfleet/proto"
)

type recSink struct {
	kinds  []proto.EventKind
	bodies []any
}

func (r *recSink) Emit(k proto.EventKind, b any) error {
	r.kinds, r.bodies = append(r.kinds, k), append(r.bodies, b)
	return nil
}

// Shapes captured from Claude Code 2.1.302 (`-p --output-format stream-json --verbose`).
const transcript = `{"type":"system","subtype":"init","cwd":"/w","session_id":"c31b84bc-592b-437f-b640-2a09a92fbc81","tools":["Bash"]}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"I'll create the file."},{"type":"tool_use","id":"t1","name":"Write","input":{"file_path":"hello.txt","content":"hi"}}]},"session_id":"c31b84bc-592b-437f-b640-2a09a92fbc81"}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t2","name":"TodoWrite","input":{"todos":[{"content":"write file","status":"completed","activeForm":"x"},{"content":"reply","status":"in_progress","activeForm":"y"}]}}]}}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"File created"}]}}
not json at all
{"type":"result","subtype":"success","is_error":false,"result":"done","num_turns":2,"session_id":"c31b84bc-592b-437f-b640-2a09a92fbc81","total_cost_usd":0.0123,"usage":{"input_tokens":120,"output_tokens":30},"permission_denials":[]}
`

func TestParseTranscript(t *testing.T) {
	s := &recSink{}
	p := newParser("turn_1", s)
	if err := p.consume(strings.NewReader(transcript)); err != nil {
		t.Fatal(err)
	}
	res := p.result()
	if !p.gotResult || res.Outcome != proto.OutcomeSuccess || res.Summary != "done" {
		t.Fatalf("result: %+v", res)
	}
	if res.NativeSessionID != "c31b84bc-592b-437f-b640-2a09a92fbc81" {
		t.Fatalf("native id: %s", res.NativeSessionID)
	}
	if res.Usage == nil || res.Usage.InputTokens != 120 || res.Usage.CostUSD != 0.0123 {
		t.Fatalf("usage: %+v", res.Usage)
	}
	want := []proto.EventKind{proto.EvtSessionMessage, proto.EvtSessionMessage, proto.EvtPlanUpdate, proto.EvtSessionMessage}
	if len(s.kinds) != len(want) {
		t.Fatalf("events: %v", s.kinds)
	}
	for i := range want {
		if s.kinds[i] != want[i] {
			t.Fatalf("event %d: %s want %s", i, s.kinds[i], want[i])
		}
	}
	if tool := s.bodies[1].(proto.SessionMessageBody); tool.Tool != "Write" || tool.Text != "hello.txt" {
		t.Fatalf("tool summary: %+v", tool)
	}
	plan := s.bodies[2].(proto.PlanUpdateBody)
	if plan.Items[0].Status != proto.PlanDone || plan.Items[1].Status != proto.PlanInProgress {
		t.Fatalf("plan: %+v", plan)
	}
}

// Observed on an expired login: subtype "success" but is_error true.
func TestErrorResultDespiteSuccessSubtype(t *testing.T) {
	p := newParser("turn_1", &recSink{})
	p.line([]byte(`{"type":"result","subtype":"success","is_error":true,"result":"Failed to authenticate: OAuth session expired","permission_denials":[]}`))
	if res := p.result(); res.Outcome != proto.OutcomeError {
		t.Fatalf("want error outcome, got %+v", res)
	}
}

func TestDenialsInSummary(t *testing.T) {
	p := newParser("turn_1", &recSink{})
	p.line([]byte(`{"type":"result","is_error":false,"result":"partial","permission_denials":[{"tool_name":"Bash"}]}`))
	if res := p.result(); !strings.Contains(res.Summary, "1 个工具调用") {
		t.Fatalf("summary: %q", res.Summary)
	}
}

func TestTurnArgs(t *testing.T) {
	first := TurnArgs(adapters.TurnSpec{Autonomy: proto.AutonomyFullAuto}, "u1", true, "")
	if !contains(first, "--session-id") || !contains(first, "auto") || !contains(first, "none") {
		t.Fatalf("first turn args: %v", first)
	}
	next := TurnArgs(adapters.TurnSpec{Autonomy: proto.AutonomyGated, Options: map[string]string{"allowed_tools": "Read,Grep"}}, "u1", false, "")
	if !contains(next, "--resume") || !contains(next, "none") || !contains(next, "Read,Grep") {
		t.Fatalf("follow-up args: %v", next)
	}
	bridged := TurnArgs(adapters.TurnSpec{Autonomy: proto.AutonomyGated}, "u1", false, `{"mcpServers":{}}`)
	if !contains(bridged, "--permission-prompt-tool") || !contains(bridged, PromptTool) || !contains(bridged, "host") ||
		contains(bridged, "none") || !contains(bridged, `{"mcpServers":{}}`) {
		t.Fatalf("gated args with approval bridge: %v", bridged)
	}
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func TestParseAuthStatus(t *testing.T) {
	for _, c := range []struct {
		out  string
		want string
	}{
		{`{"loggedIn": false, "authMethod": "none"}`, "false"},
		{`{"loggedIn": true, "authMethod": "claude.ai"}`, "true"},
		{`{"authMethod": "none"}`, "unknown"},
		{"error: unknown command 'auth'", "unknown"},
		{"", "unknown"},
	} {
		got := "unknown"
		if v := parseAuthStatus([]byte(c.out)); v != nil {
			got = map[bool]string{true: "true", false: "false"}[*v]
		}
		if got != c.want {
			t.Errorf("parseAuthStatus(%q) = %s, want %s", c.out, got, c.want)
		}
	}
}
