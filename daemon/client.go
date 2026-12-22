package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"agentfleet/proto"
)

var errRevoked = errors.New("node revoked by hub")

type rejectError struct{ r proto.HelloReject }

func (e *rejectError) Error() string {
	return fmt.Sprintf("hub rejected: %s: %s", e.r.Code, e.r.Message)
}

// WSURL turns the enrolled hub base URL into the node gateway URL.
func WSURL(hub string) string {
	u := strings.TrimRight(hub, "/")
	switch {
	case strings.HasPrefix(u, "https://"):
		u = "wss://" + strings.TrimPrefix(u, "https://")
	case strings.HasPrefix(u, "http://"):
		u = "ws://" + strings.TrimPrefix(u, "http://")
	}
	return u + "/v1/node/connect"
}

// connLoop keeps the hub link up until ctx ends or the node is revoked,
// driving the DaemonConnection state machine.
func (d *Daemon) connLoop(ctx context.Context) error {
	_ = d.conn.To(proto.ConnDialing)
	for {
		retryAfter, err := d.connectOnce(ctx)
		if errors.Is(err, errRevoked) {
			_ = d.conn.To(proto.ConnRevoked)
			return err
		}
		if ctx.Err() != nil { // shutdown goes straight to disconnected from any state
			_ = d.conn.To(proto.ConnDisconnected)
			return nil
		}
		if d.conn.State() != proto.ConnBackoff {
			_ = d.conn.To(proto.ConnBackoff)
		}
		delay := d.conn.BackoffDelay(retryAfter)
		d.log.Warn("hub link down", "err", err, "retry_in", delay.Round(time.Millisecond))
		select {
		case <-ctx.Done():
			_ = d.conn.To(proto.ConnDisconnected)
			return nil
		case <-time.After(delay):
		}
		_ = d.conn.To(proto.ConnDialing)
	}
}

type link struct {
	d   *Daemon
	ws  *websocket.Conn
	wmu sync.Mutex
	rpc proto.RPCPending // V0.8: node -> hub calls (secret.fetch)
}

func (l *link) send(ctx context.Context, t proto.MsgType, seq, ack uint64, payload any) error {
	env, err := proto.NewEnvelope(t, payload)
	if err != nil {
		return err
	}
	env.Seq, env.Ack = seq, ack
	return l.sendEnv(ctx, env)
}

func (l *link) sendEnv(ctx context.Context, env proto.Envelope) error {
	b, err := env.Marshal()
	if err != nil {
		return err
	}
	l.wmu.Lock()
	defer l.wmu.Unlock()
	wctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return l.ws.Write(wctx, websocket.MessageText, b)
}

func (l *link) read(ctx context.Context, timeout time.Duration) (proto.Envelope, error) {
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	_, b, err := l.ws.Read(rctx)
	if err != nil {
		return proto.Envelope{}, err
	}
	return proto.UnmarshalEnvelope(b)
}

func (d *Daemon) connectOnce(ctx context.Context) (time.Duration, error) {
	h := http.Header{}
	h.Set("X-Fleet-Node", d.cfg.NodeID)
	h.Set("X-Fleet-Proto", fmt.Sprint(proto.ProtocolVersion))
	dctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	ws, _, err := websocket.Dial(dctx, WSURL(d.cfg.HubURL), &websocket.DialOptions{HTTPHeader: h,
		CompressionMode: websocket.CompressionContextTakeover})
	cancel()
	if err != nil {
		return 0, fmt.Errorf("dial: %w", err)
	}
	defer ws.CloseNow()
	ws.SetReadLimit(proto.MaxFrameBytes)
	l := &link{d: d, ws: ws}
	_ = d.conn.To(proto.ConnHandshaking)

	// --- handshake
	env, err := l.read(ctx, proto.HandshakeTimeoutSec*time.Second)
	if err != nil {
		return 0, fmt.Errorf("read challenge: %w", err)
	}
	var ch proto.HelloChallenge
	if env.Type != proto.MsgHelloChallenge || env.Decode(&ch) != nil {
		return 0, errors.New("expected hello.challenge")
	}
	if err := l.send(ctx, proto.MsgHelloAuth, 0, 0, proto.HelloAuth{
		NodeID: d.cfg.NodeID, Signature: d.id.SignChallenge(ch.Nonce, d.cfg.NodeID, ch.HubTime),
		DaemonVersion: d.opts.Version, Proto: proto.ProtocolVersion, Capabilities: d.capabilities(),
		LastCseq: d.inbox.LastCseq(), Inventory: d.inventory()}); err != nil {
		return 0, err
	}
	env, err = l.read(ctx, proto.HandshakeTimeoutSec*time.Second)
	if err != nil {
		return 0, fmt.Errorf("read hello reply: %w", err)
	}
	switch env.Type {
	case proto.MsgHelloReject:
		var rj proto.HelloReject
		_ = env.Decode(&rj)
		if rj.Code == proto.RejectRevoked {
			return 0, errRevoked
		}
		return time.Duration(rj.RetryAfterSec) * time.Second, &rejectError{rj}
	case proto.MsgHelloOK:
	default:
		return 0, fmt.Errorf("unexpected %s during handshake", env.Type)
	}
	var ok proto.HelloOK
	if err := env.Decode(&ok); err != nil {
		return 0, err
	}
	if ok.HeartbeatSec > 0 {
		d.heartbeat = time.Duration(ok.HeartbeatSec) * time.Second
	}
	_ = d.conn.To(proto.ConnSyncing)
	if err := d.outbox.Resume(ok.ResumeEseq); err != nil {
		return 0, err
	}

	// --- streams
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	d.terms.setLink(l)
	defer d.terms.setLink(nil)
	d.link.Store(l)
	defer func() {
		d.link.CompareAndSwap(l, nil)
		l.rpc.FailAll(&proto.APIError{Code: proto.ErrNodeOffline, Message: "hub connection lost"})
	}()
	errc := make(chan error, 2)
	go func() { errc <- l.readLoop(ctx) }()
	go func() { errc <- l.writeLoop(ctx, ok.ResumeEseq) }()
	err = <-errc
	var ce websocket.CloseError
	if errors.As(err, &ce) && ce.Code == proto.CloseRevoked {
		return 0, errRevoked
	}
	return 0, err
}

