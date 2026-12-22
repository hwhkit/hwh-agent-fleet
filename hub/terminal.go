package hub

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"

	"agentfleet/proto"
)

// Remote terminal and login wizard (V0.8 design §5.3–5.4). The browser asks
// POST /v1/api/nodes/{id}/terminals (needs a step-up login within 5
// minutes), then connects GET /v1/api/terminals/{id}/ws?ticket=…; the hub
// relays between that WebSocket and the node's own connection. Output is
// acknowledged to the node only after the browser took it (end-to-end flow
// control). One operator per machine at a time. Shell output is recorded
// as asciicast; login wizards are not (their output carries login links).

const termTicketTTL = 60 * time.Second

type termRelay struct {
	id, nodeID, actor string
	kind              proto.TermKind
	agent             proto.AgentKind
	cols, rows        int
	ticket            string
	ticketExp         time.Time
	started           time.Time

	mu      sync.Mutex
	ws      *websocket.Conn
	opened  bool
	cast    strings.Builder
	carry   []byte // incomplete UTF-8 at the end of the last chunk
	casting bool
	done    chan struct{}
	once    sync.Once
	// out queues output — and finally the close — for the console in
	// order. The node's flow-control window bounds it.
	out      chan relayItem
	pumpDone chan struct{}
}

type relayItem struct {
	data   []byte
	closed *browserMsg
}

// browserMsg is a frame between the console and the hub.
type browserMsg struct {
	Type     string `json:"type"` // input | resize | close (from the console); opened | output | closed (to it)
	Data     string `json:"data,omitempty"`
	Cols     int    `json:"cols,omitempty"`
	Rows     int    `json:"rows,omitempty"`
	Reason   string `json:"reason,omitempty"`
	ExitCode *int   `json:"exit_code,omitempty"`
}

type termState struct {
	mu      sync.Mutex
	relays  map[string]*termRelay
	stepUps map[string]time.Time // actor -> when the second login succeeded
}

func (ts *termState) init() {
	if ts.relays == nil {
		ts.relays = map[string]*termRelay{}
		ts.stepUps = map[string]time.Time{}
	}
}

// ---------------------------------------------------------------- step-up

func (s *Server) handleWhoAmI(w http.ResponseWriter, r *http.Request) {
	a := actor(r)
	v := proto.WhoAmI{Actor: a, Kind: "token"}
	if user, ok := strings.CutPrefix(a, "operator:user:"); ok {
		v.Kind, v.Username = "user", user
	}
	respond(w, http.StatusOK, v, nil)
}

func (s *Server) handleStepUp(w http.ResponseWriter, r *http.Request) {
	if s.loginLimited(w, r) {
		return
	}
	var req proto.StepUpRequest
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	a := actor(r)
	var resp proto.StepUpResponse
	if user, ok := strings.CutPrefix(a, "operator:user:"); ok {
		ch := s.challenges.take(req.ChallengeID)
		proof, err := proto.ScramB64.DecodeString(req.ClientProof)
		if ch == nil || ch.username != user || err != nil || ch.verifier == nil ||
			!proto.ScramVerifyProof(ch.verifier.StoredKey, ch.authMessage, proof) {
			s.log.Warn("step-up failed", "actor", a, "from", clientIP(r))
			// 403, not 401: a mistyped password must not end the console session.
			writeError(w, &proto.APIError{Code: proto.ErrForbidden, Message: "密码错误", Details: map[string]any{"reason": "step_up_failed"}})
			return
		}
		resp.ServerSignature = proto.ScramB64.EncodeToString(proto.ScramServerSignature(ch.verifier.ServerKey, ch.authMessage))
	} else {
		// Operator tokens have no password: present the token again.
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if req.Token == "" || subtle.ConstantTimeCompare([]byte(req.Token), []byte(tok)) != 1 {
			s.log.Warn("step-up failed", "actor", a, "from", clientIP(r))
			writeError(w, &proto.APIError{Code: proto.ErrForbidden, Message: "令牌不对", Details: map[string]any{"reason": "step_up_failed"}})
			return
		}
	}
	now := time.Now()
	s.terms.mu.Lock()
	s.terms.init()
	s.terms.stepUps[a] = now
	s.terms.mu.Unlock()
	_ = s.store.AuditStepUp(r.Context(), a)
	resp.ValidUntil = now.Add(proto.StepUpMinutes * time.Minute).UTC()
	respond(w, http.StatusOK, resp, nil)
}

// ---------------------------------------------------------------- open

