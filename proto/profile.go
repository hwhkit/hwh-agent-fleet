package proto

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Agent profiles (V0.8 design §5.2): agent configuration edited once on the
// hub and applied by machine group, project, goal or dispatch. Drivers turn
// it into launch arguments; the machine's own agent configuration is never
// modified. Profiles carry no credentials (those come with §5.3).

// AgentProfile is one named, versioned profile. AgentKind "" applies to
// every agent; otherwise only to that kind.
type AgentProfile struct {
	ID          string              `json:"id"`
	Name        string              `json:"name"`
	AgentKind   AgentKind           `json:"agent_kind,omitempty"`
	Version     int                 `json:"version"`
	Body        ProfileBody         `json:"body"`
	Assignments []ProfileAssignment `json:"assignments"`
	Archived    bool                `json:"archived"`
	CreatedAt   time.Time           `json:"created_at"`
	UpdatedAt   time.Time           `json:"updated_at"`
}

// ProfileBody is driver-neutral; each driver applies what it can.
type ProfileBody struct {
	Model string `json:"model,omitempty"`
	// Instructions are appended to the agent's system prompt (Claude Code)
	// or put in front of the first prompt of a session (other agents).
	Instructions string `json:"instructions,omitempty"`
	// MCPServers are extra MCP servers for the agent (Claude Code, ACP).
	MCPServers map[string]MCPServer `json:"mcp_servers,omitempty"`
	// Env is added to the agent's environment (still subject to the node's
	// env_deny).
	Env map[string]string `json:"env,omitempty"`
	// Plugins are plugin directories on the node (Claude Code --plugin-dir).
	Plugins []string `json:"plugins,omitempty"`
	// IsolateUserConfig ignores the user's own global agent configuration
	// on the machine, so every machine behaves the same (Claude Code:
	// --setting-sources project,local and --strict-mcp-config).
	IsolateUserConfig bool `json:"isolate_user_config,omitempty"`
	// Secrets name hub-stored secrets the agent gets as environment
	// variables of the same name (design §5.3). Only the names travel in
	// commands; values are fetched online at the start of each turn.
	Secrets []string `json:"secrets,omitempty"`
}