func (l *link) readLoop(ctx context.Context) error {
	d := l.d
	for {
		rctx, cancel := context.WithTimeout(ctx, d.heartbeat*proto.HeartbeatMissLimit+5*time.Second)
		_, b, err := l.ws.Read(rctx)
		cancel()
		if err != nil {
			return err // transport error, close, or heartbeat timeout
		}
		env, err := proto.UnmarshalEnvelope(b)
		if errors.Is(err, proto.ErrBadVersion) {
			return err
		} else if err != nil {
			d.log.Warn("bad frame from hub", "err", err)
			continue
		}
		if env.Ack > 0 {
			if err := d.outbox.Ack(env.Ack); err != nil {
				return err
			}
		}
		switch env.Type {
		case proto.MsgCmd:
			var cmd proto.CommandPayload
			if err := env.Decode(&cmd); err != nil {
				d.log.Warn("bad command payload", "seq", env.Seq, "err", err)
				continue // not acked; hub retransmits and we log again
			}
			isNew, err := d.inbox.Accept(env.Seq, cmd)
			if err != nil && !errors.Is(err, errGap) {
				return fmt.Errorf("persist command: %w", err)
			}
			if err := l.send(ctx, proto.MsgAck, 0, d.inbox.LastCseq(), nil); err != nil {
				return err
			}
			if isNew {
				d.wakeCommands()
			}
		case proto.MsgPing:
			if err := l.send(ctx, proto.MsgPong, 0, 0, nil); err != nil {
				return err
			}
		case proto.MsgRPCRes:
			var res proto.RPCResponse
			if env.Decode(&res) == nil {
				l.rpc.Deliver(env.Corr, res)
			}
		case proto.MsgRPCReq:
			go l.serveRPC(ctx, env) // V0.8: fs.read / fs.write
		case proto.MsgTermOpen, proto.MsgTermInput, proto.MsgTermResize, proto.MsgTermAck, proto.MsgTermClose:
			d.terms.handle(env) // V0.8; never blocks the read loop for long
		default:
		}
	}
}

// RetransmitAfter is how long the hub may go without acknowledging anything
// new while events are outstanding before the unacked tail is re-sent.
var RetransmitAfter = 10 * time.Second

// retransmitDue: re-send only when events are outstanding and the hub's ack
// has not advanced for the whole interval (a slow but progressing hub must
// not trigger a storm of duplicates).
func retransmitDue(acked, sent uint64, lastProgress, now time.Time, interval time.Duration) bool {
	return acked < sent && now.Sub(lastProgress) >= interval
}

func (l *link) writeLoop(ctx context.Context, resume uint64) error {
	d := l.d
	sent := resume
	lastAcked := d.outbox.Acked()
	lastProgress := time.Now() // last ack advance, or when the window opened
	ping := time.NewTicker(d.heartbeat)
	defer ping.Stop()
	retx := time.NewTicker(RetransmitAfter / 2)
	defer retx.Stop()
	flush := func() error {
		recs := d.outbox.After(sent)
		if len(recs) > 0 && d.outbox.Acked() >= sent {
			lastProgress = time.Now() // nothing was outstanding: the clock starts now
		}
		for _, r := range recs {
			if err := l.send(ctx, proto.MsgEvt, r.Seq, d.inbox.LastCseq(), r.Payload); err != nil {
				return err
			}
			sent = r.Seq
		}
		return nil
	}
	if err := flush(); err != nil {
		return err
	}
	_ = d.conn.To(proto.ConnReady)
	d.log.Info("hub link ready", "hub", d.cfg.HubURL, "resume_eseq", resume)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-d.outbox.notify:
		case <-retx.C:
			now := time.Now()
			acked := d.outbox.Acked()
			if acked != lastAcked {
				lastAcked, lastProgress = acked, now
			}
			if retransmitDue(acked, sent, lastProgress, now, RetransmitAfter) {
				d.log.Warn("hub ack stalled; retransmitting", "acked", acked, "sent", sent)
				sent, lastProgress = acked, now
			}
		case <-ping.C:
			if err := l.send(ctx, proto.MsgPing, 0, d.inbox.LastCseq(), nil); err != nil {
				return err
			}
		}
		if err := flush(); err != nil {
			return err
		}
	}
}
