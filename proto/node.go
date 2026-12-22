package proto

import (
	"encoding/json"
	"fmt"
	"time"
)

// ===== Handshake (protocol.md §3) =====

// AuthSigningPayload is the exact byte string signed by the node key.
func AuthSigningPayload(nonce, nodeID string, hubTime time.Time) []byte {
	return []byte("agent-fleet/v1/auth\n" + nonce + "\n" + nodeID + "\n" + hubTime.UTC().Format(time.RFC3339Nano))
}

type HelloChallenge struct {
	Nonce    string    `json:"nonce"` // base64url, 32 random bytes
	HubTime  time.Time `json:"hub_time"`
	ProtoMin int       `json:"proto_min"`
	ProtoMax int       `json:"proto_max"`
}

type HelloAuth struct {
	NodeID        string         `json:"node_id"`
	Signature     string         `json:"sig"`
	DaemonVersion string         `json:"daemon_version"`
	Proto         int            `json:"proto"`
	Capabilities  []Capability   `json:"capabilities"`
	LastCseq      uint64         `json:"last_cseq"` // highest command seq durably applied
	Inventory     *InventoryBody `json:"inventory,omitempty"`
}

type HelloOK struct {
	ResumeEseq   uint64         `json:"resume_eseq"` // hub's highest stored event seq for this node
	Capabilities []Capability   `json:"capabilities"`
	HeartbeatSec int            `json:"heartbeat_sec"`
	Config       map[string]any `json:"config,omitempty"`
}

type RejectCode string

const (
	RejectProtoUnsupported RejectCode = "proto_unsupported"
	RejectUnknownNode      RejectCode = "unknown_node"
	RejectBadSignature     RejectCode = "bad_signature"
	RejectRevoked          RejectCode = "revoked" // daemon must stop reconnecting
	RejectRateLimited      RejectCode = "rate_limited"
	RejectInternal         RejectCode = "internal"
)

type HelloReject struct {
	Code          RejectCode `json:"code"`
	Message       string     `json:"message"`
	RetryAfterSec int        `json:"retry_after_sec,omitempty"`
}

// WebSocket close codes.
const (
	CloseSuperseded = 4001 // a newer connection for the same node authenticated
	CloseRevoked    = 4003
	CloseProtocol   = 4002
)

// ===== Commands: hub -> node, reliable (protocol.md §4.3) =====

type CommandKind string

const (
	CmdSessionStart     CommandKind = "session.start"
	CmdSessionSend      CommandKind = "session.send"
	CmdSessionInterrupt CommandKind = "session.interrupt"
	CmdSessionStop      CommandKind = "session.stop"
	CmdSessionResume    CommandKind = "session.resume"
	CmdSessionAdopt     CommandKind = "session.adopt"
	CmdApprovalDecide   CommandKind = "approval.decide"
	CmdNodeConfigure    CommandKind = "node.configure"
	CmdNodeUpgrade      CommandKind = "node.upgrade"
	CmdNoop             CommandKind = "noop"
)

// CommandPayload is Envelope.Payload for MsgCmd.
type CommandPayload struct {
	CommandID string          `json:"command_id"`
	Kind      CommandKind     `json:"kind"`
	SessionID string          `json:"session_id,omitempty"`
	Deadline  *time.Time      `json:"deadline,omitempty"`
	Body      json.RawMessage `json:"body,omitempty"`
}

type ProjectRef struct {
	ID        string `json:"id"`
	VCSRemote string `json:"vcs_remote,omitempty"`
	Path      string `json:"path,omitempty"` // known location on this node, if any
}

type SessionStartBody struct {
	AgentKind      AgentKind   `json:"agent_kind"`
	Project        ProjectRef  `json:"project"`
	WorkdirMode    WorkdirMode `json:"workdir_mode"`
	TurnID         string      `json:"turn_id"`
	Instruction    string      `json:"instruction"`
	Autonomy       Autonomy    `json:"autonomy"`
	NativeResumeID string      `json:"native_resume_id,omitempty"`
	EnvAllow       []string    `json:"env_allow,omitempty"`
	// Profile is the effective agent profile for this turn (V0.8,
	// capability cmd.profile).
	Profile *EffectiveProfile `json:"profile,omitempty"`
}

