package proto

import (
	"encoding/json"
	"time"
)

// ===== Errors (protocol.md §5.2) =====

type ErrorCode string

const (
	ErrBadRequest        ErrorCode = "bad_request"
	ErrUnauthorized      ErrorCode = "unauthorized"
	ErrForbidden         ErrorCode = "forbidden"
	ErrNotFound          ErrorCode = "not_found"
	ErrConflict          ErrorCode = "conflict"
	ErrInvalidTransition ErrorCode = "invalid_transition"
	ErrNodeOffline       ErrorCode = "node_offline"
	ErrCursorExpired     ErrorCode = "cursor_expired"
	ErrPolicyDenied      ErrorCode = "policy_denied"
	ErrUnsupported       ErrorCode = "unsupported"
	ErrRateLimited       ErrorCode = "rate_limited"
	ErrInternal          ErrorCode = "internal"
)

// HTTPStatus maps an error code to its HTTP status.
func (c ErrorCode) HTTPStatus() int {
	switch c {
	case ErrBadRequest:
		return 400
	case ErrUnauthorized:
		return 401
	case ErrForbidden, ErrPolicyDenied:
		return 403
	case ErrNotFound:
		return 404
	case ErrConflict, ErrInvalidTransition:
		return 409
	case ErrCursorExpired:
		return 410
	case ErrUnsupported:
		return 422
	case ErrRateLimited:
		return 429
	case ErrNodeOffline:
		return 503
	default:
		return 500
	}
}

