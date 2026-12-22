package proto

import (
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// IDPrefix identifies the entity type of an ID ("<prefix>_<uuidv7 hex>").
type IDPrefix string

const (
	PrefixNode         IDPrefix = "node"
	PrefixMachineGroup IDPrefix = "mgrp"
	PrefixGoalGroup    IDPrefix = "goal"
	PrefixProfile      IDPrefix = "prof" // V0.8
	PrefixProject      IDPrefix = "proj"
	PrefixSession      IDPrefix = "sess"
	PrefixDispatch     IDPrefix = "dsp"
	PrefixCommand      IDPrefix = "cmd"
	PrefixEvent        IDPrefix = "evt"
	PrefixApproval     IDPrefix = "apv"
	PrefixTerminal     IDPrefix = "term" // V0.8
	PrefixTurn         IDPrefix = "turn"
	PrefixEnrollToken  IDPrefix = "enr"
	PrefixAPIToken     IDPrefix = "tok"
)

// NewID returns a new time-ordered ID with the given prefix.
func NewID(p IDPrefix) string {
	return string(p) + "_" + rawUUIDv7()
}

// NewMsgID returns a bare message id for Envelope.ID.
func NewMsgID() string { return rawUUIDv7() }

func rawUUIDv7() string {
	u, err := uuid.NewV7()
	if err != nil { // only fails if the random source fails
		u = uuid.New()
	}
	return strings.ReplaceAll(u.String(), "-", "")
}

// ParseID validates an ID and checks its prefix.
func ParseID(id string, want IDPrefix) error {
	p, rest, ok := strings.Cut(id, "_")
	if !ok || IDPrefix(p) != want {
		return fmt.Errorf("id %q: want prefix %q", id, want)
	}
	if len(rest) != 32 {
		return fmt.Errorf("id %q: malformed body", id)
	}
	if _, err := uuid.Parse(rest); err != nil {
		return fmt.Errorf("id %q: %w", id, err)
	}
	return nil
}
