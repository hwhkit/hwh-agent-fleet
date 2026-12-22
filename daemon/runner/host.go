package runner

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"agentfleet/adapters"
	"agentfleet/daemon/ipc"
	"agentfleet/proto"
)

// IdleExit is how long a runner with no turn in flight stays resident. The
// daemon respawns it on the next session.send.
var IdleExit = 30 * time.Minute

// Main is the entry point of `fleet-daemon runner --dir <session dir> --sock <path>`.
func Main(args []string) int {
	fs := flag.NewFlagSet("runner", flag.ContinueOnError)
	dir := fs.String("dir", "", "session directory")
	sock := fs.String("sock", "", "control socket path")
	if err := fs.Parse(args); err != nil || *dir == "" || *sock == "" {
		fmt.Fprintln(os.Stderr, "usage: runner --dir <session dir> --sock <socket>")
		return 2
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if v, err := time.ParseDuration(os.Getenv("AGENT_FLEET_RUNNER_IDLE")); err == nil && v > 0 {
		IdleExit = v
	}
	h, err := newHost(*dir, *sock, log)
	if err != nil {
		log.Error("runner init", "err", err)
		return 1
	}
	if err := h.run(); err != nil {
		log.Error("runner exit", "err", err)
		return 1
	}
	return 0
}

type turnReq struct {
	id, text string
	profile  *proto.EffectiveProfile
	keep     bool // use the previous turn's profile
}

type host struct {
	dir, sock string
	log       *slog.Logger
	spec      Spec
	adapter   adapters.Adapter

	mu          sync.Mutex
	meta        Meta
	rseq        uint64
	events      *os.File
	queued      *turnReq
	inFlight    bool
	ctl         chan adapters.Control
	stopReq     bool
	exiting     bool              // idle exit decided: refuse new turns so none is lost
	secrets     map[string]string // V0.8: values for the profile's secrets, memory only
	wakeCh      chan struct{}
	done        chan struct{}
	closeDoneFn sync.Once
}

func newHost(dir, sock string, log *slog.Logger) (*host, error) {
	h := &host{dir: dir, sock: sock, log: log, wakeCh: make(chan struct{}, 1), done: make(chan struct{}), secrets: map[string]string{}}
	// Secrets arrive in one environment variable; take them out of the
	// environment at once so nothing else inherits them wholesale.
	if v, ok := os.LookupEnv(SecretsEnv); ok {
		_ = json.Unmarshal([]byte(v), &h.secrets)
		_ = os.Unsetenv(SecretsEnv)
	}
	if err := ReadJSON(filepath.Join(dir, SpecFile), &h.spec); err != nil {
		return nil, fmt.Errorf("spec: %w", err)
	}
	m, err := ReadMeta(dir)
	if err != nil {
		return nil, fmt.Errorf("meta: %w", err)
	}
	h.meta = m
	a, ok := adapters.Get(h.spec.AgentKind)
	if !ok && h.spec.Agent != nil && h.spec.Agent.Kind == h.spec.AgentKind {
		if a, err = adapters.FromSpec(*h.spec.Agent); err != nil {
			return nil, err
		}
		ok = true
	}
	if !ok {
		return nil, fmt.Errorf("no adapter for %s", h.spec.AgentKind)
	}
	h.adapter = a
	h.rseq = LastRSeq(dir)
	h.events, err = os.OpenFile(filepath.Join(dir, EventsFile), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	return h, err
}

func (h *host) run() error {
	defer h.events.Close()
	if c, ok := h.adapter.(adapters.Closer); ok {
		defer c.Close() // e.g. an ACP agent process kept across turns
	}
	// Refuse to run twice: if someone answers on the socket, a runner is alive.
	if c, err := ipc.Dial(h.sock, time.Second); err == nil {
		c.Close()
		return errors.New("another runner is serving this session")
	}
	ln, err := ipc.Listen(h.sock)
	if err != nil {
		return fmt.Errorf("listen %s: %w", h.sock, err)
	}
	defer func() { ln.Close(); ipc.Cleanup(h.sock) }()
	go h.serve(ln)

	h.mu.Lock()
	h.meta.PID, h.meta.StartedAt = os.Getpid(), time.Now().UTC()
	if h.meta.State == proto.SessionLost {
		_ = h.setStateLocked(proto.SessionStarting, "", "resuming")
	}
	_ = WriteMeta(h.dir, h.meta)
	var t Turn
	if err := ReadJSON(filepath.Join(h.dir, TurnFile), &t); err == nil {
		h.queued = &turnReq{id: t.TurnID, text: t.Text, profile: t.Profile, keep: t.KeepProfile}
		_ = os.Remove(filepath.Join(h.dir, TurnFile))
	}
	if h.queued == nil && h.meta.State == proto.SessionStarting {
		_ = h.setStateLocked(proto.SessionFailed, proto.OutcomeError, "runner started without a turn")
		h.mu.Unlock()
		return nil
	}
	h.mu.Unlock()

	idle := time.NewTimer(IdleExit)
	defer idle.Stop()
	for {
		h.mu.Lock()
		next, stop := h.queued, h.stopReq
		h.queued = nil
		if next != nil {
			h.inFlight = true
			h.ctl = make(chan adapters.Control, 4)
		}
		h.mu.Unlock()
		if stop {
			h.finishStop()
			return nil
		}
		if next != nil {
			h.runTurn(*next)
			idle.Reset(IdleExit)
			continue
		}
		select {
		case <-h.wakeCh:
		case <-idle.C:
			// A follow-up may have been accepted just as the timer fired:
			// run it instead of exiting with it queued.
			h.mu.Lock()
			if h.queued != nil || h.stopReq {
				h.mu.Unlock()
				continue
			}
			h.exiting = true
			h.mu.Unlock()
			h.log.Info("idle exit")
			return nil
		}
	}
}

// lastProfile is the profile the previous turn ran with.
func (h *host) lastProfile() *proto.EffectiveProfile {
	var p *proto.EffectiveProfile
	_ = ReadJSON(filepath.Join(h.dir, ProfileFile), &p)
	return p
}

// profileNote tells the conversation when the agent profile changes
// between turns (design §5.2: "配置档 v3 → v4").
func profileNote(prev, cur *proto.EffectiveProfile) string {
	switch {
	case prev == nil && cur == nil:
		return ""
	case prev == nil:
		return "使用配置档：" + cur.Label()
	case cur == nil:
		return "不再使用配置档（之前：" + prev.Label() + "）"
	case prev.SHA256 == cur.SHA256:
		return ""
	case prev.Label() == cur.Label():
		return "配置档内容已更新：" + cur.Label()
	default:
		return "配置档：" + prev.Label() + " → " + cur.Label()
	}
}

func (h *host) wake() {
	select {
	case h.wakeCh <- struct{}{}:
	default:
	}
}

func (h *host) runTurn(t turnReq) {
	h.mu.Lock()
	if err := h.setStateLocked(proto.SessionRunning, "", ""); err != nil {
		h.log.Error("cannot start turn", "err", err)
		h.inFlight = false
		h.mu.Unlock()
		return
	}
	h.meta.TurnInFlight = t.id
	_ = WriteMeta(h.dir, h.meta)
	native, ctl := h.meta.NativeSessionID, h.ctl
	h.recordLocked(proto.EvtTurnStarted, t.id, proto.TurnStartedBody{TurnID: t.id})
	h.recordLocked(proto.EvtSessionMessage, t.id, proto.SessionMessageBody{TurnID: t.id, Role: proto.RoleUser, Text: t.text})
	prev := h.lastProfile()
	prof := t.profile
	if t.keep {
		prof = prev
	}
	if note := profileNote(prev, prof); note != "" {
		h.recordLocked(proto.EvtSessionMessage, t.id, proto.SessionMessageBody{TurnID: t.id, Role: proto.RoleSystem, Tool: "profile", Text: note})
	}
	_ = WriteJSONAtomic(filepath.Join(h.dir, ProfileFile), prof) // names only, never secret values
	var secretEnv []string
	if prof != nil {
		for _, name := range prof.Body.Secrets {
			if v, ok := h.secrets[name]; ok {
				secretEnv = append(secretEnv, name+"="+v)
			}
		}
	}
	h.mu.Unlock()

	env := h.spec.Env
	if prof != nil && len(prof.Body.Env) > 0 {
		env = append([]string{}, env...)
		keys := make([]string, 0, len(prof.Body.Env))
		for k := range prof.Body.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			env = append(env, k+"="+prof.Body.Env[k])
		}
	}
	if len(secretEnv) > 0 {
		env = append(append([]string{}, env...), secretEnv...)
	}
	spec := adapters.TurnSpec{SessionID: h.spec.SessionID, TurnID: t.id, Workdir: h.spec.Workdir, Prompt: t.text,
		Autonomy: h.spec.Autonomy, NativeSessionID: native, Env: env, Options: h.spec.AgentOptions,
		ApprovalAddr: h.sock + "-apv", StateDir: h.dir, Profile: prof}
	res, err := h.adapter.RunTurn(context.Background(), spec, &sink{h: h, turnID: t.id}, ctl)
	if err != nil {
		res.Outcome, res.Summary = proto.OutcomeError, err.Error()
	}
	if res.Outcome == "" {
		res.Outcome = proto.OutcomeSuccess
	}
	git := GitSummary(context.Background(), h.spec.Workdir) // outside the lock: may take a moment

	h.mu.Lock()
	defer h.mu.Unlock()
	if res.NativeSessionID != "" {
		h.meta.NativeSessionID = res.NativeSessionID
	}
	h.meta.TurnInFlight = ""
	h.inFlight = false
	if git != nil {
		h.recordLocked(proto.EvtGitSummary, t.id, git)
	}
	h.recordLocked(proto.EvtTurnCompleted, t.id, proto.TurnCompletedBody{TurnID: t.id, Outcome: res.Outcome,
		Summary: res.Summary, NativeSessionID: h.meta.NativeSessionID, Usage: res.Usage})
	to := proto.SessionIdle
	if res.Outcome == proto.OutcomeError {
		to = proto.SessionFailed
	}
	reason := ""
	if to == proto.SessionFailed {
		reason = res.Summary
	}
	_ = h.setStateLocked(to, res.Outcome, reason)
}

func (h *host) finishStop() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.meta.State != proto.SessionStopped {
		if h.meta.State != proto.SessionStopping {
			_ = h.setStateLocked(proto.SessionStopping, "", "")
		}
		_ = h.setStateLocked(proto.SessionStopped, "", "")
	}
}

