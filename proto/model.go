package proto

import (
	"regexp"
	"time"
)

// AgentKind is layer 3 of the five-layer model. It is an open string (V0.8):
// besides the constants below, nodes may report agents from the built-in
// catalog or from definitions in their local policy.
type AgentKind string

var agentKindRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// ValidAgentKind checks the format only: lowercase letters, digits and
// underscores, starting with a letter, at most 32 characters.
func ValidAgentKind(k AgentKind) bool { return agentKindRE.MatchString(string(k)) }

const (
	AgentClaudeCode      AgentKind = "claude_code"
	AgentCodex           AgentKind = "codex"
	AgentZcode           AgentKind = "zcode"
	AgentDeepSeekHarness AgentKind = "deepseek_harness"
	AgentPTY             AgentKind = "pty"
)

// Autonomy is the per-session autonomy level.
type Autonomy string

const (
	AutonomyFullAuto Autonomy = "full_auto" // run to completion, auto-approve within policy
	AutonomyGated    Autonomy = "gated"     // pause at approvals, surface in inbox
)

// DefaultAutonomy applies when nothing in the override chain sets one.
const DefaultAutonomy = AutonomyGated

// ResolveAutonomy applies session > goal group > project > default, capped by node policy.
func ResolveAutonomy(session, goal, project, nodeMax Autonomy) Autonomy {
	a := DefaultAutonomy
	for _, c := range []Autonomy{project, goal, session} {
		if c != "" {
			a = c
		}
	}
	if nodeMax == AutonomyGated {
		a = AutonomyGated
	}
	return a
}

type SessionOrigin string

const (
	OriginManaged  SessionOrigin = "managed"
	OriginObserved SessionOrigin = "observed"
)

type WorkdirMode string

const (
	WorkdirInPlace  WorkdirMode = "in_place"
	WorkdirWorktree WorkdirMode = "worktree" // external dir under daemon data dir
)

// Node is a managed machine.
type Node struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	Hostname      string            `json:"hostname"`
	OS            string            `json:"os"` // linux | darwin | windows
	Arch          string            `json:"arch"`
	PublicKey     string            `json:"public_key"` // base64url ed25519
	DaemonVersion string            `json:"daemon_version"`
	ProtoVersion  int               `json:"proto_version"`
	Labels        map[string]string `json:"labels,omitempty"`
	AdminState    NodeAdminState    `json:"admin_state"`
	Presence      NodePresence      `json:"presence"`
	LastSeenAt    *time.Time        `json:"last_seen_at,omitempty"`
	Resources     *Resources        `json:"resources,omitempty"`
	Agents        []AgentInstall    `json:"agents,omitempty"`
	Capabilities  []Capability      `json:"capabilities,omitempty"`
	EnrolledAt    time.Time         `json:"enrolled_at"`
}

type Resources struct {
	CPUs     int     `json:"cpus"`
	Load1    float64 `json:"load1"`
	MemTotal uint64  `json:"mem_total"`
	MemFree  uint64  `json:"mem_free"`
	DiskFree uint64  `json:"disk_free"`
}

// Agent drivers (V0.8): how a node talks to an agent.
const (
	DriverNative = "native" // a dedicated adapter (Claude Code, Codex, ...)
	DriverACP    = "acp"    // Agent Client Protocol over stdio
	DriverCLI    = "cli"    // one-shot command line template
)

// Agent capabilities reported in AgentInstall.Caps (V0.8). The console hides
// actions an agent does not support and the hub refuses them.
const (
	AgentCapResume    = "resume"    // follow-up turns continue the conversation
	AgentCapInterrupt = "interrupt" // a running turn can be interrupted
	AgentCapApprovals = "approvals" // can pause for operator approval (gated)
	AgentCapPlan      = "plan"      // reports plan updates
	AgentCapUsage     = "usage"     // reports token usage
	AgentCapObserve   = "observe"   // local sessions can be observed
)

