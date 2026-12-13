package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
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
// whose transcript has lines not yet sent.
func (d *Daemon) observeOnce(ctx context.Context, st *observeState) (changed bool) {
	managed := d.managedNativeIDs()
	n := 0
	for _, a := range adapters.All() {
		if !a.Capabilities().Observe || !d.policy.AgentAllowed(a.Kind()) {
			continue
		}
		list, err := a.Discover(ctx)
		if err != nil {
			d.log.Debug("discover", "agent", a.Kind(), "err", err)
			continue
		}
		tr, _ := a.(adapters.Transcriber)
		for _, o := range list {
			if managed[o.NativeSessionID] || !d.policy.PathAllowed(o.Workdir) {
				continue
			}
			key := string(o.AgentKind) + ":" + o.NativeSessionID
			last, known := st.Seen[key]
			moved := !known || o.UpdatedAt.After(last)
			next := st.Offsets[key]
			if tr != nil {
				msgs, pos, err := tr.Transcript(ctx, o.NativeSessionID, next, maxTranscriptMsgs)
				if err != nil {
					d.log.Debug("transcript", "session", key, "err", err)
				}
				o.Messages, next = msgs, pos
			}
			if !moved && len(o.Messages) == 0 {
				continue
			}
			if n >= maxObservedPerScan {
				return changed // the rest go out on the next scan
			}
			d.emit(proto.EvtSessionDiscovered, "", "", o)
			st.Seen[key] = o.UpdatedAt
			st.Offsets[key] = next
			changed = true
			n++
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
