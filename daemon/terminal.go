package daemon

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"sync"
	"time"

	"agentfleet/adapters"
	"agentfleet/daemon/pty"
	"agentfleet/proto"
)

// Terminals (V0.8 design §5.3–5.4): the login wizard runs an agent's own
// login command in a PTY; the remote shell runs the daemon user's shell.
// Both are realtime and best effort: they end when the hub link drops.
// The shell is off unless policy.json sets allow_terminal; the login
// wizard is on unless it sets allow_agent_login to false. A terminal is not
// confined to any directory: it has this user's full rights.

// TermIdle / TermLoginLimit are vars so tests can shorten them.
var (
	TermIdle       = proto.TermIdleMinutes * time.Minute
	TermLoginLimit = proto.TermLoginMinutes * time.Minute
)

const maxTerminals = 2 // one shell and one login wizard at most

type termManager struct {
	d     *Daemon
	mu    sync.Mutex
	link  *link
	terms map[string]*terminal
}

type terminal struct {
	id     string
	kind   proto.TermKind
	agent  proto.AgentKind
	p      pty.PTY
	credit chan int // bytes of output the hub has room for
	active chan struct{}
	stop   chan string // reason
	once   sync.Once
}

func newTermManager(d *Daemon) *termManager {
	return &termManager{d: d, terms: map[string]*terminal{}}
}

// setLink is called when the hub link comes up (l) or goes down (nil);
// terminals do not outlive the link they were opened on.
func (m *termManager) setLink(l *link) {
	m.mu.Lock()
	m.link = l
	var all []*terminal
	if l == nil {
		for _, t := range m.terms {
			all = append(all, t)
		}
	}
	m.mu.Unlock()
	for _, t := range all {
		t.close("hub connection lost")
	}
}

func (m *termManager) send(t proto.MsgType, body any) error {
	m.mu.Lock()
	l := m.link
	m.mu.Unlock()
	if l == nil {
		return fmt.Errorf("no hub link")
	}
	return l.send(context.Background(), t, 0, 0, body)
}

// handle dispatches a term.* message from the hub.
func (m *termManager) handle(env proto.Envelope) {
	switch env.Type {
	case proto.MsgTermOpen:
		var b proto.TermOpenBody
		if env.Decode(&b) == nil {
			m.open(b)
		}
	case proto.MsgTermInput:
		var b proto.TermDataBody
		if env.Decode(&b) == nil {
			if t := m.get(b.TermID); t != nil {
				t.touch()
				_, _ = t.p.Write(b.Data)
			}
		}
	case proto.MsgTermResize:
		var b proto.TermResizeBody
		if env.Decode(&b) == nil && b.Cols > 0 && b.Rows > 0 {
			if t := m.get(b.TermID); t != nil {
				_ = t.p.Resize(b.Cols, b.Rows)
			}
		}
	case proto.MsgTermAck:
		var b proto.TermAckBody
		if env.Decode(&b) == nil {
			if t := m.get(b.TermID); t != nil {
				select {
				case t.credit <- b.Bytes:
				default:
				}
			}
		}
	case proto.MsgTermClose:
		var b proto.TermCloseBody
		if env.Decode(&b) == nil {
			if t := m.get(b.TermID); t != nil {
				t.close("closed by the operator")
			}
		}
	}
}

func (m *termManager) get(id string) *terminal {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.terms[id]
}

// argv picks what a terminal runs, enforcing the node policy.
func (m *termManager) argv(b proto.TermOpenBody) ([]string, error) {
	pol := m.d.policy
	switch b.Kind {
	case proto.TermShell:
		if !pol.AllowTerminal {
			return nil, fmt.Errorf("this machine does not allow a remote terminal (allow_terminal in policy.json)")
		}
		if runtime.GOOS == "windows" {
			return []string{"powershell.exe", "-NoLogo"}, nil
		}
		sh := os.Getenv("SHELL")
		if sh == "" {
			sh = "/bin/sh"
		}
		return []string{sh, "-l"}, nil
	case proto.TermLogin:
		if !pol.AgentLoginAllowed() {
			return nil, fmt.Errorf("this machine does not allow the login wizard (allow_agent_login in policy.json)")
		}
		if !pol.AgentAllowed(b.AgentKind) {
			return nil, fmt.Errorf("%s is not allowed by node policy", b.AgentKind)
		}
		a, ok := adapters.Get(b.AgentKind)
		if !ok {
			return nil, fmt.Errorf("no adapter for %s on this node", b.AgentKind)
		}
		login := adapters.LoginArgs(a)
		if len(login) == 0 {
			return nil, fmt.Errorf("%s has no login command; log in on the machine itself", b.AgentKind)
		}
		inst, ok := proto.FindAgent(m.d.inventory().Agents, b.AgentKind)
		if !ok || inst.Path == "" {
			return nil, fmt.Errorf("%s is not installed on this node", b.AgentKind)
		}
		return append([]string{inst.Path}, login...), nil
	}
	return nil, fmt.Errorf("unknown terminal kind %q", b.Kind)
}

