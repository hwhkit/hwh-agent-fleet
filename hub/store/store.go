// Package store is the hub persistence layer (SQLite v1; Postgres later).
//
// Invariants:
//   - Every mutation of a GUI-visible entity appends a proto.Change in the same
//     transaction (txn.change).
//   - Every state change goes through the proto state machines; node-reported
//     session states that violate the table are applied anyway and audited as
//     anomalies (protocol.md §6).
package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"agentfleet/proto"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schemaSQL string

const SchemaVersion = 1

// SQLite implements the hub store.
type SQLite struct {
	db    *sql.DB
	hubID string
	path  string // database file; secrets.key lives next to it (V0.8)

	mu        sync.Mutex
	onChange  func()
	onCommand func(nodeID string)
}

// OpenSQLite opens (and migrates) the database at path.
func OpenSQLite(ctx context.Context, path string) (*SQLite, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, err
	}
	// One connection: SQLite has a single writer and transactions serialize.
	// synchronous=NORMAL is durable across process crashes under WAL and
	// avoids an fsync per commit (V0.6).
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, schemaSQL); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	if err := migrate(ctx, db); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	if err := upgradeOperatorHashes(ctx, db); err != nil {
		db.Close()
		return nil, fmt.Errorf("upgrade operator hashes: %w", err)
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
	id, err := ensureHubID(ctx, db)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &SQLite{db: db, hubID: id, path: path}, nil
}

