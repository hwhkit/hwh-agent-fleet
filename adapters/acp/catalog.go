package acp

import (
	"agentfleet/adapters"
	"agentfleet/proto"
)

// Catalog is the built-in list of ACP agents (design §4.5). A node offers
// one only when its command is installed and answers the ACP handshake, so
// a wrong or outdated switch here makes the agent "not usable" in
// `fleet-daemon doctor` rather than breaking tasks. A node can override any
// entry by defining the same kind in policy.json "agents".
//
// Switches checked against each project's documentation on 2026-12-22:
// gemini --acp (geminicli.com/docs/cli/acp-mode), qwen --acp (qwen-code
// docs, Zed integration), opencode acp (opencode.ai/docs/cli/acp). goose acp
// could not be confirmed (its ACP page was gone); the handshake decides.
// The compatibility check (round 5) confirms them per installed version.
func Catalog() []adapters.AgentSpec {
	return []adapters.AgentSpec{
		{Kind: "gemini_cli", Name: "Gemini CLI", Driver: proto.DriverACP, Command: "gemini",
			Args: []string{"--acp"}, Version: []string{"--version"}},
		{Kind: "qwen_code", Name: "Qwen Code", Driver: proto.DriverACP, Command: "qwen",
			Args: []string{"--acp"}, Version: []string{"--version"}},
		// OpenCode allows edits and commands without asking by default:
		// gated sessions switch its permissions to "ask" (verified with
		// 1.19.6: it then sends session/request_permission).
		{Kind: "opencode", Name: "OpenCode", Driver: proto.DriverACP, Command: "opencode",
			Args: []string{"acp"}, Version: []string{"--version"}, Login: []string{"auth", "login"},
			GatedEnv: []string{`OPENCODE_CONFIG_CONTENT={"permission":{"edit":"ask","bash":"ask","webfetch":"ask"}}`}},
		// GOOSE_MODE: approve asks before every tool, auto runs freely.
		{Kind: "goose", Name: "Goose", Driver: proto.DriverACP, Command: "goose",
			Args: []string{"acp"}, Version: []string{"--version"}, Login: []string{"configure"},
			GatedEnv: []string{"GOOSE_MODE=approve"}, FullAutoEnv: []string{"GOOSE_MODE=auto"}},
	}
}
