// Package hub wires the HTTP API, the node gateway and the store together.
package hub

import (
	"context"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"agentfleet/hub/store"
	"agentfleet/proto"
)

type Config struct {
	Listen       string // e.g. ":8080"
	PublicURL    string // externally reachable base URL handed to enrolling nodes
	DBPath       string
	HeartbeatSec int
	GUI          fs.FS // optional static console served at /
	GUIFromDisk  bool  // GUI is a live directory (-gui-dir): do not cache ETags
	Version      string

	RetainDays      int // archived events older than this are pruned (0 = keep)
	EnrollPerMinute int // per source IP; 0 = default 10
	// RecordTerminals keeps an asciicast of every remote shell for
	// proto.TermRetentionDays (V0.8 design §5.4).
	RecordTerminals bool
}

type Server struct {
	cfg   Config
	store *store.SQLite
	log   *slog.Logger
	mux   *http.ServeMux

	mu       sync.Mutex
	changeCh chan struct{}        // closed and replaced on every committed change
	nodes    map[string]*nodeConn // live node connections

	tickets    tickets
	enroll     *rateLimiter
	login      *rateLimiter
	challenges *challenges
	handshakes chan struct{}  // bounds concurrent unauthenticated node handshakes
	conns      sync.WaitGroup // live node connection handlers
	terms      termState      // V0.8 remote terminals and login wizards
}

func New(cfg Config, st *store.SQLite, log *slog.Logger) *Server {
	if cfg.HeartbeatSec <= 0 {
		cfg.HeartbeatSec = proto.DefaultHeartbeatSec
	}
	cfg.PublicURL = strings.TrimRight(cfg.PublicURL, "/")
	if cfg.EnrollPerMinute <= 0 {
		cfg.EnrollPerMinute = 10
	}
	s := &Server{cfg: cfg, store: st, log: log, mux: http.NewServeMux(),
		changeCh: make(chan struct{}), nodes: map[string]*nodeConn{},
		enroll: newRateLimiter(cfg.EnrollPerMinute, time.Minute),
		login:  newRateLimiter(20, time.Minute), challenges: newChallenges(), handshakes: make(chan struct{}, maxHandshakes)}
	st.SetNotifiers(s.notifyChange, s.wakeNode)
	s.routes()
	return s
}

func (s *Server) Handler() http.Handler { return s.mux }

// maxHandshakes caps node connections that have not authenticated yet.
const maxHandshakes = 64

// Wait blocks until every node connection handler has returned (and
// recorded its node offline). Call it after the request context is done.
func (s *Server) Wait() { s.conns.Wait() }

