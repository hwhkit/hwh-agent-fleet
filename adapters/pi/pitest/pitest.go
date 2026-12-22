// Package pitest is a fake pi RPC agent for tests, emitting the shapes real
// pi 1.11.0 emits. Arguments: --version, --list-models, --mode rpc,
// --session <id>. Prompt keywords:
//
//	"nokey" – refuse the prompt like pi without credentials
//	"fail"  – end with an assistant error (stopReason "error")
//	"sleep" – work for 5s unless aborted
//
// Otherwise it runs a bash tool call and replies "echo: <prompt>".
// PIFAKE_NO_MODELS=1 makes --list-models report no models.
package pitest

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Main runs the fake with args (without the program name).
func Main(args []string) int {
	session, model, appended := "", "", ""
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--version":
			fmt.Println("1.11.0")
			return 0
		case "--list-models":
			if os.Getenv("PIFAKE_NO_MODELS") == "1" {
				fmt.Println("No models available. Use /login to log into a provider via OAuth or API key.")
			} else {
				fmt.Println("provider  model\nfake      fake-1")
			}
			return 0
		case "--session":
			i++
			session = args[i]
		case "--model":
			i++
			model = args[i]
		case "--append-system-prompt":
			i++
			appended = args[i]
		}
	}
	if session == "" {
		session = uuid.NewString()
	}
	f := &fake{session: session, out: bufio.NewWriter(os.Stdout), abort: make(chan struct{}, 1), model: model, appended: appended}
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var c map[string]any
		if json.Unmarshal(sc.Bytes(), &c) != nil {
			f.write(map[string]any{"type": "response", "command": "parse", "success": false, "error": "bad json"})
			continue
		}
		f.handle(c)
	}
	return 0
}

type fake struct {
	session  string
	model    string // --model, reported by the "whoami" prompt
	appended string // --append-system-prompt
	mu       sync.Mutex
	out      *bufio.Writer
	running  bool
	abort    chan struct{}
}

func (f *fake) write(v any) {
	b, _ := json.Marshal(v)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.out.Write(append(b, '\n'))
	f.out.Flush()
}

func (f *fake) respond(c map[string]any, ok bool, data any, errMsg string) {
	r := map[string]any{"type": "response", "command": c["type"], "success": ok}
	if id, has := c["id"]; has {
		r["id"] = id
	}
	if data != nil {
		r["data"] = data
	}
	if errMsg != "" {
		r["error"] = errMsg
	}
	f.write(r)
}

func (f *fake) handle(c map[string]any) {
	switch c["type"] {
	case "get_state":
		f.respond(c, true, map[string]any{"sessionId": f.session, "sessionFile": "/fake/" + f.session + ".jsonl", "isStreaming": f.running}, "")
	case "clear_queue":
		f.respond(c, true, map[string]any{"steering": []string{}, "followUp": []string{}}, "")
	case "abort":
		select {
		case f.abort <- struct{}{}:
		default:
		}
		f.respond(c, true, nil, "")
	case "prompt":
		msg, _ := c["message"].(string)
		if strings.Contains(msg, "nokey") {
			f.respond(c, false, nil, "No API key found for the selected model.\n\nUse /login to log into a provider via OAuth or API key.")
			return
		}
		f.respond(c, true, map[string]any{"disposition": "started"}, "")
		go f.run(msg)
	default:
		f.respond(c, false, nil, fmt.Sprintf("Unknown command: %v", c["type"]))
	}
}

func assistant(text, stop, errMsg string) map[string]any {
	m := map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": text}},
		"stopReason": stop, "usage": map[string]any{"input": 10, "output": 5, "totalTokens": 15}}
	if errMsg != "" {
		m["content"] = []any{}
		m["errorMessage"] = errMsg
	}
	return m
}

func (f *fake) run(msg string) {
	f.write(map[string]any{"type": "agent_start"})
	f.write(map[string]any{"type": "turn_start"})
	user := map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": msg}}}
	f.write(map[string]any{"type": "message_start", "message": user})
	f.write(map[string]any{"type": "message_end", "message": user})
	settle := func(aborted bool) {
		f.write(map[string]any{"type": "agent_end", "messages": []any{}})
		f.write(map[string]any{"type": "agent_settled", "aborted": aborted})
	}
	switch {
	case strings.Contains(msg, "fail"):
		m := assistant("", "error", `429: {"type":"FreeUsageLimitError","message":"Free usage limit reached."}`)
		f.write(map[string]any{"type": "message_end", "message": m})
		settle(false)
		return
	case strings.Contains(msg, "sleep"):
		select {
		case <-f.abort:
			settle(true)
			return
		case <-time.After(5 * time.Second):
		}
	}
	if strings.Contains(msg, "whoami") {
		msg += fmt.Sprintf(" [model=%s system=%s mark=%s]", f.model, f.appended, os.Getenv("FLEET_PROFILE_MARK"))
	}
	f.write(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]any{"type": "text_delta", "delta": "echo"}})
	f.write(map[string]any{"type": "tool_execution_start", "toolCallId": "c1", "toolName": "bash", "args": map[string]any{"command": "echo hi"}})
	f.write(map[string]any{"type": "tool_execution_end", "toolCallId": "c1", "toolName": "bash",
		"result": map[string]any{"content": []any{map[string]any{"type": "text", "text": "hi"}}, "details": map[string]any{}}, "isError": false})
	f.write(map[string]any{"type": "message_end", "message": assistant("echo: "+msg, "stop", "")})
	f.write(map[string]any{"type": "turn_end"})
	settle(false)
}
