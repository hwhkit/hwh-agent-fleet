package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"agentfleet/proto"
)

// V0.7: archive hides finished work (never live work) and comes back with
// activity; search finds conversations by their content.
func TestArchiveAndSearch(t *testing.T) {
	ctx := context.Background()
	st, err := OpenSQLite(ctx, filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	node := proto.NewID(proto.PrefixNode)
	if _, err := st.db.ExecContext(ctx, `INSERT INTO nodes(id, name, hostname, os, arch, public_key, admin_state, enrolled_at)
		VALUES (?, 'n', 'n', 'linux', 'amd64', 'k', 'active', ?)`, node, now()); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Add(-time.Hour)
	observe := func(native, title string, at time.Time, msgs ...proto.ObservedMessage) proto.Session {
		t.Helper()
		if err := st.tx(ctx, func(tx *txn) error {
			return tx.observeSession(node, &proto.ObservedSession{NativeSessionID: native, AgentKind: proto.AgentClaudeCode,
				Workdir: "/srv/api", Title: title, UpdatedAt: at, Messages: msgs})
		}); err != nil {
			t.Fatal(err)
		}
		list, _ := st.ListSessions(ctx, proto.SessionFilter{Origin: proto.OriginObserved})
		for _, s := range list {
			if s.NativeSessionID == native {
				return s
			}
		}
		t.Fatalf("session %s missing", native)
		return proto.Session{}
	}
	a := observe("a", "修复登录", at, proto.ObservedMessage{Offset: 0, Role: "user", Text: "请把 OAuth 回调里的 100% 超时问题修掉"})
	b := observe("b", "整理文档", at)

	// Live managed work is never archived.
	if _, err := st.db.ExecContext(ctx, `UPDATE sessions SET origin = 'managed', state = 'running' WHERE id = ?`, b.ID); err != nil {
		t.Fatal(err)
	}
	r, err := st.ArchiveSessions(ctx, []string{a.ID, b.ID, "sess_missing"}, true)
	if err != nil || len(r.Changed) != 1 || r.Changed[0] != a.ID || len(r.Skipped) != 2 {
		t.Fatalf("archive: %+v %v", r, err)
	}
	if s, _ := st.GetSession(ctx, a.ID); !s.Archived {
		t.Fatal("session should be archived")
	}
	// New activity brings it back.
	observe("a", "修复登录", at.Add(time.Minute))
	if s, _ := st.GetSession(ctx, a.ID); s.Archived {
		t.Fatal("activity must un-archive")
	}

	hits, err := st.Search(ctx, "oauth 回调", 10)
	if err != nil || len(hits) != 1 || hits[0].SessionID != a.ID || hits[0].Where != "transcript" {
		t.Fatalf("content search: %+v %v", hits, err)
	}
	if hits, _ = st.Search(ctx, "整理", 10); len(hits) != 1 || hits[0].Where != "title" {
		t.Fatalf("title search: %+v", hits)
	}
	// LIKE wildcards in the query are literal.
	if hits, _ = st.Search(ctx, "100%", 10); len(hits) != 1 {
		t.Fatalf("literal %% search: %+v", hits)
	}
	if hits, _ = st.Search(ctx, "1_0", 10); len(hits) != 0 {
		t.Fatalf("underscore must be literal: %+v", hits)
	}
	if hits, _ = st.Search(ctx, "x", 10); len(hits) != 0 {
		t.Fatal("one-character queries return nothing")
	}
}
