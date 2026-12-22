package hub

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"

	"agentfleet/proto"
)

// nodeConn is one authenticated daemon connection. The reader goroutine
// ingests events and processes acks; the writer goroutine streams commands.
type nodeConn struct {
	s      *Server
	nodeID string
	ws     *websocket.Conn
	wmu    sync.Mutex
	wakeCh chan struct{}

	rpc proto.RPCPending // V0.8: hub -> node calls waiting for rpc.res

	mu       sync.Mutex
	sentUpTo uint64 // highest cseq written to the socket
	acked    uint64 // highest cseq acked by the node
	lastSend time.Time
}

func (nc *nodeConn) wake() {
	select {
	case nc.wakeCh <- struct{}{}:
	default:
	}
}

func (nc *nodeConn) send(ctx context.Context, t proto.MsgType, seq, ack uint64, payload any) error {
	env, err := proto.NewEnvelope(t, payload)
	if err != nil {
		return err
	}
	env.Seq, env.Ack = seq, ack
	return nc.sendEnv(ctx, env)
}

func (nc *nodeConn) sendEnv(ctx context.Context, env proto.Envelope) error {
	b, err := env.Marshal()
	if err != nil {
		return err
	}
	nc.wmu.Lock()
	defer nc.wmu.Unlock()
	wctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return nc.ws.Write(wctx, websocket.MessageText, b)
}

func (nc *nodeConn) read(ctx context.Context, timeout time.Duration) (proto.Envelope, error) {
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	_, b, err := nc.ws.Read(rctx)
	if err != nil {
		return proto.Envelope{}, err
	}
	return proto.UnmarshalEnvelope(b)
}

func (s *Server) handleNodeConnect(w http.ResponseWriter, r *http.Request) {
	select {
	case s.handshakes <- struct{}{}:
	default:
		http.Error(w, "too many pending node handshakes", http.StatusServiceUnavailable)
		return
	}
	s.conns.Add(1)
	defer s.conns.Done()
	// No context takeover: a takeover flate writer pins ~1.2 MB per
	// connection for its whole life, before authentication too (V0.6).
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionNoContextTakeover})
	if err != nil {
		<-s.handshakes
		return
	}
	ws.SetReadLimit(proto.MaxFrameBytes)
	nc := &nodeConn{s: s, ws: ws, wakeCh: make(chan struct{}, 1)}
	ctx := r.Context()

	auth, err := nc.handshake(ctx, r.Header.Get("X-Fleet-Node"))
	<-s.handshakes
	if err != nil {
		s.log.Warn("node handshake failed", "remote", r.RemoteAddr, "err", err)
		ws.CloseNow()
		return
	}
	if old := s.register(nc); old != nil {
		// A dead peer never answers the close handshake; don't block on it.
		go old.ws.Close(proto.CloseSuperseded, "superseded by a newer connection")
	}
	s.log.Info("node connected", "node", nc.nodeID, "daemon", auth.DaemonVersion, "last_cseq", auth.LastCseq)

	err = nc.run(ctx)
	nc.rpc.FailAll(&proto.APIError{Code: proto.ErrNodeOffline, Message: "node disconnected"})
	s.closeNodeTerminals(nc.nodeID)
	if s.unregister(nc) {
		if perr := s.store.SetPresence(context.Background(), nc.nodeID, proto.PresenceOffline); perr != nil {
			s.log.Error("set offline", "node", nc.nodeID, "err", perr)
		}
	}
	s.log.Info("node disconnected", "node", nc.nodeID, "err", err)
	ws.CloseNow()
}

func (nc *nodeConn) reject(ctx context.Context, code proto.RejectCode, msg string) error {
	_ = nc.send(ctx, proto.MsgHelloReject, 0, 0, proto.HelloReject{Code: code, Message: msg})
	closeCode := websocket.StatusPolicyViolation
	if code == proto.RejectRevoked {
		closeCode = proto.CloseRevoked
	}
	nc.ws.Close(closeCode, string(code))
	return fmt.Errorf("rejected: %s: %s", code, msg)
}

