// Package store is the hub persistence boundary. Everything above it talks to
// the Store interface; SQLite is the v1 implementation (Postgres later).
//
// Invariant: every mutation that changes an entity visible to the GUI must, in
// the same transaction, append a proto.Change to the change feed.
package store

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"

	"agentfleet/proto"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schemaSQL string

const SchemaVersion = 1

// Store is the full persistence contract used by the hub.
type Store interface {
	// Nodes & enrollment
	ConsumeEnrollToken(ctx context.Context, tokenSHA256 string, n proto.Node) (proto.Node, error)
	GetNode(ctx context.Context, id string) (proto.Node, error)
	SetPresence(ctx context.Context, nodeID string, p proto.NodePresence) error
	SetNodeAdmin(ctx context.Context, nodeID string, to proto.NodeAdminState) error

	// Hub -> node stream
	EnqueueCommand(ctx context.Context, nodeID string, c proto.CommandPayload) (seq uint64, err error)
	OutstandingCommands(ctx context.Context, nodeID string, afterSeq uint64) ([]SeqCommand, error)
	AckCommands(ctx context.Context, nodeID string, upToSeq uint64) error
	TransitionCommand(ctx context.Context, commandID string, to proto.CommandState, errMsg string) error

	// Node -> hub stream: stores the event and applies its side effects atomically.
	// Returns the node's last stored eseq (the ack value).
	IngestEvents(ctx context.Context, nodeID string, evts []SeqEvent) (lastEseq uint64, err error)
	LastEseq(ctx context.Context, nodeID string) (uint64, error)

	// Dispatch & sessions
	CreateDispatch(ctx context.Context, d proto.Dispatch, sessions []proto.Session, cmds []NodeCommand) error
	ListSessions(ctx context.Context, f proto.SessionFilter) ([]proto.Session, error)
	GetSession(ctx context.Context, id string) (proto.Session, error)

	// Approvals
	DecideApproval(ctx context.Context, id string, to proto.ApprovalState, by proto.DecisionSource) (proto.Approval, error)

	// GUI sync
	ChangesAfter(ctx context.Context, hubSeq uint64, limit int) (proto.SyncResponse, error)
	Snapshot(ctx context.Context) (proto.Snapshot, error)

	Close() error
}

type SeqCommand struct {
	Seq     uint64
	Payload proto.CommandPayload
}

type SeqEvent struct {
	Seq     uint64
	Payload proto.EventPayload
}

type NodeCommand struct {
	NodeID  string
	Payload proto.CommandPayload
}

// SQLite is the v1 Store implementation. Methods are added incrementally in
// M1; unimplemented ones return ErrNotImplemented.
type SQLite struct {
	db *sql.DB
}

var ErrNotImplemented = &proto.APIError{Code: proto.ErrInternal, Message: "not implemented"}

// OpenSQLite opens (and migrates) the database at path.
func OpenSQLite(ctx context.Context, path string) (*SQLite, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // single writer; WAL lets readers proceed
	if _, err := db.ExecContext(ctx, schemaSQL); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_version`).Scan(&n); err != nil {
		db.Close()
		return nil, err
	}
	if n == 0 {
		if _, err := db.ExecContext(ctx, `INSERT INTO schema_version(version) VALUES (?)`, SchemaVersion); err != nil {
			db.Close()
			return nil, err
		}
	}
	return &SQLite{db: db}, nil
}

func (s *SQLite) Close() error { return s.db.Close() }

// LastEseq is implemented as a reference for the stream bookkeeping pattern.
func (s *SQLite) LastEseq(ctx context.Context, nodeID string) (uint64, error) {
	var v uint64
	err := s.db.QueryRowContext(ctx, `SELECT last_eseq FROM nodes WHERE id = ?`, nodeID).Scan(&v)
	if err == sql.ErrNoRows {
		return 0, &proto.APIError{Code: proto.ErrNotFound, Message: "node " + nodeID}
	}
	return v, err
}
