package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"agentfleet/adapters"
	"agentfleet/daemon/ipc"
	"agentfleet/daemon/runner"
	"agentfleet/proto"
)

// SessionManager applies session commands and bridges runners to the outbox.
// Ownership of meta.json: the runner while it is alive, the daemon otherwise.
type SessionManager struct {
	d       *Daemon
	mu      sync.Mutex
	tailers map[string]*tailer
	wg      sync.WaitGroup
	ctx     context.Context
	cancel  context.CancelFunc
}

type tailer struct{ again bool }

func newSessionManager(d *Daemon) *SessionManager {
	ctx, cancel := context.WithCancel(context.Background())
	return &SessionManager{d: d, tailers: map[string]*tailer{}, ctx: ctx, cancel: cancel}
}

func (m *SessionManager) dir(id string) string  { return m.d.opts.Paths.Session(id) }
func (m *SessionManager) sock(id string) string { return m.d.opts.Paths.ControlSocket(id) }

// ---------------------------------------------------------------------------
// command handling

func (m *SessionManager) handle(cmd proto.CommandPayload) {
	d := m.d
	reject := func(code proto.ErrorCode, format string, a ...any) {
		d.emit(proto.EvtCommandRejected, cmd.SessionID, cmd.CommandID,
			proto.CommandErrorBody{Code: code, Message: fmt.Sprintf(format, a...)})
	}
	done := func() {
		d.emit(proto.EvtCommandAccepted, cmd.SessionID, cmd.CommandID, proto.EmptyBody{})
		d.emit(proto.EvtCommandCompleted, cmd.SessionID, cmd.CommandID, proto.CommandCompletedBody{})
	}
	if cmd.Kind == proto.CmdNoop {
		d.emit(proto.EvtCommandCompleted, "", cmd.CommandID, proto.CommandCompletedBody{})
		return
	}
	if cmd.Deadline != nil && time.Now().After(*cmd.Deadline) {
		reject(proto.ErrConflict, "deadline passed before the node could apply the command")
		return
	}
	body, err := cmd.DecodeBody()
	var uk *proto.ErrUnknownKind
	if errors.As(err, &uk) {
		reject(proto.ErrUnsupported, "unknown command kind %s", cmd.Kind)
		return
	} else if err != nil {
		reject(proto.ErrBadRequest, "%v", err)
		return
	}
	d.log.Info("command", "kind", cmd.Kind, "session", cmd.SessionID, "id", cmd.CommandID)

	switch b := body.(type) {
	case *proto.SessionStartBody:
		m.start(cmd, b)
	case *proto.SessionSendBody:
		m.send(cmd, b, reject, done)
	case *proto.ApprovalDecideBody:
		if !m.alive(cmd.SessionID) {
			reject(proto.ErrConflict, "session runner is not running")
			return
		}
		if r, err := m.ctl(cmd.SessionID, runner.ControlRequest{Op: runner.OpApprove, ApprovalID: b.ApprovalID, Decision: b.Decision, Note: b.Note}); err != nil || !r.OK {
			reject(proto.ErrInvalidTransition, "%s", errText(r, err))
			return
		}
		done()
	case *proto.NodeConfigureBody:
		if b.Observe != nil {
			if err := d.setObserve(*b.Observe); err != nil {
				reject(proto.ErrInternal, "persist observe: %v", err)
				return
			}
		}
		done() // labels are hub-side; heartbeat applies on the next connect
	case *proto.EmptyBody:
		switch cmd.Kind {
		case proto.CmdSessionInterrupt:
			if m.alive(cmd.SessionID) {
				if r, err := m.ctl(cmd.SessionID, runner.ControlRequest{Op: runner.OpInterrupt}); err != nil || !r.OK {
					reject(proto.ErrInvalidTransition, "%s", errText(r, err))
					return
				}
			}
			done()
		case proto.CmdSessionStop:
			m.stop(cmd, reject, done)
		case proto.CmdSessionResume:
			m.resume(cmd, reject, done)
		default:
			reject(proto.ErrUnsupported, "%s is not supported by this daemon yet", cmd.Kind)
		}
	default:
		reject(proto.ErrUnsupported, "%s is not supported by this daemon yet", cmd.Kind)
	}
}

