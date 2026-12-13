// Package fake is a deterministic adapter for tests and demos. It is only
// registered when imported. Prompt keywords drive its behaviour:
//
//	"sleep"   – work for up to 5s (interruptible)
//	"fail"    – end the turn with an error
//	"approve" – in gated mode, request an approval and wait for the decision
package fake

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"

	"agentfleet/adapters"
	"agentfleet/proto"
)

const Kind proto.AgentKind = "fake"

func init() { adapters.Register(Adapter{}) }

type Adapter struct{}

func (Adapter) Kind() proto.AgentKind { return Kind }

func (Adapter) Capabilities() adapters.Capabilities {
	return adapters.Capabilities{Resume: true, Interrupt: true, Approvals: adapters.ApprovalsNative,
		StructuredOutput: true, PlanUpdates: true, Observe: true}
}

// Detect only advertises the fake agent when AGENT_FLEET_FAKE=1, so production
// nodes never offer it to the hub even though the binary contains it.
func (Adapter) Detect(context.Context) (*proto.AgentInstall, error) {
	if os.Getenv("AGENT_FLEET_FAKE") != "1" {
		return nil, adapters.ErrUnsupported
	}
	return &proto.AgentInstall{Kind: Kind, Version: "1.0.0", Path: "builtin"}, nil
}

// Discover returns the sessions listed in the JSON file named by
// AGENT_FLEET_FAKE_OBSERVED (tests use it to simulate passive observation).
func (Adapter) Discover(context.Context) ([]proto.ObservedSession, error) {
	path := os.Getenv("AGENT_FLEET_FAKE_OBSERVED")
	if os.Getenv("AGENT_FLEET_FAKE") != "1" || path == "" {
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

	if strings.Contains(spec.Prompt, "approve") && spec.Autonomy == proto.AutonomyGated {
		id := proto.NewID(proto.PrefixApproval)
		_ = sink.Emit(proto.EvtApprovalRequested, proto.ApprovalRequestedBody{ApprovalID: id, TurnID: spec.TurnID,
			Tool: "Bash", Summary: "run `make deploy`"})
		select {
		case c := <-ctl:
			if c.Interrupt {
				res.Outcome, res.Summary = proto.OutcomeInterrupted, "interrupted while awaiting approval"
				return res, nil
			}
			_ = sink.Emit(proto.EvtSessionMessage, proto.SessionMessageBody{TurnID: spec.TurnID, Role: proto.RoleTool,
				Tool: "Bash", Text: "approval " + string(c.Decision)})
		case <-ctx.Done():
			return res, ctx.Err()
		}
	}
	if strings.Contains(spec.Prompt, "sleep") {
		select {
		case c := <-ctl:
			if c.Interrupt {
				res.Outcome, res.Summary = proto.OutcomeInterrupted, "interrupted"
				return res, nil
			}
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
	_ = sink.Emit(proto.EvtSessionMessage, proto.SessionMessageBody{TurnID: spec.TurnID, Role: proto.RoleAssistant, Text: reply})
	res.Outcome, res.Summary = proto.OutcomeSuccess, reply
	return res, nil
}