type APIError struct {
	Code    ErrorCode      `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

func (e *APIError) Error() string { return string(e.Code) + ": " + e.Message }

type ErrorResponse struct {
	Error APIError `json:"error"`
}

// ===== Sync feed (protocol.md §5.3) =====

type EntityType string

const (
	EntityNode         EntityType = "node"
	EntityMachineGroup EntityType = "machine_group"
	EntityGoalGroup    EntityType = "goal_group"
	EntityProfile      EntityType = "profile" // V0.8
	EntitySecret       EntityType = "secret"  // V0.8: name and update time only, never the value
	EntityProject      EntityType = "project"
	EntitySession      EntityType = "session"
	EntityTurn         EntityType = "turn"
	EntityDispatch     EntityType = "dispatch"
	EntityCommand      EntityType = "command"
	EntityApproval     EntityType = "approval"
	EntitySetting      EntityType = "setting" // hub-wide switches, e.g. emergency_stop
)

type ChangeOp string

const (
	OpUpsert ChangeOp = "upsert"
	OpDelete ChangeOp = "delete"
)

// Change is one entry of the global, monotonically ordered change feed.
// Data is the full post-change snapshot of the entity (not a diff).
type Change struct {
	HubSeq   uint64          `json:"hub_seq"`
	Entity   EntityType      `json:"entity"`
	EntityID string          `json:"entity_id"`
	Op       ChangeOp        `json:"op"`
	Data     json.RawMessage `json:"data,omitempty"`
	TS       time.Time       `json:"ts"`
}

type SyncResponse struct {
	Changes []Change `json:"changes"`
	Next    uint64   `json:"next"`
	HasMore bool     `json:"has_more"`
	// HubID identifies the database the cursor belongs to (V0.6): a client
	// holding a cached cursor from another hub (or a reset one) must reload
	// the snapshot instead of resuming.
	HubID string `json:"hub_id,omitempty"`
}

type Snapshot struct {
	HubSeq        uint64         `json:"hub_seq"`
	HubID         string         `json:"hub_id,omitempty"` // V0.6, see SyncResponse.HubID
	Nodes         []Node         `json:"nodes"`
	MachineGroups []MachineGroup `json:"machine_groups"`
	GoalGroups    []GoalGroup    `json:"goal_groups"`
	Profiles      []AgentProfile `json:"profiles"` // V0.8
	Secrets       []Secret       `json:"secrets"`  // V0.8: names only
	Projects      []Project      `json:"projects"`
	Sessions      []Session      `json:"sessions"`
	Approvals     []Approval     `json:"approvals"` // pending only
	Emergency     EmergencyState `json:"emergency"`
}

// ===== Requests =====

type CreateDispatchRequest struct {
	ID          string         `json:"id,omitempty"` // optional client-generated dsp_ id
	Instruction string         `json:"instruction"`
	Target      TargetSelector `json:"target"`
	Autonomy    Autonomy       `json:"autonomy,omitempty"`
	WorkdirMode WorkdirMode    `json:"workdir_mode,omitempty"`
	GoalGroupID string         `json:"goal_group_id,omitempty"`
	TTLSec      int            `json:"ttl_sec,omitempty"` // 0 = wait for the node indefinitely
	// ProfileID adds a profile for this dispatch only, as the most specific
	// layer (V0.8).
	ProfileID string `json:"profile_id,omitempty"`
}

type CreateDispatchResponse struct {
	Dispatch Dispatch  `json:"dispatch"`
	Sessions []Session `json:"sessions"`
	// Nodes matched by the selector but skipped (offline is NOT a skip reason).
	Skipped []SkippedTarget `json:"skipped,omitempty"`
}

type SkippedTarget struct {
	NodeID string    `json:"node_id"`
	Code   ErrorCode `json:"code"` // policy_denied | unsupported (agent missing) | forbidden (cordoned)
	Reason string    `json:"reason"`
}

// DispatchPreview is POST /v1/api/dispatches/preview: what a dispatch with
// the same request would do, without writing anything (review U-15).
type DispatchPreview struct {
	Targets  []DispatchTarget `json:"targets"`
	Skipped  []SkippedTarget  `json:"skipped,omitempty"`
	Autonomy Autonomy         `json:"autonomy"` // after the goal/project override chain
	// Matched nodes dropped because target.max_nodes was reached.
	Truncated int `json:"truncated,omitempty"`
}

type DispatchTarget struct {
	NodeID   string       `json:"node_id"`
	NodeName string       `json:"node_name"`
	Presence NodePresence `json:"presence"` // offline targets queue until the node returns
	Workdir  string       `json:"workdir"`
	// Profile names the effective agent profile there (V0.8); ProfileNote
	// says why none applies although one is assigned (an older daemon).
	Profile     string `json:"profile,omitempty"`
	ProfileNote string `json:"profile_note,omitempty"`
}

// StopDispatchResponse is POST /v1/api/dispatches/{id}/stop.
type StopDispatchResponse struct {
	DispatchID string   `json:"dispatch_id"`
	Stopping   []string `json:"stopping"` // session ids a stop was issued for
}

// EmergencyStopRequest is POST /v1/api/emergency-stop.
type EmergencyStopRequest struct {
	Engaged bool   `json:"engaged"`
	Reason  string `json:"reason,omitempty"`
}

// EmergencyState is the fleet-wide kill switch. While engaged the hub stops
// every active managed session and refuses new dispatches and follow-ups.
// It is synced as entity "setting", id "emergency_stop".
type EmergencyState struct {
	Engaged bool      `json:"engaged"`
	Reason  string    `json:"reason,omitempty"`
	By      string    `json:"by,omitempty"`
	At      time.Time `json:"at"`
	Stopped int       `json:"stopped,omitempty"` // sessions a stop was issued for when engaged
}

const SettingEmergencyStop = "emergency_stop"

// SettingHubID holds the hub_id created with the database (V0.6).
const SettingHubID = "hub_id"

type SendMessageRequest struct {
	Text string `json:"text"`
}

type ApprovalDecisionRequest struct {
	Decision Decision `json:"decision"`
	Note     string   `json:"note,omitempty"`
}

// WSTicketResponse is POST /v1/api/ws-ticket: a single-use credential for
// WSS /v1/api/stream?ticket=, so long-lived tokens never appear in URLs.
type WSTicketResponse struct {
	Ticket    string    `json:"ticket"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Operator login types live in scram.go (V0.6).

// WSTicketTTL bounds how long a ws ticket may sit unused.
const WSTicketTTL = 60 * time.Second

type CreateEnrollTokenRequest struct {
	MachineGroupIDs []string          `json:"machine_group_ids,omitempty"`
	Labels          map[string]string `json:"labels,omitempty"`
	TTLSec          int               `json:"ttl_sec,omitempty"`
	// MaxUses lets one token enroll several machines (V0.7), e.g. a rollout
	// to 30 machines with one command. 0 or 1 means single use.
	MaxUses int `json:"max_uses,omitempty"`
}

// MaxEnrollUses caps a multi-use enroll token.
const MaxEnrollUses = 1000

type CreateEnrollTokenResponse struct {
	Token          string            `json:"token"` // shown once
	ExpiresAt      time.Time         `json:"expires_at"`
	InstallCommand map[string]string `json:"install_command"`    // keyed by os: linux|darwin|windows
	MaxUses        int               `json:"max_uses,omitempty"` // V0.7
}

// EnrollRequest is POST /v1/enroll from a fresh daemon.
type EnrollRequest struct {
	Token         string `json:"token"`
	PublicKey     string `json:"public_key"`
	Hostname      string `json:"hostname"`
	OS            string `json:"os"`
	Arch          string `json:"arch"`
	DaemonVersion string `json:"daemon_version"`
}

type EnrollResponse struct {
	NodeID       string `json:"node_id"`
	HubURL       string `json:"hub_url"`
	HeartbeatSec int    `json:"heartbeat_sec"`
}

type InboxResponse struct {
	Counts   map[Attention]int `json:"counts"`
	Sessions []Session         `json:"sessions"`
}

// SessionFilter mirrors the query params of GET /v1/api/sessions.
type SessionFilter struct {
	GoalGroupID    string        `json:"goal,omitempty"`
	MachineGroupID string        `json:"mgrp,omitempty"`
	NodeID         string        `json:"node,omitempty"`
	AgentKind      AgentKind     `json:"agent,omitempty"`
	ProjectID      string        `json:"project,omitempty"`
	State          SessionState  `json:"state,omitempty"`
	Attention      Attention     `json:"attention,omitempty"`
	Unread         *bool         `json:"unread,omitempty"`
	Origin         SessionOrigin `json:"origin,omitempty"`
}

// ===== Configuration requests (M1) =====

type CreateProjectRequest struct {
	Name            string            `json:"name"`
	VCSRemote       string            `json:"vcs_remote,omitempty"`
	DefaultBranch   string            `json:"default_branch,omitempty"`
	DefaultAutonomy Autonomy          `json:"default_autonomy,omitempty"`
	Locations       []ProjectLocation `json:"locations,omitempty"` // node_id + path
}

type AddProjectLocationRequest struct {
	NodeID string `json:"node_id"`
	Path   string `json:"path"`
	// Locations adds several checkouts in one transaction (V0.7), e.g. the
	// same path on every machine of a group. NodeID/Path may then be empty.
	Locations []ProjectLocation `json:"locations,omitempty"`
}

// UpdateSessionRequest is PATCH /v1/api/sessions/{id} (V0.7): file a
// session under a goal ("" removes it) or rename a managed session.
type UpdateSessionRequest struct {
	Title       *string `json:"title,omitempty"`
	GoalGroupID *string `json:"goal_group_id,omitempty"`
}

// ArchiveSessionsRequest is POST /v1/api/sessions/archive (V0.7). Only
// sessions that are not running can be archived; others are reported back.
type ArchiveSessionsRequest struct {
	SessionIDs []string `json:"session_ids"`
	Archived   bool     `json:"archived"`
}

type ArchiveSessionsResponse struct {
	Changed []string `json:"changed"`
	Skipped []string `json:"skipped,omitempty"` // still running, or unknown
}

// SearchHit is one result of GET /v1/api/search?q= (V0.7): the session and
// where the text matched, with a short excerpt around the match.
type SearchHit struct {
	SessionID string `json:"session_id"`
	Where     string `json:"where"` // title | input | reply | transcript
	Snippet   string `json:"snippet"`
}

// UpdateGoalGroupRequest is PATCH /v1/api/goal-groups/{id} (V0.7).
type UpdateGoalGroupRequest struct {
	Name            *string   `json:"name,omitempty"`
	Description     *string   `json:"description,omitempty"`
	DefaultAutonomy *Autonomy `json:"default_autonomy,omitempty"`
	Archived        *bool     `json:"archived,omitempty"`
	Instructions    *string   `json:"instructions,omitempty"` // V0.8
}

// RetryDispatchRequest is POST /v1/api/dispatches/{id}/retry (V0.7): run the
// same instruction again on the listed nodes, or, when empty, on every node
// whose latest session of this dispatch failed or was lost. New sessions
// join the same dispatch, so the batch keeps its history.
type RetryDispatchRequest struct {
	NodeIDs []string `json:"node_ids,omitempty"`
}

// UpdateProjectRequest is PATCH /v1/api/projects/{id} (V0.7).
type UpdateProjectRequest struct {
	Name         *string `json:"name,omitempty"`
	VCSRemote    *string `json:"vcs_remote,omitempty"`
	Instructions *string `json:"instructions,omitempty"` // V0.8
}

// MergeProjectsRequest is POST /v1/api/projects/{id}/merge (V0.7): the
// listed projects are folded into {id}. Their checkouts and sessions move
// over and they are deleted. Used when the same repository was discovered
// on several machines as separate projects.
type MergeProjectsRequest struct {
	ProjectIDs []string `json:"project_ids"`
}

type CreateMachineGroupRequest struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	NodeIDs     []string `json:"node_ids,omitempty"`
}

type CreateGoalGroupRequest struct {
	Name            string   `json:"name"`
	Description     string   `json:"description,omitempty"`
	DefaultAutonomy Autonomy `json:"default_autonomy,omitempty"`
	Instructions    string   `json:"instructions,omitempty"` // V0.8
}

type UpdateNodeRequest struct {
	Name       *string           `json:"name,omitempty"`
	Labels     map[string]string `json:"labels,omitempty"`
	AdminState *NodeAdminState   `json:"admin_state,omitempty"`
}
