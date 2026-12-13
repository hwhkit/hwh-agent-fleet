package claude

import (
	"context"
	"os"
	"path/filepath"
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