// steppedUp reports whether actor passed a second login recently.
func (s *Server) steppedUp(actor string) bool {
	s.terms.mu.Lock()
	defer s.terms.mu.Unlock()
	at, ok := s.terms.stepUps[actor]
	return ok && time.Since(at) <= proto.StepUpMinutes*time.Minute
}

func (s *Server) handleOpenTerminal(w http.ResponseWriter, r *http.Request) {
	var req proto.OpenTerminalRequest
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	a, nodeID := actor(r), r.PathValue("id")
	n, err := s.store.GetNode(r.Context(), nodeID)
	if err != nil {
		writeError(w, err)
		return
	}
	deny := func(code proto.ErrorCode, msg string) {
		writeError(w, &proto.APIError{Code: code, Message: msg})
	}
	switch req.Kind {
	case proto.TermShell:
		if !hasCap(n.Capabilities, proto.CapTermAttach) {
			deny(proto.ErrPolicyDenied, "这台机器没有开启远程终端（节点 policy.json 的 allow_terminal）")
			return
		}
	case proto.TermLogin:
		if !hasCap(n.Capabilities, proto.CapAgentLogin) {
			deny(proto.ErrPolicyDenied, "这台机器不允许登录向导（节点 policy.json 的 allow_agent_login），或 daemon 版本过旧")
			return
		}
		if _, ok := proto.FindAgent(n.Agents, req.AgentKind); !ok {
			deny(proto.ErrUnsupported, string(req.AgentKind)+" 没有安装在这台机器上")
			return
		}
	default:
		deny(proto.ErrBadRequest, "kind must be shell or login")
		return
	}
	if s.liveNode(nodeID) == nil {
		deny(proto.ErrUnsupported, "这台机器离线，终端需要它在线")
		return
	}
	now := time.Now()
	if !s.steppedUp(a) {
		writeError(w, &proto.APIError{Code: proto.ErrForbidden, Message: "打开终端前需要再验证一次登录",
			Details: map[string]any{"reason": "step_up_required"}})
		return
	}
	s.terms.mu.Lock()
	s.terms.init()
	for _, x := range s.terms.relays {
		if x.nodeID != nodeID {
			continue
		}
		if x.actor != a {
			s.terms.mu.Unlock()
			deny(proto.ErrConflict, fmt.Sprintf("%s 正在使用这台机器的终端", strings.TrimPrefix(strings.TrimPrefix(x.actor, "operator:"), "user:")))
			return
		}
		if x.kind == req.Kind {
			s.terms.mu.Unlock()
			deny(proto.ErrConflict, "这台机器上已经开着一个同类终端")
			return
		}
	}
	rl := &termRelay{id: proto.NewID(proto.PrefixTerminal), nodeID: nodeID, actor: a, kind: req.Kind, agent: req.AgentKind,
		cols: req.Cols, rows: req.Rows, ticket: randToken(24), ticketExp: now.Add(termTicketTTL), started: now,
		casting: req.Kind == proto.TermShell && s.cfg.RecordTerminals, done: make(chan struct{}),
		out: make(chan relayItem, proto.TermWindowBytes/proto.TermChunkBytes+8), pumpDone: make(chan struct{})}
	s.terms.relays[rl.id] = rl
	s.terms.mu.Unlock()
	go func() { // a ticket never used frees its slot
		time.Sleep(termTicketTTL + time.Second)
		rl.mu.Lock()
		unused := rl.ws == nil
		rl.mu.Unlock()
		if unused {
			s.dropRelay(rl.id)
		}
	}()
	respond(w, http.StatusCreated, proto.OpenTerminalResponse{TermID: rl.id, Ticket: rl.ticket}, nil)
}

func hasCap(caps []proto.Capability, c proto.Capability) bool {
	for _, x := range caps {
		if x == c {
			return true
		}
	}
	return false
}

func (s *Server) relay(id string) *termRelay {
	s.terms.mu.Lock()
	defer s.terms.mu.Unlock()
	return s.terms.relays[id]
}

func (s *Server) dropRelay(id string) {
	s.terms.mu.Lock()
	delete(s.terms.relays, id)
	s.terms.mu.Unlock()
}

// ---------------------------------------------------------------- browser side