type SessionSendBody struct {
	TurnID  string            `json:"turn_id"`
	Text    string            `json:"text"`
	Profile *EffectiveProfile `json:"profile,omitempty"` // V0.8, as in SessionStartBody
}

type EmptyBody struct{}

type SessionAdoptBody struct {
	NativeSessionID string    `json:"native_session_id"`
	AgentKind       AgentKind `json:"agent_kind"`
	Workdir         string    `json:"workdir"`
}

type Decision string

const (
	DecisionApprove Decision = "approve"
	DecisionDeny    Decision = "deny"
)

type ApprovalDecideBody struct {
	ApprovalID string   `json:"approval_id"`
	Decision   Decision `json:"decision"`
	Note       string   `json:"note,omitempty"`
}

type NodeConfigureBody struct {
	Labels       map[string]string `json:"labels,omitempty"`
	HeartbeatSec int               `json:"heartbeat_sec,omitempty"`
	Observe      *bool             `json:"observe,omitempty"`
}

type NodeUpgradeBody struct {
	Version   string `json:"version"`
	URL       string `json:"url"`
	SHA256    string `json:"sha256"`
	Signature string `json:"signature"` // release-key signature over manifest
}

type NoopBody struct {
	Reason string `json:"reason"`
}

// ===== Events: node -> hub, reliable (protocol.md §4.4) =====

type EventKind string

const (
	EvtCommandAccepted   EventKind = "command.accepted"
	EvtCommandRejected   EventKind = "command.rejected"
	EvtCommandCompleted  EventKind = "command.completed"
	EvtCommandFailed     EventKind = "command.failed"
	EvtSessionState      EventKind = "session.state"
	EvtSessionDiscovered EventKind = "session.discovered"
	EvtTurnStarted       EventKind = "turn.started"
	EvtTurnCompleted     EventKind = "turn.completed"
	EvtSessionMessage    EventKind = "session.message"
	EvtPlanUpdate        EventKind = "plan.update"
	EvtApprovalRequested EventKind = "approval.requested"
	EvtApprovalResolved  EventKind = "approval.resolved"
	EvtGitSummary        EventKind = "git.summary"
	EvtNodeInventory     EventKind = "node.inventory"
	EvtNodeUpgrade       EventKind = "node.upgrade"
	EvtOutboxDropped     EventKind = "outbox.dropped"
)

// EventPayload is Envelope.Payload for MsgEvt.
type EventPayload struct {
	EventID   string          `json:"event_id"`
	Kind      EventKind       `json:"kind"`
	SessionID string          `json:"session_id,omitempty"`
	CommandID string          `json:"command_id,omitempty"`
	At        time.Time       `json:"at"`
	Body      json.RawMessage `json:"body,omitempty"`
}

type CommandErrorBody struct {
	Code    ErrorCode `json:"code"`
	Message string    `json:"message"`
}

type CommandCompletedBody struct {
	Result json.RawMessage `json:"result,omitempty"`
}

type SessionStateBody struct {
	State   SessionState `json:"state"`
	Prev    SessionState `json:"prev"`
	Version uint64       `json:"version"` // monotonic per session, assigned by node
	Outcome TurnOutcome  `json:"outcome,omitempty"`
	Reason  string       `json:"reason,omitempty"`
}

type TurnStartedBody struct {
	TurnID string `json:"turn_id"`
	Index  int    `json:"index"`
}

type TurnCompletedBody struct {
	TurnID          string      `json:"turn_id"`
	Outcome         TurnOutcome `json:"outcome"`
	Summary         string      `json:"summary"`
	NativeSessionID string      `json:"native_session_id,omitempty"`
	Usage           *Usage      `json:"usage,omitempty"`
}

type MessageRole string

const (
	RoleUser      MessageRole = "user"
	RoleAssistant MessageRole = "assistant"
	RoleTool      MessageRole = "tool"
	RoleSystem    MessageRole = "system"
)

type SessionMessageBody struct {
	TurnID    string      `json:"turn_id"`
	Role      MessageRole `json:"role"`
	Text      string      `json:"text"`
	Tool      string      `json:"tool,omitempty"`
	Truncated bool        `json:"truncated,omitempty"`
}

