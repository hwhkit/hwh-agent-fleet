package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"agentfleet/proto"
)

// DiscoverWindow limits passive observation to recently active sessions.
var DiscoverWindow = 7 * 24 * time.Hour

const discoverHeadBytes = 256 << 10

// headCache keeps each transcript's parsed head keyed by (mtime, size), so a
// scan every few seconds does not re-read unchanged files.
var (
	headMu    sync.Mutex
	headCache = map[string]headEntry{} // transcript path -> parsed head
)

type headEntry struct {
	mtime time.Time
	size  int64
	o     proto.ObservedSession
	ok    bool
}

func cachedHead(path string, fi os.FileInfo) (proto.ObservedSession, bool) {
	headMu.Lock()
	e, hit := headCache[path]
	headMu.Unlock()
	if hit && e.mtime.Equal(fi.ModTime()) && e.size == fi.Size() {
		return e.o, e.ok
	}
	o, ok := readTranscriptHead(path)
	headMu.Lock()
	headCache[path] = headEntry{mtime: fi.ModTime(), size: fi.Size(), o: o, ok: ok}
	headMu.Unlock()
	return o, ok
}

// pruneHeads drops cache entries (and remembered transcript paths) for
// files that are gone or fell out of the discovery window.
func pruneHeads(live map[string]bool) {
	headMu.Lock()
	for p := range headCache {
		if !live[p] {
			delete(headCache, p)
		}
	}
	headMu.Unlock()
	transcriptPaths.Range(func(k, v any) bool {
		if !live[v.(string)] {
			transcriptPaths.Delete(k)
		}
		return true
	})
}

// configDir honours CLAUDE_CONFIG_DIR like Claude Code itself.
func configDir() (string, error) {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".claude"), nil
}

// Discover lists Claude Code sessions on this machine from the transcripts
// under <config>/projects/<encoded cwd>/<session id>.jsonl (V0.3). Read-only:
// it opens transcripts, never credentials, and reads at most the first
// 256 KiB of each file to learn the working directory and a title.
func (*Adapter) Discover(ctx context.Context) ([]proto.ObservedSession, error) {
	dir, err := configDir()
	if err != nil {
		return nil, err
	}
	files, err := filepath.Glob(filepath.Join(dir, "projects", "*", "*.jsonl"))
	if err != nil {
		return nil, err
	}
	cutoff := time.Now().Add(-DiscoverWindow)
	var out []proto.ObservedSession
	live := map[string]bool{}
	for _, f := range files {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		fi, err := os.Stat(f)
		if err != nil || fi.ModTime().Before(cutoff) {
			continue
		}
		live[f] = true
		o, ok := cachedHead(f, fi)
		if !ok {
			continue
		}
		o.NativeSessionID = strings.TrimSuffix(filepath.Base(f), ".jsonl")
		transcriptPaths.Store(o.NativeSessionID, f)
		o.AgentKind = proto.AgentClaudeCode
		o.UpdatedAt = fi.ModTime().UTC()
		out = append(out, o)
	}
	pruneHeads(live)
	return out, nil
}

type transcriptLine struct {
	Type    string `json:"type"`
	Cwd     string `json:"cwd"`
	Summary string `json:"summary"`
	IsMeta  bool   `json:"isMeta"`
	Message *struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

func readTranscriptHead(path string) (proto.ObservedSession, bool) {
	var o proto.ObservedSession
	f, err := os.Open(path)
	if err != nil {
		return o, false
	}
	defer f.Close()
	sc := bufio.NewScanner(io.LimitReader(f, discoverHeadBytes))
	sc.Buffer(make([]byte, 64*1024), discoverHeadBytes)
	var firstPrompt string
	for sc.Scan() {
		var l transcriptLine
		if json.Unmarshal(sc.Bytes(), &l) != nil {
			continue
		}
		if o.Workdir == "" && l.Cwd != "" {
			o.Workdir = l.Cwd
		}
		if l.Type == "summary" && l.Summary != "" && o.Title == "" {
			o.Title = l.Summary
		}
		if firstPrompt == "" && l.Type == "user" && !l.IsMeta && l.Message != nil {
			firstPrompt = promptText(l.Message.Content)
		}
	}
	if o.Title == "" {
		o.Title = firstPrompt
	}
	return o, o.Workdir != ""
}

// promptText extracts typed user text, skipping tool results and the
// <command-…>/<system-reminder> wrappers Claude Code stores as user turns.
func promptText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(raw, &parts) != nil {
			return ""
		}
		for _, p := range parts {
			if p.Type == "text" {
				s = p.Text
				break
			}
		}
	}
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "<") {
		return ""
	}
	return truncate(strings.SplitN(s, "\n", 2)[0], 120)
}
