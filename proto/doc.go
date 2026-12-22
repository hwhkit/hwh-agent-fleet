// Package proto is the single source of truth for agent-fleet: wire envelope,
// node<->hub messages, GUI API types, domain entities, enums and state machines.
//
// Rules for changing this package (see active protocol.md §1 via docs/README.md):
//   - New fields must be optional (omitempty) and ignorable by old peers.
//   - New optional message types / enum values must be gated by a Capability.
//   - Removing or re-purposing anything requires bumping ProtocolVersion.
//   - State machine edits must be followed by `go run ./cmd/fsmdoc` so that
//     the latest docs/designs/YYYY-MM-DD-*/state-machines.md stays in sync
//     (enforced by TestStateMachineDocsInSync).
package proto

// ProtocolVersion is the wire major version carried in every Envelope.V.
const ProtocolVersion = 1

// Supported protocol range of this build.
const (
	ProtocolMin = 1
	ProtocolMax = 1
)

// Capability names exchanged during handshake for minor feature negotiation.
type Capability string

const (
	CapRPCGitDiff      Capability = "rpc.git_diff"
	CapRPCFsList       Capability = "rpc.fs_list"
	CapRPCTranscript   Capability = "rpc.transcript"
	CapTermAttach      Capability = "term.attach" // V0.8: remote shell (node policy allow_terminal)
	CapAgentLogin      Capability = "term.login"  // V0.8: login wizard (node policy allow_agent_login)
	CapRPCSecret       Capability = "rpc.secret"  // V0.8: node takes secrets from the hub (policy accept_secrets)
	CapRPCFsEdit       Capability = "rpc.fs_edit" // V0.8: file panel (policy allow_file_edit)
	CapSessionAdopt    Capability = "cmd.session_adopt"
	CapSelfUpgrade     Capability = "cmd.node_upgrade"
	CapObserveSessions Capability = "evt.session_discovered"
	CapGitSummary      Capability = "evt.git_summary"
	// CapObserveTranscript: session.discovered may carry messages (V0.5).
	CapObserveTranscript Capability = "evt.session_transcript"
	// CapProfile: session.start / session.send may carry an effective agent
	// profile (V0.8); the hub only sends one to nodes that declare it.
	CapProfile Capability = "cmd.profile"
)

// Defaults shared by hub and daemon.
const (
	DefaultHeartbeatSec  = 20
	HeartbeatMissLimit   = 3
	HandshakeTimeoutSec  = 10
	AckMaxDelayMillis    = 200
	AckMaxPending        = 64
	MaxFrameBytes        = 1 << 20
	OutboxBatchMax       = 256
	DefaultRPCTimeoutSec = 15
	DefaultEnrollTTLSec  = 3600
	SyncRetentionDays    = 30
)