func (s *Server) handleTerminalWS(w http.ResponseWriter, r *http.Request) {
	rl := s.relay(r.PathValue("id"))
	t := r.URL.Query().Get("ticket")
	if rl == nil {
		writeError(w, &proto.APIError{Code: proto.ErrNotFound, Message: "terminal not found"})
		return
	}
	rl.mu.Lock()
	ok := rl.ws == nil && t != "" && subtle.ConstantTimeCompare([]byte(t), []byte(rl.ticket)) == 1 && time.Now().Before(rl.ticketExp)
	if ok {
		rl.ticket = "" // single use
	}
	rl.mu.Unlock()
	if !ok {
		writeError(w, &proto.APIError{Code: proto.ErrUnauthorized, Message: "invalid or expired terminal ticket"})
		return
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	ws.SetReadLimit(1 << 20)
	rl.mu.Lock()
	rl.ws = ws
	rl.mu.Unlock()
	ctx := r.Context()
	go s.pumpToBrowser(rl)
	nc := s.liveNode(rl.nodeID)
	if nc == nil || nc.send(ctx, proto.MsgTermOpen, 0, 0, proto.TermOpenBody{TermID: rl.id, Kind: rl.kind, AgentKind: rl.agent,
		Cols: rl.cols, Rows: rl.rows, Operator: rl.actor}) != nil {
		s.finishRelay(rl, "这台机器离线", nil, false)
		return
	}
	for {
		_, b, err := ws.Read(ctx)
		if err != nil {
			break
		}
		var m browserMsg
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		nc := s.liveNode(rl.nodeID)
		if nc == nil {
			break
		}
		switch m.Type {
		case "input":
			_ = nc.send(ctx, proto.MsgTermInput, 0, 0, proto.TermDataBody{TermID: rl.id, Data: []byte(m.Data)})
		case "resize":
			if m.Cols > 0 && m.Rows > 0 && m.Cols <= 1000 && m.Rows <= 500 {
				rl.mu.Lock()
				rl.cols, rl.rows = m.Cols, m.Rows
				rl.mu.Unlock()
				_ = nc.send(ctx, proto.MsgTermResize, 0, 0, proto.TermResizeBody{TermID: rl.id, Cols: m.Cols, Rows: m.Rows})
			}
		case "close":
			_ = nc.send(ctx, proto.MsgTermClose, 0, 0, proto.TermCloseBody{TermID: rl.id})
		}
	}
	// The console went away: stop the program; the node's term.close
	// finishes the record (or the timeout below, if the node is gone).
	if nc := s.liveNode(rl.nodeID); nc != nil {
		_ = nc.send(context.Background(), proto.MsgTermClose, 0, 0, proto.TermCloseBody{TermID: rl.id})
	}
	select {
	case <-rl.done:
	case <-time.After(15 * time.Second):
		s.finishRelay(rl, "控制台已断开", nil, true)
	}
}

// pumpToBrowser relays output in order; the node gets its window back
// only once the console took the chunk (end-to-end flow control).
func (s *Server) pumpToBrowser(rl *termRelay) {
	defer close(rl.pumpDone)
	for it := range rl.out {
		if it.closed != nil {
			_ = rl.toBrowser(*it.closed)
			return
		}
		// base64: a chunk may end inside a UTF-8 sequence; the console
		// decodes the stream with a streaming TextDecoder.
		if rl.toBrowser(browserMsg{Type: "output", Data: base64.StdEncoding.EncodeToString(it.data)}) != nil {
			continue // the console is gone; keep draining until the close
		}
		if nc := s.liveNode(rl.nodeID); nc != nil {
			_ = nc.send(context.Background(), proto.MsgTermAck, 0, 0, proto.TermAckBody{TermID: rl.id, Bytes: len(it.data)})
		}
	}
}

func (rl *termRelay) toBrowser(m browserMsg) error {
	rl.mu.Lock()
	ws := rl.ws
	rl.mu.Unlock()
	if ws == nil {
		return fmt.Errorf("no console")
	}
	b, _ := json.Marshal(m)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return ws.Write(ctx, websocket.MessageText, b)
}

// ---------------------------------------------------------------- node side

// termFromNode handles term.data / term.close from a node's connection.
func (s *Server) termFromNode(nc *nodeConn, env proto.Envelope) {
	switch env.Type {
	case proto.MsgTermData:
		var b proto.TermDataBody
		if env.Decode(&b) != nil {
			return
		}
		rl := s.relay(b.TermID)
		if rl == nil || rl.nodeID != nc.nodeID {
			return
		}
		if len(b.Data) == 0 { // the node started the program
			rl.mu.Lock()
			first := !rl.opened
			rl.opened = true
			rl.mu.Unlock()
			if first {
				_ = rl.toBrowser(browserMsg{Type: "opened"})
				_ = s.store.AuditTerminalOpened(context.Background(), rl.actor, rl.nodeID, rl.id, rl.kind, rl.agent)
			}
			return
		}
		rl.record(b.Data)
		select { // never blocks the node's read loop
		case rl.out <- relayItem{data: b.Data}:
		case <-rl.done:
		default:
			s.log.Warn("terminal output beyond the flow-control window dropped", "term", rl.id)
		}
	case proto.MsgTermClose:
		var b proto.TermCloseBody
		if env.Decode(&b) != nil {
			return
		}
		if rl := s.relay(b.TermID); rl != nil && rl.nodeID == nc.nodeID {
			s.finishRelay(rl, b.Reason, b.ExitCode, true)
		}
	}
}

// closeNodeTerminals ends every terminal of a node whose connection dropped.
func (s *Server) closeNodeTerminals(nodeID string) {
	s.terms.mu.Lock()
	var list []*termRelay
	for _, rl := range s.terms.relays {
		if rl.nodeID == nodeID {
			list = append(list, rl)
		}
	}
	s.terms.mu.Unlock()
	for _, rl := range list {
		s.finishRelay(rl, "这台机器的连接断开了", nil, true)
	}
}

// record appends output to the asciicast recording (shells only).
func (rl *termRelay) record(b []byte) {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if !rl.casting {
		return
	}
	if rl.cast.Len() == 0 {
		h, _ := json.Marshal(map[string]any{"version": 2, "width": max(rl.cols, 1), "height": max(rl.rows, 1),
			"timestamp": rl.started.Unix(), "title": rl.nodeID + " · " + rl.actor})
		rl.cast.Write(h)
		rl.cast.WriteByte('\n')
	}
	data := append(rl.carry, b...)
	cut := len(data)
	for cut > 0 && cut > len(data)-utf8.UTFMax && !utf8.FullRune(data[cut-1:]) {
		cut-- // keep a split UTF-8 sequence for the next chunk
	}
	if cut > 0 && !utf8.Valid(data[:cut]) {
		cut = len(data)
	}
	rl.carry = append([]byte(nil), data[cut:]...)
	ev, _ := json.Marshal([]any{time.Since(rl.started).Seconds(), "o", strings.ToValidUTF8(string(data[:cut]), "�")})
	rl.cast.Write(ev)
	rl.cast.WriteByte('\n')
	if rl.cast.Len() >= proto.TermRecordBytes {
		rl.casting = false // stop growing; the session itself goes on
		end, _ := json.Marshal([]any{time.Since(rl.started).Seconds(), "o", "\r\n[recording stopped: size limit]\r\n"})
		rl.cast.Write(end)
		rl.cast.WriteByte('\n')
	}
}

// finishRelay tells the console, closes its socket and stores the record.
func (s *Server) finishRelay(rl *termRelay, reason string, code *int, save bool) {
	rl.once.Do(func() {
		s.dropRelay(rl.id)
		rl.mu.Lock()
		ws, opened := rl.ws, rl.opened
		rl.mu.Unlock()
		if ws != nil {
			// After the output already queued, then stop the pump.
			select {
			case rl.out <- relayItem{closed: &browserMsg{Type: "closed", Reason: reason, ExitCode: code}}:
				select {
				case <-rl.pumpDone:
				case <-time.After(10 * time.Second):
				}
			case <-time.After(5 * time.Second):
			}
			_ = ws.Close(websocket.StatusNormalClosure, "terminal closed")
		}
		close(rl.done)
		rl.mu.Lock()
		cast := rl.cast.String()
		rl.mu.Unlock()
		if !save || (!opened && ws == nil) {
			return
		}
		ts := proto.TerminalSession{ID: rl.id, NodeID: rl.nodeID, Operator: rl.actor, Kind: rl.kind, AgentKind: rl.agent,
			StartedAt: rl.started, EndedAt: time.Now(), Reason: reason, ExitCode: code}
		if err := s.store.SaveTerminal(context.Background(), ts, cast); err != nil {
			s.log.Error("save terminal", "term", rl.id, "err", err)
		}
	})
}

// ---------------------------------------------------------------- history

func (s *Server) handleListTerminals(w http.ResponseWriter, r *http.Request) {
	v, err := s.store.ListTerminals(r.Context(), r.URL.Query().Get("node"), 0)
	respond(w, http.StatusOK, v, err)
}

func (s *Server) handleTerminalCast(w http.ResponseWriter, r *http.Request) {
	c, err := s.store.TerminalCast(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/x-asciicast")
	w.Header().Set("Content-Disposition", `attachment; filename="`+r.PathValue("id")+`.cast"`)
	_, _ = w.Write([]byte(c))
}
