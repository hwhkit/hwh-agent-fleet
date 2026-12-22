package proto

// ---------------------------------------------------------------------------
// Session — long-lived execution unit. Authority: hub for `pending` and
// pre-delivery cancel; node for everything else (protocol.md §6).
// ---------------------------------------------------------------------------

type SessionState string

const (
	SessionPending          SessionState = "pending"           // created at hub, start command not yet accepted
	SessionStarting         SessionState = "starting"          // node accepted, runner spawning
	SessionRunning          SessionState = "running"           // a turn is in flight
	SessionAwaitingApproval SessionState = "awaiting_approval" // gated: agent asked for permission
	SessionAwaitingInput    SessionState = "awaiting_input"    // agent asked the human a question
	SessionIdle             SessionState = "idle"              // no turn in flight; resumable, accepts follow-ups
	SessionFailed           SessionState = "failed"            // last turn/start errored; retryable
	SessionLost             SessionState = "lost"              // runner vanished mid-turn (reboot, kill)
	SessionStopping         SessionState = "stopping"          // stop requested, runner shutting down
	SessionStopped          SessionState = "stopped"           // terminal
)

var SessionMachine = NewMachine("Session",
	"Managed sessions start in `pending`; observed (passively discovered) sessions start in `idle` or `running`. "+
		"Interrupt ends the current turn and returns to `idle` with outcome `interrupted`.",
	[]SessionState{SessionPending, SessionStarting, SessionRunning, SessionAwaitingApproval, SessionAwaitingInput,
		SessionIdle, SessionFailed, SessionLost, SessionStopping, SessionStopped},
	[]SessionState{SessionPending, SessionIdle, SessionRunning},
	[]SessionState{SessionStopped},
	[]Transition[SessionState]{
		{SessionPending, SessionStarting, "command.accepted"},
		{SessionPending, SessionFailed, "command rejected / expired"},
		{SessionPending, SessionStopped, "user stop before delivery"},
		{SessionStarting, SessionRunning, "runner up, first turn started"},
		{SessionStarting, SessionFailed, "spawn / policy error"},
		{SessionStarting, SessionLost, "runner died"},
		{SessionRunning, SessionAwaitingApproval, "approval.requested"},
		{SessionRunning, SessionAwaitingInput, "agent asks user"},
		{SessionRunning, SessionIdle, "turn.completed success / interrupted"},
		{SessionRunning, SessionFailed, "turn.completed error"},
		{SessionRunning, SessionStopping, "session.stop"},
		{SessionRunning, SessionLost, "runner died mid-turn"},
		{SessionAwaitingApproval, SessionRunning, "approval decided"},
		{SessionAwaitingApproval, SessionIdle, "session.interrupt"},
		{SessionAwaitingApproval, SessionStopping, "session.stop"},
		{SessionAwaitingApproval, SessionLost, "runner died"},
		{SessionAwaitingInput, SessionRunning, "session.send"},
		{SessionAwaitingInput, SessionIdle, "session.interrupt"},
		{SessionAwaitingInput, SessionStopping, "session.stop"},
		{SessionAwaitingInput, SessionLost, "runner died"},
		{SessionIdle, SessionRunning, "session.send / observed activity"},
		{SessionIdle, SessionStopping, "session.stop"},
		{SessionFailed, SessionRunning, "session.send (retry)"},
		{SessionFailed, SessionStopping, "session.stop"},
		{SessionLost, SessionStarting, "session.resume"},
		{SessionLost, SessionStopped, "session.stop"},
		{SessionStopping, SessionStopped, "runner exited"},
	})

// TurnOutcome is the result of one turn.
type TurnOutcome string

const (
	OutcomeSuccess     TurnOutcome = "success"
	OutcomeError       TurnOutcome = "error"
	OutcomeInterrupted TurnOutcome = "interrupted"
)

// ---------------------------------------------------------------------------
// Command — hub->node delivery unit. Covers delivery + application only;
// long-running execution is tracked by the Session machine.
// ---------------------------------------------------------------------------

type CommandState string

const (
	CommandQueued    CommandState = "queued"    // persisted at hub with cseq, not yet acked
	CommandDelivered CommandState = "delivered" // node durably stored it (transport ack)
	CommandAccepted  CommandState = "accepted"  // node validated and began applying
	CommandCompleted CommandState = "completed"
	CommandFailed    CommandState = "failed"
	CommandRejected  CommandState = "rejected" // policy / unsupported / invalid state on node
	CommandExpired   CommandState = "expired"  // deadline passed while queued
	CommandCanceled  CommandState = "canceled" // user canceled while queued
)

