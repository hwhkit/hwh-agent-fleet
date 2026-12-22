package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"

	"agentfleet/proto"
)

type ctxKey int

const actorKey ctxKey = 0

func actor(r *http.Request) string {
	if a, ok := r.Context().Value(actorKey).(string); ok {
		return a
	}
	return "unknown"
}

// auth enforces operator bearer tokens. Tokens are only ever accepted in the
// Authorization header, never in the URL (review U-03).
func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		name, ok := s.store.CheckAPIToken(r.Context(), tok)
		if tok == "" || !ok {
			writeError(w, &proto.APIError{Code: proto.ErrUnauthorized, Message: "invalid or missing bearer token"})
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), actorKey, "operator:"+name)))
	}
}

// streamAuth accepts either a bearer header (non-browser clients) or a
// single-use ?ticket= from POST /v1/api/ws-ticket (browsers cannot set
// headers on a WebSocket).
func (s *Server) streamAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if t := r.URL.Query().Get("ticket"); t != "" {
			a, ok := s.tickets.redeem(t)
			if !ok {
				writeError(w, &proto.APIError{Code: proto.ErrUnauthorized, Message: "invalid or expired ws ticket"})
				return
			}
			next(w, r.WithContext(context.WithValue(r.Context(), actorKey, a)))
			return
		}
		s.auth(next)(w, r)
	}
}

// idempotent replays the stored response for a repeated Idempotency-Key.
func (s *Server) idempotent(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Idempotency-Key")
		if key == "" {
			next(w, r)
			return
		}
		if status, body, ok := s.store.GetIdempotent(r.Context(), key); ok {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Idempotent-Replayed", "true")
			w.WriteHeader(status)
			w.Write(body)
			return
		}
		rec := &recorder{ResponseWriter: w, status: http.StatusOK}
		next(rec, r)
		if rec.status < 500 {
			_ = s.store.PutIdempotent(r.Context(), key, rec.status, rec.buf.Bytes())
		}
	}
}

type recorder struct {
	http.ResponseWriter
	status int
	buf    bytes.Buffer
}

func (r *recorder) WriteHeader(c int)           { r.status = c; r.ResponseWriter.WriteHeader(c) }
func (r *recorder) Write(b []byte) (int, error) { r.buf.Write(b); return r.ResponseWriter.Write(b) }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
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

func decode(r *http.Request, v any) error {
	b, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, proto.MaxFrameBytes))
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		return &proto.APIError{Code: proto.ErrBadRequest, Message: fmt.Sprintf("request body exceeds %d bytes", tooBig.Limit)}
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return &proto.APIError{Code: proto.ErrBadRequest, Message: "invalid JSON: " + err.Error()}
	}
	return nil
}

// respond writes v (or the error) with the given success status.
func respond(w http.ResponseWriter, status int, v any, err error) {
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, status, v)
}

func filterFrom(r *http.Request) proto.SessionFilter {
	q := r.URL.Query()
	f := proto.SessionFilter{GoalGroupID: q.Get("goal"), MachineGroupID: q.Get("mgrp"), NodeID: q.Get("node"),
		AgentKind: proto.AgentKind(q.Get("agent")), ProjectID: q.Get("project"), State: proto.SessionState(q.Get("state")),
		Attention: proto.Attention(q.Get("attention")), Origin: proto.SessionOrigin(q.Get("origin"))}
	if u := q.Get("unread"); u != "" {
		b := u == "true" || u == "1"
		f.Unread = &b
	}
	return f
}

func uintParam(r *http.Request, name string) uint64 {
	v, _ := strconv.ParseUint(r.URL.Query().Get(name), 10, 64)
	return v
}

// ---------------------------------------------------------------------------
// node plane

func (s *Server) handleEnroll(w http.ResponseWriter, r *http.Request) {
	var req proto.EnrollRequest
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	n, err := s.store.Enroll(r.Context(), req)
	if err != nil {
		writeError(w, err)
		return
	}
	s.log.Info("node enrolled", "node", n.ID, "hostname", n.Hostname)
	writeJSON(w, http.StatusCreated, proto.EnrollResponse{NodeID: n.ID, HubURL: s.cfg.PublicURL, HeartbeatSec: s.cfg.HeartbeatSec})
}

