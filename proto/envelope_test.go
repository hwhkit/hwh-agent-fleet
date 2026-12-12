package proto

import (
	"errors"
	"testing"
)

func TestEnvelopeRoundTrip(t *testing.T) {
	cmd, err := NewCommand(CmdSessionSend, NewID(PrefixSession), SessionSendBody{TurnID: NewID(PrefixTurn), Text: "continue"})
	if err != nil {
		t.Fatal(err)
	}
	env, err := NewEnvelope(MsgCmd, cmd)
	if err != nil {
		t.Fatal(err)
	}
	env.Seq = 7
	b, err := env.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	got, err := UnmarshalEnvelope(b)
	if err != nil {
		t.Fatal(err)
	}
	var p CommandPayload
	if err := got.Decode(&p); err != nil {
		t.Fatal(err)
	}
	body, err := p.DecodeBody()
	if err != nil {
		t.Fatal(err)
	}
	if body.(*SessionSendBody).Text != "continue" {
		t.Fatalf("body mismatch: %+v", body)
	}
}

func TestReliableRequiresSeq(t *testing.T) {
	env, _ := NewEnvelope(MsgEvt, map[string]string{})
	if !errors.Is(env.Validate(), ErrMissingSeq) {
		t.Fatal("evt without seq must be invalid")
	}
}

func TestUnknownTypeIsNotAnError(t *testing.T) {
	env, _ := NewEnvelope(MsgType("future.thing"), nil)
	if err := env.Validate(); err != nil {
		t.Fatalf("unknown types must be ignorable, got %v", err)
	}
}

func TestUnknownCommandKind(t *testing.T) {
	p := CommandPayload{CommandID: NewID(PrefixCommand), Kind: "session.teleport"}
	_, err := p.DecodeBody()
	var uk *ErrUnknownKind
	if !errors.As(err, &uk) {
		t.Fatalf("want ErrUnknownKind, got %v", err)
	}
}

func TestEveryKindHasBody(t *testing.T) {
	for k := range commandBodies {
		if _, err := (CommandPayload{Kind: k}).DecodeBody(); err != nil {
			t.Errorf("%s: %v", k, err)
		}
	}
	for k := range eventBodies {
		if _, err := (EventPayload{Kind: k}).DecodeBody(); err != nil {
			t.Errorf("%s: %v", k, err)
		}
	}
}

func TestIDs(t *testing.T) {
	id := NewID(PrefixSession)
	if err := ParseID(id, PrefixSession); err != nil {
		t.Fatal(err)
	}
	if err := ParseID(id, PrefixNode); err == nil {
		t.Fatal("prefix mismatch must fail")
	}
}
