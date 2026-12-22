package adapters

import (
	"encoding/json"
	"sort"
	"strings"

	"agentfleet/proto"
)

// Helpers for drivers applying an agent profile (V0.8 design §5.2).

// WithInstructions puts the profile's instructions in front of a prompt,
// for agents without a system prompt option. Empty instructions leave the
// prompt as is.
func WithInstructions(p *proto.EffectiveProfile, prompt string) string {
	if p == nil || strings.TrimSpace(p.Body.Instructions) == "" {
		return prompt
	}
	return "Standing instructions for this task (from the operator):\n" + p.Body.Instructions +
		"\n\n---\n\n" + prompt
}

// ProfileModel is the profile's model unless the node's own agent_options
// set one: the machine's local policy has the last word.
func ProfileModel(spec TurnSpec) string {
	if m := spec.Options["model"]; m != "" {
		return m
	}
	if spec.Profile != nil {
		return spec.Profile.Body.Model
	}
	return ""
}

// ProfileSHA identifies the profile a long-lived agent process was started
// with; a change restarts it (env and MCP servers are fixed at start).
func ProfileSHA(spec TurnSpec) string {
	if spec.Profile == nil {
		return ""
	}
	return spec.Profile.SHA256
}

// MCPServerNames lists the profile's MCP servers in a stable order.
func MCPServerNames(p *proto.EffectiveProfile) []string {
	if p == nil {
		return nil
	}
	names := make([]string, 0, len(p.Body.MCPServers))
	for n := range p.Body.MCPServers {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// ClaudeMCPConfig renders MCP servers in the {"mcpServers": {...}} shape
// Claude Code's --mcp-config takes ("" when there are none).
func ClaudeMCPConfig(p *proto.EffectiveProfile) string {
	if p == nil || len(p.Body.MCPServers) == 0 {
		return ""
	}
	type server struct {
		Type    string            `json:"type"`
		Command string            `json:"command"`
		Args    []string          `json:"args"`
		Env     map[string]string `json:"env,omitempty"`
	}
	out := map[string]map[string]server{"mcpServers": {}}
	for name, s := range p.Body.MCPServers {
		args := s.Args
		if args == nil {
			args = []string{}
		}
		out["mcpServers"][name] = server{Type: "stdio", Command: s.Command, Args: args, Env: s.Env}
	}
	b, _ := json.Marshal(out)
	return string(b)
}