func (s *Server) handleCreateEnrollToken(w http.ResponseWriter, r *http.Request) {
	var req proto.CreateEnrollTokenRequest
	if r.ContentLength != 0 {
		if err := decode(r, &req); err != nil {
			writeError(w, err)
			return
		}
	}
	tok, exp, err := s.store.CreateEnrollToken(r.Context(), req)
	if err != nil {
		writeError(w, err)
		return
	}
	// enroll, then install as a login service so the node survives reboots
	// (V0.7; "run" only lasted until the terminal closed).
	cmd := "fleet-daemon enroll --hub " + s.cfg.PublicURL + " --token " + tok
	uses := req.MaxUses
	if uses < 1 {
		uses = 1
	}
	writeJSON(w, http.StatusCreated, proto.CreateEnrollTokenResponse{Token: tok, ExpiresAt: exp, MaxUses: uses, InstallCommand: map[string]string{
		"linux":   cmd + " && fleet-daemon install",
		"darwin":  cmd + " && fleet-daemon install",
		"windows": strings.Replace(cmd, "fleet-daemon", "fleet-daemon.exe", 1) + "; fleet-daemon.exe install",
	}})
}

// ---------------------------------------------------------------------------
// sync

func (s *Server) handleSnapshot(w http.ResponseWriter, r *http.Request) {
	snap, err := s.store.Snapshot(r.Context())
	respond(w, http.StatusOK, snap, err)
}

func (s *Server) handleSync(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	resp, err := s.store.ChangesAfter(r.Context(), uintParam(r, "after"), limit)
	respond(w, http.StatusOK, resp, err)
}

// handleStream pushes the change feed over a WebSocket: first catch-up from
// ?after=, then live. Each frame is a proto.SyncResponse.
func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	// Default options: a browser Origin must match the Host (CSWSH guard);
	// clients that send no Origin header are allowed.
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ctx := ws.CloseRead(r.Context()) // we never expect client messages
	cursor := uintParam(r, "after")
	for {
		sig := s.changeSignal() // grab before querying to avoid missing a change
		for {
			resp, err := s.store.ChangesAfter(ctx, cursor, 500)
			if err != nil {
				return
			}
			if len(resp.Changes) > 0 {
				b, _ := json.Marshal(resp)
				wctx, cancel := context.WithTimeout(ctx, 15*time.Second)
				err = ws.Write(wctx, websocket.MessageText, b)
				cancel()
				if err != nil {
					return
				}
				cursor = resp.Next
			}
			if !resp.HasMore {
				break
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-sig:
		case <-time.After(25 * time.Second):
			pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := ws.Ping(pctx)
			cancel()
			if err != nil {
				return
			}
		}
	}
}

func (s *Server) handleInbox(w http.ResponseWriter, r *http.Request) {
	resp, err := s.store.Inbox(r.Context(), filterFrom(r))
	respond(w, http.StatusOK, resp, err)
}

// ---------------------------------------------------------------------------
// nodes & groups & projects

func (s *Server) handleListNodes(w http.ResponseWriter, r *http.Request) {
	v, err := s.store.ListNodes(r.Context())
	respond(w, http.StatusOK, v, err)
}

func (s *Server) handleGetNode(w http.ResponseWriter, r *http.Request) {
	v, err := s.store.GetNode(r.Context(), r.PathValue("id"))
	respond(w, http.StatusOK, v, err)
}

func (s *Server) handleUpdateNode(w http.ResponseWriter, r *http.Request) {
	var req proto.UpdateNodeRequest
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	n, err := s.store.UpdateNode(r.Context(), r.PathValue("id"), actor(r), req)
	if err == nil && n.AdminState == proto.NodeRevoked {
		if nc := s.liveNode(n.ID); nc != nil {
			go nc.ws.Close(proto.CloseRevoked, "revoked")
		}
	}
	respond(w, http.StatusOK, n, err)
}

func (s *Server) handleRPC(w http.ResponseWriter, r *http.Request) {
	if s.liveNode(r.PathValue("id")) == nil {
		writeError(w, &proto.APIError{Code: proto.ErrNodeOffline, Message: "node is offline"})
		return
	}
	writeError(w, &proto.APIError{Code: proto.ErrUnsupported, Message: "rpc arrives in M2"})
}

func (s *Server) handleListMachineGroups(w http.ResponseWriter, r *http.Request) {
	v, err := s.store.ListMachineGroups(r.Context())
	respond(w, http.StatusOK, v, err)
}

func (s *Server) handleCreateMachineGroup(w http.ResponseWriter, r *http.Request) {
	var req proto.CreateMachineGroupRequest
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	v, err := s.store.CreateMachineGroup(r.Context(), req)
	respond(w, http.StatusCreated, v, err)
}

func (s *Server) handleSetMembers(w http.ResponseWriter, r *http.Request) {
	var req struct {
		NodeIDs []string `json:"node_ids"`
	}
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	v, err := s.store.SetMachineGroupMembers(r.Context(), r.PathValue("id"), req.NodeIDs)
	respond(w, http.StatusOK, v, err)
}

func (s *Server) handleListGoalGroups(w http.ResponseWriter, r *http.Request) {
	v, err := s.store.ListGoalGroups(r.Context())
	respond(w, http.StatusOK, v, err)
}

