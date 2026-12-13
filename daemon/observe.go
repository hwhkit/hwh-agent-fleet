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
// this machine and reports new or changed ones as session.discovered.
// Sessions this daemon manages itself are skipped. Strictly read-only.

// ObserveInterval is how often adapters are scanned.
var ObserveInterval = time.Minute

// maxObservedPerScan bounds one scan's burst into the outbox.
const maxObservedPerScan = 200

func (d *Daemon) observeLoop(ctx context.Context) {
	seen := d.loadObserved()
	t := time.NewTimer(min(5*time.Second, ObserveInterval)) // first scan shortly after start
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if d.observe.Load() {
			if d.observeOnce(ctx, seen) {
				d.saveObserved(seen)
			}
		}
		t.Reset(ObserveInterval)
	}
}

// observeOnce reports sessions whose mtime moved since the last report.
func (d *Daemon) observeOnce(ctx context.Context, seen map[string]time.Time) (changed bool) {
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
		for _, o := range list {
			if managed[o.NativeSessionID] || !d.policy.PathAllowed(o.Workdir) {
				continue
			}
			key := string(o.AgentKind) + ":" + o.NativeSessionID
			if last, ok := seen[key]; ok && !o.UpdatedAt.After(last) {
				continue
			}
			if n >= maxObservedPerScan {
				return changed // the rest go out on the next scan
			}
			d.emit(proto.EvtSessionDiscovered, "", "", o)
			seen[key] = o.UpdatedAt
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

func (d *Daemon) loadObserved() map[string]time.Time {
	m := map[string]time.Time{}
	if b, err := os.ReadFile(d.observedPath()); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

func (d *Daemon) saveObserved(m map[string]time.Time) {
	b, _ := json.Marshal(m)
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