func (m *SessionManager) start(cmd proto.CommandPayload, b *proto.SessionStartBody) {
	d, id := m.d, cmd.SessionID
	reject := func(code proto.ErrorCode, format string, a ...any) {
		d.emit(proto.EvtCommandRejected, id, cmd.CommandID, proto.CommandErrorBody{Code: code, Message: fmt.Sprintf(format, a...)})
	}
	dir := m.dir(id)
	if _, err := runner.ReadMeta(dir); err == nil {
		// Replayed after a crash: already applied.
		d.emit(proto.EvtCommandAccepted, id, cmd.CommandID, proto.EmptyBody{})
		d.emit(proto.EvtCommandCompleted, id, cmd.CommandID, proto.CommandCompletedBody{})
		m.startTailer(id)
		return
	}
	if _, ok := adapters.Get(b.AgentKind); !ok {
		reject(proto.ErrUnsupported, "no adapter for %s on this node", b.AgentKind)
		return
	}
	if !d.policy.AgentAllowed(b.AgentKind) {
		reject(proto.ErrPolicyDenied, "%s is not allowed by node policy", b.AgentKind)
		return
	}
	workdir := b.Project.Path
	if workdir == "" {
		reject(proto.ErrUnsupported, "project %s has no known path on this node", b.Project.ID)
		return
	}
	if fi, err := os.Stat(workdir); err != nil || !fi.IsDir() {
		reject(proto.ErrNotFound, "workdir %s does not exist", workdir)
		return
	}
	if !d.policy.PathAllowed(workdir) {
		reject(proto.ErrPolicyDenied, "workdir %s is outside allowed_project_roots", workdir)
		return
	}
	if max := d.policy.MaxConcurrent; max > 0 && m.activeCount() >= max {
		reject(proto.ErrPolicyDenied, "max_concurrent_sessions (%d) reached", max)
		return
	}
	autonomy := proto.ResolveAutonomy(b.Autonomy, "", "", d.policy.MaxAutonomy)
	d.emit(proto.EvtCommandAccepted, id, cmd.CommandID, proto.EmptyBody{})

	fail := func(err error) {
		d.emit(proto.EvtCommandFailed, id, cmd.CommandID, proto.CommandErrorBody{Code: proto.ErrInternal, Message: err.Error()})
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fail(err)
		return
	}
	spec := runner.Spec{SessionID: id, AgentKind: b.AgentKind, Workdir: workdir, Autonomy: autonomy,
		AgentOptions: d.policy.AgentOptions[b.AgentKind]}
	meta := runner.Meta{SessionID: id, AgentKind: b.AgentKind, State: proto.SessionPending,
		NativeSessionID: b.NativeResumeID}
	if err := runner.WriteJSONAtomic(filepath.Join(dir, runner.SpecFile), spec); err != nil {
		fail(err)
		return
	}
	if err := runner.WriteJSONAtomic(filepath.Join(dir, runner.TurnFile), runner.Turn{TurnID: b.TurnID, Text: b.Instruction}); err != nil {
		fail(err)
		return
	}
	if err := m.writeState(&meta, proto.SessionStarting, "", ""); err != nil {
		fail(err)
		return
	}
	if err := m.spawn(id); err != nil {
		_ = m.writeState(&meta, proto.SessionFailed, proto.OutcomeError, "failed to start runner: "+err.Error())
		fail(err)
		return
	}
	d.emit(proto.EvtCommandCompleted, id, cmd.CommandID, proto.CommandCompletedBody{})
}

func (m *SessionManager) send(cmd proto.CommandPayload, b *proto.SessionSendBody, reject func(proto.ErrorCode, string, ...any), done func()) {
	id := cmd.SessionID
	meta, err := runner.ReadMeta(m.dir(id))
	if err != nil {
		reject(proto.ErrNotFound, "session %s is unknown on this node", id)
		return
	}
	if m.alive(id) {
		r, err := m.ctl(id, runner.ControlRequest{Op: runner.OpSend, TurnID: b.TurnID, Text: b.Text})
		if err != nil || !r.OK {
			reject(proto.ErrInvalidTransition, "%s", errText(r, err))
			return
		}
		done()
		return
	}
	if !proto.AcceptsFollowUp(meta.State) {
		reject(proto.ErrInvalidTransition, "session is %s; cannot accept a follow-up", meta.State)
		return
	}
	if err := runner.WriteJSONAtomic(filepath.Join(m.dir(id), runner.TurnFile), runner.Turn{TurnID: b.TurnID, Text: b.Text}); err != nil {
		reject(proto.ErrInternal, "%v", err)
		return
	}
	if err := m.spawn(id); err != nil {
		reject(proto.ErrInternal, "failed to start runner: %v", err)
		return
	}
	done()
}