type PlanItemStatus string

const (
	PlanPending    PlanItemStatus = "pending"
	PlanInProgress PlanItemStatus = "in_progress"
	PlanDone       PlanItemStatus = "done"
)

type PlanItem struct {
	Text   string         `json:"text"`
	Status PlanItemStatus `json:"status"`
}

type PlanUpdateBody struct {
	Items []PlanItem `json:"items"`
}

type ApprovalRequestedBody struct {
	ApprovalID string `json:"approval_id"`
	TurnID     string `json:"turn_id"`
	Tool       string `json:"tool"`
	Summary    string `json:"summary"`
	Detail     string `json:"detail,omitempty"`
}

type ApprovalResolvedBody struct {
	ApprovalID string         `json:"approval_id"`
	State      ApprovalState  `json:"state"`
	DecidedBy  DecisionSource `json:"decided_by"`
}

type GitSummaryBody struct {
	Branch     string   `json:"branch"`
	Head       string   `json:"head"`
	Ahead      int      `json:"ahead"`
	Behind     int      `json:"behind"`
	DirtyFiles []string `json:"dirty_files,omitempty"`
	Insertions int      `json:"insertions"`
	Deletions  int      `json:"deletions"`
}

type InventoryBody struct {
	Agents    []AgentInstall    `json:"agents"`
	Projects  []ProjectLocation `json:"projects,omitempty"`
	Resources *Resources        `json:"resources,omitempty"`
	OS        string            `json:"os"`
	Arch      string            `json:"arch"`
	Hostname  string            `json:"hostname"`
}

type NodeUpgradeEventBody struct {
	State   UpgradeState `json:"state"`
	Version string       `json:"version"`
	Error   string       `json:"error,omitempty"`
}

type OutboxDroppedBody struct {
	FromSeq uint64 `json:"from_seq"`
	ToSeq   uint64 `json:"to_seq"`
	Count   int    `json:"count"`
}

// ===== RPC (online only, protocol.md §4.5) =====

type RPCMethod string

const (
	RPCGitDiff    RPCMethod = "git.diff"
	RPCFsList     RPCMethod = "fs.list"
	RPCTranscript RPCMethod = "session.transcript"
	RPCNodeProbe  RPCMethod = "node.probe"
	// V0.8 (design §5.3–5.4)
	RPCSecretFetch RPCMethod = "secret.fetch" // node -> hub, capability rpc.secret
	RPCFsRead      RPCMethod = "fs.read"      // hub -> node, capability rpc.fs_edit
	RPCFsWrite     RPCMethod = "fs.write"     // hub -> node, capability rpc.fs_edit
)

// SecretFetchParams asks the hub for secret values at the start of a turn.
// The hub only answers for names the session's current profile references.
type SecretFetchParams struct {
	SessionID string   `json:"session_id"`
	Names     []string `json:"names"`
}

type SecretFetchResult struct {
	Values map[string]string `json:"values"`
}

// FsReadParams / FsWriteParams: the file panel (design §5.4), limited on the
// node to allowed_project_roots and the agents' configuration directories.
type FsReadParams struct {
	Path string `json:"path"`
}

type FsFile struct {
	Path    string    `json:"path"`
	Content string    `json:"content"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mod_time"`
	Exists  bool      `json:"exists"`
}

type FsWriteParams struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	// ExpectModTime guards against overwriting a newer change; zero = the
	// file must not exist yet.
	ExpectModTime *time.Time `json:"expect_mod_time,omitempty"`
}

// MaxFsFileBytes bounds the file panel (text configuration files).
const MaxFsFileBytes = 1 << 20

// RPCTimeout is the default wait for an rpc.res.
const RPCTimeout = DefaultRPCTimeoutSec * time.Second

