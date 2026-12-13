package codex

import (
	"strings"
	"testing"

	"agentfleet/adapters"
	"agentfleet/proto"
)

type rec struct {
	kinds  []proto.EventKind
	bodies []any
}

func (r *rec) Emit(k proto.EventKind, b any) error {
	r.kinds = append(r.kinds, k)
	r.bodies = append(r.bodies, b)
	return nil
}

func TestTurnArgs(t *testing.T) {
	got := strings.Join(TurnArgs(adapters.TurnSpec{Autonomy: proto.AutonomyFullAuto}), " ")
	if got != "exec --json --skip-git-repo-check --full-auto -" {
		t.Fatalf("first turn: %s", got)
	}
	got = strings.Join(TurnArgs(adapters.TurnSpec{Autonomy: proto.AutonomyGated, NativeSessionID: "th_1",
		Options: map[string]string{"model": "gpt-5-codex"}}), " ")
	if got != "exec --json --skip-git-repo-check --sandbox read-only -m gpt-5-codex resume th_1 -" {
		t.Fatalf("resume: %s", got)
	}
}

const transcript = `{"type":"thread.started","thread_id":"0199a213-81c0-7800-8aa1-bbab2a035a53"}
{"type":"turn.started"}
{"type":"item.completed","item":{"id":"item_0","type":"reasoning","text":"**Planning**"}}
{"type":"item.started","item":{"id":"item_1","type":"todo_list","items":[{"text":"read code","completed":true},{"text":"fix bug","completed":false},{"text":"test","completed":false}]}}
{"type":"item.completed","item":{"id":"item_2","type":"command_execution","command":"bash -lc ls","aggregated_output":"README.md\n","exit_code":0,"status":"completed"}}
{"type":"item.completed","item":{"id":"item_3","type":"file_change","changes":[{"path":"main.go","kind":"update"}],"status":"completed"}}
{"type":"item.completed","item":{"id":"item_4","type":"agent_message","text":"Fixed the bug in main.go."}}
not json at all
{"type":"turn.completed","usage":{"input_tokens":24763,"cached_input_tokens":24448,"output_tokens":122}}
`

func TestParser(t *testing.T) {
	r := &rec{}
	p := NewParser("turn_1", r)
	if err := p.Consume(strings.NewReader(transcript)); err != nil {
		t.Fatal(err)
	}
	res := p.Result()
	if !p.Done || res.Outcome != proto.OutcomeSuccess || res.Summary != "Fixed the bug in main.go." ||
		res.NativeSessionID != "0199a213-81c0-7800-8aa1-bbab2a035a53" {
		t.Fatalf("result: %+v", res)
	}
	if res.Usage == nil || res.Usage.InputTokens != 24763+24448 || res.Usage.OutputTokens != 122 {
		t.Fatalf("usage: %+v", res.Usage)
	}
	plan, ok := r.bodies[0].(proto.PlanUpdateBody)
	if !ok || len(plan.Items) != 3 || plan.Items[0].Status != proto.PlanDone || plan.Items[1].Status != proto.PlanInProgress ||
		plan.Items[2].Status != proto.PlanPending {
		t.Fatalf("plan: %+v", r.bodies[0])
	}
	var tools []string
	for _, b := range r.bodies {
		if m, ok := b.(proto.SessionMessageBody); ok {
			if m.TurnID != "turn_1" {
				t.Fatalf("turn id missing: %+v", m)
			}
			tools = append(tools, m.Tool+":"+m.Text)
		}
	}
	want := "shell:bash -lc ls|result:README.md\n|edit:update main.go|:Fixed the bug in main.go."
	if strings.Join(tools, "|") != want {
		t.Fatalf("messages:\n%q\nwant\n%q", strings.Join(tools, "|"), want)
	}
}

func TestParserFailure(t *testing.T) {
	p := NewParser("turn_1", &rec{})
	p.Line([]byte(`{"type":"thread.started","thread_id":"th"}`))
	p.Line([]byte(`{"type":"turn.failed","error":{"message":"stream disconnected"}}`))
	res := p.Result()
	if !p.Done || res.Outcome != proto.OutcomeError || !strings.Contains(res.Summary, "stream disconnected") {
		t.Fatalf("%+v", res)
	}
}
