package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"agentfleet/adapters"
	"agentfleet/proto"
)

// Options configure a daemon instance.
type Options struct {
	Paths   Paths
	Version string
	Log     *slog.Logger
	// RunnerCommand builds the command that hosts one session. The default
	// re-executes this binary as `runner --dir <dir> --sock <sock>`.
	RunnerCommand func(dir, sock string) (*exec.Cmd, error)
	// Observe forces passive observation on regardless of daemon.json.
	Observe bool
}

type Daemon struct {
	opts      Options
	log       *slog.Logger
	cfg       Config
	policy    Policy
	id        *Identity
	inbox     *Inbox
	outbox    *Outbox
	conn      *ConnFSM
	sm        *SessionManager
	heartbeat time.Duration
	cmdWake   chan struct{}
	observe   atomic.Bool
}

// New loads an enrolled daemon's state from disk.
func New(opts Options) (*Daemon, error) {
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.RunnerCommand == nil {
		opts.RunnerCommand = defaultRunnerCommand
	}
	p := opts.Paths
	if err := p.EnsureDirs(); err != nil {
		return nil, err
	}
	d := &Daemon{opts: opts, log: opts.Log, cmdWake: make(chan struct{}, 1)}
	var err error
	if d.cfg, err = LoadConfig(p); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("not enrolled: run `fleet-daemon enroll --hub URL --token TOKEN` first")
		}
		return nil, err
	}
	d.heartbeat = time.Duration(d.cfg.HeartbeatSec) * time.Second
	d.observe.Store(d.cfg.Observe || opts.Observe)
	if d.policy, err = LoadPolicy(p); err != nil {
		return nil, fmt.Errorf("policy.json: %w", err)
	}
	d.policy.ApplyExtraPaths()
	if d.id, err = LoadOrCreateIdentity(p); err != nil {
		return nil, err
	}
	if d.inbox, err = OpenInbox(p.Inbox()); err != nil {
		return nil, err
	}
	if d.outbox, err = OpenOutbox(p.Outbox()); err != nil {
		return nil, err
	}
	d.conn = NewConnFSM(d.log, nil)
	d.sm = newSessionManager(d)
	return d, nil
}

// Run serves until ctx is canceled. Runners keep going after Run returns.
func (d *Daemon) Run(ctx context.Context) error {
	defer d.outbox.Close()
	if err := d.sm.reconcile(); err != nil {
		d.log.Error("reconcile sessions", "err", err)
	}
	go d.commandLoop(ctx)
	go d.observeLoop(ctx)
	err := d.connLoop(ctx)
	d.sm.stopTailers()
	return err
}

func (d *Daemon) wakeCommands() {
	select {
	case d.cmdWake <- struct{}{}:
	default:
	}
}

// commandLoop applies persisted commands strictly in order.
func (d *Daemon) commandLoop(ctx context.Context) {
	for {
		for {
			cmd, ok := d.inbox.Next()
			if !ok {
				break
			}
			d.sm.handle(cmd)
			if err := d.inbox.Done(cmd.CommandID); err != nil {
				d.log.Error("inbox done", "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-d.cmdWake:
		case <-time.After(time.Minute):
		}
	}
}

// emit appends an event to the outbox.
func (d *Daemon) emit(kind proto.EventKind, sessionID, commandID string, body any) {
	ev, err := proto.NewEvent(kind, sessionID, commandID, body)
	if err == nil {
		_, err = d.outbox.Append(ev)
	}
	if err != nil {
		d.log.Error("emit event", "kind", kind, "err", err)
	}
}

func (d *Daemon) capabilities() []proto.Capability {
	return []proto.Capability{proto.CapGitSummary, proto.CapObserveSessions, proto.CapObserveTranscript}
}

func (d *Daemon) inventory(ctx context.Context) *proto.InventoryBody {
	host, _ := os.Hostname()
	inv := &proto.InventoryBody{OS: runtime.GOOS, Arch: runtime.GOARCH, Hostname: host,
		Agents: []proto.AgentInstall{}, Resources: &proto.Resources{CPUs: runtime.NumCPU()}}
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for _, a := range adapters.All() {
		if !d.policy.AgentAllowed(a.Kind()) {
			continue
		}
		if inst, err := a.Detect(dctx); err == nil {
			inv.Agents = append(inv.Agents, *inst)
		}
	}
	return inv
}

func defaultRunnerCommand(dir, sock string) (*exec.Cmd, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return exec.Command(exe, "runner", "--dir", dir, "--sock", sock), nil
}

// Enroll performs one-time enrollment against the hub and writes daemon.json.
func Enroll(ctx context.Context, p Paths, hubURL, token, version string) (Config, error) {
	if err := p.EnsureDirs(); err != nil {
		return Config{}, err
	}
	if _, err := os.Stat(p.DaemonConfig()); err == nil {
		return Config{}, fmt.Errorf("already enrolled (%s exists)", p.DaemonConfig())
	}
	id, err := LoadOrCreateIdentity(p)
	if err != nil {
		return Config{}, err
	}
	host, _ := os.Hostname()
	body, _ := json.Marshal(proto.EnrollRequest{Token: token, PublicKey: id.PublicKey(), Hostname: host,
		OS: runtime.GOOS, Arch: runtime.GOARCH, DaemonVersion: version})
	hubURL = strings.TrimRight(hubURL, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, hubURL+"/v1/enroll", bytes.NewReader(body))
	if err != nil {
		return Config{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return Config{}, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusCreated {
		var e proto.ErrorResponse
		if json.Unmarshal(b, &e) == nil && e.Error.Message != "" {
			return Config{}, fmt.Errorf("enroll failed: %s", e.Error.Message)
		}
		return Config{}, fmt.Errorf("enroll failed: HTTP %d", resp.StatusCode)
	}
	var er proto.EnrollResponse
	if err := json.Unmarshal(b, &er); err != nil {
		return Config{}, err
	}
	cfg := Config{HubURL: hubURL, NodeID: er.NodeID, HeartbeatSec: er.HeartbeatSec}
	// A node enrolling over loopback sits next to the hub and keeps talking
	// to it that way (V0.5): the public URL may use a certificate the node
	// does not trust, and the detour through the public address is pointless.
	if er.HubURL != "" && !isLoopbackURL(hubURL) {
		cfg.HubURL = er.HubURL
	}
	cb, _ := json.MarshalIndent(cfg, "", "  ")
	return cfg, writeFileAtomic(p.DaemonConfig(), cb, 0o600)
}

func isLoopbackURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	h := u.Hostname()
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}