type RPCRequest struct {
	Method RPCMethod       `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

type RPCResponse struct {
	Result json.RawMessage `json:"result,omitempty"`
	Error  *APIError       `json:"error,omitempty"`
}

// ===== Body registries: decode + reject unknown kinds =====

var commandBodies = map[CommandKind]func() any{
	CmdSessionStart:     func() any { return &SessionStartBody{} },
	CmdSessionSend:      func() any { return &SessionSendBody{} },
	CmdSessionInterrupt: func() any { return &EmptyBody{} },
	CmdSessionStop:      func() any { return &EmptyBody{} },
	CmdSessionResume:    func() any { return &EmptyBody{} },
	CmdSessionAdopt:     func() any { return &SessionAdoptBody{} },
	CmdApprovalDecide:   func() any { return &ApprovalDecideBody{} },
	CmdNodeConfigure:    func() any { return &NodeConfigureBody{} },
	CmdNodeUpgrade:      func() any { return &NodeUpgradeBody{} },
	CmdNoop:             func() any { return &NoopBody{} },
}

var eventBodies = map[EventKind]func() any{
	EvtCommandAccepted:   func() any { return &EmptyBody{} },
	EvtCommandRejected:   func() any { return &CommandErrorBody{} },
	EvtCommandCompleted:  func() any { return &CommandCompletedBody{} },
	EvtCommandFailed:     func() any { return &CommandErrorBody{} },
	EvtSessionState:      func() any { return &SessionStateBody{} },
	EvtSessionDiscovered: func() any { return &ObservedSession{} },
	EvtTurnStarted:       func() any { return &TurnStartedBody{} },
	EvtTurnCompleted:     func() any { return &TurnCompletedBody{} },
	EvtSessionMessage:    func() any { return &SessionMessageBody{} },
	EvtPlanUpdate:        func() any { return &PlanUpdateBody{} },
	EvtApprovalRequested: func() any { return &ApprovalRequestedBody{} },
	EvtApprovalResolved:  func() any { return &ApprovalResolvedBody{} },
	EvtGitSummary:        func() any { return &GitSummaryBody{} },
	EvtNodeInventory:     func() any { return &InventoryBody{} },
	EvtNodeUpgrade:       func() any { return &NodeUpgradeEventBody{} },
	EvtOutboxDropped:     func() any { return &OutboxDroppedBody{} },
}

// ErrUnknownKind signals a kind this build does not understand. For commands
// the node must answer command.rejected{code: unsupported}.
type ErrUnknownKind struct{ Kind string }

func (e *ErrUnknownKind) Error() string { return fmt.Sprintf("unknown kind %q", e.Kind) }

// DecodeBody returns the typed body for a command.
func (c CommandPayload) DecodeBody() (any, error) {
	f, ok := commandBodies[c.Kind]
	if !ok {
		return nil, &ErrUnknownKind{string(c.Kind)}
	}
	v := f()
	if len(c.Body) > 0 {
		if err := json.Unmarshal(c.Body, v); err != nil {
			return nil, fmt.Errorf("%s body: %w", c.Kind, err)
		}
	}
	return v, nil
}

// DecodeBody returns the typed body for an event.
func (e EventPayload) DecodeBody() (any, error) {
	f, ok := eventBodies[e.Kind]
	if !ok {
		return nil, &ErrUnknownKind{string(e.Kind)}
	}
	v := f()
	if len(e.Body) > 0 {
		if err := json.Unmarshal(e.Body, v); err != nil {
			return nil, fmt.Errorf("%s body: %w", e.Kind, err)
		}
	}
	return v, nil
}

// NewCommand builds a CommandPayload with an encoded body.
func NewCommand(kind CommandKind, sessionID string, body any) (CommandPayload, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return CommandPayload{}, err
	}
	return CommandPayload{CommandID: NewID(PrefixCommand), Kind: kind, SessionID: sessionID, Body: b}, nil
}

// NewEvent builds an EventPayload with an encoded body.
func NewEvent(kind EventKind, sessionID, commandID string, body any) (EventPayload, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return EventPayload{}, err
	}
	return EventPayload{EventID: NewID(PrefixEvent), Kind: kind, SessionID: sessionID,
		CommandID: commandID, At: time.Now().UTC(), Body: b}, nil
}

// ===== Terminals (V0.8 design §5.4; realtime, best effort) =====

type TermKind string

const (
	TermShell TermKind = "shell" // the node user's shell (capability term.attach)
	TermLogin TermKind = "login" // an agent's own login command (capability term.login)
)

// Terminal limits.
const (
	TermChunkBytes    = 32 << 10  // largest term.data payload
	TermWindowBytes   = 256 << 10 // term.data a node may have unacknowledged
	TermIdleMinutes   = 15        // a shell with no input or output closes
	TermLoginMinutes  = 10        // a login wizard closes after this
	TermRetentionDays = 30        // terminal sessions and recordings kept on the hub
	TermRecordBytes   = 8 << 20   // a recording stops growing here
	StepUpMinutes     = 5         // a terminal needs a fresh login this recent
)

// TerminalSession is GET /v1/api/terminals: one terminal or login wizard
// run, for audit (V0.8). Recorded says a shell's output can be downloaded
// as asciicast from GET /v1/api/terminals/{id}/cast.
type TerminalSession struct {
	ID        string    `json:"id"`
	NodeID    string    `json:"node_id"`
	Operator  string    `json:"operator"`
	Kind      TermKind  `json:"kind"`
	AgentKind AgentKind `json:"agent_kind,omitempty"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
	Reason    string    `json:"reason,omitempty"`
	ExitCode  *int      `json:"exit_code,omitempty"`
	Recorded  bool      `json:"recorded"`
}

