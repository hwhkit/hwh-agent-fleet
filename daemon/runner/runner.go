// Package runner defines the per-session host process contract
// (docs/adapters.md §3). One runner per session, detached from the daemon's
// process group so daemon restarts/upgrades never kill running work.
package runner

import (
	"encoding/json"
	"time"

	"agentfleet/proto"
)

// Op is a control operation sent by the daemon over ctl.sock (JSON lines).
type Op string

const (
	OpSend      Op = "send"
	OpInterrupt Op = "interrupt"
	OpApprove   Op = "approve"
	OpStop      Op = "stop"
	OpStatus    Op = "status"
)

type ControlRequest struct {
	ID         string         `json:"id"`
	Op         Op             `json:"op"`
	TurnID     string         `json:"turn_id,omitempty"`
	Text       string         `json:"text,omitempty"`
	ApprovalID string         `json:"approval_id,omitempty"`
	Decision   proto.Decision `json:"decision,omitempty"`
}

type ControlResponse struct {
	ID    string `json:"id"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	Meta  *Meta  `json:"meta,omitempty"` // for status
}

// Record is one line of events.jsonl. Kind/Body use proto event kinds and bodies.
type Record struct {
	RSeq   uint64          `json:"rseq"` // per-session monotonic, daemon dedupes on it
	At     time.Time       `json:"at"`
	Kind   proto.EventKind `json:"kind"`
	TurnID string          `json:"turn_id,omitempty"`
	Body   json.RawMessage `json:"body,omitempty"`
}

// Meta is meta.json, rewritten atomically on every state change.
type Meta struct {
	SessionID       string             `json:"session_id"`
	PID             int                `json:"pid"`
	StartedAt       time.Time          `json:"started_at"`
	AgentKind       proto.AgentKind    `json:"agent_kind"`
	NativeSessionID string             `json:"native_session_id,omitempty"`
	State           proto.SessionState `json:"state"`
	StateVersion    uint64             `json:"state_version"`
	TurnInFlight    string             `json:"turn_in_flight,omitempty"`
}

// ReconcileOnDaemonStart decides what to report for a session directory found
// at daemon startup. alive = pid exists and ctl.sock accepts connections.
func ReconcileOnDaemonStart(m Meta, alive bool) (report proto.SessionState, reattach bool) {
	if alive {
		return m.State, true
	}
	if m.TurnInFlight != "" || m.State == proto.SessionStarting {
		return proto.SessionLost, false
	}
	return m.State, false // idle/failed/stopped sessions survive without a process
}
