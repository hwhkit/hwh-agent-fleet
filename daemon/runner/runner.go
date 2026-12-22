// Package runner implements the per-session host process
// (adapters.md §3). One runner per session, detached from the daemon's
// process group so daemon restarts/upgrades never kill running work.
//
// The daemon and the runner share a session directory:
//
//	spec.json    static session spec (daemon writes once)
//	meta.json    live state, rewritten atomically by whoever owns the session
//	             (the runner while alive, the daemon otherwise)
//	turn.json    a queued turn for a runner that is about to start (consumed)
//	events.jsonl normalized events appended by the runner, tailed by the daemon
//	runner.log   runner stdout/stderr
package runner

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"agentfleet/adapters"
	"agentfleet/proto"
)

const (
	SpecFile   = "spec.json"
	MetaFile   = "meta.json"
	TurnFile   = "turn.json"
	EventsFile = "events.jsonl"
	LogFile    = "runner.log"
)

// ResumePrompt is used for session.resume of a lost session.
const ResumePrompt = "The previous run was interrupted unexpectedly (machine restart or crash). Continue the task from where you left off."

// Op is a control operation sent by the daemon over the control socket (JSON lines).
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
	Note       string         `json:"note,omitempty"` // operator note forwarded with an approval decision
	// Profile goes with OpSend (V0.8), and the values of the secrets it
	// names, in memory only.
	Profile *proto.EffectiveProfile `json:"profile,omitempty"`
	Secrets map[string]string       `json:"secrets,omitempty"`
}

// SecretsEnv carries secret values (JSON) to a runner started for a turn
// that needs them; the runner unsets it at once (V0.8).
const SecretsEnv = "AGENT_FLEET_SECRETS"

type ControlResponse struct {
	ID    string `json:"id"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	Meta  *Meta  `json:"meta,omitempty"` // for status
}

// Record is one line of events.jsonl. Kind/Body use proto event kinds and bodies.
type Record struct {
	RSeq   uint64          `json:"rseq"` // per-session monotonic; event ids derive from it
	At     time.Time       `json:"at"`
	Kind   proto.EventKind `json:"kind"`
	TurnID string          `json:"turn_id,omitempty"`
	Body   json.RawMessage `json:"body,omitempty"`
}

// ErrExiting is the control error of a runner that is shutting down after
// its idle timeout; the daemon waits for it to exit and starts a new one.
const ErrExiting = "runner is exiting"

// Spec is spec.json.
type Spec struct {
	SessionID    string            `json:"session_id"`
	AgentKind    proto.AgentKind   `json:"agent_kind"`
	Workdir      string            `json:"workdir"`
	Autonomy     proto.Autonomy    `json:"autonomy"` // already capped by node policy
	Env          []string          `json:"env,omitempty"`
	AgentOptions map[string]string `json:"agent_options,omitempty"` // from node policy
	// Agent is set when the agent comes from a policy definition (V0.8).
	Agent *adapters.AgentSpec `json:"agent,omitempty"`
}

// Turn is turn.json.
type Turn struct {
	TurnID string `json:"turn_id"`
	Text   string `json:"text"`
	// Profile is the agent profile for this turn (V0.8). KeepProfile runs
	// with the previous turn's profile (a resumed turn has none of its own).
	Profile     *proto.EffectiveProfile `json:"profile,omitempty"`
	KeepProfile bool                    `json:"keep_profile,omitempty"`
}

// ProfileFile holds the profile of the latest turn (profile.json).
const ProfileFile = "profile.json"

// Meta is meta.json.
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
// at daemon startup. alive = the control socket accepts connections.
func ReconcileOnDaemonStart(m Meta, alive bool) (report proto.SessionState, reattach bool) {
	if alive {
		return m.State, true
	}
	if m.State == proto.SessionStopping {
		return proto.SessionStopped, false // the runner died after being asked to stop (review U-05)
	}
	if m.TurnInFlight != "" || m.State == proto.SessionStarting || m.State == proto.SessionRunning ||
		m.State == proto.SessionAwaitingApproval || m.State == proto.SessionAwaitingInput {
		return proto.SessionLost, false
	}
	return m.State, false // idle/failed/stopped sessions survive without a process
}

// ---------------------------------------------------------------------------
// file helpers shared with the daemon

func ReadJSON(path string, v any) error {
	var err error
	for i := 0; i < 5; i++ { // Windows may briefly deny access during a rename
		var b []byte
		if b, err = os.ReadFile(path); err == nil {
			return json.Unmarshal(b, v)
		}
		if errors.Is(err, os.ErrNotExist) {
			return err
		}
		time.Sleep(20 * time.Millisecond)
	}
	return err
}

// WriteJSONAtomic writes via temp file + fsync + rename.
func WriteJSONAtomic(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(path, b, 0o600)
}

// WriteFileAtomic makes the new content durable before it becomes visible:
// a power loss leaves either the old or the new file, never a torn one
// (review U-14). The rename is retried because Windows briefly denies it
// while another process has the target open.
func WriteFileAtomic(path string, b []byte, mode os.FileMode) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	for i := 0; ; i++ {
		if err = os.Rename(tmp, path); err == nil || i == 5 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err == nil {
		syncDir(filepath.Dir(path))
	}
	return err
}

// syncDir persists a rename on Unix; directories cannot be fsynced on Windows.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
}

func ReadMeta(dir string) (Meta, error) {
	var m Meta
	err := ReadJSON(filepath.Join(dir, MetaFile), &m)
	return m, err
}

func WriteMeta(dir string, m Meta) error { return WriteJSONAtomic(filepath.Join(dir, MetaFile), m) }

// LastRSeq scans events.jsonl for the highest rseq (0 if none).
func LastRSeq(dir string) uint64 {
	f, err := os.Open(filepath.Join(dir, EventsFile))
	if err != nil {
		return 0
	}
	defer f.Close()
	var last uint64
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), proto.MaxFrameBytes)
	for sc.Scan() {
		var r struct {
			RSeq uint64 `json:"rseq"`
		}
		if json.Unmarshal(sc.Bytes(), &r) == nil && r.RSeq > last {
			last = r.RSeq
		}
	}
	return last
}
