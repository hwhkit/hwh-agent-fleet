// Package hub wires the HTTP API, the node gateway and the store together.
package hub

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"agentfleet/hub/store"
	"agentfleet/proto"
)

type Config struct {
	Listen    string // e.g. ":8443" (TLS terminated here or by a reverse proxy)
	PublicURL string // e.g. "wss://hub.example.com" handed to enrolling nodes
	DBPath    string
}

type Server struct {
	cfg   Config
	store store.Store
	log   *slog.Logger
	mux   *http.ServeMux
}

func New(cfg Config, st store.Store, log *slog.Logger) *Server {
	s := &Server{cfg: cfg, store: st, log: log, mux: http.NewServeMux()}
	s.routes()
	return s
}

func (s *Server) Handler() http.Handler { return s.mux }

// routes is the authoritative route table; it mirrors docs/protocol.md §5.1 and §7.
func (s *Server) routes() {
	// Node plane
	s.mux.HandleFunc("POST /v1/enroll", s.todo("enroll"))
	s.mux.HandleFunc("GET /v1/node/connect", s.todo("node gateway"))

	// GUI plane (operator bearer auth)
	api := func(pattern string, h http.HandlerFunc) { s.mux.HandleFunc(pattern, s.auth(h)) }
	api("GET /v1/api/snapshot", s.todo("snapshot"))
	api("GET /v1/api/sync", s.todo("sync"))
	api("GET /v1/api/stream", s.todo("stream"))
	api("GET /v1/api/inbox", s.todo("inbox"))
	api("GET /v1/api/nodes", s.todo("list nodes"))
	api("PATCH /v1/api/nodes/{id}", s.todo("update node (cordon/revoke/labels)"))
	api("GET /v1/api/nodes/{id}/rpc/{method}", s.todo("rpc proxy"))
	api("GET /v1/api/machine-groups", s.todo("list machine groups"))
	api("POST /v1/api/machine-groups", s.todo("create machine group"))
	api("GET /v1/api/goal-groups", s.todo("list goal groups"))
	api("POST /v1/api/goal-groups", s.todo("create goal group"))
	api("GET /v1/api/projects", s.todo("list projects"))
	api("POST /v1/api/projects", s.todo("create project"))
	api("GET /v1/api/sessions", s.todo("list sessions"))
	api("GET /v1/api/sessions/{id}", s.todo("get session"))
	api("GET /v1/api/sessions/{id}/turns", s.todo("list turns"))
	api("GET /v1/api/sessions/{id}/messages", s.todo("list messages"))
	api("POST /v1/api/sessions/{id}/messages", s.todo("follow-up"))
	api("POST /v1/api/sessions/{id}/{action}", s.todo("interrupt|stop|resume|adopt|read"))
	api("POST /v1/api/dispatches", s.todo("dispatch"))
	api("POST /v1/api/approvals/{id}/decision", s.todo("approval decision"))
	api("POST /v1/api/enroll-tokens", s.todo("create enroll token"))

	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "proto": proto.ProtocolVersion})
	})
}

// auth enforces operator bearer tokens. TODO(M1): verify against api_tokens.
func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			writeError(w, &proto.APIError{Code: proto.ErrUnauthorized, Message: "missing bearer token"})
			return
		}
		next(w, r)
	}
}

func (s *Server) todo(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, &proto.APIError{Code: proto.ErrUnsupported, Message: name + ": not implemented yet (M1)"})
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError renders the standard error envelope; FSM violations map to 409.
func writeError(w http.ResponseWriter, err error) {
	var ae *proto.APIError
	var te *proto.TransitionError
	switch {
	case errors.As(err, &ae):
	case errors.As(err, &te):
		ae = &proto.APIError{Code: proto.ErrInvalidTransition, Message: te.Error(),
			Details: map[string]any{"machine": te.Machine, "from": te.From, "to": te.To}}
	default:
		ae = &proto.APIError{Code: proto.ErrInternal, Message: err.Error()}
	}
	writeJSON(w, ae.Code.HTTPStatus(), proto.ErrorResponse{Error: *ae})
}