var CommandMachine = NewMachine("Command",
	"Canceled/expired commands keep their cseq; the hub sends a `noop` in their place so the stream stays gap-free.",
	[]CommandState{CommandQueued, CommandDelivered, CommandAccepted, CommandCompleted, CommandFailed,
		CommandRejected, CommandExpired, CommandCanceled},
	[]CommandState{CommandQueued},
	[]CommandState{CommandCompleted, CommandFailed, CommandRejected, CommandExpired, CommandCanceled},
	[]Transition[CommandState]{
		{CommandQueued, CommandDelivered, "node ack >= cseq"},
		{CommandQueued, CommandCanceled, "user cancel"},
		{CommandQueued, CommandExpired, "deadline passed"},
		{CommandDelivered, CommandAccepted, "command.accepted"},
		{CommandDelivered, CommandRejected, "command.rejected"},
		{CommandDelivered, CommandCompleted, "command.completed (instant apply, e.g. noop)"},
		{CommandAccepted, CommandCompleted, "command.completed"},
		{CommandAccepted, CommandFailed, "command.failed"},
	})

// ---------------------------------------------------------------------------
// Approval
// ---------------------------------------------------------------------------

type ApprovalState string

const (
	ApprovalPending  ApprovalState = "pending"
	ApprovalApproved ApprovalState = "approved"
	ApprovalDenied   ApprovalState = "denied"
	ApprovalExpired  ApprovalState = "expired"
	ApprovalCanceled ApprovalState = "canceled" // session interrupted / stopped / lost
)

// DecisionSource records who resolved an approval.
type DecisionSource string

const (
	DecidedByUser    DecisionSource = "user"
	DecidedByPolicy  DecisionSource = "policy" // full_auto auto-approval, recorded for audit
	DecidedByTimeout DecisionSource = "timeout"
)

var ApprovalMachine = NewMachine("Approval",
	"First writer wins at the hub; a late decision gets 409 conflict.",
	[]ApprovalState{ApprovalPending, ApprovalApproved, ApprovalDenied, ApprovalExpired, ApprovalCanceled},
	[]ApprovalState{ApprovalPending},
	[]ApprovalState{ApprovalApproved, ApprovalDenied, ApprovalExpired, ApprovalCanceled},
	[]Transition[ApprovalState]{
		{ApprovalPending, ApprovalApproved, "user / policy approve"},
		{ApprovalPending, ApprovalDenied, "user deny"},
		{ApprovalPending, ApprovalExpired, "timeout"},
		{ApprovalPending, ApprovalCanceled, "session left awaiting_approval"},
	})

// ---------------------------------------------------------------------------
// Node admin state (orthogonal to presence online/offline)
// ---------------------------------------------------------------------------

type NodeAdminState string

const (
	NodeActive   NodeAdminState = "active"
	NodeCordoned NodeAdminState = "cordoned" // no new sessions; existing ones continue
	NodeRevoked  NodeAdminState = "revoked"  // terminal; connections rejected
)

type NodePresence string

const (
	PresenceOnline  NodePresence = "online"
	PresenceOffline NodePresence = "offline"
)

var NodeAdminMachine = NewMachine("NodeAdmin",
	"Presence (`online`/`offline`) is a separate field driven by heartbeats, not part of this machine.",
	[]NodeAdminState{NodeActive, NodeCordoned, NodeRevoked},
	[]NodeAdminState{NodeActive},
	[]NodeAdminState{NodeRevoked},
	[]Transition[NodeAdminState]{
		{NodeActive, NodeCordoned, "operator cordon"},
		{NodeCordoned, NodeActive, "operator uncordon"},
		{NodeActive, NodeRevoked, "operator revoke"},
		{NodeCordoned, NodeRevoked, "operator revoke"},
	})

// ---------------------------------------------------------------------------
// Daemon connection (node-side view of the hub link)
// ---------------------------------------------------------------------------

type ConnState string

const (
	ConnDisconnected ConnState = "disconnected"
	ConnDialing      ConnState = "dialing"
	ConnHandshaking  ConnState = "handshaking"
	ConnSyncing      ConnState = "syncing" // replaying outbox / receiving missed commands
	ConnReady        ConnState = "ready"
	ConnBackoff      ConnState = "backoff"
	ConnRevoked      ConnState = "revoked" // terminal: stop reconnecting
)

var ConnMachine = NewMachine("DaemonConnection",
	"Backoff is exponential 1s→60s with ±20% jitter; `rate_limited` rejects honour retry_after_sec.",
	[]ConnState{ConnDisconnected, ConnDialing, ConnHandshaking, ConnSyncing, ConnReady, ConnBackoff, ConnRevoked},
	[]ConnState{ConnDisconnected},
	[]ConnState{ConnRevoked},
	[]Transition[ConnState]{
		{ConnDisconnected, ConnDialing, "start"},
		{ConnDialing, ConnHandshaking, "websocket open"},
		{ConnDialing, ConnBackoff, "dial error"},
		{ConnHandshaking, ConnSyncing, "hello.ok"},
		{ConnHandshaking, ConnBackoff, "hello.reject (retryable) / timeout"},
		{ConnHandshaking, ConnRevoked, "hello.reject revoked"},
		{ConnSyncing, ConnReady, "outbox replay caught up"},
		{ConnSyncing, ConnBackoff, "connection lost"},
		{ConnReady, ConnBackoff, "connection lost / heartbeat miss"},
		{ConnReady, ConnDisconnected, "shutdown"},
		{ConnDialing, ConnDisconnected, "shutdown"},
		{ConnHandshaking, ConnDisconnected, "shutdown"},
		{ConnSyncing, ConnDisconnected, "shutdown"},
		{ConnBackoff, ConnDialing, "timer fired"},
		{ConnBackoff, ConnDisconnected, "shutdown"},
	})