// ensureHubID returns the database's random identity, creating it once.
func ensureHubID(ctx context.Context, db *sql.DB) (string, error) {
	var v string
	err := db.QueryRowContext(ctx, `SELECT value FROM hub_settings WHERE key = ?`, proto.SettingHubID).Scan(&v)
	if err == nil {
		var id string
		if json.Unmarshal([]byte(v), &id) == nil && id != "" {
			return id, nil
		}
	} else if !isNoRows(err) {
		return "", err
	}
	id := "hub_" + proto.NewMsgID()
	b, _ := json.Marshal(id)
	_, err = db.ExecContext(ctx, `INSERT INTO hub_settings(key, value, updated_at) VALUES (?,?,?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, proto.SettingHubID, string(b), now())
	return id, err
}

// HubID is the database's identity (see proto.SyncResponse.HubID).
func (s *SQLite) HubID() string { return s.hubID }

func (s *SQLite) Close() error { return s.db.Close() }

// addedColumns are columns introduced after v0.1. schema.sql only creates
// missing tables, so existing databases get them via ALTER TABLE here.
// Additive and idempotent: safe on every start.
var addedColumns = []struct{ table, column, ddl string }{
	{"sessions", "git_summary", "TEXT"},                         // V0.3
	{"api_tokens", "expires_at", "TEXT"},                        // V0.5
	{"enroll_tokens", "max_uses", "INTEGER NOT NULL DEFAULT 1"}, // V0.7
	{"enroll_tokens", "uses", "INTEGER NOT NULL DEFAULT 0"},     // V0.7
	{"sessions", "archived", "INTEGER NOT NULL DEFAULT 0"},      // V0.7
	{"projects", "instructions", "TEXT NOT NULL DEFAULT ''"},    // V0.8
	{"goal_groups", "instructions", "TEXT NOT NULL DEFAULT ''"}, // V0.8
	{"sessions", "profile", "TEXT NOT NULL DEFAULT ''"},         // V0.8
	{"dispatches", "profile_id", "TEXT NOT NULL DEFAULT ''"},    // V0.8
	{"sessions", "handoff_from", "TEXT NOT NULL DEFAULT ''"},    // V0.8
}

// postMigrate runs after addedColumns: DDL that references an added
// column cannot live in schema.sql, which runs first on old databases.
var postMigrate = []string{
	`CREATE INDEX IF NOT EXISTS api_tokens_by_expiry ON api_tokens(expires_at) WHERE expires_at IS NOT NULL`, // V0.6
}

func migrate(ctx context.Context, db *sql.DB) error {
	for _, c := range addedColumns {
		var n int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, c.table, c.column).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			if _, err := db.ExecContext(ctx, `ALTER TABLE `+c.table+` ADD COLUMN `+c.column+` `+c.ddl); err != nil {
				return fmt.Errorf("add %s.%s: %w", c.table, c.column, err)
			}
		}
	}
	for _, q := range postMigrate {
		if _, err := db.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("post-migrate: %w", err)
		}
	}
	return nil
}

// SetNotifiers registers callbacks fired after commit: onChange when the change
// feed grew, onCommand when commands were enqueued for a node.
func (s *SQLite) SetNotifiers(onChange func(), onCommand func(nodeID string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onChange, s.onCommand = onChange, onCommand
}

// ---------------------------------------------------------------------------
// transaction helper

type txn struct {
	*sql.Tx
	ctx     context.Context
	changed bool
	nodes   map[string]bool
}

func (t *txn) exec(q string, args ...any) (sql.Result, error) {
	return t.ExecContext(t.ctx, q, args...)
}
func (t *txn) row(q string, args ...any) *sql.Row { return t.QueryRowContext(t.ctx, q, args...) }
func (t *txn) query(q string, args ...any) (*sql.Rows, error) {
	return t.QueryContext(t.ctx, q, args...)
}

// change appends to the GUI change feed.
func (t *txn) change(e proto.EntityType, id string, op proto.ChangeOp, v any) error {
	var data []byte
	if v != nil {
		var err error
		if data, err = json.Marshal(v); err != nil {
			return err
		}
	}
	_, err := t.exec(`INSERT INTO changes(entity, entity_id, op, data, ts) VALUES (?,?,?,?,?)`,
		e, id, op, nullBytes(data), now())
	t.changed = true
	return err
}

func (t *txn) wakeNode(id string) {
	if t.nodes == nil {
		t.nodes = map[string]bool{}
	}
	t.nodes[id] = true
}

func (t *txn) audit(actor, action string, entity proto.EntityType, id string, detail any) error {
	b, _ := json.Marshal(detail)
	_, err := t.exec(`INSERT INTO audit_log(ts, actor, action, entity, entity_id, detail) VALUES (?,?,?,?,?,?)`,
		now(), actor, action, entity, id, string(b))
	return err
}

func (s *SQLite) tx(ctx context.Context, fn func(t *txn) error) error {
	sqlTx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	t := &txn{Tx: sqlTx, ctx: ctx}
	if err := fn(t); err != nil {
		sqlTx.Rollback()
		return err
	}
	if err := sqlTx.Commit(); err != nil {
		return err
	}
	s.mu.Lock()
	onChange, onCommand := s.onChange, s.onCommand
	s.mu.Unlock()
	if t.changed && onChange != nil {
		onChange()
	}
	if onCommand != nil {
		for id := range t.nodes {
			onCommand(id)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// small helpers

func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

func parseTimePtr(ns sql.NullString) *time.Time {
	if !ns.Valid || ns.String == "" {
		return nil
	}
	t := parseTime(ns.String)
	return &t
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullBytes(b []byte) any {
	if b == nil {
		return nil
	}
	return string(b)
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func randomToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// HashToken is the storage form of enroll and API tokens.
func HashToken(tok string) string {
	h := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(h[:])
}

func notFound(what, id string) error {
	return &proto.APIError{Code: proto.ErrNotFound, Message: what + " " + id + " not found"}
}

func badRequest(msg string) error {
	return &proto.APIError{Code: proto.ErrBadRequest, Message: msg}
}

func conflict(msg string) error {
	return &proto.APIError{Code: proto.ErrConflict, Message: msg}
}

func isNoRows(err error) bool { return errors.Is(err, sql.ErrNoRows) }

func isNotFound(err error) bool {
	var ae *proto.APIError
	return errors.As(err, &ae) && ae.Code == proto.ErrNotFound
}

// ---------------------------------------------------------------------------
// operator API tokens

// EnsureAPIToken registers a plaintext token (idempotent).
func (s *SQLite) EnsureAPIToken(ctx context.Context, name, plain string) error {
	return s.tx(ctx, func(t *txn) error {
		_, err := t.exec(`INSERT OR IGNORE INTO api_tokens(id, name, token_sha256, created_at) VALUES (?,?,?,?)`,
			proto.NewID(proto.PrefixAPIToken), name, HashToken(plain), now())
		return err
	})
}

// GetIdempotent returns a stored response for an Idempotency-Key (24h window).
func (s *SQLite) GetIdempotent(ctx context.Context, key string) (int, []byte, bool) {
	var status int
	var body, created string
	err := s.db.QueryRowContext(ctx, `SELECT status, response, created_at FROM idempotency_keys WHERE key = ?`, key).
		Scan(&status, &body, &created)
	if err != nil || time.Since(parseTime(created)) > 24*time.Hour {
		return 0, nil, false
	}
	return status, []byte(body), true
}

func (s *SQLite) PutIdempotent(ctx context.Context, key string, status int, body []byte) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO idempotency_keys(key, response, status, created_at) VALUES (?,?,?,?)`,
		key, string(body), status, now())
	return err
}

// HasAPITokens reports whether any operator token exists.
func (s *SQLite) HasAPITokens(ctx context.Context) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM api_tokens WHERE revoked = 0`).Scan(&n)
	return n > 0, err
}

// CheckAPIToken returns the token name if valid.
func (s *SQLite) CheckAPIToken(ctx context.Context, plain string) (string, bool) {
	var name string
	err := s.db.QueryRowContext(ctx, `SELECT name FROM api_tokens WHERE token_sha256 = ? AND revoked = 0
		AND (expires_at IS NULL OR expires_at > ?)`, HashToken(plain), now()).Scan(&name)
	return name, err == nil
}