// setStateLocked performs a checked transition and records it.
func (h *host) setStateLocked(to proto.SessionState, outcome proto.TurnOutcome, reason string) error {
	prev := h.meta.State
	if prev == to {
		return nil
	}
	if err := proto.SessionMachine.Check(prev, to); err != nil {
		h.log.Error("illegal transition refused", "err", err)
		return err
	}
	h.meta.State = to
	h.meta.StateVersion++
	if err := WriteMeta(h.dir, h.meta); err != nil {
		h.log.Error("write meta", "err", err)
	}
	h.recordLocked(proto.EvtSessionState, "", proto.SessionStateBody{State: to, Prev: prev,
		Version: h.meta.StateVersion, Outcome: outcome, Reason: reason})
	return nil
}

func (h *host) recordLocked(kind proto.EventKind, turnID string, body any) {
	b, err := json.Marshal(body)
	if err != nil {
		h.log.Error("marshal record", "err", err)
		return
	}
	h.rseq++
	line, _ := json.Marshal(Record{RSeq: h.rseq, At: time.Now().UTC(), Kind: kind, TurnID: turnID, Body: b})
	line = append(line, '\n')
	if _, err := h.events.Write(line); err != nil {
		h.log.Error("append event", "err", err)
		return
	}
	_ = h.events.Sync()
}