// OpenTerminalRequest is POST /v1/api/nodes/{id}/terminals.
type OpenTerminalRequest struct {
	Kind      TermKind  `json:"kind"`
	AgentKind AgentKind `json:"agent_kind,omitempty"`
	Cols      int       `json:"cols,omitempty"`
	Rows      int       `json:"rows,omitempty"`
}

// OpenTerminalResponse carries a single-use ticket for
// GET /v1/api/terminals/{id}/ws?ticket=... (60 seconds).
type OpenTerminalResponse struct {
	TermID string `json:"term_id"`
	Ticket string `json:"ticket"`
}

// StepUpRequest is POST /v1/api/step-up (V0.8): prove the login again
// before a terminal opens. Console accounts send a SCRAM proof for a
// challenge from POST /v1/api/login/challenge; operator-token sessions send
// the token again.
type StepUpRequest struct {
	ChallengeID string `json:"challenge_id,omitempty"`
	ClientProof string `json:"client_proof,omitempty"`
	Token       string `json:"token,omitempty"`
}

// WhoAmI is GET /v1/api/whoami (V0.8): how this session logged in, so the
// console asks for the right proof at step-up.
type WhoAmI struct {
	Actor    string `json:"actor"`
	Kind     string `json:"kind"` // user (console account, password) | token (operator token)
	Username string `json:"username,omitempty"`
}

// StepUpResponse says until when a terminal may be opened.
type StepUpResponse struct {
	ValidUntil      time.Time `json:"valid_until"`
	ServerSignature string    `json:"server_signature,omitempty"`
}

// TermOpenBody is term.open (hub -> node).
type TermOpenBody struct {
	TermID    string    `json:"term_id"`
	Kind      TermKind  `json:"kind"`
	AgentKind AgentKind `json:"agent_kind,omitempty"` // login
	Cols      int       `json:"cols"`
	Rows      int       `json:"rows"`
	Operator  string    `json:"operator"` // for the node's own log
}

// TermDataBody is term.data (node -> hub, output) and term.input
// (hub -> node, keystrokes). Data is base64 in JSON.
type TermDataBody struct {
	TermID string `json:"term_id"`
	Data   []byte `json:"data"`
}

// TermAckBody is term.ack (hub -> node): Bytes more output may be sent.
type TermAckBody struct {
	TermID string `json:"term_id"`
	Bytes  int    `json:"bytes"`
}

type TermResizeBody struct {
	TermID string `json:"term_id"`
	Cols   int    `json:"cols"`
	Rows   int    `json:"rows"`
}

// TermCloseBody is term.close, either way. From the node it carries why the
// terminal ended; Opened says whether it ever ran.
type TermCloseBody struct {
	TermID   string `json:"term_id"`
	Reason   string `json:"reason,omitempty"`
	ExitCode *int   `json:"exit_code,omitempty"`
	Opened   bool   `json:"opened,omitempty"`
}
