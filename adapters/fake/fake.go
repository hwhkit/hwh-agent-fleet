// Package fake is a deterministic adapter for tests and demos. It is only
// registered when imported. Prompt keywords drive its behaviour:
//
//	"sleep"   – work for up to 5s (interruptible)
//	"fail"    – end the turn with an error
//	"approve" – in gated mode, request an approval and wait for the decision
//	            (suspends after AGENT_FLEET_FAKE_APPROVAL_WINDOW, if set)
//
// The package also registers the "fake" driver, so node policy can define
// more fake agents (tests use it for a full_auto-only agent):
//
//	"agents": [{"kind": "fake_auto", "driver": "fake", "max_autonomy": "full_auto"}]
//
// Spec args "no_resume" and "no_interrupt" drop those capabilities.
package fake

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"agentfleet/adapters"
	"agentfleet/proto"
)

const Kind proto.AgentKind = "fake"

func init() {
	adapters.Register(Adapter{})
	adapters.RegisterDriver("fake", func(s adapters.AgentSpec) (adapters.Adapter, error) {
		a := Adapter{kind: s.Kind}
		for _, arg := range s.Args {
			switch arg {
			case "no_resume":
				a.noResume = true
			case "no_interrupt":
				a.noInterrupt = true
			}
		}
		return a, nil
	})
}

// Adapter is the fake agent; kind is set when built from a spec.
type Adapter struct {
	kind                  proto.AgentKind
	noResume, noInterrupt bool
}

func (a Adapter) Kind() proto.AgentKind {
	if a.kind != "" {
		return a.kind
	}
	return Kind
}

// Login (tests): with AGENT_FLEET_FAKE_LOGIN set to a program, the fake
// reports that program as its executable and "login-fake" as its login
// command; the program marks the fake as logged in by creating the file
// AGENT_FLEET_FAKE_LOGIN_FILE, which Detect then reports.
func (Adapter) Info() adapters.Info {
	info := adapters.Info{Name: "Fake"}
	if os.Getenv("AGENT_FLEET_FAKE_LOGIN") != "" {
		info.Login = []string{"login-fake"}
	}
	return info
}

func (a Adapter) Capabilities() adapters.Capabilities {
	return adapters.Capabilities{Resume: !a.noResume, Interrupt: !a.noInterrupt, Approvals: adapters.ApprovalsNative,
		StructuredOutput: true, PlanUpdates: true, Observe: a.kind == ""} // spec-built ones do not observe
}

// Detect only advertises the fake agent when AGENT_FLEET_FAKE=1, so production
// nodes never offer it to the hub even though the binary contains it.
func (a Adapter) Detect(context.Context) (*proto.AgentInstall, error) {
	if os.Getenv("AGENT_FLEET_FAKE") != "1" {
		return nil, adapters.ErrUnsupported
	}
	inst := &proto.AgentInstall{Kind: a.Kind(), Version: "1.0.0", Path: "builtin"}
	// AGENT_FLEET_FAKE_LOGGED_IN=0/1 simulates the agent's login state.
	if v := os.Getenv("AGENT_FLEET_FAKE_LOGGED_IN"); v != "" {
		in := v == "1"
		inst.LoggedIn = &in
	}
	if p := os.Getenv("AGENT_FLEET_FAKE_LOGIN"); p != "" && a.kind == "" {
		inst.Path = p // the login wizard runs "<p> login-fake"
		if f := os.Getenv("AGENT_FLEET_FAKE_LOGIN_FILE"); f != "" {
			_, err := os.Stat(f)
			in := err == nil
			inst.LoggedIn = &in
		}
	}
	return inst, nil
}

// Discover returns the sessions listed in the JSON file named by
// AGENT_FLEET_FAKE_OBSERVED (tests use it to simulate passive observation).
func (a Adapter) Discover(context.Context) ([]proto.ObservedSession, error) {
	path := os.Getenv("AGENT_FLEET_FAKE_OBSERVED")
	if os.Getenv("AGENT_FLEET_FAKE") != "1" || path == "" || a.kind != "" {
		return nil, adapters.ErrUnsupported
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, nil
	}
	var list []proto.ObservedSession
	return list, json.Unmarshal(b, &list)
}

