package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"agentfleet/proto"
)

// transcriptPaths remembers where Discover found each native session.
var transcriptPaths sync.Map // native id -> transcript path

const (
	maxTranscriptText  = 8000      // runes kept per message
	maxTranscriptBatch = 384 << 10 // bytes of text per Transcript call
)

func transcriptPath(nativeID string) (string, error) {
	if p, ok := transcriptPaths.Load(nativeID); ok {
		return p.(string), nil
	}
	if strings.ContainsAny(nativeID, `/\*?[`) || nativeID == "" {
		return "", errors.New("bad session id")
	}
	dir, err := configDir()
	if err != nil {
		return "", err
	}
	m, _ := filepath.Glob(filepath.Join(dir, "projects", "*", nativeID+".jsonl"))
	if len(m) == 0 {
		return "", os.ErrNotExist
	}
	transcriptPaths.Store(nativeID, m[0])
	return m[0], nil
}

// Transcript reads the conversation of an observed Claude Code session
// (V0.5): typed user prompts, assistant text and tool calls, one message per
// transcript line. Tool results, thinking and Claude Code's own wrappers are
// skipped. A trailing partial line is left for the next call.
func (*Adapter) Transcript(ctx context.Context, nativeID string, from int64, max int) ([]proto.ObservedMessage, int64, error) {
	path, err := transcriptPath(nativeID)
	if err != nil {
		return nil, from, err
	}
	fi, err := os.Stat(path)
	if err != nil {
		return nil, from, err
	}
	switch {
	case fi.Size() == from:
		return nil, from, nil // nothing new: do not open the file
	case fi.Size() < from:
		from = 0 // file was rewritten
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, from, err
	}
	defer f.Close()
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return nil, from, err
	}
	r := bufio.NewReaderSize(f, 256<<10)
	var out []proto.ObservedMessage
	pos, budget := from, maxTranscriptBatch
	for len(out) < max && budget > 0 && ctx.Err() == nil {
		line, err := r.ReadBytes('\n')
		if err != nil { // EOF or partial line: stop before it
			break
		}
		if m, ok := transcriptMessage(line); ok {
			m.Offset = pos
			budget -= len(m.Text)
			out = append(out, m)
		}
		pos += int64(len(line))
	}
	return out, pos, nil
}

type transcriptEntry struct {
	Type      string    `json:"type"`
	IsMeta    bool      `json:"isMeta"`
	Timestamp time.Time `json:"timestamp"`
	Message   *struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type contentPart struct {
	Type  string          `json:"type"`
	Text  string          `json:"text"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

func transcriptMessage(line []byte) (proto.ObservedMessage, bool) {
	var e transcriptEntry
	if json.Unmarshal(line, &e) != nil || e.Message == nil || e.IsMeta || (e.Type != "user" && e.Type != "assistant") {
		return proto.ObservedMessage{}, false
	}
	m := proto.ObservedMessage{Role: proto.RoleAssistant}
	if e.Type == "user" {
		m.Role = proto.RoleUser
	}
	if !e.Timestamp.IsZero() {
		ts := e.Timestamp.UTC()
		m.At = &ts
	}
	var parts []contentPart
	var s string
	if json.Unmarshal(e.Message.Content, &s) == nil {
		parts = []contentPart{{Type: "text", Text: s}}
	} else if json.Unmarshal(e.Message.Content, &parts) != nil {
		return m, false
	}
	var texts []string
	for _, p := range parts {
		switch p.Type {
		case "text":
			t := strings.TrimSpace(p.Text)
			if t == "" || (m.Role == proto.RoleUser && strings.HasPrefix(t, "<")) {
				continue // <command-…>, <system-reminder>, local-command wrappers
			}
			texts = append(texts, t)
		case "tool_use":
			if len(texts) == 0 && m.Tool == "" {
				m.Role, m.Tool = proto.RoleTool, p.Name
				m.Text = toolBrief(p.Input)
			}
		}
	}
	if len(texts) > 0 {
		m.Tool = ""
		if m.Role == proto.RoleTool {
			m.Role = proto.RoleAssistant
		}
		m.Text = truncate(strings.Join(texts, "\n\n"), maxTranscriptText)
	}
	return m, m.Text != "" || m.Tool != ""
}

// toolBrief picks the most telling input field of a tool call.
func toolBrief(raw json.RawMessage) string {
	var in map[string]any
	if json.Unmarshal(raw, &in) != nil {
		return ""
	}
	for _, k := range []string{"command", "file_path", "path", "pattern", "url", "description", "prompt", "query"} {
		if v, ok := in[k].(string); ok && v != "" {
			return truncate(strings.SplitN(v, "\n", 2)[0], 300)
		}
	}
	b, _ := json.Marshal(in)
	return truncate(string(b), 300)
}