func (nc *nodeConn) handshake(ctx context.Context, headerNode string) (proto.HelloAuth, error) {
	var auth proto.HelloAuth
	nb := make([]byte, 32)
	if _, err := rand.Read(nb); err != nil {
		return auth, err
	}
	nonce := base64.RawURLEncoding.EncodeToString(nb)
	hubTime := time.Now().UTC()
	if err := nc.send(ctx, proto.MsgHelloChallenge, 0, 0, proto.HelloChallenge{
		Nonce: nonce, HubTime: hubTime, ProtoMin: proto.ProtocolMin, ProtoMax: proto.ProtocolMax}); err != nil {
		return auth, err
	}
	env, err := nc.read(ctx, proto.HandshakeTimeoutSec*time.Second)
	if err != nil {
		return auth, err
	}
	if env.Type != proto.MsgHelloAuth {
		return auth, nc.reject(ctx, proto.RejectInternal, "expected hello.auth")
	}
	if err := env.Decode(&auth); err != nil {
		return auth, nc.reject(ctx, proto.RejectInternal, "bad hello.auth")
	}
	if headerNode != "" && headerNode != auth.NodeID {
		return auth, nc.reject(ctx, proto.RejectUnknownNode, "node id mismatch")
	}
	if auth.Proto < proto.ProtocolMin || auth.Proto > proto.ProtocolMax {
		return auth, nc.reject(ctx, proto.RejectProtoUnsupported, fmt.Sprintf("hub supports %d..%d", proto.ProtocolMin, proto.ProtocolMax))
	}
	pub, state, err := nc.s.store.NodeAuth(ctx, auth.NodeID)
	var ae *proto.APIError
	if errors.As(err, &ae) && ae.Code == proto.ErrNotFound {
		return auth, nc.reject(ctx, proto.RejectUnknownNode, "unknown node")
	} else if err != nil {
		return auth, nc.reject(ctx, proto.RejectInternal, "store error")
	}
	if state == proto.NodeRevoked {
		return auth, nc.reject(ctx, proto.RejectRevoked, "node revoked")
	}
	if !proto.VerifyAuthSignature(pub, auth.Signature, nonce, auth.NodeID, hubTime) {
		return auth, nc.reject(ctx, proto.RejectBadSignature, "signature verification failed")
	}
	nc.nodeID = auth.NodeID

	if err := nc.s.store.NodeConnected(ctx, nc.nodeID, auth); err != nil {
		return auth, nc.reject(ctx, proto.RejectInternal, "store error")
	}
	// The node has durably applied everything up to last_cseq.
	if err := nc.s.store.AckCommands(ctx, nc.nodeID, auth.LastCseq); err != nil {
		return auth, err
	}
	resume, err := nc.s.store.LastEseq(ctx, nc.nodeID)
	if err != nil {
		return auth, err
	}
	nc.sentUpTo, nc.acked = auth.LastCseq, auth.LastCseq
	return auth, nc.send(ctx, proto.MsgHelloOK, 0, 0, proto.HelloOK{
		ResumeEseq: resume, HeartbeatSec: nc.s.cfg.HeartbeatSec,
		Capabilities: []proto.Capability{proto.CapGitSummary}})
}

func (nc *nodeConn) run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errc := make(chan error, 2)
	go func() { errc <- nc.readLoop(ctx) }()
	go func() { errc <- nc.writeLoop(ctx) }()
	nc.wake()
	return <-errc
}

func (nc *nodeConn) readLoop(ctx context.Context) error {
	timeout := time.Duration(nc.s.cfg.HeartbeatSec*proto.HeartbeatMissLimit)*time.Second + 5*time.Second
	for {
		rctx, cancel := context.WithTimeout(ctx, timeout)
		_, b, err := nc.ws.Read(rctx)
		cancel()
		if err != nil {
			return err // transport error, close, or heartbeat timeout
		}
		env, err := proto.UnmarshalEnvelope(b)
		if errors.Is(err, proto.ErrBadVersion) {
			nc.ws.Close(proto.CloseProtocol, "protocol version")
			return err
		} else if err != nil {
			nc.s.log.Warn("bad frame from node", "node", nc.nodeID, "err", err)
			continue // receivers are lenient; reliable frames will be retransmitted
		}
		if env.Ack > 0 {
			if err := nc.onAck(ctx, env.Ack); err != nil {
				return err
			}
		}
		switch env.Type {
		case proto.MsgEvt:
			var ev proto.EventPayload
			if err := env.Decode(&ev); err != nil {
				nc.s.log.Warn("bad event payload", "node", nc.nodeID, "seq", env.Seq, "err", err)
				continue // not acked: the daemon will retransmit, and we log it
			}
			last, err := nc.s.store.IngestEvent(ctx, nc.nodeID, env.Seq, ev)
			if err != nil {
				return fmt.Errorf("ingest: %w", err)
			}
			if err := nc.send(ctx, proto.MsgAck, 0, last, nil); err != nil {
				return err
			}
		case proto.MsgPing:
			if err := nc.send(ctx, proto.MsgPong, 0, 0, nil); err != nil {
				return err
			}
		case proto.MsgRPCRes:
			var res proto.RPCResponse
			if env.Decode(&res) == nil {
				nc.rpc.Deliver(env.Corr, res)
			}
		case proto.MsgRPCReq:
			go nc.serveRPC(ctx, env) // V0.8: node -> hub (secret.fetch)
		case proto.MsgTermData, proto.MsgTermClose:
			nc.s.termFromNode(nc, env) // V0.8 terminals: best effort, never fails the link
		case proto.MsgAck, proto.MsgPong:
		default:
			// unknown / not-yet-supported types are ignored by design
		}
	}
}

func (nc *nodeConn) onAck(ctx context.Context, ack uint64) error {
	nc.mu.Lock()
	if ack <= nc.acked {
		nc.mu.Unlock()
		return nil
	}
	nc.acked = ack
	nc.mu.Unlock()
	return nc.s.store.AckCommands(ctx, nc.nodeID, ack)
}

func (nc *nodeConn) writeLoop(ctx context.Context) error {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
			// Retransmit if the node has not acked what we sent.
			nc.mu.Lock()
			if nc.acked < nc.sentUpTo && time.Since(nc.lastSend) > 5*time.Second {
				nc.sentUpTo = nc.acked
			}
			nc.mu.Unlock()
		case <-nc.wakeCh:
		}
		for {
			nc.mu.Lock()
			after := nc.sentUpTo
			nc.mu.Unlock()
			cmds, err := nc.s.store.OutstandingCommands(ctx, nc.nodeID, after, proto.OutboxBatchMax)
			if err != nil {
				return err
			}
			for _, c := range cmds {
				if err := nc.send(ctx, proto.MsgCmd, c.Seq, 0, c.Payload); err != nil {
					return err
				}
				nc.mu.Lock()
				nc.sentUpTo, nc.lastSend = c.Seq, time.Now()
				nc.mu.Unlock()
			}
			if len(cmds) < proto.OutboxBatchMax {
				break
			}
		}
	}
}