func (s *Server) handleCreateGoalGroup(w http.ResponseWriter, r *http.Request) {
	var req proto.CreateGoalGroupRequest
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	v, err := s.store.CreateGoalGroup(r.Context(), req)
	respond(w, http.StatusCreated, v, err)
}

func (s *Server) handleListProjects(w http.ResponseWriter, r *http.Request) {
	v, err := s.store.ListProjects(r.Context())
	respond(w, http.StatusOK, v, err)
}

func (s *Server) handleCreateProject(w http.ResponseWriter, r *http.Request) {
	var req proto.CreateProjectRequest
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	v, err := s.store.CreateProject(r.Context(), req)
	respond(w, http.StatusCreated, v, err)
}

func (s *Server) handleUpdateSession(w http.ResponseWriter, r *http.Request) {
	var req proto.UpdateSessionRequest
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	v, err := s.store.UpdateSession(r.Context(), r.PathValue("id"), req)
	respond(w, http.StatusOK, v, err)
}

func (s *Server) handleArchiveSessions(w http.ResponseWriter, r *http.Request) {
	var req proto.ArchiveSessionsRequest
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	v, err := s.store.ArchiveSessions(r.Context(), req.SessionIDs, req.Archived)
	respond(w, http.StatusOK, v, err)
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	v, err := s.store.Search(r.Context(), r.URL.Query().Get("q"), limit)
	respond(w, http.StatusOK, v, err)
}

func (s *Server) handleUpdateGoalGroup(w http.ResponseWriter, r *http.Request) {
	var req proto.UpdateGoalGroupRequest
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	v, err := s.store.UpdateGoalGroup(r.Context(), r.PathValue("id"), req)
	respond(w, http.StatusOK, v, err)
}

// Agent profiles (V0.8 design §5.2).

func (s *Server) handleListProfiles(w http.ResponseWriter, r *http.Request) {
	v, err := s.store.ListProfiles(r.Context())
	respond(w, http.StatusOK, v, err)
}

func (s *Server) handleCreateProfile(w http.ResponseWriter, r *http.Request) {
	var req proto.CreateProfileRequest
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	v, err := s.store.CreateProfile(r.Context(), req, actor(r))
	respond(w, http.StatusCreated, v, err)
}

func (s *Server) handleUpdateProfile(w http.ResponseWriter, r *http.Request) {
	var req proto.UpdateProfileRequest
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	v, err := s.store.UpdateProfile(r.Context(), r.PathValue("id"), req, actor(r))
	respond(w, http.StatusOK, v, err)
}

// Handoff (V0.8 design §7.3).
func (s *Server) handleHandoff(w http.ResponseWriter, r *http.Request) {
	var req proto.HandoffRequest
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	v, err := s.store.Handoff(r.Context(), r.PathValue("id"), req, actor(r))
	if err == nil {
		for _, sess := range v.Sessions {
			s.wakeNode(sess.NodeID)
		}
	}
	respond(w, http.StatusCreated, v, err)
}

// File panel (V0.8 design §5.4): the node decides what may be opened;
// the hub requires a fresh second login and audits writes.
func (s *Server) fileNode(w http.ResponseWriter, r *http.Request) *nodeConn {
	if !s.steppedUp(actor(r)) {
		writeError(w, &proto.APIError{Code: proto.ErrForbidden, Message: "打开文件前需要再验证一次登录", Details: map[string]any{"reason": "step_up_required"}})
		return nil
	}
	n, err := s.store.GetNode(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return nil
	}
	if !hasCap(n.Capabilities, proto.CapRPCFsEdit) {
		writeError(w, &proto.APIError{Code: proto.ErrPolicyDenied, Message: "这台机器没有开启文件面板（节点 policy.json 的 allow_file_edit）"})
		return nil
	}
	nc := s.liveNode(n.ID)
	if nc == nil {
		writeError(w, &proto.APIError{Code: proto.ErrNodeOffline, Message: "这台机器离线"})
	}
	return nc
}

func (s *Server) handleReadFile(w http.ResponseWriter, r *http.Request) {
	nc := s.fileNode(w, r)
	if nc == nil {
		return
	}
	var f proto.FsFile
	err := nc.call(r.Context(), proto.RPCFsRead, proto.FsReadParams{Path: r.URL.Query().Get("path")}, &f)
	respond(w, http.StatusOK, f, err)
}

func (s *Server) handleWriteFile(w http.ResponseWriter, r *http.Request) {
	var req proto.FsWriteParams
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	nc := s.fileNode(w, r)
	if nc == nil {
		return
	}
	var f proto.FsFile
	err := nc.call(r.Context(), proto.RPCFsWrite, req, &f)
	if err == nil {
		_ = s.store.AuditFileWrite(r.Context(), actor(r), nc.nodeID, req.Path, len(req.Content))
	}
	respond(w, http.StatusOK, f, err)
}