// MCPServer is a stdio MCP server.
type MCPServer struct {
	Command string            `json:"command"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
}

// Profile scopes, from the least to the most specific.
const (
	ScopeDefault      = "default"
	ScopeMachineGroup = "machine_group"
	ScopeProject      = "project"
	ScopeGoalGroup    = "goal_group"
)

// ProfileAssignment applies a profile to a scope (scope_id "" for default).
type ProfileAssignment struct {
	Scope   string `json:"scope"`
	ScopeID string `json:"scope_id,omitempty"`
}

// ProfileLayer is one contribution to an effective profile, in order.
type ProfileLayer struct {
	Source string      // e.g. "prof_x@3" or "project:proj_y"
	Body   ProfileBody // instructions-only for project / goal text
}

// EffectiveProfile is what a turn runs with: the merged layers, carried in
// session.start / session.send (capability cmd.profile). Sources name the
// profile versions it came from; SHA256 identifies the content.
type EffectiveProfile struct {
	Sources []string    `json:"sources"`
	SHA256  string      `json:"sha256"`
	Body    ProfileBody `json:"body"`
}

// Label is how the console and the conversation name it: "名称 v3" for one
// profile, else the sources.
func (e *EffectiveProfile) Label() string {
	if e == nil {
		return ""
	}
	return strings.Join(e.Sources, " + ")
}

// MergeProfiles combines layers from the least to the most specific: later
// scalars win, maps merge by key, plugins add up, instructions are joined
// in order. Nil when nothing applies.
func MergeProfiles(layers []ProfileLayer) *EffectiveProfile {
	if len(layers) == 0 {
		return nil
	}
	out := &EffectiveProfile{}
	var instr []string
	seenPlugin, seenSecret := map[string]bool{}, map[string]bool{}
	for _, l := range layers {
		b := l.Body
		out.Sources = append(out.Sources, l.Source)
		if b.Model != "" {
			out.Body.Model = b.Model
		}
		if s := strings.TrimSpace(b.Instructions); s != "" {
			instr = append(instr, s)
		}
		for k, v := range b.MCPServers {
			if out.Body.MCPServers == nil {
				out.Body.MCPServers = map[string]MCPServer{}
			}
			out.Body.MCPServers[k] = v
		}
		for k, v := range b.Env {
			if out.Body.Env == nil {
				out.Body.Env = map[string]string{}
			}
			out.Body.Env[k] = v
		}
		for _, p := range b.Plugins {
			if !seenPlugin[p] {
				seenPlugin[p] = true
				out.Body.Plugins = append(out.Body.Plugins, p)
			}
		}
		if b.IsolateUserConfig {
			out.Body.IsolateUserConfig = true
		}
		for _, n := range b.Secrets {
			if !seenSecret[n] {
				seenSecret[n] = true
				out.Body.Secrets = append(out.Body.Secrets, n)
			}
		}
	}
	out.Body.Instructions = strings.Join(instr, "\n\n")
	b, _ := json.Marshal(out.Body) // maps marshal in key order: stable
	sum := sha256.Sum256(b)
	out.SHA256 = hex.EncodeToString(sum[:])
	return out
}

var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// MaxProfileBytes bounds a profile body (it travels in every turn command).
const MaxProfileBytes = 64 << 10

// Validate checks a profile body before it is stored.
func (b ProfileBody) Validate() error {
	for k := range b.Env {
		if !envNameRE.MatchString(k) {
			return fmt.Errorf("env: %q is not a valid variable name", k)
		}
	}
	names := make([]string, 0, len(b.MCPServers))
	for k := range b.MCPServers {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		if strings.TrimSpace(k) == "" || strings.TrimSpace(b.MCPServers[k].Command) == "" {
			return fmt.Errorf("mcp_servers: %q needs a name and a command", k)
		}
	}
	for _, p := range b.Plugins {
		if strings.TrimSpace(p) == "" {
			return fmt.Errorf("plugins: empty path")
		}
	}
	for _, n := range b.Secrets {
		if !envNameRE.MatchString(n) {
			return fmt.Errorf("secrets: %q is not a valid variable name", n)
		}
	}
	if raw, _ := json.Marshal(b); len(raw) > MaxProfileBytes {
		return fmt.Errorf("profile is %d bytes; the limit is %d", len(raw), MaxProfileBytes)
	}
	return nil
}

// CreateProfileRequest is POST /v1/api/profiles.
type CreateProfileRequest struct {
	Name        string              `json:"name"`
	AgentKind   AgentKind           `json:"agent_kind,omitempty"`
	Body        ProfileBody         `json:"body"`
	Assignments []ProfileAssignment `json:"assignments,omitempty"`
}

// UpdateProfileRequest is PATCH /v1/api/profiles/{id}. A new body bumps the
// version; the next turn of every session it applies to uses it.
type UpdateProfileRequest struct {
	Name        *string              `json:"name,omitempty"`
	AgentKind   *AgentKind           `json:"agent_kind,omitempty"`
	Body        *ProfileBody         `json:"body,omitempty"`
	Assignments *[]ProfileAssignment `json:"assignments,omitempty"`
	Archived    *bool                `json:"archived,omitempty"`
}

// Secret is the console's view of a hub-stored secret: never its value.
type Secret struct {
	Name      string    `json:"name"`
	UpdatedAt time.Time `json:"updated_at"`
	UpdatedBy string    `json:"updated_by"`
}

// SetSecretRequest is PUT /v1/api/secrets/{name}: write-only.
type SetSecretRequest struct {
	Value string `json:"value"`
}

// ValidSecretName: secrets are environment variables.
func ValidSecretName(n string) bool { return envNameRE.MatchString(n) }

// HandoffRequest is POST /v1/api/sessions/{id}/handoff (design §7.3): a new
// session on another machine and/or agent, opened with a handoff package
// built from this one. Empty node / agent keep the source's.
type HandoffRequest struct {
	NodeID      string    `json:"node_id,omitempty"`
	AgentKind   AgentKind `json:"agent_kind,omitempty"`
	Instruction string    `json:"instruction"`
	Autonomy    Autonomy  `json:"autonomy,omitempty"`
}
