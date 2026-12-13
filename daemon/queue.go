package daemon

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"agentfleet/daemon/runner"
	"agentfleet/proto"
)

// ---------------------------------------------------------------------------
// Outbox: node->hub reliable event stream (protocol.md §4.2).
// Events are fsync'ed to an append-only file before they are sent; the file
// is compacted once the acked prefix dominates it.

type outRec struct {
	Seq     uint64             `json:"seq"`
	Payload proto.EventPayload `json:"p"`
	size    int64              // bytes on disk, newline included
}

type outboxState struct {
	Acked uint64 `json:"acked"`
}

// Pending caps (review: unbounded outbox). Managed-session events are always
// accepted; best-effort producers (the observer) check Full before emitting.
var (
	MaxPendingRecords       = 5000
	MaxPendingBytes   int64 = 64 << 20
)

// ackPersistEvery coalesces state.json writes. Records are deduplicated by
// seq on the hub, so a slightly stale acked value after a crash is harmless.
var ackPersistEvery = time.Second

// compactMinBytes is the acked-prefix size from which the log is rewritten
// (when that prefix is also more than half of the file).
var compactMinBytes int64 = 1 << 20

// errEventTooLarge marks an event that can never fit in one frame.
var errEventTooLarge = errors.New("event too large for one frame")

type Outbox struct {
	mu           sync.Mutex
	dir          string
	f            *os.File
	recs         []outRec // unacked, ascending
	pendingBytes int64    // sum of recs[i].size
	fileBytes    int64    // current size of events.jsonl
	nextSeq      uint64
	acked        uint64
	notify       chan struct{}

	persisted   uint64 // acked value last written to state.json
	lastPersist time.Time
	flushTimer  *time.Timer
	closed      bool
}

func OpenOutbox(dir string) (*Outbox, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	o := &Outbox{dir: dir, notify: make(chan struct{}, 1)}
	var st outboxState
	if err := runner.ReadJSON(o.statePath(), &st); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	o.acked, o.persisted = st.Acked, st.Acked
	max := st.Acked
	if f, err := os.Open(o.logPath()); err == nil {
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64*1024), 2*proto.MaxFrameBytes)
		for sc.Scan() {
			var r outRec
			if json.Unmarshal(sc.Bytes(), &r) != nil {
				continue // torn final line after a crash
			}
			if r.Seq > max {
				max = r.Seq
			}
			if r.Seq > o.acked {
				r.size = int64(len(sc.Bytes())) + 1
				o.recs = append(o.recs, r)
			}
		}
		f.Close()
	}
	o.nextSeq = max + 1
	if err := o.rewrite(); err != nil {
		return nil, err
	}
	return o, nil
}

func (o *Outbox) logPath() string   { return filepath.Join(o.dir, "events.jsonl") }
func (o *Outbox) statePath() string { return filepath.Join(o.dir, "state.json") }

// rewrite compacts the log to the unacked records. Caller holds mu (or init).
func (o *Outbox) rewrite() error {
	if o.f != nil {
		o.f.Close()
	}
	tmp := o.logPath() + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	var total int64
	for i, r := range o.recs {
		b, _ := json.Marshal(r)
		w.Write(append(b, '\n'))
		o.recs[i].size = int64(len(b)) + 1
		total += o.recs[i].size
	}
	if err := w.Flush(); err != nil {
		f.Close()
		return err
	}
	f.Sync()
	f.Close()
	if err := os.Rename(tmp, o.logPath()); err != nil {
		return err
	}
	o.pendingBytes, o.fileBytes = total, total
	o.f, err = os.OpenFile(o.logPath(), os.O_APPEND|os.O_WRONLY, 0o600)
	return err
}

// Append durably stores an event and assigns its eseq. It is never refused
// for being over the pending caps: callers that may drop or defer work check
// Full first.
func (o *Outbox) Append(p proto.EventPayload) (uint64, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	r := outRec{Seq: o.nextSeq, Payload: p}
	b, err := json.Marshal(r)
	if err != nil {
		return 0, err
	}
	if len(b) > proto.MaxFrameBytes-512 {
		return 0, fmt.Errorf("%w: %s is %d bytes", errEventTooLarge, p.Kind, len(b))
	}
	if _, err := o.f.Write(append(b, '\n')); err != nil {
		return 0, err
	}
	if err := o.f.Sync(); err != nil {
		return 0, err
	}
	r.size = int64(len(b)) + 1
	o.recs = append(o.recs, r)
	o.pendingBytes += r.size
	o.fileBytes += r.size
	o.nextSeq++
	select {
	case o.notify <- struct{}{}:
	default:
	}
	return r.Seq, nil
}

// Pending reports the unacked backlog.
func (o *Outbox) Pending() (records int, bytes int64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.recs), o.pendingBytes
}

// Full reports whether the backlog is over the pending caps.
func (o *Outbox) Full() bool {
	n, b := o.Pending()
	return n >= MaxPendingRecords || b >= MaxPendingBytes
}