func (m *termManager) open(b proto.TermOpenBody) {
	refuse := func(reason string) {
		_ = m.send(proto.MsgTermClose, proto.TermCloseBody{TermID: b.TermID, Reason: reason})
	}
	argv, err := m.argv(b)
	if err != nil {
		refuse(err.Error())
		return
	}
	m.mu.Lock()
	if m.terms[b.TermID] != nil || len(m.terms) >= maxTerminals {
		m.mu.Unlock()
		refuse("too many terminals open on this machine")
		return
	}
	m.mu.Unlock()
	home, _ := os.UserHomeDir()
	env := m.d.policy.FilterEnv(os.Environ())
	if runtime.GOOS != "windows" {
		env = append(env, "TERM=xterm-256color")
	}
	p, err := pty.Start(argv, home, env, b.Cols, b.Rows)
	if err != nil {
		refuse("failed to start: " + err.Error())
		return
	}
	t := &terminal{id: b.TermID, kind: b.Kind, agent: b.AgentKind, p: p, credit: make(chan int, 64),
		active: make(chan struct{}, 1), stop: make(chan string, 1)}
	m.mu.Lock()
	m.terms[t.id] = t
	m.mu.Unlock()
	m.d.log.Info("terminal opened", "term", t.id, "kind", t.kind, "agent", t.agent, "operator", b.Operator)
	go m.pump(t)
}

func (t *terminal) touch() {
	select {
	case t.active <- struct{}{}:
	default:
	}
}

func (t *terminal) close(reason string) {
	t.once.Do(func() {
		t.stop <- reason
		_ = t.p.Kill()
	})
}

// pump streams output to the hub within the flow-control window, watches
// the time limits, and reports how the terminal ended.
func (m *termManager) pump(t *terminal) {
	out := make(chan []byte, 4)
	go func() {
		defer close(out)
		buf := make([]byte, proto.TermChunkBytes)
		for {
			n, err := t.p.Read(buf)
			if n > 0 {
				out <- append([]byte(nil), buf[:n]...)
			}
			if err != nil {
				return
			}
		}
	}()
	exited := make(chan int, 1)
	go func() {
		code, _ := t.p.Wait()
		exited <- code
	}()

	window := proto.TermWindowBytes
	idle := time.NewTimer(TermIdle)
	defer idle.Stop()
	var limit <-chan time.Time
	if t.kind == proto.TermLogin {
		lt := time.NewTimer(TermLoginLimit)
		defer lt.Stop()
		limit = lt.C
	}
	reason, code := "", (*int)(nil)
	opened := false
	if err := m.send(proto.MsgTermData, proto.TermDataBody{TermID: t.id}); err == nil { // empty data: started
		opened = true
	}
	var pending [][]byte
loop:
	for {
		var sendCh chan []byte
		if len(pending) == 0 {
			sendCh = out
		}
		select {
		case b, ok := <-sendCh:
			if !ok {
				out = nil // output ended; the exit check below decides
			} else {
				pending = append(pending, b)
			}
		case n := <-t.credit:
			window += n
		case <-t.active:
			resetTimer(idle, TermIdle)
		case <-idle.C:
			if t.kind == proto.TermShell {
				t.close(fmt.Sprintf("idle for %d minutes", proto.TermIdleMinutes))
			} else {
				resetTimer(idle, TermIdle)
			}
		case <-limit:
			t.close(fmt.Sprintf("login not finished within %d minutes", proto.TermLoginMinutes))
		case c := <-exited:
			code = &c
			exited = nil
			if out == nil {
				break loop
			}
		case r := <-t.stop:
			reason = r
		}
		for len(pending) > 0 && window >= len(pending[0]) {
			b := pending[0]
			pending = pending[1:]
			if err := m.send(proto.MsgTermData, proto.TermDataBody{TermID: t.id, Data: b}); err != nil {
				t.close("hub connection lost")
				pending = nil
				break
			}
			window -= len(b)
			resetTimer(idle, TermIdle)
		}
		if exited == nil && out == nil {
			break
		}
	}
	if code == nil {
		c := <-exited
		code = &c
	}
	_ = t.p.Close()
	m.mu.Lock()
	delete(m.terms, t.id)
	m.mu.Unlock()
	if reason == "" {
		reason = fmt.Sprintf("exited with code %d", *code)
	}
	_ = m.send(proto.MsgTermClose, proto.TermCloseBody{TermID: t.id, Reason: reason, ExitCode: code, Opened: opened})
	m.d.log.Info("terminal closed", "term", t.id, "kind", t.kind, "reason", reason)
	if t.kind == proto.TermLogin {
		m.d.kickInventory() // the console learns the new login state right away
	}
}

func resetTimer(t *time.Timer, d time.Duration) {
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
	t.Reset(d)
}
