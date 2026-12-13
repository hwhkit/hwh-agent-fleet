package claude

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentfleet/proto"
)

func TestDiscover(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	proj := filepath.Join(cfg, "projects", "C--work-api")
	os.MkdirAll(proj, 0o700)
	write := func(name, body string, age time.Duration) {
		p := filepath.Join(proj, name)
		os.WriteFile(p, []byte(body), 0o600)
		mt := time.Now().Add(-age)
		os.Chtimes(p, mt, mt)
	}
	write("11111111-1111-1111-1111-111111111111.jsonl",
		`{"type":"user","isMeta":true,"cwd":"C:\\work\\api","message":{"role":"user","content":"<command-name>/clear</command-name>"}}
{"type":"user","cwd":"C:\\work\\api","message":{"role":"user","content":[{"type":"text","text":"Fix the flaky retry test\nand more"}]}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"ok"}]}}
`, time.Hour)
	write("22222222-2222-2222-2222-222222222222.jsonl",
		`{"type":"summary","summary":"Refactor billing"}
{"type":"user","cwd":"/srv/billing","message":{"role":"user","content":"start"}}
`, time.Minute)
	write("33333333-3333-3333-3333-333333333333.jsonl", `{"type":"user","cwd":"/old","message":{"content":"x"}}`, 30*24*time.Hour)
	write("44444444-4444-4444-4444-444444444444.jsonl", `{"type":"assistant"}`, time.Minute) // no cwd: skipped

	list, err := (&Adapter{}).Discover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]proto.ObservedSession{}
	for _, o := range list {
		got[o.NativeSessionID] = o
	}
	if len(got) != 2 {
		t.Fatalf("want 2 recent sessions with a cwd, got %+v", list)
	}
	a := got["11111111-1111-1111-1111-111111111111"]
	if a.Workdir != `C:\work\api` || a.Title != "Fix the flaky retry test" || a.AgentKind != proto.AgentClaudeCode || a.UpdatedAt.IsZero() {
		t.Fatalf("first: %+v", a)
	}
	if b := got["22222222-2222-2222-2222-222222222222"]; b.Title != "Refactor billing" || b.Workdir != "/srv/billing" {
		t.Fatalf("summary title: %+v", b)
	}
}

func TestDiscoverCachesHeadsAndPrunes(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	proj := filepath.Join(cfg, "projects", "p")
	os.MkdirAll(proj, 0o700)
	file := filepath.Join(proj, "55555555-5555-5555-5555-555555555555.jsonl")
	body := `{"type":"user","cwd":"/a","message":{"role":"user","content":"alpha"}}` + "\n"
	os.WriteFile(file, []byte(body), 0o600)
	mt := time.Now().Add(-time.Minute).Truncate(time.Second)
	os.Chtimes(file, mt, mt)
	a := &Adapter{}
	title := func() string {
		list, err := a.Discover(context.Background())
		if err != nil || len(list) != 1 {
			t.Fatalf("discover: %+v %v", list, err)
		}
		return list[0].Title
	}
	if title() != "alpha" {
		t.Fatal("first scan")
	}
	// Same size and mtime: served from the cache without re-reading.
	os.WriteFile(file, []byte(strings.Replace(body, "alpha", "omega", 1)), 0o600)
	os.Chtimes(file, mt, mt)
	if title() != "alpha" {
		t.Fatal("unchanged file must not be re-read")
	}
	// A real change (mtime moves) is picked up.
	os.Chtimes(file, mt.Add(time.Second), mt.Add(time.Second))
	if title() != "omega" {
		t.Fatal("changed file must be re-read")
	}
	// Out of the window: forgotten.
	old := time.Now().Add(-30 * 24 * time.Hour)
	os.Chtimes(file, old, old)
	if list, _ := a.Discover(context.Background()); len(list) != 0 {
		t.Fatalf("old session listed: %+v", list)
	}
	headMu.Lock()
	_, cached := headCache[file]
	headMu.Unlock()
	if cached {
		t.Fatal("cache entry must be pruned outside the window")
	}
}
