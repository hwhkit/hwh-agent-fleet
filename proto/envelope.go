package proto

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// MsgType is Envelope.Type. See protocol.md §4.1.
type MsgType string

const (
	// Handshake
	MsgHelloChallenge MsgType = "hello.challenge"
	MsgHelloAuth      MsgType = "hello.auth"
	MsgHelloOK        MsgType = "hello.ok"
	MsgHelloReject    MsgType = "hello.reject"
	// Heartbeat
	MsgPing MsgType = "ping"
	MsgPong MsgType = "pong"
	// Reliable streams
	MsgCmd MsgType = "cmd" // hub -> node, Seq = cseq
	MsgEvt MsgType = "evt" // node -> hub, Seq = eseq
	MsgAck MsgType = "ack" // bare acknowledgement
	// RPC (online only)
	MsgRPCReq MsgType = "rpc.req"
	MsgRPCRes MsgType = "rpc.res"
	// Realtime, best-effort
	MsgTermOpen   MsgType = "term.open"
	MsgTermData   MsgType = "term.data"
	MsgTermInput  MsgType = "term.input"
	MsgTermResize MsgType = "term.resize"
	MsgTermClose  MsgType = "term.close"
	MsgTermAck    MsgType = "term.ack" // V0.8: flow control for term.data
	MsgMetrics    MsgType = "metrics"
)

// Reliable reports whether messages of this type travel on a sequenced stream.
func (t MsgType) Reliable() bool { return t == MsgCmd || t == MsgEvt }

// Envelope is the frame wrapper for every node<->hub WebSocket text frame.
type Envelope struct {
	V       int             `json:"v"`
	Type    MsgType         `json:"type"`
	ID      string          `json:"id"`
	TS      time.Time       `json:"ts"`
	Seq     uint64          `json:"seq,omitempty"`
	Ack     uint64          `json:"ack,omitempty"`
	Corr    string          `json:"corr,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// NewEnvelope builds an envelope with a fresh id and timestamp.
func NewEnvelope(t MsgType, payload any) (Envelope, error) {
	e := Envelope{V: ProtocolVersion, Type: t, ID: NewMsgID(), TS: time.Now().UTC()}
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return e, fmt.Errorf("marshal %s payload: %w", t, err)
		}
		e.Payload = b
	}
	return e, nil
}

// Decode unmarshals the payload into v.
func (e Envelope) Decode(v any) error {
	if len(e.Payload) == 0 {
		return fmt.Errorf("%s: empty payload", e.Type)
	}
	return json.Unmarshal(e.Payload, v)
}

var (
	ErrBadVersion = errors.New("unsupported protocol version")
	ErrMissingSeq = errors.New("reliable message without seq")
)

// Validate checks structural invariants. Unknown types are NOT an error:
// receivers must ignore them (protocol.md §1).
func (e Envelope) Validate() error {
	if e.V < ProtocolMin || e.V > ProtocolMax {
		return fmt.Errorf("%w: %d", ErrBadVersion, e.V)
	}
	if e.Type == "" || e.ID == "" {
		return errors.New("envelope: type and id are required")
	}
	if e.Type.Reliable() && e.Seq == 0 {
		return ErrMissingSeq
	}
	if (e.Type == MsgRPCReq || e.Type == MsgRPCRes) && e.Corr == "" {
		return errors.New("envelope: rpc requires corr")
	}
	return nil
}

// Marshal encodes the envelope and enforces MaxFrameBytes.
func (e Envelope) Marshal() ([]byte, error) {
	b, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	if len(b) > MaxFrameBytes {
		return nil, fmt.Errorf("frame %d bytes exceeds limit %d", len(b), MaxFrameBytes)
	}
	return b, nil
}

// UnmarshalEnvelope decodes and validates one frame.
func UnmarshalEnvelope(b []byte) (Envelope, error) {
	var e Envelope
	if err := json.Unmarshal(b, &e); err != nil {
		return e, err
	}
	return e, e.Validate()
}