// Ack drops everything up to seq.
func (o *Outbox) Ack(seq uint64) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if seq <= o.acked {
		return nil
	}
	if seq >= o.nextSeq {
		seq = o.nextSeq - 1
	}
	o.acked = seq
	i := 0
	for i < len(o.recs) && o.recs[i].Seq <= seq {
		o.pendingBytes -= o.recs[i].size
		i++
	}
	o.recs = o.recs[i:]
	if ackedBytes := o.fileBytes - o.pendingBytes; ackedBytes > compactMinBytes && ackedBytes*2 > o.fileBytes {
		// Persist first: after compaction the file no longer holds the acked
		// records, so state.json must not lag behind them.
		if err := o.persistLocked(); err != nil {
			return err
		}
		return o.rewrite()
	}
	return o.schedulePersistLocked()
}

// schedulePersistLocked writes state.json now if the last write is old
// enough, otherwise arms a timer. Caller holds mu.
func (o *Outbox) schedulePersistLocked() error {
	if o.acked == o.persisted {
		return nil
	}
	if time.Since(o.lastPersist) >= ackPersistEvery {
		return o.persistLocked()
	}
	if o.flushTimer == nil {
		o.flushTimer = time.AfterFunc(ackPersistEvery-time.Since(o.lastPersist), func() {
			o.mu.Lock()
			defer o.mu.Unlock()
			o.flushTimer = nil
			if !o.closed {
				_ = o.persistLocked()
			}
		})
	}
	return nil
}

// persistLocked writes the acked position. Caller holds mu.
func (o *Outbox) persistLocked() error {
	if o.flushTimer != nil {
		o.flushTimer.Stop()
		o.flushTimer = nil
	}
	if o.acked == o.persisted {
		return nil
	}
	if err := runner.WriteJSONAtomic(o.statePath(), outboxState{Acked: o.acked}); err != nil {
		return err
	}
	o.persisted, o.lastPersist = o.acked, time.Now()
	return nil
}

// Resume aligns with the hub after hello.ok. If the hub is ahead of anything
// we ever produced (local state was lost), unacked records are renumbered
// after the hub's position so they are not mistaken for duplicates.
func (o *Outbox) Resume(hubEseq uint64) error {
	o.mu.Lock()
	if hubEseq >= o.nextSeq {
		defer o.mu.Unlock()
		for i := range o.recs {
			o.recs[i].Seq = hubEseq + 1 + uint64(i)
		}
		o.nextSeq = hubEseq + 1 + uint64(len(o.recs))
		o.acked = hubEseq
		if err := o.rewrite(); err != nil {
			return err
		}
		return o.persistLocked()
	}
	o.mu.Unlock()
	return o.Ack(hubEseq)
}

// After returns unacked records with seq > after.
func (o *Outbox) After(after uint64) []outRec {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []outRec
	for _, r := range o.recs {
		if r.Seq > after {
			out = append(out, r)
		}
	}
	return out
}

func (o *Outbox) Acked() uint64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.acked
}

func (o *Outbox) Close() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return nil
	}
	perr := o.persistLocked()
	o.closed = true
	if err := o.f.Close(); err != nil {
		return err
	}
	return perr
}

// ---------------------------------------------------------------------------
// Inbox: hub->node command stream. A command is persisted before it is acked
// and stays pending until fully applied, so a crash in between replays it.

type inboxFile struct {
	LastCseq uint64                 `json:"last_cseq"`
	Pending  []proto.CommandPayload `json:"pending"`
}

type Inbox struct {
	mu   sync.Mutex
	path string
	st   inboxFile
}

var errGap = errors.New("command sequence gap")

func OpenInbox(path string) (*Inbox, error) {
	in := &Inbox{path: path}
	if err := runner.ReadJSON(path, &in.st); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return in, nil
}

// Accept stores cmd if seq is the next one. Duplicates return (false, nil);
// gaps return errGap. Either way the caller acks LastCseq().
func (in *Inbox) Accept(seq uint64, cmd proto.CommandPayload) (bool, error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if seq <= in.st.LastCseq {
		return false, nil
	}
	if seq != in.st.LastCseq+1 {
		return false, errGap
	}
	in.st.Pending = append(in.st.Pending, cmd)
	in.st.LastCseq = seq
	if err := runner.WriteJSONAtomic(in.path, in.st); err != nil {
		in.st.Pending = in.st.Pending[:len(in.st.Pending)-1]
		in.st.LastCseq--
		return false, err
	}
	return true, nil
}

func (in *Inbox) LastCseq() uint64 {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.st.LastCseq
}

// Next returns the oldest pending command.
func (in *Inbox) Next() (proto.CommandPayload, bool) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if len(in.st.Pending) == 0 {
		return proto.CommandPayload{}, false
	}
	return in.st.Pending[0], true
}

// Done removes an applied command.
func (in *Inbox) Done(commandID string) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	for i, c := range in.st.Pending {
		if c.CommandID == commandID {
			in.st.Pending = append(in.st.Pending[:i], in.st.Pending[i+1:]...)
			return runner.WriteJSONAtomic(in.path, in.st)
		}
	}
	return nil
}
