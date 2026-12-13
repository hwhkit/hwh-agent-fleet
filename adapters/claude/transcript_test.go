package claude

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentfleet/proto"
)

func TestTranscript(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	proj := filepath.Join(dir, "projects", "C--work")
	os.MkdirAll(proj, 0o755)
	lines := []string{
		`{"type":"user","cwd":"C:\\work","timestamp":"2026-12-13T01:00:00Z","message":{"role":"user","content":"修一下登录页"}}`,
		`{"type":"user","isMeta":true,"message":{"role":"user","content":"<local-command-caveat>x</local-command-caveat>"}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"thinking","thinking":"hmm"}]}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","name":"Bash","input":{"command":"go test ./...\nmore"}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"ok"}]}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"已修好。"}]}}`,
		`{"type":"user","message":{"role":"user","content":"<command-name>/clear</command-name>"}}`,
	}
	file := filepath.Join(proj, "sess-1.jsonl")
	os.WriteFile(file, []byte(strings.Join(lines, "\n")+"\n"+`{"type":"assistant"`), 0o600)

	a := &Adapter{}
	got, next, err := a.Transcript(context.Background(), "sess-1", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("want 3 messages, got %+v", got)
	}
	if got[0].Role != proto.RoleUser || got[0].Text != "修一下登录页" || got[0].At == nil || got[0].Offset != 0 {
		t.Fatalf("user prompt: %+v", got[0])
	}
	if got[1].Role != proto.RoleTool || got[1].Tool != "Bash" || got[1].Text != "go test ./..." {
		t.Fatalf("tool call: %+v", got[1])
	}
	if got[2].Role != proto.RoleAssistant || got[2].Text != "已修好。" {
		t.Fatalf("reply: %+v", got[2])
	}
	// The partial last line is not consumed; once completed it is returned.
	f, _ := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`,"message":{"role":"assistant","content":"done"}}` + "\n")
	f.Close()
	more, _, err := a.Transcript(context.Background(), "sess-1", next, 100)
	if err != nil || len(more) != 1 || more[0].Text != "done" || more[0].Offset != next {
		t.Fatalf("continuation: %+v %v", more, err)
	}
	// Batches respect max.
	if two, _, _ := a.Transcript(context.Background(), "sess-1", 0, 2); len(two) != 2 {
		t.Fatalf("max: %+v", two)
	}
}

func TestTranscriptSkipsUnchangedFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	proj := filepath.Join(dir, "projects", "p")
	os.MkdirAll(proj, 0o755)
	file := filepath.Join(proj, "sess-2.jsonl")
	line := `{"type":"assistant","message":{"role":"assistant","content":"hi"}}` + "\n"
	os.WriteFile(file, []byte(line), 0o600)
	a := &Adapter{}
	got, next, err := a.Transcript(context.Background(), "sess-2", 0, 10)
	if err != nil || len(got) != 1 || next != int64(len(line)) {
		t.Fatalf("first read: %+v %d %v", got, next, err)
	}
	// At end of file nothing is read; the offset stays.
	if more, pos, err := a.Transcript(context.Background(), "sess-2", next, 10); err != nil || len(more) != 0 || pos != next {
		t.Fatalf("at EOF: %+v %d %v", more, pos, err)
	}
	// A shorter file was rewritten: start over.
	os.WriteFile(file, []byte(line[:10]), 0o600)
	if _, pos, _ := a.Transcript(context.Background(), "sess-2", next, 10); pos != 0 {
		t.Fatalf("rewritten file: pos %d", pos)
	}
}
