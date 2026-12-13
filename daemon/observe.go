package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"agentfleet/adapters"
	"agentfleet/daemon/runner"
	"agentfleet/proto"
)

// Passive observation (V0.3, review U-16). When enabled (daemon.json
// "observe": true, `fleet-daemon run --observe`, or node.configure), the
// daemon periodically asks adapters that support it for native sessions on
// this machine and reports new or changed ones as session.discovered,
// carrying (V0.5) the conversation lines added since the last report.
// Sessions this daemon manages itself are skipped. Strictly read-only.

// ObserveInterval is how often adapters are scanned.
var ObserveInterval = 15 * time.Second

// maxObservedPerScan bounds one scan's burst into the outbox.
const maxObservedPerScan = 200

func (d *Daemon) observeLoop(ctx context.Context) {
	st := d.loadObserved()
	t := time.NewTimer(min(5*time.Second, ObserveInterval)) // first scan shortly after start
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if d.observe.Load() {
			if d.observeOnce(ctx, st) {
				d.saveObserved(st)
			}
		}
		t.Reset(ObserveInterval)
	}
}

// observeState is what was already reported: per session the last mtime and
// (V0.5) how far into its transcript the conversation was sent.
type observeState struct {
	Seen    map[string]time.Time `json:"seen"`
	Offsets map[string]int64     `json:"offsets"`
}

// maxTranscriptMsgs bounds the conversation lines carried by one event.
const maxTranscriptMsgs = 200

// observeOnce reports sessions whose mtime moved since the last report, or
// whose transcript has lines not yet sent. Observation is best effort: when
// the outbox backlog is over its cap nothing is emitted (and no offset
// advances) until the hub catches up; managed-session events are never held
// back for it.
func (d *Daemon) observeOnce(ctx context.Context, st *observeState) (changed bool) {
	managed := d.managedNativeIDs()
	n := 0
	stopped := false // budget or backlog cap reached: keep discovering for pruning only
	for _, a := range adapters.All() {
		if !a.Capabilities().Observe || !d.policy.AgentAllowed(a.Kind()) {
			continue
		}
		list, err := a.Discover(ctx)
		if err != nil {
			d.log.Debug("discover", "agent", a.Kind(), "err", err)
			continue
		}
		if pruneObserved(st, a.Kind(), list) {
			changed = true
		}
		tr, _ := a.(adapters.Transcriber)
		for _, o := range list {
			if stopped || ctx.Err() != nil {
				break
			}
			if managed[o.NativeSessionID] || !d.policy.PathAllowed(o.Workdir) {
				continue
			}
			if n >= maxObservedPerScan {
				stopped = true // the rest go out on the next scan
				break
			}
			if d.outbox.Full() {
				d.log.Warn("outbox backlog over cap; deferring observed sessions")
				stopped = true
				break
			}
			if d.observeSession(ctx, st, tr, o) {
				changed = true
				n++
			}
		}
	}
	return changed
}

// observeSession emits one observed session with its new transcript lines.
// Offsets advance only after the event is stored; a batch too large for one
// frame is halved until it fits.
func (d *Daemon) observeSession(ctx context.Context, st *observeState, tr adapters.Transcriber, o proto.ObservedSession) bool {
	key := string(o.AgentKind) + ":" + o.NativeSessionID
	last, known := st.Seen[key]
	moved := !known || o.UpdatedAt.After(last)
	from := st.Offsets[key]
	for limit := maxTranscriptMsgs; ; limit /= 2 {
		next := from
		o.Messages = nil
		if tr != nil {
			msgs, pos, err := tr.Transcript(ctx, o.NativeSessionID, from, limit)
			if err != nil {
				d.log.Debug("transcript", "session", key, "err", err)
			}
			o.Messages, next = msgs, pos
		}
		if !moved && len(o.Messages) == 0 {
			if next != from { // skipped lines without messages: remember the position
				st.Offsets[key] = next
				return true
			}
			return false
		}
		err := d.emitErr(proto.EvtSessionDiscovered, "", "", o)
		if err == nil {
			st.Seen[key] = o.UpdatedAt
			st.Offsets[key] = next
			return true
		}
		if errors.Is(err, errEventTooLarge) && len(o.Messages) > 1 && limit > 1 {
			limit = min(limit, len(o.Messages)) // halved at the loop step
			continue
		}
		d.log.Error("emit observed session", "session", key, "err", err)
		return false
	}
}

// pruneObserved forgets sessions an adapter no longer reports (outside its
// discovery window or deleted), so observed.json does not grow forever.
func pruneObserved(st *observeState, kind proto.AgentKind, list []proto.ObservedSession) (changed bool) {
	prefix := string(kind) + ":"
	live := make(map[string]bool, len(list))
	for _, o := range list {
		live[prefix+o.NativeSessionID] = true
	}
	for k := range st.Seen {
		if strings.HasPrefix(k, prefix) && !live[k] {
			delete(st.Seen, k)
			changed = true
		}
	}
	for k := range st.Offsets {
		if strings.HasPrefix(k, prefix) && !live[k] {
			delete(st.Offsets, k)
			changed = true
		}
	}
	return changed
}

// managedNativeIDs collects native ids of sessions this daemon runs, so a
// managed Claude session is never reported back as "observed".
func (d *Daemon) managedNativeIDs() map[string]bool {
	out := map[string]bool{}
	root := filepath.Join(d.opts.Paths.State, "sessions")
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		if m, err := runner.ReadMeta(filepath.Join(root, e.Name())); err == nil && m.NativeSessionID != "" {
			out[m.NativeSessionID] = true
		}
	}
	return out
}

func (d *Daemon) observedPath() string { return filepath.Join(d.opts.Paths.State, "observed.json") }

func (d *Daemon) loadObserved() *observeState {
	st := &observeState{}
	if b, err := os.ReadFile(d.observedPath()); err == nil {
		if json.Unmarshal(b, st) != nil || st.Seen == nil {
			// v0.3/v0.4 file: a bare {key: mtime} map
			st = &observeState{}
			_ = json.Unmarshal(b, &st.Seen)
		}
	}
	if st.Seen == nil {
		st.Seen = map[string]time.Time{}
	}
	if st.Offsets == nil {
		st.Offsets = map[string]int64{}
	}
	return st
}

func (d *Daemon) saveObserved(st *observeState) {
	b, _ := json.Marshal(st)
	if err := writeFileAtomic(d.observedPath(), b, 0o600); err != nil {
		d.log.Warn("save observed", "err", err)
	}
}

// setObserve applies node.configure{observe} and persists it in daemon.json.
func (d *Daemon) setObserve(on bool) error {
	d.observe.Store(on)
	d.cfg.Observe = on
	b, _ := json.MarshalIndent(d.cfg, "", "  ")
	return writeFileAtomic(d.opts.Paths.DaemonConfig(), b, 0o600)
}