func (m *SessionManager) stop(cmd proto.CommandPayload, reject func(proto.ErrorCode, string, ...any), done func()) {
	id := cmd.SessionID
	if m.alive(id) {
		if r, err := m.ctl(id, runner.ControlRequest{Op: runner.OpStop}); err != nil || !r.OK {
			reject(proto.ErrInvalidTransition, "%s", errText(r, err))
			return
		}
		done()
		return
	}
	meta, err := runner.ReadMeta(m.dir(id))
	if err != nil {
		reject(proto.ErrNotFound, "session %s is unknown on this node", id)
		return
	}
	if meta.State != proto.SessionStopped {
		if proto.SessionMachine.Can(meta.State, proto.SessionStopping) {
			_ = m.writeState(&meta, proto.SessionStopping, "", "")
		}
		if err := m.writeState(&meta, proto.SessionStopped, "", ""); err != nil {
			reject(proto.ErrInvalidTransition, "%v", err)
			return
		}
	}
	done()
}

func (m *SessionManager) resume(cmd proto.CommandPayload, reject func(proto.ErrorCode, string, ...any), done func()) {
	id := cmd.SessionID
	meta, err := runner.ReadMeta(m.dir(id))
	if err != nil {
		reject(proto.ErrNotFound, "session %s is unknown on this node", id)
		return
	}
	if meta.State != proto.SessionLost || m.alive(id) {
		reject(proto.ErrInvalidTransition, "only lost sessions can be resumed (session is %s)", meta.State)
		return
	}
	turn := runner.Turn{TurnID: proto.NewID(proto.PrefixTurn), Text: runner.ResumePrompt}
	if err := runner.WriteJSONAtomic(filepath.Join(m.dir(id), runner.TurnFile), turn); err != nil {
		reject(proto.ErrInternal, "%v", err)
		return
	}
	if err := m.spawn(id); err != nil {
		reject(proto.ErrInternal, "failed to start runner: %v", err)
		return
	}
	done()
}

// writeState is a daemon-owned transition (runner not alive). It updates
// meta.json and reports session.state directly through the outbox.
func (m *SessionManager) writeState(meta *runner.Meta, to proto.SessionState, outcome proto.TurnOutcome, reason string) error {
	prev := meta.State
	if err := proto.SessionMachine.Check(prev, to); err != nil {
		return err
	}
	meta.State = to
	meta.StateVersion++
	if to == proto.SessionLost || to == proto.SessionStopped {
		meta.TurnInFlight = ""
	}
	if err := runner.WriteMeta(m.dir(meta.SessionID), *meta); err != nil {
		return err
	}
	m.d.emit(proto.EvtSessionState, meta.SessionID, "", proto.SessionStateBody{State: to, Prev: prev,
		Version: meta.StateVersion, Outcome: outcome, Reason: reason})
	return nil
}

func (m *SessionManager) activeCount() int {
	n := 0
	entries, _ := os.ReadDir(filepath.Join(m.d.opts.Paths.State, "sessions"))
	for _, e := range entries {
		if meta, err := runner.ReadMeta(filepath.Join(m.d.opts.Paths.State, "sessions", e.Name())); err == nil {
			switch meta.State {
			case proto.SessionStarting, proto.SessionRunning, proto.SessionAwaitingApproval, proto.SessionAwaitingInput:
				n++
			}
		}
	}
	return n
}

// ---------------------------------------------------------------------------
// runner processes

