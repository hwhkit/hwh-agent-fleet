package daemon

import (
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentfleet/daemon/runner"
	"agentfleet/proto"
)

func testEvent(t *testing.T, text string) proto.EventPayload {
	t.Helper()
	ev, err := proto.NewEvent(proto.EvtSessionMessage, "ses_x", "", proto.SessionMessageBody{Role: proto.RoleAssistant, Text: text})
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

func TestOutboxPendingCap(t *testing.T) {
	defer func(n int, b int64) { MaxPendingRecords, MaxPendingBytes = n, b }(MaxPendingRecords, MaxPendingBytes)
	MaxPendingRecords, MaxPendingBytes = 3, 1<<30
	o, err := OpenOutbox(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	for i := 0; i < 3; i++ {
		if o.Full() {
			t.Fatalf("full after %d records", i)
		}
		if _, err := o.Append(testEvent(t, "x")); err != nil {
			t.Fatal(err)
		}
	}
	if n, b := o.Pending(); n != 3 || b <= 0 || !o.Full() {
		t.Fatalf("pending %d/%d full=%v", n, b, o.Full())
	}
	// Managed-session events are still accepted over the cap.
	if _, err := o.Append(testEvent(t, "y")); err != nil {
		t.Fatal(err)
	}
	if err := o.Ack(3); err != nil {
		t.Fatal(err)
	}
	if n, _ := o.Pending(); n != 1 || o.Full() {
		t.Fatalf("after ack: pending %d full=%v", n, o.Full())
	}
	MaxPendingRecords, MaxPendingBytes = 1000, 10 // byte cap
	if !o.Full() {
		t.Fatal("byte cap not enforced")
	}
}

func TestOutboxCompactionAndCoalescedAck(t *testing.T) {
	defer func(c int64, p time.Duration) { compactMinBytes, ackPersistEvery = c, p }(compactMinBytes, ackPersistEvery)
	compactMinBytes, ackPersistEvery = 1000, time.Hour
	dir := t.TempDir()
	o, err := OpenOutbox(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 30; i++ {
		if _, err := o.Append(testEvent(t, strings.Repeat("z", 100))); err != nil {
			t.Fatal(err)
		}
	}
	size := func() int64 {
		fi, err := os.Stat(filepath.Join(dir, "events.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		return fi.Size()
	}
	full := size()
	if err := o.Ack(5); err != nil { // small prefix: no rewrite, state.json write coalesced
		t.Fatal(err)
	}
	if size() != full {
		t.Fatal("compacted too early")
	}
	if err := o.Ack(6); err != nil {
		t.Fatal(err)
	}
	var st outboxState
	_ = runner.ReadJSON(filepath.Join(dir, "state.json"), &st)
	if st.Acked == 6 {
		t.Fatal("state.json must be coalesced, not written on every ack")
	}
	if err := o.Ack(20); err != nil { // acked prefix > 50% and > compactMinBytes
		t.Fatal(err)
	}
	if s := size(); s >= full/2 {
		t.Fatalf("not compacted: %d of %d", s, full)
	}
	_ = runner.ReadJSON(filepath.Join(dir, "state.json"), &st)
	if st.Acked != 20 {
		t.Fatalf("state.json must be persisted before compaction, got %d", st.Acked)
	}
	if err := o.Ack(22); err != nil {
		t.Fatal(err)
	}
	if err := o.Close(); err != nil { // flushes the coalesced ack
		t.Fatal(err)
	}
	o, err = OpenOutbox(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	if o.Acked() != 22 {
		t.Fatalf("acked after reopen: %d", o.Acked())
	}
	recs := o.After(0)
	if len(recs) != 8 || recs[0].Seq != 23 {
		t.Fatalf("records after reopen: %d first %v", len(recs), recs)
	}
	if seq, _ := o.Append(testEvent(t, "next")); seq != 31 {
		t.Fatalf("next seq %d", seq)
	}
}

func TestRetransmitDue(t *testing.T) {
	now := time.Now()
	iv := 10 * time.Second
	cases := []struct {
		acked, sent uint64
		since       time.Duration
		want        bool
	}{
		{5, 5, time.Minute, false},          // nothing outstanding
		{3, 9, 2 * time.Second, false},      // ack progressed recently
		{3, 9, 11 * time.Second, true},      // stalled for the interval
		{8, 9, 9*time.Second + 999, false},  // just under the interval
		{0, 1, 10 * time.Second, true},      // boundary
		{9, 9, 10 * time.Hour, false},       // idle link
		{10, 9, 10 * time.Second, false},    // ack ahead after resume
		{1, 1000, time.Millisecond, false},  // big window, hub keeping up
		{999, 1000, 30 * time.Second, true}, // stuck on the last record
	}
	for _, c := range cases {
		if got := retransmitDue(c.acked, c.sent, now.Add(-c.since), now, iv); got != c.want {
			t.Errorf("acked=%d sent=%d since=%v: got %v", c.acked, c.sent, c.since, got)
		}
	}
}

func TestRotatingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.log")
	r, err := OpenRotatingFile(path, 100, 2)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Repeat("a", 39) + "\n" // 40 bytes
	for i := 0; i < 12; i++ {
		if _, err := io.WriteString(r, line); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, path + ".1", path + ".2"} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if fi.Size() > 100 {
			t.Fatalf("%s too big: %d", p, fi.Size())
		}
	}
	if _, err := os.Stat(path + ".3"); !os.IsNotExist(err) {
		t.Fatal("keep=2 must drop older files")
	}
	if _, err := r.Write([]byte("x")); err == nil {
		t.Fatal("write after close must fail")
	}
}

func TestConnBackoffResetsOnlyAfterStableLink(t *testing.T) {
	defer func(d time.Duration) { ReadyStable = d }(ReadyStable)
	c := NewConnFSM(slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	flap := func() {
		for _, s := range []proto.ConnState{proto.ConnDialing, proto.ConnHandshaking, proto.ConnSyncing, proto.ConnReady, proto.ConnBackoff} {
			if err := c.To(s); err != nil {
				t.Fatal(err)
			}
		}
	}
	ReadyStable = time.Hour
	flap()
	flap()
	flap()
	if d := c.BackoffDelay(0); d < 3200*time.Millisecond {
		t.Fatalf("short-lived links must keep backing off, got %v", d)
	}
	ReadyStable = 0
	flap()
	if d := c.BackoffDelay(0); d > 1200*time.Millisecond {
		t.Fatalf("a stable link resets the backoff, got %v", d)
	}
}

func TestTailFinishMarksCrashedSessionLost(t *testing.T) {
	root := t.TempDir()
	p := Paths{Config: filepath.Join(root, "c"), State: filepath.Join(root, "s"), Data: filepath.Join(root, "d")}
	if err := p.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	ob, err := OpenOutbox(p.Outbox())
	if err != nil {
		t.Fatal(err)
	}
	defer ob.Close()
	d := &Daemon{opts: Options{Paths: p}, log: slog.New(slog.NewTextHandler(io.Discard, nil)), outbox: ob}
	m := newSessionManager(d)
	defer m.cancel()
	write := func(id string, meta runner.Meta) {
		meta.SessionID = id
		if err := os.MkdirAll(p.Session(id), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := runner.WriteMeta(p.Session(id), meta); err != nil {
			t.Fatal(err)
		}
	}
	write("ses_crash", runner.Meta{State: proto.SessionRunning, StateVersion: 3, TurnInFlight: "turn_1"})
	write("ses_idle", runner.Meta{State: proto.SessionIdle, StateVersion: 2})

	// A runner we spawned that is still running blocks finishing.
	running := make(chan struct{})
	m.procs["ses_crash"] = running
	if m.finishTail("ses_crash", &tailer{}) {
		t.Fatal("must not finish while the spawned runner is running")
	}
	close(running)
	if !m.finishTail("ses_crash", &tailer{}) || !m.finishTail("ses_idle", &tailer{}) {
		t.Fatal("finish refused")
	}
	if meta, _ := runner.ReadMeta(p.Session("ses_crash")); meta.State != proto.SessionLost || meta.TurnInFlight != "" || meta.StateVersion != 4 {
		t.Fatalf("crashed session: %+v", meta)
	}
	if meta, _ := runner.ReadMeta(p.Session("ses_idle")); meta.State != proto.SessionIdle {
		t.Fatalf("idle session must stay idle: %+v", meta)
	}
	recs := ob.After(0)
	if len(recs) != 1 || recs[0].Payload.Kind != proto.EvtSessionState {
		t.Fatalf("want one session.state event, got %+v", recs)
	}
	var body proto.SessionStateBody
	_ = json.Unmarshal(recs[0].Payload.Body, &body)
	if body.State != proto.SessionLost || body.Prev != proto.SessionRunning || !strings.Contains(body.Reason, "unexpectedly") {
		t.Fatalf("state body: %+v", body)
	}
}

func TestTailDelayBacksOff(t *testing.T) {
	if tailDelay(0) != tailPollMin || tailDelay(1) != 2*tailPollMin || tailDelay(100) != tailPollMax {
		t.Fatalf("delays: %v %v %v", tailDelay(0), tailDelay(1), tailDelay(100))
	}
}