// Secrets (V0.8 design §5.3): write-only.

func (s *Server) handleListSecrets(w http.ResponseWriter, r *http.Request) {
	v, err := s.store.ListSecrets(r.Context())
	respond(w, http.StatusOK, v, err)
}

func (s *Server) handleSetSecret(w http.ResponseWriter, r *http.Request) {
	var req proto.SetSecretRequest
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	v, err := s.store.SetSecret(r.Context(), r.PathValue("name"), req.Value, actor(r))
	respond(w, http.StatusOK, v, err)
}

func (s *Server) handleDeleteSecret(w http.ResponseWriter, r *http.Request) {
	err := s.store.DeleteSecret(r.Context(), r.PathValue("name"), actor(r))
	respond(w, http.StatusOK, map[string]bool{"ok": true}, err)
}

func (s *Server) handleRetryDispatch(w http.ResponseWriter, r *http.Request) {
	var req proto.RetryDispatchRequest
	if r.ContentLength != 0 {
		if err := decode(r, &req); err != nil {
			writeError(w, err)
			return
		}
	}
	v, err := s.store.RetryDispatch(r.Context(), r.PathValue("id"), req.NodeIDs, actor(r))
	respond(w, http.StatusCreated, v, err)
}

func (s *Server) handleUpdateProject(w http.ResponseWriter, r *http.Request) {
	var req proto.UpdateProjectRequest
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	v, err := s.store.UpdateProject(r.Context(), r.PathValue("id"), req)
	respond(w, http.StatusOK, v, err)
}

func (s *Server) handleMergeProjects(w http.ResponseWriter, r *http.Request) {
	var req proto.MergeProjectsRequest
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	if len(req.ProjectIDs) == 0 {
		writeError(w, &proto.APIError{Code: proto.ErrBadRequest, Message: "project_ids is required"})
		return
	}
	v, err := s.store.MergeProjects(r.Context(), r.PathValue("id"), req.ProjectIDs)
	respond(w, http.StatusOK, v, err)
}

func (s *Server) handleAddLocation(w http.ResponseWriter, r *http.Request) {
	var req proto.AddProjectLocationRequest
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	v, err := s.store.AddProjectLocation(r.Context(), r.PathValue("id"), req)
	respond(w, http.StatusOK, v, err)
}

// ---------------------------------------------------------------------------
// sessions, dispatch, approvals

func (s *Server) handleListSessions(w http.ResponseWriter, r *http.Request) {
	v, err := s.store.ListSessions(r.Context(), filterFrom(r))
	respond(w, http.StatusOK, v, err)
}

func (s *Server) handleGetSession(w http.ResponseWriter, r *http.Request) {
	v, err := s.store.GetSession(r.Context(), r.PathValue("id"))
	respond(w, http.StatusOK, v, err)
}

func (s *Server) handleListTurns(w http.ResponseWriter, r *http.Request) {
	v, err := s.store.ListTurns(r.Context(), r.PathValue("id"))
	respond(w, http.StatusOK, v, err)
}

func (s *Server) handleListMessages(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	q := r.URL.Query()
	v, err := s.store.SessionEventsAfter(r.Context(), r.PathValue("id"), q.Get("turn"), q.Get("after_event"), limit)
	respond(w, http.StatusOK, v, err)
}

func (s *Server) handleFollowUp(w http.ResponseWriter, r *http.Request) {
	var req proto.SendMessageRequest
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	v, err := s.store.FollowUp(r.Context(), r.PathValue("id"), req.Text, actor(r))
	respond(w, http.StatusAccepted, v, err)
}

func (s *Server) handleSessionAction(w http.ResponseWriter, r *http.Request) {
	v, err := s.store.SessionAction(r.Context(), r.PathValue("id"), r.PathValue("action"), actor(r))
	respond(w, http.StatusAccepted, v, err)
}

func (s *Server) handleDispatch(w http.ResponseWriter, r *http.Request) {
	var req proto.CreateDispatchRequest
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	v, err := s.store.CreateDispatch(r.Context(), req, actor(r))
	respond(w, http.StatusCreated, v, err)
}

func (s *Server) handleListApprovals(w http.ResponseWriter, r *http.Request) {
	v, err := s.store.PendingApprovals(r.Context())
	respond(w, http.StatusOK, v, err)
}

func (s *Server) handleDecision(w http.ResponseWriter, r *http.Request) {
	var req proto.ApprovalDecisionRequest
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	v, err := s.store.DecideApproval(r.Context(), r.PathValue("id"), req, actor(r))
	respond(w, http.StatusOK, v, err)
}