// AgentInstall is an agent detected on a node.
type AgentInstall struct {
	Kind     AgentKind `json:"kind"`
	Version  string    `json:"version"`
	Path     string    `json:"path"`
	LoggedIn *bool     `json:"logged_in,omitempty"` // nil = unknown
	// V0.8, all optional; older daemons leave them empty.
	Name   string `json:"name,omitempty"`   // display name
	Driver string `json:"driver,omitempty"` // native | acp | cli
	// Caps lists AgentCap* values. null means not reported (older daemon):
	// nothing is gated then. Not omitempty, so an agent with no capability
	// at all still reports [].
	Caps        []string `json:"caps"`
	MaxAutonomy Autonomy `json:"max_autonomy,omitempty"` // full_auto when the agent cannot pause for approvals
	// CanLogin: the agent has a login command the login wizard can run (V0.8).
	CanLogin bool `json:"can_login,omitempty"`
}

// Lacks reports whether the install declares its capabilities and cap is
// not among them. Unreported capabilities never gate anything.
func (a AgentInstall) Lacks(cap string) bool {
	if a.Caps == nil {
		return false
	}
	for _, c := range a.Caps {
		if c == cap {
			return false
		}
	}
	return true
}

// FindAgent returns the install of kind k, if any.
func FindAgent(agents []AgentInstall, k AgentKind) (AgentInstall, bool) {
	for _, a := range agents {
		if a.Kind == k {
			return a, true
		}
	}
	return AgentInstall{}, false
}

type MachineGroup struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	NodeIDs     []string `json:"node_ids"`
}

type GoalGroup struct {
	ID              string    `json:"id"`
	Name            string    `json:"name"`
	Description     string    `json:"description,omitempty"`
	DefaultAutonomy Autonomy  `json:"default_autonomy,omitempty"`
	Archived        bool      `json:"archived"`
	CreatedAt       time.Time `json:"created_at"`
	// Instructions reach every agent working on the goal (V0.8 §7.1).
	Instructions string `json:"instructions,omitempty"`
}

type Project struct {
	ID              string            `json:"id"`
	Name            string            `json:"name"`
	VCSRemote       string            `json:"vcs_remote,omitempty"` // normalized; identity key when present
	DefaultBranch   string            `json:"default_branch,omitempty"`
	DefaultAutonomy Autonomy          `json:"default_autonomy,omitempty"`
	Locations       []ProjectLocation `json:"locations,omitempty"`
	// Instructions reach every agent working on the project (V0.8 §7.1).
	Instructions string `json:"instructions,omitempty"`
}

type ProjectLocation struct {
	ProjectID  string `json:"project_id,omitempty"`
	NodeID     string `json:"node_id,omitempty"`
	Path       string `json:"path"`
	VCSRemote  string `json:"vcs_remote,omitempty"`
	Discovered bool   `json:"discovered"`
}

type Usage struct {
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	CostUSD      float64 `json:"cost_usd,omitempty"`
}

type Worktree struct {
	Path   string `json:"path"`
	Branch string `json:"branch"`
}

// Session is layer 5.
type Session struct {
	ID              string        `json:"id"`
	NodeID          string        `json:"node_id"`
	ProjectID       string        `json:"project_id"`
	AgentKind       AgentKind     `json:"agent_kind"`
	GoalGroupID     string        `json:"goal_group_id,omitempty"`
	DispatchID      string        `json:"dispatch_id,omitempty"`
	Origin          SessionOrigin `json:"origin"`
	Title           string        `json:"title"`
	State           SessionState  `json:"state"`
	StateVersion    uint64        `json:"state_version"`
	Autonomy        Autonomy      `json:"autonomy"`
	NativeSessionID string        `json:"native_session_id,omitempty"`
	Workdir         string        `json:"workdir,omitempty"`
	Worktree        *Worktree     `json:"worktree,omitempty"`
	LastTurnOutcome TurnOutcome   `json:"last_turn_outcome,omitempty"`
	Summary         string        `json:"summary,omitempty"`
	Unread          bool          `json:"unread"`
	Usage           *Usage        `json:"usage,omitempty"`
	// GitSummary is the workdir's git state after the latest turn (V0.3).
	GitSummary *GitSummaryBody `json:"git_summary,omitempty"`
	CreatedAt  time.Time       `json:"created_at"`
	UpdatedAt  time.Time       `json:"updated_at"`
	// Archived sessions are hidden from the console's lists (V0.7); new
	// activity on the session clears it.
	Archived bool `json:"archived,omitempty"`
	// Profile names the agent profile of the latest turn (V0.8), e.g.
	// "构建机 v3 + 项目说明".
	Profile string `json:"profile,omitempty"`
	// HandoffFrom is the session this one was handed off from (V0.8 §7.3).
	HandoffFrom string `json:"handoff_from,omitempty"`
}

