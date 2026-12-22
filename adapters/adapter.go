// Package adapters defines the contract between runners and heterogeneous
// coding agents (adapters.md §2). Adapters never modify the agent and
// never read or copy its credentials.
package adapters

import (
	"context"
	"errors"
	"sort"
	"sync"

	"agentfleet/proto"
)

var ErrUnsupported = errors.New("adapter: unsupported")

type ApprovalMode string

const (
	ApprovalsNone   ApprovalMode = "none"
	ApprovalsNative ApprovalMode = "native"
)

// Capabilities are reported in node.inventory and gate GUI actions.
type Capabilities struct {
	Resume           bool         `json:"resume"`
	Interrupt        bool         `json:"interrupt"`
	Approvals        ApprovalMode `json:"approvals"`
	StructuredOutput bool         `json:"structured_output"`
	PlanUpdates      bool         `json:"plan_updates"`
	Usage            bool         `json:"usage"`
	Observe          bool         `json:"observe"`
	Interactive      bool         `json:"interactive"` // can run in a PTY for terminal takeover
	// FullAutoOnly marks agents with no gated mode at all (no approvals and
	// no restricted sandbox): the hub refuses gated dispatches to them.
	FullAutoOnly bool `json:"full_auto_only"`
}

// TurnSpec describes one turn to execute.
type TurnSpec struct {
	SessionID       string
	TurnID          string
	Workdir         string
	Prompt          string
	Autonomy        proto.Autonomy
	NativeSessionID string            // empty on the first turn
	Env             []string          // extra env vars, already filtered by env_allow
	Options         map[string]string // per-agent options from node policy
	// ApprovalAddr is a local ipc address the adapter may listen on for
	// permission questions from helper processes (V0.4 approval bridge).
	ApprovalAddr string
	// StateDir is the session's private directory under the daemon's data
	// dir (V0.8). Adapters may keep small per-session state there, e.g. the
	// context a one-shot CLI agent gets on follow-ups. Never the project.
	StateDir string
	// Profile is the agent profile for this turn (V0.8 design §5.2), nil
	// when none applies. Its env is already in Env; adapters apply the
	// rest (model, instructions, MCP servers, ...) as launch arguments and
	// never modify the user's own agent configuration.
	Profile *proto.EffectiveProfile
}

// TurnResult is returned when a turn ends.
type TurnResult struct {
	Outcome         proto.TurnOutcome
	Summary         string
	NativeSessionID string
	Usage           *proto.Usage
}

// EventSink receives normalized events; the runner assigns rseq and persists.
type EventSink interface {
	Emit(kind proto.EventKind, body any) error
}

// Control is delivered to a running turn.
type Control struct {
	Interrupt  bool
	ApprovalID string
	Decision   proto.Decision
	Note       string // operator note; adapters may relay it to the agent (e.g. as a deny reason)
}

type Adapter interface {
	Kind() proto.AgentKind
	Capabilities() Capabilities
	Detect(ctx context.Context) (*proto.AgentInstall, error)
	RunTurn(ctx context.Context, spec TurnSpec, sink EventSink, ctl <-chan Control) (TurnResult, error)
	Discover(ctx context.Context) ([]proto.ObservedSession, error)
}

// Transcriber is implemented by adapters that can read an observed
// session's conversation (V0.5). Transcript returns complete lines starting
// at byte offset from, at most max messages, and the offset to continue at.
// Read-only, like Discover.
type Transcriber interface {
	Transcript(ctx context.Context, nativeID string, from int64, max int) ([]proto.ObservedMessage, int64, error)
}

var (
	regMu    sync.RWMutex
	registry = map[proto.AgentKind]Adapter{}
)

// Register is called from adapter packages' init.
func Register(a Adapter) {
	regMu.Lock()
	defer regMu.Unlock()
	if _, dup := registry[a.Kind()]; dup {
		panic("adapters: duplicate registration for " + string(a.Kind()))
	}
	registry[a.Kind()] = a
}

func Get(k proto.AgentKind) (Adapter, bool) {
	regMu.RLock()
	defer regMu.RUnlock()
	a, ok := registry[k]
	return a, ok
}

func All() []Adapter {
	regMu.RLock()
	defer regMu.RUnlock()
	out := make([]Adapter, 0, len(registry))
	for _, a := range registry {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Kind() < out[j].Kind() })
	return out
}