func (m *SessionManager) spawn(id string) error {
	dir, sock := m.dir(id), m.sock(id)
	cmd, err := m.d.opts.RunnerCommand(dir, sock)
	if err != nil {
		return err
	}
	logf, err := os.OpenFile(filepath.Join(dir, runner.LogFile), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer logf.Close()
	cmd.Stdout, cmd.Stderr, cmd.Stdin = logf, logf, nil
	if cmd.Env == nil {
		cmd.Env = os.Environ()
	}
	cmd.Env = m.d.policy.FilterEnv(cmd.Env) // runners and agents inherit the filtered env
	if err := startDetached(cmd); err != nil {
		return err
	}
	go cmd.Wait() // reap; the runner outlives us if the daemon exits first
	m.startTailer(id)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if m.alive(id) {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	// The runner may have finished a very short turn already; that is fine.
	return nil
}

func (m *SessionManager) alive(id string) bool {
	c, err := ipc.Dial(m.sock(id), time.Second)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func (m *SessionManager) ctl(id string, req runner.ControlRequest) (runner.ControlResponse, error) {
	var resp runner.ControlResponse
	c, err := ipc.Dial(m.sock(id), 2*time.Second)
	if err != nil {
		return resp, err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	req.ID = proto.NewMsgID()
	b, _ := json.Marshal(req)
	if _, err := c.Write(append(b, '\n')); err != nil {
		return resp, err
	}
	sc := bufio.NewScanner(c)
	sc.Buffer(make([]byte, 64*1024), proto.MaxFrameBytes)
	if !sc.Scan() {
		return resp, fmt.Errorf("runner closed control connection: %v", sc.Err())
	}
	err = json.Unmarshal(sc.Bytes(), &resp)
	return resp, err
}

func errText(r runner.ControlResponse, err error) string {
	if err != nil {
		return err.Error()
	}
	return r.Error
}

// reconcile runs at daemon start: re-attach to live runners, report sessions
// whose runner vanished mid-turn as lost, and resume tailing.
func (m *SessionManager) reconcile() error {
	root := filepath.Join(m.d.opts.Paths.State, "sessions")
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		id := e.Name()
		meta, err := runner.ReadMeta(filepath.Join(root, id))
		if err != nil {
			continue
		}
		alive := m.alive(id)
		st, _ := runner.ReconcileOnDaemonStart(meta, alive)
		switch {
		case alive || st == meta.State:
		case st == proto.SessionLost:
			m.d.log.Warn("runner vanished; marking session lost", "session", id, "was", meta.State)
			if err := m.writeState(&meta, proto.SessionLost, "", "runner exited unexpectedly (machine restart or crash)"); err != nil {
				m.d.log.Error("mark lost", "session", id, "err", err)
			}
		case st == proto.SessionStopped:
			m.d.log.Info("runner gone while stopping; marking session stopped", "session", id)
			if err := m.writeState(&meta, proto.SessionStopped, "", ""); err != nil {
				m.d.log.Error("mark stopped", "session", id, "err", err)
			}
		}
		m.startTailer(id)
	}
	return nil
}

// ---------------------------------------------------------------------------
// tailing events.jsonl into the outbox

func (m *SessionManager) startTailer(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if t := m.tailers[id]; t != nil {
		t.again = true
		return
	}
	t := &tailer{}
	m.tailers[id] = t
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.tail(id, t)
	}()
}

func (m *SessionManager) stopTailers() {
	m.cancel()
	m.wg.Wait()
}

var eventNS = uuid.MustParse("5b0c2f4e-8d4a-4f61-9a65-4b1f0f6a7e10")

// recordEventID is deterministic so a record re-sent after a crash is
// recognised by the hub as a duplicate.
func recordEventID(sessionID string, rseq uint64) string {
	u := uuid.NewSHA1(eventNS, []byte(sessionID+":"+strconv.FormatUint(rseq, 10)))
	return string(proto.PrefixEvent) + "_" + strings.ReplaceAll(u.String(), "-", "")
}

func (m *SessionManager) tail(id string, t *tailer) {
	dir := m.dir(id)
	offPath := filepath.Join(dir, "tail.offset")
	var off int64
	if b, err := os.ReadFile(offPath); err == nil {
		off, _ = strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	}
	idle := 0
	for {
		progressed := false
		if f, err := os.Open(filepath.Join(dir, runner.EventsFile)); err == nil {
			if _, err := f.Seek(off, 0); err == nil {
				r := bufio.NewReaderSize(f, 64*1024)
				for {
					line, err := r.ReadBytes('\n')
					if err != nil {
						break // partial line: wait for the rest
					}
					m.forward(id, line)
					off += int64(len(line))
					progressed = true
				}
			}
			f.Close()
		}
		if progressed {
			_ = os.WriteFile(offPath, []byte(strconv.FormatInt(off, 10)), 0o600)
			idle = 0
		} else {
			idle++
		}
		// After ~2s without progress, exit if no runner is serving this session.
		if idle >= 8 && !m.alive(id) {
			m.mu.Lock()
			if t.again {
				t.again, idle = false, 0
				m.mu.Unlock()
				continue
			}
			delete(m.tailers, id)
			m.mu.Unlock()
			return
		}
		select {
		case <-m.ctx.Done():
			return
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (m *SessionManager) forward(id string, line []byte) {
	var rec runner.Record
	if err := json.Unmarshal(line, &rec); err != nil {
		m.d.log.Warn("bad runner record", "session", id, "err", err)
		return
	}
	ev := proto.EventPayload{EventID: recordEventID(id, rec.RSeq), Kind: rec.Kind, SessionID: id, At: rec.At, Body: rec.Body}
	if _, err := m.d.outbox.Append(ev); err != nil {
		m.d.log.Error("outbox append", "session", id, "err", err)
	}
}
