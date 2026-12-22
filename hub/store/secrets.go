package store

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"agentfleet/proto"
)

// Secrets (V0.8 design §5.3). Values are encrypted with AES-256-GCM under a
// key in secrets.key next to the database, so a copy of the database alone
// reveals nothing; the name is the additional data, so a ciphertext cannot
// be moved to another name. Values leave the hub only through FetchSecrets,
// online, for a session whose profile names them.

func (s *SQLite) secretKey() ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := filepath.Join(filepath.Dir(s.path), "secrets.key")
	if b, err := os.ReadFile(path); err == nil {
		if len(b) != 32 {
			return nil, fmt.Errorf("%s: want 32 bytes, found %d", path, len(b))
		}
		return b, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	if _, err := f.Write(key); err != nil {
		f.Close()
		return nil, err
	}
	return key, f.Close()
}

func (s *SQLite) aead() (cipher.AEAD, error) {
	key, err := s.secretKey()
	if err != nil {
		return nil, fmt.Errorf("secrets key: %w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// SetSecret stores (or replaces) a secret. The change feed carries only
// its name and time.
func (s *SQLite) SetSecret(ctx context.Context, name, value, actor string) (proto.Secret, error) {
	sec := proto.Secret{Name: name, UpdatedAt: time.Now().UTC(), UpdatedBy: actor}
	if !proto.ValidSecretName(name) {
		return sec, badRequest("a secret name is an environment variable name: letters, digits and underscores")
	}
	if value == "" || len(value) > 64<<10 {
		return sec, badRequest("value must be 1 byte to 64 KiB")
	}
	g, err := s.aead()
	if err != nil {
		return sec, err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return sec, err
	}
	ct := g.Seal(nil, nonce, []byte(value), []byte(name))
	err = s.tx(ctx, func(t *txn) error {
		if _, err := t.exec(`INSERT INTO secrets(name, nonce, ciphertext, updated_at, updated_by) VALUES (?,?,?,?,?)
			ON CONFLICT(name) DO UPDATE SET nonce = excluded.nonce, ciphertext = excluded.ciphertext,
			updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
			name, nonce, ct, sec.UpdatedAt.Format(time.RFC3339Nano), actor); err != nil {
			return err
		}
		if err := t.change(proto.EntitySecret, name, proto.OpUpsert, sec); err != nil {
			return err
		}
		return t.audit(actor, "secret.set", proto.EntitySecret, name, nil)
	})
	return sec, err
}

// DeleteSecret removes a secret.
func (s *SQLite) DeleteSecret(ctx context.Context, name, actor string) error {
	return s.tx(ctx, func(t *txn) error {
		res, err := t.exec(`DELETE FROM secrets WHERE name = ?`, name)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return notFound("secret", name)
		}
		if err := t.change(proto.EntitySecret, name, proto.OpDelete, proto.Secret{Name: name}); err != nil {
			return err
		}
		return t.audit(actor, "secret.deleted", proto.EntitySecret, name, nil)
	})
}

// ListSecrets returns names and update times, never values.
func (s *SQLite) ListSecrets(ctx context.Context) ([]proto.Secret, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name, updated_at, updated_by FROM secrets ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []proto.Secret{}
	for rows.Next() {
		var sec proto.Secret
		var at string
		if err := rows.Scan(&sec.Name, &at, &sec.UpdatedBy); err != nil {
			return nil, err
		}
		sec.UpdatedAt = parseTime(at)
		out = append(out, sec)
	}
	return out, rows.Err()
}

// FetchSecrets answers a node's secret.fetch: only for a session on that
// node, only names its current effective profile references, and each
// delivery is audited (without the values).
func (s *SQLite) FetchSecrets(ctx context.Context, nodeID, sessionID string, names []string) (map[string]string, error) {
	g, err := s.aead()
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	err = s.tx(ctx, func(t *txn) error {
		sess, err := t.session(sessionID)
		if err != nil {
			return err
		}
		if sess.NodeID != nodeID {
			return &proto.APIError{Code: proto.ErrForbidden, Message: "this session does not run on this node"}
		}
		ep, err := t.sessionProfile(sess)
		if err != nil {
			return err
		}
		allowed := map[string]bool{}
		if ep != nil {
			for _, n := range ep.Body.Secrets {
				allowed[n] = true
			}
		}
		sorted := append([]string(nil), names...)
		sort.Strings(sorted)
		for _, n := range sorted {
			if !allowed[n] {
				return &proto.APIError{Code: proto.ErrForbidden, Message: "secret " + n + " is not named by this session's profile"}
			}
			var nonce, ct []byte
			if err := t.row(`SELECT nonce, ciphertext FROM secrets WHERE name = ?`, n).Scan(&nonce, &ct); err != nil {
				if isNoRows(err) {
					return &proto.APIError{Code: proto.ErrNotFound, Message: "secret " + n + " is not set on the hub"}
				}
				return err
			}
			v, err := g.Open(nil, nonce, ct, []byte(n))
			if err != nil {
				return fmt.Errorf("secret %s: cannot decrypt (wrong secrets.key?)", n)
			}
			out[n] = string(v)
		}
		return t.audit("node:"+nodeID, "secret.fetched", proto.EntitySession, sessionID, map[string]any{"names": sorted})
	})
	return out, err
}
