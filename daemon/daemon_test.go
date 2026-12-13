package daemon

import (
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"agentfleet/daemon/runner"
	"agentfleet/proto"
)

func TestIdentitySignVerify(t *testing.T) {
	p := Paths{Config: t.TempDir()}
	id, err := LoadOrCreateIdentity(p)
	if err != nil {
		t.Fatal(err)
	}
	again, err := LoadOrCreateIdentity(p)
	if err != nil || again.PublicKey() != id.PublicKey() {
		t.Fatal("identity must persist across loads")
	}
	now := time.Now()
	sig := id.SignChallenge("nonce", "node_x", now)
	if !proto.VerifyAuthSignature(id.PublicKey(), sig, "nonce", "node_x", now) {
		t.Fatal("valid signature rejected")
	}
	if proto.VerifyAuthSignature(id.PublicKey(), sig, "nonce", "node_y", now) {
		t.Fatal("signature must bind node id")
	}
}

func TestConnFSMRejectsIllegal(t *testing.T) {
	c := NewConnFSM(slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	if err := c.To(proto.ConnReady); err == nil {
		t.Fatal("disconnected -> ready must be rejected")
	}
	for _, s := range []proto.ConnState{proto.ConnDialing, proto.ConnBackoff, proto.ConnDialing,
		proto.ConnHandshaking, proto.ConnSyncing, proto.ConnReady} {
		if err := c.To(s); err != nil {
			t.Fatal(err)
		}
	}
	if d := c.BackoffDelay(0); d < 800*time.Millisecond || d > 1200*time.Millisecond {
		t.Fatalf("backoff after ready should reset to ~1s, got %v", d)
	}
}

func TestReconcileOnDaemonStart(t *testing.T) {
	cases := []struct {
		meta   runner.Meta
		alive  bool
		want   proto.SessionState
		attach bool
	}{
		{runner.Meta{State: proto.SessionRunning, TurnInFlight: "turn_1"}, true, proto.SessionRunning, true},
		{runner.Meta{State: proto.SessionRunning, TurnInFlight: "turn_1"}, false, proto.SessionLost, false},
		{runner.Meta{State: proto.SessionIdle}, false, proto.SessionIdle, false},
		{runner.Meta{State: proto.SessionStopping}, false, proto.SessionStopped, false},
		{runner.Meta{State: proto.SessionStopping}, true, proto.SessionStopping, true},
	}
	for _, c := range cases {
		got, attach := runner.ReconcileOnDaemonStart(c.meta, c.alive)
		if got != c.want || attach != c.attach {
			t.Errorf("%+v alive=%v: got %s/%v", c.meta, c.alive, got, attach)
		}
	}
}

func TestFilterEnv(t *testing.T) {
	env := []string{"PATH=/bin", "FLEET_ADMIN_TOKEN=x", "AWS_SECRET_ACCESS_KEY=y", "DB_SECRET=z", "ANTHROPIC_API_KEY=k"}
	got := Policy{}.FilterEnv(env) // defaults
	if strings.Join(got, ",") != "PATH=/bin,AWS_SECRET_ACCESS_KEY=y,DB_SECRET=z,ANTHROPIC_API_KEY=k" {
		t.Fatalf("default deny: %v", got)
	}
	got = Policy{EnvDeny: []string{"AWS_*", "*_SECRET"}}.FilterEnv(env)
	if strings.Join(got, ",") != "PATH=/bin,FLEET_ADMIN_TOKEN=x,ANTHROPIC_API_KEY=k" {
		t.Fatalf("custom deny: %v", got)
	}
	if got = (Policy{EnvDeny: []string{}}).FilterEnv(env); len(got) != len(env) {
		t.Fatalf("explicit empty list must disable filtering: %v", got)
	}
}

func TestControlSocketPathIsShort(t *testing.T) {
	p := Paths{State: "/Users/someone/Library/Application Support/agent-fleet/state"}
	if s := p.ControlSocket(proto.NewID(proto.PrefixSession)); len(s) >= 100 {
		t.Fatalf("socket path too long (%d): %s", len(s), s)
	}
}