// Attention is derived, never stored.
func (s Session) Attention() Attention { return AttentionOf(s.State) }

type Turn struct {
	ID        string      `json:"id"`
	SessionID string      `json:"session_id"`
	Index     int         `json:"index"`
	CommandID string      `json:"command_id,omitempty"`
	Input     string      `json:"input"`
	StartedAt *time.Time  `json:"started_at,omitempty"`
	EndedAt   *time.Time  `json:"ended_at,omitempty"`
	Outcome   TurnOutcome `json:"outcome,omitempty"`
	Summary   string      `json:"summary,omitempty"`
}

// TargetSelector: union within each list, intersection across non-empty fields.
type TargetSelector struct {
	NodeIDs         []string          `json:"node_ids,omitempty"`
	MachineGroupIDs []string          `json:"machine_group_ids,omitempty"`
	Labels          map[string]string `json:"labels,omitempty"`
	AgentKind       AgentKind         `json:"agent_kind"`
	ProjectID       string            `json:"project_id"`
	MaxNodes        int               `json:"max_nodes,omitempty"`
}

type Dispatch struct {
	ID          string         `json:"id"`
	Instruction string         `json:"instruction"`
	Target      TargetSelector `json:"target"`
	Autonomy    Autonomy       `json:"autonomy,omitempty"`
	WorkdirMode WorkdirMode    `json:"workdir_mode,omitempty"`
	GoalGroupID string         `json:"goal_group_id,omitempty"`
	CreatedBy   string         `json:"created_by"`
	CreatedAt   time.Time      `json:"created_at"`
	ProfileID   string         `json:"profile_id,omitempty"` // V0.8: dispatch-level profile
}

type Approval struct {
	ID        string         `json:"id"`
	SessionID string         `json:"session_id"`
	TurnID    string         `json:"turn_id,omitempty"`
	Tool      string         `json:"tool"`
	Summary   string         `json:"summary"`
	Detail    string         `json:"detail,omitempty"`
	State     ApprovalState  `json:"state"`
	DecidedBy DecisionSource `json:"decided_by,omitempty"`
	DecidedAt *time.Time     `json:"decided_at,omitempty"`
	CreatedAt time.Time      `json:"created_at"`
}

// ObservedSession is a native session found by passive observation.
type ObservedSession struct {
	NativeSessionID string    `json:"native_session_id"`
	AgentKind       AgentKind `json:"agent_kind"`
	Workdir         string    `json:"workdir"`
	Title           string    `json:"title"`
	UpdatedAt       time.Time `json:"updated_at"`
	// Messages carries new conversation lines (V0.5, optional; only sent
	// when the node advertises CapObserveTranscript).
	Messages []ObservedMessage `json:"messages,omitempty"`
}

// ObservedMessage is one line of an observed session's conversation.
// Offset is the line's byte offset in the native transcript and makes
// delivery idempotent.
type ObservedMessage struct {
	Offset int64       `json:"offset"`
	Role   MessageRole `json:"role"`
	Tool   string      `json:"tool,omitempty"`
	Text   string      `json:"text"`
	At     *time.Time  `json:"at,omitempty"`
}