// sink is the adapter's view of the runner.
type sink struct {
	h      *host
	turnID string
}

func (s *sink) Emit(kind proto.EventKind, body any) error {
	s.h.mu.Lock()
	defer s.h.mu.Unlock()
	s.h.recordLocked(kind, s.turnID, body)
	if kind == proto.EvtApprovalRequested {
		return s.h.setStateLocked(proto.SessionAwaitingApproval, "", "")
	}
	return nil
}

// ---------------------------------------------------------------------------
// control socket

func (h *host) serve(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go h.handleConn(c)
	}
}

func (h *host) handleConn(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	sc := bufio.NewScanner(c)
	sc.Buffer(make([]byte, 64*1024), proto.MaxFrameBytes)
	enc := json.NewEncoder(c)
	for sc.Scan() {
		var req ControlRequest
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			_ = enc.Encode(ControlResponse{OK: false, Error: "bad request"})
			continue
		}
		resp := h.handle(req)
		resp.ID = req.ID
		_ = enc.Encode(resp)
	}
}

func (h *host) handle(req ControlRequest) ControlResponse {
	h.mu.Lock()
	defer h.mu.Unlock()
	fail := func(msg string) ControlResponse { return ControlResponse{Error: msg} }
	switch req.Op {
	case OpStatus:
		m := h.meta
		return ControlResponse{OK: true, Meta: &m}
	case OpSend:
		if h.stopReq {
			return fail("session is stopping")
		}
		if h.exiting {
			return fail(ErrExiting)
		}
		if h.inFlight || h.queued != nil || !proto.AcceptsFollowUp(h.meta.State) {
			return fail(fmt.Sprintf("session is %s; cannot accept a follow-up", h.meta.State))
		}
		h.queued = &turnReq{id: req.TurnID, text: req.Text, profile: req.Profile}
		for k, v := range req.Secrets {
			h.secrets[k] = v
		}
		h.wake()
	case OpInterrupt:
		if h.inFlight {
			h.sendCtl(adapters.Control{Interrupt: true})
		}
	case OpApprove:
		if !h.inFlight || h.meta.State != proto.SessionAwaitingApproval {
			return fail("no approval is pending")
		}
		h.sendCtl(adapters.Control{ApprovalID: req.ApprovalID, Decision: req.Decision, Note: req.Note})
		_ = h.setStateLocked(proto.SessionRunning, "", "")
	case OpStop:
		h.stopReq = true
		if h.inFlight {
			h.sendCtl(adapters.Control{Interrupt: true})
		}
		h.wake()
	default:
		return fail("unknown op " + string(req.Op))
	}
	return ControlResponse{OK: true}
}

// sendCtl never blocks: the channel is buffered and a full buffer means the
// adapter already has an undelivered control of the same kind pending.
func (h *host) sendCtl(c adapters.Control) {
	select {
	case h.ctl <- c:
	default:
		h.log.Warn("control dropped: adapter not draining", "control", c)
	}
}
