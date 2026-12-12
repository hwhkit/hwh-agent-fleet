// Package claude adapts Claude Code via its headless stream-json interface.
// Flag mapping (to be verified against the installed CLI in M1):
//
//	claude -p <prompt> --output-format stream-json --verbose [--resume <id>]
//	full_auto: --permission-mode acceptEdits (+ policy-allowed tools)
//	gated:     --permission-prompt-tool <runner-provided MCP tool>
package claude

import (
	"context"
	"os/exec"
	"strings"

	"agentfleet/adapters"
	"agentfleet/proto"
)

func init() { adapters.Register(&Adapter{}) }

type Adapter struct{}

func (*Adapter) Kind() proto.AgentKind { return proto.AgentClaudeCode }

func (*Adapter) Capabilities() adapters.Capabilities {
	return adapters.Capabilities{Resume: true, Interrupt: true, Approvals: adapters.ApprovalsNative,
		StructuredOutput: true, PlanUpdates: true, Usage: true, Observe: true, Interactive: true}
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

// TurnArgs builds the CLI arguments for one turn.
func TurnArgs(spec adapters.TurnSpec) []string {
	args := []string{"-p", spec.Prompt, "--output-format", "stream-json", "--verbose"}
	if spec.NativeSessionID != "" {
		args = append(args, "--resume", spec.NativeSessionID)
	}
	if spec.Autonomy == proto.AutonomyFullAuto {
		args = append(args, "--permission-mode", "acceptEdits")
	}
	return args
}

// RunTurn: TODO(M1) spawn with TurnArgs in spec.Workdir, parse stream-json
// lines into session.message / plan.update / turn.completed, honour ctl.
func (*Adapter) RunTurn(context.Context, adapters.TurnSpec, adapters.EventSink, <-chan adapters.Control) (adapters.TurnResult, error) {
	return adapters.TurnResult{}, adapters.ErrUnsupported
}

// Discover: TODO(M2) read ~/.claude/projects/*/*.jsonl (read-only).
func (*Adapter) Discover(context.Context) ([]proto.ObservedSession, error) {
	return nil, adapters.ErrUnsupported
}