// ---------------------------------------------------------------------------
// Enrollment token
// ---------------------------------------------------------------------------

type EnrollTokenState string

const (
	EnrollActive  EnrollTokenState = "active"
	EnrollUsed    EnrollTokenState = "used"
	EnrollExpired EnrollTokenState = "expired"
	EnrollRevoked EnrollTokenState = "revoked"
)

var EnrollTokenMachine = NewMachine("EnrollToken",
	"Single use unless created with max_uses > 1 (V0.7): it then stays active until its last use. The hub stores only SHA-256(token).",
	[]EnrollTokenState{EnrollActive, EnrollUsed, EnrollExpired, EnrollRevoked},
	[]EnrollTokenState{EnrollActive},
	[]EnrollTokenState{EnrollUsed, EnrollExpired, EnrollRevoked},
	[]Transition[EnrollTokenState]{
		{EnrollActive, EnrollUsed, "POST /v1/enroll succeeded"},
		{EnrollActive, EnrollExpired, "ttl passed"},
		{EnrollActive, EnrollRevoked, "operator revoke"},
	})

// ---------------------------------------------------------------------------
// Daemon self-upgrade. Runners are never killed by an upgrade.
// ---------------------------------------------------------------------------

type UpgradeState string

const (
	UpgradeIdle        UpgradeState = "idle"
	UpgradeDownloading UpgradeState = "downloading"
	UpgradeVerifying   UpgradeState = "verifying" // sha256 + release-key signature
	UpgradeStaged      UpgradeState = "staged"
	UpgradeRestarting  UpgradeState = "restarting" // swap binary, re-exec daemon only
	UpgradeProbation   UpgradeState = "probation"  // new daemon must reach ConnReady within window
	UpgradeCommitted   UpgradeState = "committed"
	UpgradeRolledBack  UpgradeState = "rolled_back"
	UpgradeFailed      UpgradeState = "failed"
)

var UpgradeMachine = NewMachine("DaemonUpgrade",
	"The previous binary is kept until `committed`; probation failure restores it.",
	[]UpgradeState{UpgradeIdle, UpgradeDownloading, UpgradeVerifying, UpgradeStaged, UpgradeRestarting,
		UpgradeProbation, UpgradeCommitted, UpgradeRolledBack, UpgradeFailed},
	[]UpgradeState{UpgradeIdle},
	nil,
	[]Transition[UpgradeState]{
		{UpgradeIdle, UpgradeDownloading, "node.upgrade command"},
		{UpgradeDownloading, UpgradeVerifying, "download complete"},
		{UpgradeDownloading, UpgradeFailed, "download error"},
		{UpgradeVerifying, UpgradeStaged, "signature ok"},
		{UpgradeVerifying, UpgradeFailed, "bad hash / signature"},
		{UpgradeStaged, UpgradeRestarting, "no blocking work"},
		{UpgradeStaged, UpgradeFailed, "swap error"},
		{UpgradeRestarting, UpgradeProbation, "new daemon started"},
		{UpgradeRestarting, UpgradeRolledBack, "new daemon failed to start"},
		{UpgradeProbation, UpgradeCommitted, "reached ready in window"},
		{UpgradeProbation, UpgradeRolledBack, "probation timeout / crash"},
		{UpgradeCommitted, UpgradeIdle, "done"},
		{UpgradeRolledBack, UpgradeIdle, "done"},
		{UpgradeFailed, UpgradeIdle, "done"},
	})

// ---------------------------------------------------------------------------
// Terminal (V0.8 design §5.4): the remote terminal and the login wizard
// ---------------------------------------------------------------------------

type TerminalState string

const (
	TermOpening TerminalState = "opening"
	TermOpen    TerminalState = "open"
	TermClosed  TerminalState = "closed"
)

var TerminalMachine = NewMachine("Terminal",
	"A remote shell or an agent's login command in a PTY on a node. Best effort: it lives only while both the console and the node are connected; the close reason and exit code say how it ended (for a login: exit 0 = logged in).",
	[]TerminalState{TermOpening, TermOpen, TermClosed},
	[]TerminalState{TermOpening},
	[]TerminalState{TermClosed},
	[]Transition[TerminalState]{
		{TermOpening, TermOpen, "node started the PTY"},
		{TermOpening, TermClosed, "refused by policy / failed to start / node offline"},
		{TermOpen, TermClosed, "program exited / operator closed / idle 15 min / disconnected / login timeout"},
	})

// AllMachines lists every machine for doc generation and tests.
func AllMachines() []Diagram {
	return []Diagram{SessionMachine, CommandMachine, ApprovalMachine, NodeAdminMachine,
		ConnMachine, EnrollTokenMachine, UpgradeMachine, TerminalMachine}
}