// Start runs background maintenance until ctx is done.
func (s *Server) Start(ctx context.Context) {
	if n, err := s.store.ResetPresence(ctx); err != nil {
		s.log.Error("reset presence", "err", err)
	} else if n > 0 {
		s.log.Info("marked nodes offline until they reconnect", "count", n)
	}
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if n, err := s.store.SweepExpired(ctx); err != nil {
					s.log.Error("sweep expired", "err", err)
				} else if n > 0 {
					s.log.Info("expired queued commands", "count", n)
				}
			}
		}
	}()
	go func() {
		t := time.NewTicker(6 * time.Hour)
		defer t.Stop()
		for {
			s.prune(ctx)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

// prune applies the retention policy (V0.2, review U-11). Short-lived rows
// (idempotency keys, expired tokens) are pruned even when events are kept
// forever.
func (s *Server) prune(ctx context.Context) {
	var before time.Time
	if s.cfg.RetainDays > 0 {
		before = time.Now().AddDate(0, 0, -s.cfg.RetainDays)
	}
	r, err := s.store.Prune(ctx, before)
	if err != nil {
		s.log.Error("prune", "err", err)
	} else if r.Events+r.IdempotencyKeys+r.EnrollTokens+r.APITokens > 0 {
		s.log.Info("pruned", "events", r.Events, "idempotency_keys", r.IdempotencyKeys,
			"enroll_tokens", r.EnrollTokens, "api_tokens", r.APITokens)
	}
}

// routes is the authoritative route table; it mirrors protocol.md §5.1 and §7.
func (s *Server) routes() {
	// Node plane
	s.mux.HandleFunc("POST /v1/enroll", s.limitEnroll(s.handleEnroll))
	s.mux.HandleFunc("GET /v1/node/connect", s.handleNodeConnect)

	// GUI plane (operator bearer auth)
	api := func(pattern string, h http.HandlerFunc) { s.mux.HandleFunc(pattern, s.auth(h)) }
	s.mux.HandleFunc("POST /v1/api/login/challenge", s.handleLoginChallenge)
	s.mux.HandleFunc("POST /v1/api/login", s.handleLogin)
	api("POST /v1/api/logout", s.handleLogout)
	api("GET /v1/api/snapshot", s.handleSnapshot)
	api("GET /v1/api/sync", s.handleSync)
	s.mux.HandleFunc("GET /v1/api/stream", s.streamAuth(s.handleStream))
	api("POST /v1/api/ws-ticket", s.handleWSTicket)
	api("GET /v1/api/inbox", s.handleInbox)
	api("GET /v1/api/nodes", s.handleListNodes)
	api("GET /v1/api/nodes/{id}", s.handleGetNode)
	api("PATCH /v1/api/nodes/{id}", s.handleUpdateNode)
	api("POST /v1/api/nodes/{id}/rpc/{method}", s.handleRPC)
	api("GET /v1/api/machine-groups", s.handleListMachineGroups)
	api("POST /v1/api/machine-groups", s.idempotent(s.handleCreateMachineGroup))
	api("PUT /v1/api/machine-groups/{id}/members", s.handleSetMembers)
	api("GET /v1/api/goal-groups", s.handleListGoalGroups)
	api("POST /v1/api/goal-groups", s.idempotent(s.handleCreateGoalGroup))
	api("PATCH /v1/api/goal-groups/{id}", s.handleUpdateGoalGroup)
	api("GET /v1/api/profiles", s.handleListProfiles)
	api("POST /v1/api/profiles", s.idempotent(s.handleCreateProfile))
	api("PATCH /v1/api/profiles/{id}", s.handleUpdateProfile)
	api("GET /v1/api/whoami", s.handleWhoAmI)
	api("GET /v1/api/secrets", s.handleListSecrets)
	api("PUT /v1/api/secrets/{name}", s.handleSetSecret)
	api("DELETE /v1/api/secrets/{name}", s.handleDeleteSecret)
	api("POST /v1/api/sessions/{id}/handoff", s.idempotent(s.handleHandoff))
	api("GET /v1/api/nodes/{id}/files", s.handleReadFile)
	api("PUT /v1/api/nodes/{id}/files", s.handleWriteFile)
	api("POST /v1/api/step-up", s.handleStepUp)
	api("POST /v1/api/nodes/{id}/terminals", s.handleOpenTerminal)
	api("GET /v1/api/terminals", s.handleListTerminals)
	api("GET /v1/api/terminals/{id}/cast", s.handleTerminalCast)
	s.mux.HandleFunc("GET /v1/api/terminals/{id}/ws", s.handleTerminalWS) // single-use ticket from the open call
	api("GET /v1/api/projects", s.handleListProjects)
	api("POST /v1/api/projects", s.idempotent(s.handleCreateProject))
	api("POST /v1/api/projects/{id}/locations", s.handleAddLocation)
	api("PATCH /v1/api/projects/{id}", s.handleUpdateProject)
	api("POST /v1/api/projects/{id}/merge", s.handleMergeProjects)
	api("GET /v1/api/sessions", s.handleListSessions)
	api("POST /v1/api/sessions/archive", s.handleArchiveSessions)
	api("GET /v1/api/search", s.handleSearch)
	api("GET /v1/api/sessions/{id}", s.handleGetSession)
	api("PATCH /v1/api/sessions/{id}", s.handleUpdateSession)
	api("GET /v1/api/sessions/{id}/turns", s.handleListTurns)
	api("GET /v1/api/sessions/{id}/messages", s.handleListMessages)
	api("GET /v1/api/sessions/{id}/transcript", s.handleTranscript)
	api("POST /v1/api/sessions/{id}/messages", s.idempotent(s.handleFollowUp))
	api("POST /v1/api/sessions/{id}/{action}", s.handleSessionAction)
	api("POST /v1/api/dispatches", s.idempotent(s.handleDispatch))
	api("POST /v1/api/dispatches/preview", s.handleDispatchPreview)
	api("POST /v1/api/dispatches/{id}/stop", s.handleStopDispatch)
	api("POST /v1/api/dispatches/{id}/retry", s.idempotent(s.handleRetryDispatch))
	api("GET /v1/api/emergency-stop", s.handleGetEmergency)
	api("POST /v1/api/emergency-stop", s.handleSetEmergency)
	api("GET /v1/api/approvals", s.handleListApprovals)
	api("POST /v1/api/approvals/{id}/decision", s.handleDecision)
	api("POST /v1/api/enroll-tokens", s.handleCreateEnrollToken)

	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "proto": proto.ProtocolVersion, "version": s.cfg.Version})
	})
	if s.cfg.GUI != nil {
		s.mux.Handle("GET /", guiHandler(s.cfg.GUI, s.cfg.GUIFromDisk))
	}
}

// ---------------------------------------------------------------------------
// notification fan-out

func (s *Server) notifyChange() {
	s.mu.Lock()
	close(s.changeCh)
	s.changeCh = make(chan struct{})
	s.mu.Unlock()
}

func (s *Server) changeSignal() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changeCh
}

func (s *Server) wakeNode(id string) {
	s.mu.Lock()
	nc := s.nodes[id]
	s.mu.Unlock()
	if nc != nil {
		nc.wake()
	}
}

// register installs nc as the live connection and returns the one it replaced.
func (s *Server) register(nc *nodeConn) *nodeConn {
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.nodes[nc.nodeID]
	s.nodes[nc.nodeID] = nc
	return old
}

// unregister removes nc if it is still current; reports whether it was.
func (s *Server) unregister(nc *nodeConn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.nodes[nc.nodeID] == nc {
		delete(s.nodes, nc.nodeID)
		return true
	}
	return false
}

func (s *Server) liveNode(id string) *nodeConn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.nodes[id]
}