func (Adapter) RunTurn(ctx context.Context, spec adapters.TurnSpec, sink adapters.EventSink, ctl <-chan adapters.Control) (adapters.TurnResult, error) {
	native := spec.NativeSessionID
	if native == "" {
		native = uuid.NewString()
	}
	res := adapters.TurnResult{NativeSessionID: native, Usage: &proto.Usage{InputTokens: 10, OutputTokens: 5}}
	_ = sink.Emit(proto.EvtPlanUpdate, proto.PlanUpdateBody{Items: []proto.PlanItem{
		{Text: "read prompt", Status: proto.PlanDone}, {Text: "respond", Status: proto.PlanInProgress}}})

	gate := adapters.NewGate(ctx, sink, spec.TurnID, approvalWindow(), ctl)
	if strings.Contains(spec.Prompt, "approve") && spec.Autonomy == proto.AutonomyGated {
		v := gate.Ask(ctx, "Bash", "run `make deploy`", "")
		if v.Suspended { // two-phase: no agent "process" while waiting
			v = gate.Await(ctx, v.ApprovalID)
			if !v.Interrupted {
				_ = sink.Emit(proto.EvtSessionMessage, proto.SessionMessageBody{TurnID: spec.TurnID, Role: proto.RoleSystem,
					Text: "resumed after suspended approval"})
			}
		}
		if v.Interrupted {
			res.Outcome, res.Summary = proto.OutcomeInterrupted, "interrupted while awaiting approval"
			return res, nil
		}
		_ = sink.Emit(proto.EvtSessionMessage, proto.SessionMessageBody{TurnID: spec.TurnID, Role: proto.RoleTool,
			Tool: "Bash", Text: "approval " + string(v.Decision) + noteSuffix(v.Note)})
	}
	if strings.Contains(spec.Prompt, "sleep") {
		select {
		case <-gate.Interrupted():
			res.Outcome, res.Summary = proto.OutcomeInterrupted, "interrupted"
			return res, nil
		case <-time.After(5 * time.Second):
		case <-ctx.Done():
			return res, ctx.Err()
		}
	}
	if strings.Contains(spec.Prompt, "fail") {
		res.Outcome, res.Summary = proto.OutcomeError, "simulated failure"
		return res, nil
	}
	reply := "echo: " + spec.Prompt
	if strings.Contains(spec.Prompt, "whoami") { // V0.8: what the agent profile handed over
		model, instr := "", ""
		if spec.Profile != nil {
			model, instr = spec.Profile.Body.Model, spec.Profile.Body.Instructions
		}
		reply += fmt.Sprintf(" [model=%s instructions=%q mark=%s admin_token=%s]", model, instr,
			envOf(spec.Env, "FLEET_PROFILE_MARK"), envOf(spec.Env, "FLEET_ADMIN_TOKEN"))
		if v := envOf(spec.Env, "FLEET_TEST_SECRET"); v != "" { // proves delivery without echoing it
			sum := sha256.Sum256([]byte(v))
			reply += fmt.Sprintf(" [secret=%d:%x]", len(v), sum[:4])
		}
	}
	_ = sink.Emit(proto.EvtSessionMessage, proto.SessionMessageBody{TurnID: spec.TurnID, Role: proto.RoleAssistant, Text: reply})
	res.Outcome, res.Summary = proto.OutcomeSuccess, reply
	return res, nil
}

func envOf(env []string, name string) string {
	v := ""
	for _, kv := range env {
		if k, val, ok := strings.Cut(kv, "="); ok && k == name {
			v = val
		}
	}
	return v
}

// approvalWindow is the hot window; AGENT_FLEET_FAKE_APPROVAL_WINDOW lets
// tests exercise suspension. Default: wait forever.
func approvalWindow() time.Duration {
	d, _ := time.ParseDuration(os.Getenv("AGENT_FLEET_FAKE_APPROVAL_WINDOW"))
	return d
}

func noteSuffix(n string) string {
	if n == "" {
		return ""
	}
	return " (note: " + n + ")"
}

// Transcript serves "<role>: <text>" lines from <native id>.transcript next
// to the AGENT_FLEET_FAKE_OBSERVED file (V0.5 tests).
func (Adapter) Transcript(_ context.Context, nativeID string, from int64, max int) ([]proto.ObservedMessage, int64, error) {
	path := os.Getenv("AGENT_FLEET_FAKE_OBSERVED")
	if path == "" {
		return nil, from, adapters.ErrUnsupported
	}
	b, err := os.ReadFile(filepath.Join(filepath.Dir(path), nativeID+".transcript"))
	if err != nil || int64(len(b)) < from {
		return nil, from, nil
	}
	var out []proto.ObservedMessage
	pos := from
	for len(out) < max {
		i := bytes.IndexByte(b[pos:], '\n')
		if i < 0 {
			break
		}
		role, text, _ := strings.Cut(string(b[pos:pos+int64(i)]), ": ")
		out = append(out, proto.ObservedMessage{Offset: pos, Role: proto.MessageRole(role), Text: text})
		pos += int64(i) + 1
	}
	return out, pos, nil
}
