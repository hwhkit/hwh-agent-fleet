// Package e2e runs the hub, a real daemon and real detached runner processes
// end to end. The test binary doubles as the runner executable.
package e2e

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"agentfleet/adapters"
	"agentfleet/adapters/acp/acptest"
	_ "agentfleet/adapters/cli" // drivers the node policy refers to
	"agentfleet/adapters/cli/clitest"
	"agentfleet/adapters/fake"
	_ "agentfleet/adapters/pi"
	"agentfleet/adapters/pi/pitest"
	"agentfleet/daemon"
	"agentfleet/daemon/runner"
	"agentfleet/hub"
	"agentfleet/hub/store"
	"agentfleet/proto"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "runner" {
		os.Exit(runner.Main(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "acp-fake" { // V0.8: an ACP agent
		os.Exit(acptest.Main())
	}
	if len(os.Args) > 1 && os.Args[1] == "pi-fake" { // V0.8: pi in RPC mode
		os.Exit(pitest.Main(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "cli-fake" { // V0.8: a one-shot CLI agent
		os.Exit(clitest.Main(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "login-fake" { // V0.8: an agent's interactive login, run in a PTY
		os.Exit(loginFake())
	}
	os.Setenv("AGENT_FLEET_FAKE", "1")
	os.Setenv("AGENT_FLEET_RUNNER_IDLE", "3s")
	daemon.ObserveInterval = 300 * time.Millisecond
	os.Exit(m.Run())
}

const token = "test-operator-token"

type env struct {
	t    *testing.T
	url  string
	root string
	log  *slog.Logger
}

func (e *env) do(method, path string, body, out any) int {
	e.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, e.url+path, r)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if out != nil && resp.StatusCode < 300 {
		if err := json.Unmarshal(b, out); err != nil {
			e.t.Fatalf("%s %s: decode %s: %v", method, path, b, err)
		}
	}
	if resp.StatusCode >= 300 && out != nil {
		e.t.Fatalf("%s %s: HTTP %d %s", method, path, resp.StatusCode, b)
	}
	return resp.StatusCode
}

func (e *env) session(id string) proto.Session {
	var s proto.Session
	e.do("GET", "/v1/api/sessions/"+id, nil, &s)
	return s
}

// waitState polls until the session reaches want (fails on timeout).
func (e *env) waitState(id string, want proto.SessionState) proto.Session {
	e.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	var s proto.Session
	for time.Now().Before(deadline) {
		if s = e.session(id); s.State == want {
			return s
		}
		time.Sleep(100 * time.Millisecond)
	}
	e.t.Fatalf("session %s: want %s, still %s (summary %q)", id, want, s.State, s.Summary)
	return s
}

type node struct {
	paths  daemon.Paths
	cancel context.CancelFunc
	done   chan error
}

func (e *env) startDaemon(p daemon.Paths) *node {
	e.t.Helper()
	exe, _ := os.Executable()
	d, err := daemon.New(daemon.Options{Paths: p, Version: "e2e", Log: e.log, Observe: true,
		RunnerCommand: func(dir, sock string) (*exec.Cmd, error) {
			return exec.Command(exe, "runner", "--dir", dir, "--sock", sock), nil
		}})
	if err != nil {
		e.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	n := &node{paths: p, cancel: cancel, done: make(chan error, 1)}
	go func() { n.done <- d.Run(ctx) }()
	return n
}

func (n *node) stop(t *testing.T) {
	n.cancel()
	select {
	case <-n.done:
	case <-time.After(15 * time.Second):
		t.Fatal("daemon did not stop")
	}
}

func TestEndToEnd(t *testing.T) {
	root, err := os.MkdirTemp("", "fleet-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { // runners may still hold files for a moment on Windows
		for i := 0; i < 20 && os.RemoveAll(root) != nil; i++ {
			time.Sleep(250 * time.Millisecond)
		}
	}()
	// Logs go to a file under root as well, so the secrets scan (V0.8)
	// covers them.
	logFile, err := os.Create(filepath.Join(root, "hub-and-daemon.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	var logW io.Writer = logFile
	if testing.Verbose() {
		logW = io.MultiWriter(logFile, os.Stderr)
	}
	log := slog.New(slog.NewTextHandler(logW, &slog.HandlerOptions{Level: slog.LevelDebug}))

	// --- hub
	ctx := context.Background()
	st, err := store.OpenSQLite(ctx, filepath.Join(root, "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.EnsureAPIToken(ctx, "admin", token); err != nil {
		t.Fatal(err)
	}
	if err := st.SetOperatorPassword(ctx, "ops", "correct horse 42"); err != nil { // V0.5
		t.Fatal(err)
	}
	var h http.Handler
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	defer ts.Close()
	srv := hub.New(hub.Config{PublicURL: ts.URL, HeartbeatSec: 5, RecordTerminals: true}, st, log)
	h = srv.Handler()
	e := &env{t: t, url: ts.URL, root: root, log: log}

	// --- organize + enroll
	var grp proto.MachineGroup
	e.do("POST", "/v1/api/machine-groups", proto.CreateMachineGroupRequest{Name: "lab"}, &grp)
	var goal proto.GoalGroup
	e.do("POST", "/v1/api/goal-groups", proto.CreateGoalGroupRequest{Name: "refactor", DefaultAutonomy: proto.AutonomyFullAuto}, &goal)
	var tok proto.CreateEnrollTokenResponse
	e.do("POST", "/v1/api/enroll-tokens", proto.CreateEnrollTokenRequest{MachineGroupIDs: []string{grp.ID}}, &tok)
	if !strings.Contains(tok.InstallCommand["linux"], tok.Token) {
		t.Fatalf("install command: %v", tok.InstallCommand)
	}

	np := daemon.Paths{Config: filepath.Join(root, "n1", "config"), State: filepath.Join(root, "n1", "state"), Data: filepath.Join(root, "n1", "data")}
	cfg, err := daemon.Enroll(ctx, np, ts.URL, tok.Token, "e2e")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := daemon.Enroll(ctx, daemon.Paths{Config: filepath.Join(root, "n2", "c"), State: filepath.Join(root, "n2", "s"),
		Data: filepath.Join(root, "n2", "d")}, ts.URL, tok.Token, "e2e"); err == nil {
		t.Fatal("enroll token must be single-use")
	}
	// V0.7: one token for a rollout; spent by its last use.
	var multi proto.CreateEnrollTokenResponse
	e.do("POST", "/v1/api/enroll-tokens", proto.CreateEnrollTokenRequest{MaxUses: 2}, &multi)
	if multi.MaxUses != 2 || !strings.Contains(multi.InstallCommand["linux"], "fleet-daemon install") {
		t.Fatalf("multi-use token: %+v", multi)
	}
	for i, ok := range []bool{true, true, false} {
		dir := filepath.Join(root, fmt.Sprintf("m%d", i))
		_, err := daemon.Enroll(ctx, daemon.Paths{Config: filepath.Join(dir, "c"), State: filepath.Join(dir, "s"), Data: filepath.Join(dir, "d")}, ts.URL, multi.Token, "e2e")
		if (err == nil) != ok {
			t.Fatalf("multi-use enroll %d: ok=%v err=%v", i+1, ok, err)
		}
	}

	work := filepath.Join(root, "work")
	os.MkdirAll(work, 0o755)
	hasGit := gitInit(t, work)
	// V0.3 passive observation: the fake adapter reports this list.
	obsFile := filepath.Join(root, "observed.json")
	obsAt := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	ob, _ := json.Marshal([]proto.ObservedSession{{NativeSessionID: "native-local-1", AgentKind: fake.Kind,
		Workdir: filepath.Join(work, "sub"), Title: "local tinkering", UpdatedAt: obsAt}})
	os.WriteFile(obsFile, ob, 0o600)
	t.Setenv("AGENT_FLEET_FAKE_OBSERVED", obsFile)
	t.Setenv("AGENT_FLEET_FAKE_LOGGED_IN", "0") // V0.7.1: flipped to "1" in step 3
	// V0.5: and its conversation, synced incrementally.
	trFile := filepath.Join(root, "native-local-1.transcript")
	os.WriteFile(trFile, []byte("user: 看看构建为什么失败\nassistant: 缺少依赖，已补上\n"), 0o600)
	var proj proto.Project
	e.do("POST", "/v1/api/projects", proto.CreateProjectRequest{Name: "demo",
		Locations: []proto.ProjectLocation{{NodeID: cfg.NodeID, Path: work}}}, &proj)

	dreq := func(instr string, autonomy proto.Autonomy) proto.CreateDispatchRequest {
		return proto.CreateDispatchRequest{Instruction: instr, Autonomy: autonomy,
			GoalGroupID: goal.ID, Target: proto.TargetSelector{MachineGroupIDs: []string{grp.ID}, AgentKind: fake.Kind,
				ProjectID: proj.ID}}
	}
	dispatch := func(instr string, autonomy proto.Autonomy) proto.Session {
		t.Helper()
		var resp proto.CreateDispatchResponse
		e.do("POST", "/v1/api/dispatches", dreq(instr, autonomy), &resp)
		if len(resp.Sessions) != 1 {
			t.Fatalf("dispatch: %+v", resp)
		}
		return resp.Sessions[0]
	}

	// 1. Dispatch while the node is offline: the command waits in the queue.
	s1 := dispatch("hello", "")
	if s1.State != proto.SessionPending || s1.Autonomy != proto.AutonomyFullAuto {
		t.Fatalf("new session: %+v", s1)
	}
	time.Sleep(300 * time.Millisecond)
	if e.session(s1.ID).State != proto.SessionPending {
		t.Fatal("offline node must leave the session pending")
	}

	// V0.8: the node's local policy defines more agents: one through the
	// fake driver that cannot pause for approvals, and an ACP agent (this
	// test binary in "acp-fake" mode) through the ACP driver.
	exe, _ := os.Executable()
	// allowed_agents keeps the test hermetic: agents really installed on this
	// machine (the built-in catalog) are not detected.
	// V0.8 round 6: this node accepts secrets and opens the file panel
	// under root.
	pol, _ := json.Marshal(daemon.Policy{MaxAutonomy: proto.AutonomyFullAuto, AcceptSecrets: true, AllowFileEdit: true,
		AllowedProjectRoots: []string{root},
		AllowedAgents:       []proto.AgentKind{fake.Kind, fakeAuto, acpFake, piFake, cliFake}, Agents: []adapters.AgentSpec{
			{Kind: fakeAuto, Name: "Fake Auto", Driver: "fake", Args: []string{"no_resume"}, MaxAutonomy: proto.AutonomyFullAuto},
			{Kind: acpFake, Name: "ACP Fake", Driver: proto.DriverACP, Command: exe, Args: []string{"acp-fake"}},
			{Kind: piFake, Name: "pi Fake", Driver: "pi", Command: exe, Args: []string{"pi-fake"}, Version: []string{"--version"},
				MaxAutonomy: proto.AutonomyFullAuto},
			{Kind: cliFake, Name: "CLI Fake", Driver: proto.DriverCLI, Command: exe, Args: []string{"cli-fake"}, MaxAutonomy: proto.AutonomyFullAuto,
				CLI: &adapters.CLITemplate{First: []string{"--file", "{prompt_file}"}, PromptVia: "file"}}}})
	if err := os.WriteFile(np.Policy(), pol, 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Node comes online, claims and runs it.
	n := e.startDaemon(np)
	got := e.waitState(s1.ID, proto.SessionIdle)
	if got.Summary != "echo: hello" || got.NativeSessionID == "" || !got.Unread {
		t.Fatalf("after first turn: %+v", got)
	}
	if hasGit {
		if g := got.GitSummary; g == nil || g.Branch == "" || g.Head == "" || len(g.DirtyFiles) != 1 {
			t.Fatalf("git summary after first turn: %+v", got.GitSummary)
		}
	}
	// V0.3: the observed session shows up read-only under the matching project.
	obs := e.waitObserved("native-local-1")
	if obs.ProjectID != proj.ID || obs.Title != "local tinkering" || obs.State != proto.SessionIdle {
		t.Fatalf("observed session: %+v", obs)
	}
	if code := e.do("POST", "/v1/api/sessions/"+obs.ID+"/messages", proto.SendMessageRequest{Text: "x"}, nil); code != http.StatusConflict {
		t.Fatalf("follow-up on observed session: want 409, got %d", code)
	}
	// V0.5: the observed conversation arrives, then grows without the
	// session's mtime moving (the daemon tracks transcript offsets).
	if tr := e.waitTranscript(obs.ID, 2); tr[0].Role != proto.RoleUser || tr[1].Text != "缺少依赖，已补上" {
		t.Fatalf("observed transcript: %+v", tr)
	}
	f, _ := os.OpenFile(trFile, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("assistant: 测试也通过了\n")
	f.Close()
	if tr := e.waitTranscript(obs.ID, 3); tr[2].Text != "测试也通过了" {
		t.Fatalf("observed transcript after append: %+v", tr)
	}
	checkLogin(t, e.url)

	// V0.7 repositories: the same checkout registered twice (as discovery
	// does on many machines) merges into one project and one location.
	var dup proto.Project
	e.do("POST", "/v1/api/projects", proto.CreateProjectRequest{Name: "demo-copy",
		Locations: []proto.ProjectLocation{{NodeID: cfg.NodeID, Path: work}}}, &dup)
	var merged proto.Project
	if code := e.do("POST", "/v1/api/projects/"+proj.ID+"/merge", proto.MergeProjectsRequest{ProjectIDs: []string{dup.ID}}, &merged); code != http.StatusOK || len(merged.Locations) != 1 {
		t.Fatalf("merge: %d %+v", code, merged)
	}
	if code := e.do("GET", "/v1/api/sessions?project_id="+dup.ID, nil, nil); code != http.StatusOK {
		t.Fatalf("list after merge: %d", code)
	}
	newName := "demo"
	var renamed proto.Project
	e.do("PATCH", "/v1/api/projects/"+proj.ID, proto.UpdateProjectRequest{Name: &newName}, &renamed)
	if renamed.Name != "demo" {
		t.Fatalf("rename: %+v", renamed)
	}
	var nodeView proto.Node
	e.do("GET", "/v1/api/nodes/"+cfg.NodeID, nil, &nodeView)
	if nodeView.Presence != proto.PresenceOnline || len(nodeView.Agents) == 0 {
		t.Fatalf("node view: %+v", nodeView)
	}
	if a, _ := proto.FindAgent(nodeView.Agents, fake.Kind); a.LoggedIn == nil || *a.LoggedIn {
		t.Fatalf("agent login state should be reported as logged out: %+v", a)
	}
	reqFor := func(instr string) func(proto.AgentKind, proto.Autonomy) proto.CreateDispatchRequest {
		return func(kind proto.AgentKind, autonomy proto.Autonomy) proto.CreateDispatchRequest {
			r := dreq(instr, autonomy)
			r.Target.AgentKind = kind
			return r
		}
	}
	checkAgentRegistry(t, e, nodeView, reqFor("registry check"))
	checkACP(t, e, nodeView, reqFor("please approve the deploy"))
	checkPiAndCLI(t, e, nodeView, reqFor)
	checkProfiles(t, e, grp.ID, proj.ID, reqFor)
	checkTerminals(t, e, cfg.NodeID, reqFor("refresh the inventory"))
	checkSecretsHandoffFiles(t, e, cfg.NodeID, grp.ID, work, reqFor)

	// 3. Follow-up turn on the same native session. The agent was logged in
	// meanwhile; the end of the turn re-detects agents (V0.7.1), so the
	// console learns it without waiting for the periodic refresh.
	os.Setenv("AGENT_FLEET_FAKE_LOGGED_IN", "1")
	var turn proto.Turn
	e.do("POST", "/v1/api/sessions/"+s1.ID+"/messages", proto.SendMessageRequest{Text: "second"}, &turn)
	e.waitTurn(s1.ID, turn.ID)
	e.waitLoggedIn(cfg.NodeID)
	got = e.waitState(s1.ID, proto.SessionIdle)
	if got.Summary != "echo: second" || got.NativeSessionID != e.session(s1.ID).NativeSessionID {
		t.Fatalf("after follow-up: %+v", got)
	}
	var turns []proto.Turn
	e.do("GET", "/v1/api/sessions/"+s1.ID+"/turns", nil, &turns)
	if len(turns) != 2 || turns[1].Outcome != proto.OutcomeSuccess || turns[0].StartedAt == nil {
		t.Fatalf("turns: %+v", turns)
	}
	var msgs []proto.EventPayload
	e.do("GET", "/v1/api/sessions/"+s1.ID+"/messages", nil, &msgs)
	if !hasMessage(msgs, "echo: second") {
		t.Fatalf("messages missing assistant reply: %d events", len(msgs))
	}
	// V0.6 resumable reads: a cached cursor resumes only from the same hub,
	// and messages page forward from the last event a client holds.
	var snapAll proto.Snapshot
	e.do("GET", "/v1/api/snapshot", nil, &snapAll)
	var syncPage proto.SyncResponse
	e.do("GET", fmt.Sprintf("/v1/api/sync?after=%d", snapAll.HubSeq), nil, &syncPage)
	if snapAll.HubID == "" || syncPage.HubID != snapAll.HubID {
		t.Fatalf("hub_id: snapshot %q, sync %q", snapAll.HubID, syncPage.HubID)
	}
	var tail []proto.EventPayload
	e.do("GET", "/v1/api/sessions/"+s1.ID+"/messages?after_event="+msgs[0].EventID, nil, &tail)
	if len(tail) != len(msgs)-1 || (len(tail) > 0 && tail[0].EventID != msgs[1].EventID) {
		t.Fatalf("messages after_event: got %d, want %d", len(tail), len(msgs)-1)
	}
	if code := e.do("GET", "/v1/api/sessions/"+s1.ID+"/messages?after_event=evt_unknown", nil, nil); code != http.StatusGone {
		t.Fatalf("unknown after_event: want 410, got %d", code)
	}

	// 4. Gated session: approval round trip through the inbox.
	s2 := dispatch("please approve the deploy", proto.AutonomyGated)
	e.waitState(s2.ID, proto.SessionAwaitingApproval)
	var inbox proto.InboxResponse
	e.do("GET", "/v1/api/inbox", nil, &inbox)
	if inbox.Counts[proto.AttentionWaiting] != 1 {
		t.Fatalf("inbox counts: %+v", inbox.Counts)
	}
	var apvs []proto.Approval
	e.do("GET", "/v1/api/approvals", nil, &apvs)
	if len(apvs) != 1 || apvs[0].SessionID != s2.ID {
		t.Fatalf("approvals: %+v", apvs)
	}
	var decided proto.Approval
	e.do("POST", "/v1/api/approvals/"+apvs[0].ID+"/decision", proto.ApprovalDecisionRequest{Decision: proto.DecisionApprove}, &decided)
	if code := e.do("POST", "/v1/api/approvals/"+apvs[0].ID+"/decision", proto.ApprovalDecisionRequest{Decision: proto.DecisionDeny}, nil); code != http.StatusConflict {
		t.Fatalf("second decision: want 409, got %d", code)
	}
	e.waitState(s2.ID, proto.SessionIdle)

	// 5. Interrupt a long turn.
	e.do("POST", "/v1/api/sessions/"+s1.ID+"/messages", proto.SendMessageRequest{Text: "sleep please"}, &turn)
	e.waitState(s1.ID, proto.SessionRunning)
	e.do("POST", "/v1/api/sessions/"+s1.ID+"/interrupt", nil, &proto.Session{})
	got = e.waitState(s1.ID, proto.SessionIdle)
	if got.LastTurnOutcome != proto.OutcomeInterrupted {
		t.Fatalf("interrupt outcome: %+v", got)
	}

	// 6. Invalid transition is a 409.
	if code := e.do("POST", "/v1/api/sessions/"+s1.ID+"/resume", nil, nil); code != http.StatusConflict {
		t.Fatalf("resume of idle session: want 409, got %d", code)
	}

	// 7. Failing turn -> failed -> retry succeeds.
	e.do("POST", "/v1/api/sessions/"+s2.ID+"/messages", proto.SendMessageRequest{Text: "fail now"}, &turn)
	e.waitState(s2.ID, proto.SessionFailed)
	e.do("POST", "/v1/api/sessions/"+s2.ID+"/messages", proto.SendMessageRequest{Text: "retry"}, &turn)
	e.waitState(s2.ID, proto.SessionIdle)

	// 8. Stop.
	e.do("POST", "/v1/api/sessions/"+s2.ID+"/stop", nil, &proto.Session{})
	e.waitState(s2.ID, proto.SessionStopped)

	// 9. Daemon restart: commands issued while it is down are delivered after.
	n.stop(t)
	e.waitPresence(cfg.NodeID, proto.PresenceOffline)
	e.do("POST", "/v1/api/sessions/"+s1.ID+"/messages", proto.SendMessageRequest{Text: "after restart"}, &turn)
	// U-12: a second follow-up while the first is still queued is refused
	// at the hub instead of producing a turn the node will reject.
	if code := e.do("POST", "/v1/api/sessions/"+s1.ID+"/messages", proto.SendMessageRequest{Text: "too eager"}, nil); code != http.StatusConflict {
		t.Fatalf("second queued follow-up: want 409, got %d", code)
	}
	s3 := dispatch("queued while daemon down", "")
	n = e.startDaemon(np)
	e.waitTurn(s1.ID, turn.ID)
	if got = e.waitState(s1.ID, proto.SessionIdle); got.Summary != "echo: after restart" {
		t.Fatalf("after restart: %+v", got)
	}
	e.waitState(s3.ID, proto.SessionIdle)

	// 10. Crash mid-turn: daemon and runner both die -> lost -> resume.
	e.do("POST", "/v1/api/sessions/"+s3.ID+"/messages", proto.SendMessageRequest{Text: "sleep long"}, &turn)
	e.waitState(s3.ID, proto.SessionRunning)
	n.stop(t)
	meta, err := runner.ReadMeta(np.Session(s3.ID))
	if err != nil || meta.PID == 0 {
		t.Fatalf("meta: %+v %v", meta, err)
	}
	if p, err := os.FindProcess(meta.PID); err == nil {
		_ = p.Kill()
	}
	time.Sleep(500 * time.Millisecond)
	n = e.startDaemon(np)
	got = e.waitState(s3.ID, proto.SessionLost)
	if !strings.Contains(got.Summary, "unexpectedly") {
		t.Fatalf("lost summary: %q", got.Summary)
	}
	if code := e.do("POST", "/v1/api/sessions/"+s3.ID+"/messages", proto.SendMessageRequest{Text: "x"}, nil); code != http.StatusConflict {
		t.Fatalf("follow-up on lost session: want 409, got %d", code)
	}
	e.do("POST", "/v1/api/sessions/"+s3.ID+"/resume", nil, &proto.Session{})
	if got = e.waitState(s3.ID, proto.SessionIdle); !strings.Contains(got.Summary, "Continue the task") {
		t.Fatalf("resumed: %+v", got)
	}

	// 10b. Runner killed while the daemon keeps running (V0.6): the daemon
	// notices the exit and reports lost right away, without a restart.
	e.do("POST", "/v1/api/sessions/"+s3.ID+"/messages", proto.SendMessageRequest{Text: "sleep long"}, &turn)
	e.waitState(s3.ID, proto.SessionRunning)
	if meta, err = runner.ReadMeta(np.Session(s3.ID)); err != nil || meta.PID == 0 {
		t.Fatalf("meta: %+v %v", meta, err)
	}
	if p, err := os.FindProcess(meta.PID); err == nil {
		_ = p.Kill()
	}
	if got = e.waitState(s3.ID, proto.SessionLost); !strings.Contains(got.Summary, "unexpectedly") {
		t.Fatalf("lost summary after live crash: %q", got.Summary)
	}
	e.do("POST", "/v1/api/sessions/"+s3.ID+"/resume", nil, &proto.Session{})
	e.waitState(s3.ID, proto.SessionIdle)

	// 11. Cancel before delivery: stop a pending session while the node is down.
	n.stop(t)
	e.waitPresence(cfg.NodeID, proto.PresenceOffline)
	s4 := dispatch("never runs", "")
	e.do("POST", "/v1/api/sessions/"+s4.ID+"/stop", nil, &proto.Session{})
	e.waitState(s4.ID, proto.SessionStopped)
	n = e.startDaemon(np)
	e.waitPresence(cfg.NodeID, proto.PresenceOnline)
	time.Sleep(time.Second)
	if _, err := os.Stat(np.Session(s4.ID)); !os.IsNotExist(err) {
		t.Fatal("canceled session must never reach the node")
	}

	// 12. Incremental sync replays to the same state the API reports.
	state := map[string]proto.Session{}
	var cursor uint64
	for {
		var page proto.SyncResponse
		e.do("GET", fmt.Sprintf("/v1/api/sync?after=%d&limit=50", cursor), nil, &page)
		for _, c := range page.Changes {
			if c.HubSeq <= cursor {
				t.Fatal("change feed must be strictly increasing")
			}
			cursor = c.HubSeq
			if c.Entity == proto.EntitySession {
				var s proto.Session
				_ = json.Unmarshal(c.Data, &s)
				state[s.ID] = s
			}
		}
		if !page.HasMore {
			break
		}
	}
	for _, id := range []string{s1.ID, s2.ID, s3.ID, s4.ID} {
		if api := e.session(id); state[id].State != api.State || state[id].StateVersion != api.StateVersion {
			t.Fatalf("sync replay diverged for %s: %s/%d vs %s/%d", id, state[id].State, state[id].StateVersion, api.State, api.StateVersion)
		}
	}

	// 13. GUI stream auth (U-03): single-use tickets, no tokens in URLs.
	e.checkStreamAuth(cursor)

	// 13b. V0.7 goals and batches: a failed dispatch is retried in place,
	// a session is renamed and moved out of its goal, a goal is archived.
	var failing proto.CreateDispatchResponse
	e.do("POST", "/v1/api/dispatches", dreq("this will fail", ""), &failing)
	e.waitState(failing.Sessions[0].ID, proto.SessionFailed)
	var retry proto.CreateDispatchResponse
	if code := e.do("POST", "/v1/api/dispatches/"+failing.Dispatch.ID+"/retry", nil, &retry); code != http.StatusCreated ||
		len(retry.Sessions) != 1 || retry.Sessions[0].DispatchID != failing.Dispatch.ID || retry.Sessions[0].ID == failing.Sessions[0].ID {
		t.Fatalf("retry: %d %+v", code, retry)
	}
	e.waitState(retry.Sessions[0].ID, proto.SessionFailed)
	title, noGoal := "flaky build", ""
	var edited proto.Session
	e.do("PATCH", "/v1/api/sessions/"+retry.Sessions[0].ID, proto.UpdateSessionRequest{Title: &title, GoalGroupID: &noGoal}, &edited)
	if edited.Title != title || edited.GoalGroupID != "" {
		t.Fatalf("session edit: %+v", edited)
	}
	archived := true
	var g2 proto.GoalGroup
	e.do("PATCH", "/v1/api/goal-groups/"+goal.ID, proto.UpdateGoalGroupRequest{Archived: &archived}, &g2)
	if !g2.Archived {
		t.Fatalf("goal archive: %+v", g2)
	}
	unarchive := false
	e.do("PATCH", "/v1/api/goal-groups/"+goal.ID, proto.UpdateGoalGroupRequest{Archived: &unarchive}, &g2)
	// V0.7 focus: content search, bulk archive.
	var hits []proto.SearchHit
	e.do("GET", "/v1/api/search?q="+url.QueryEscape("this will fail"), nil, &hits)
	if len(hits) == 0 || hits[0].SessionID != retry.Sessions[0].ID && hits[0].SessionID != failing.Sessions[0].ID {
		t.Fatalf("search: %+v", hits)
	}
	var arch proto.ArchiveSessionsResponse
	e.do("POST", "/v1/api/sessions/archive", proto.ArchiveSessionsRequest{SessionIDs: []string{failing.Sessions[0].ID}, Archived: true}, &arch)
	if len(arch.Changed) != 1 || !e.session(failing.Sessions[0].ID).Archived {
		t.Fatalf("archive: %+v", arch)
	}
	e.do("POST", "/v1/api/sessions/archive", proto.ArchiveSessionsRequest{SessionIDs: []string{failing.Sessions[0].ID}, Archived: false}, &arch)

	// 14. V0.2 fleet operations: preview, batch stop, emergency stop.
	var pv proto.DispatchPreview
	e.do("POST", "/v1/api/dispatches/preview", dreq("preview only", ""), &pv)
	if len(pv.Targets) != 1 || pv.Targets[0].NodeID != cfg.NodeID || pv.Targets[0].Presence != proto.PresenceOnline ||
		pv.Targets[0].Workdir != work || pv.Autonomy != proto.AutonomyFullAuto {
		t.Fatalf("preview: %+v", pv)
	}
	s5 := dispatch("sleep long in a batch", "")
	e.waitState(s5.ID, proto.SessionRunning)
	var sr proto.StopDispatchResponse
	e.do("POST", "/v1/api/dispatches/"+s5.DispatchID+"/stop", nil, &sr)
	if len(sr.Stopping) != 1 || sr.Stopping[0] != s5.ID {
		t.Fatalf("stop dispatch: %+v", sr)
	}
	e.waitState(s5.ID, proto.SessionStopped)

	var es proto.EmergencyState
	e.do("POST", "/v1/api/emergency-stop", proto.EmergencyStopRequest{Engaged: true, Reason: "drill"}, &es)
	if !es.Engaged || es.Stopped != 10 { // s1, s3 and the V0.8 sessions (fake_auto, ACP, pi, CLI, profile, terminal, secrets, handoff) are idle
		t.Fatalf("emergency: %+v", es)
	}
	e.waitState(s1.ID, proto.SessionStopped)
	e.waitState(s3.ID, proto.SessionStopped)
	if code := e.do("POST", "/v1/api/dispatches", dreq("blocked", ""), nil); code != http.StatusForbidden {
		t.Fatalf("dispatch during emergency stop: want 403, got %d", code)
	}
	var snap proto.Snapshot
	e.do("GET", "/v1/api/snapshot", nil, &snap)
	if !snap.Emergency.Engaged || snap.Emergency.Reason != "drill" {
		t.Fatalf("snapshot emergency: %+v", snap.Emergency)
	}
	e.do("POST", "/v1/api/emergency-stop", proto.EmergencyStopRequest{Engaged: false}, &es)
	var pv2 proto.DispatchPreview
	if e.do("POST", "/v1/api/dispatches/preview", dreq("after release", ""), &pv2); len(pv2.Targets) != 1 {
		t.Fatalf("preview after release: %+v", pv2)
	}

	// 15. V0.4 two-phase approval: the hot window passes, the agent is
	// suspended, the daemon restarts, and a late decision still resumes it.
	os.Setenv("AGENT_FLEET_FAKE_APPROVAL_WINDOW", "300ms")
	s6 := dispatch("please approve the release", proto.AutonomyGated)
	e.waitState(s6.ID, proto.SessionAwaitingApproval)
	os.Unsetenv("AGENT_FLEET_FAKE_APPROVAL_WINDOW") // the runner has inherited it
	e.waitMessage(s6.ID, "已挂起")
	n.stop(t)
	n = e.startDaemon(np)
	e.waitPresence(cfg.NodeID, proto.PresenceOnline)
	if st := e.session(s6.ID).State; st != proto.SessionAwaitingApproval {
		t.Fatalf("suspended approval must survive a daemon restart, got %s", st)
	}
	e.do("GET", "/v1/api/approvals", nil, &apvs)
	var late string
	for _, a := range apvs {
		if a.SessionID == s6.ID {
			late = a.ID
		}
	}
	if late == "" {
		t.Fatalf("no pending approval for %s: %+v", s6.ID, apvs)
	}
	e.do("POST", "/v1/api/approvals/"+late+"/decision", proto.ApprovalDecisionRequest{Decision: proto.DecisionApprove, Note: "ship it"}, &decided)
	e.waitState(s6.ID, proto.SessionIdle)
	e.waitMessage(s6.ID, "resumed after suspended approval")
	e.waitMessage(s6.ID, "approval approve (note: ship it)")

	// Clean shutdown: stop remaining sessions so runners exit.
	for _, id := range []string{s1.ID, s3.ID} {
		e.do("POST", "/v1/api/sessions/"+id+"/stop", nil, &proto.Session{})
		e.waitState(id, proto.SessionStopped)
	}
	n.stop(t)
}

// waitMessage waits for a session.message whose text contains sub.
const fakeAuto proto.AgentKind = "fake_auto"

// checkAgentRegistry covers V0.8 round 1: agents report driver, capabilities
// and autonomy ceiling; the hub refuses a gated dispatch to an agent that
// cannot pause for approvals, with the reason, and the full_auto one runs
// through a runner that builds the adapter from the policy definition.
func checkAgentRegistry(t *testing.T, e *env, n proto.Node, req func(proto.AgentKind, proto.Autonomy) proto.CreateDispatchRequest) {
	t.Helper()
	native, ok1 := proto.FindAgent(n.Agents, fake.Kind)
	auto, ok2 := proto.FindAgent(n.Agents, fakeAuto)
	if !ok1 || !ok2 {
		t.Fatalf("agents: %+v", n.Agents)
	}
	if native.Driver != proto.DriverNative || native.MaxAutonomy != "" || native.Lacks(proto.AgentCapApprovals) || native.Lacks(proto.AgentCapResume) {
		t.Fatalf("fake agent: %+v", native)
	}
	if auto.Name != "Fake Auto" || auto.Driver != "fake" || auto.MaxAutonomy != proto.AutonomyFullAuto ||
		!auto.Lacks(proto.AgentCapApprovals) || !auto.Lacks(proto.AgentCapObserve) || !auto.Lacks(proto.AgentCapResume) ||
		auto.Lacks(proto.AgentCapInterrupt) {
		t.Fatalf("fake_auto agent: %+v", auto)
	}

	var pv proto.DispatchPreview
	e.do("POST", "/v1/api/dispatches/preview", req(fakeAuto, proto.AutonomyGated), &pv)
	if len(pv.Targets) != 0 || len(pv.Skipped) != 1 || !strings.Contains(pv.Skipped[0].Reason, "cannot pause for approvals") {
		t.Fatalf("gated preview: %+v", pv)
	}
	code, apiErr := e.doError("POST", "/v1/api/dispatches", req(fakeAuto, proto.AutonomyGated))
	if code != http.StatusUnprocessableEntity || apiErr.Code != proto.ErrUnsupported || !strings.Contains(apiErr.Message, "fake_auto cannot pause for approvals") {
		t.Fatalf("gated dispatch to fake_auto: %d %+v", code, apiErr)
	}
	if code, apiErr = e.doError("POST", "/v1/api/dispatches", req("Not-A-Kind", "")); code != http.StatusBadRequest {
		t.Fatalf("malformed agent kind: %d %+v", code, apiErr)
	}

	var resp proto.CreateDispatchResponse
	e.do("POST", "/v1/api/dispatches", req(fakeAuto, proto.AutonomyFullAuto), &resp)
	if len(resp.Sessions) != 1 {
		t.Fatalf("full_auto dispatch to fake_auto: %+v", resp)
	}
	got := e.waitState(resp.Sessions[0].ID, proto.SessionIdle)
	if got.Summary != "echo: registry check" || got.AgentKind != fakeAuto {
		t.Fatalf("fake_auto session: %+v", got)
	}
	// It declared no resume: the hub refuses a follow-up instead of queueing
	// a turn the agent would start from scratch.
	code, apiErr = e.doError("POST", "/v1/api/sessions/"+got.ID+"/messages", proto.SendMessageRequest{Text: "more"})
	if code != http.StatusUnprocessableEntity || apiErr.Details["reason"] != "no_resume" {
		t.Fatalf("follow-up without resume: %d %+v", code, apiErr)
	}
}

const acpFake proto.AgentKind = "acp_fake"

// checkACP covers V0.8 round 2: an ACP agent through the real hub, daemon
// and runner: approval round trip, a follow-up after the runner's idle exit
// (a new agent process resumes with session/load, without replaying the
// history into the console), and interrupt.
func checkACP(t *testing.T, e *env, n proto.Node, req func(proto.AgentKind, proto.Autonomy) proto.CreateDispatchRequest) {
	t.Helper()
	a, ok := proto.FindAgent(n.Agents, acpFake)
	if !ok || a.Driver != proto.DriverACP || a.Version != "0.1.0" || a.Lacks(proto.AgentCapResume) || a.Lacks(proto.AgentCapApprovals) {
		t.Fatalf("acp agent: %+v", a)
	}
	var resp proto.CreateDispatchResponse
	e.do("POST", "/v1/api/dispatches", req(acpFake, proto.AutonomyGated), &resp)
	s := resp.Sessions[0]
	e.waitState(s.ID, proto.SessionAwaitingApproval)
	var apvs []proto.Approval
	e.do("GET", "/v1/api/approvals", nil, &apvs)
	if len(apvs) != 1 || apvs[0].SessionID != s.ID || apvs[0].Summary != "Run make deploy" {
		t.Fatalf("acp approvals: %+v", apvs)
	}
	e.do("POST", "/v1/api/approvals/"+apvs[0].ID+"/decision", proto.ApprovalDecisionRequest{Decision: proto.DecisionApprove}, &proto.Approval{})
	got := e.waitState(s.ID, proto.SessionIdle)
	if !strings.Contains(got.Summary, "approval allowed") || got.NativeSessionID == "" {
		t.Fatalf("acp after approval: %+v", got)
	}

	time.Sleep(4 * time.Second) // past AGENT_FLEET_RUNNER_IDLE: runner and agent exit
	var tr proto.Turn
	e.do("POST", "/v1/api/sessions/"+s.ID+"/messages", proto.SendMessageRequest{Text: "after restart"}, &tr)
	e.waitTurn(s.ID, tr.ID)
	again := e.waitState(s.ID, proto.SessionIdle)
	if again.Summary != "echo: after restart" || again.NativeSessionID != got.NativeSessionID {
		t.Fatalf("acp resumed: %+v", again)
	}
	var msgs []proto.EventPayload
	e.do("GET", "/v1/api/sessions/"+s.ID+"/messages", nil, &msgs)
	if hasMessage(msgs, "replayed history") || !hasMessage(msgs, "echo: after restart") {
		t.Fatalf("acp messages: %d events", len(msgs))
	}

	e.do("POST", "/v1/api/sessions/"+s.ID+"/messages", proto.SendMessageRequest{Text: "sleep a while"}, &tr)
	e.waitState(s.ID, proto.SessionRunning)
	e.do("POST", "/v1/api/sessions/"+s.ID+"/interrupt", nil, &proto.Session{})
	if got := e.waitState(s.ID, proto.SessionIdle); got.LastTurnOutcome != proto.OutcomeInterrupted {
		t.Fatalf("acp interrupt: %+v", got)
	}
}

const (
	piFake  proto.AgentKind = "pi_fake"
	cliFake proto.AgentKind = "cli_fake"
)

// checkPiAndCLI covers V0.8 round 3: pi over RPC (full_auto only, usage,
// resume after the runner's idle exit with --session) and a one-shot CLI
// template (follow-ups carry the transcript).
func checkPiAndCLI(t *testing.T, e *env, n proto.Node, req func(string) func(proto.AgentKind, proto.Autonomy) proto.CreateDispatchRequest) {
	t.Helper()
	pi, ok := proto.FindAgent(n.Agents, piFake)
	if !ok || pi.Driver != "pi" || pi.Version != "1.11.0" || pi.MaxAutonomy != proto.AutonomyFullAuto || pi.LoggedIn == nil || !*pi.LoggedIn {
		t.Fatalf("pi agent: %+v", pi)
	}
	if c, ok := proto.FindAgent(n.Agents, cliFake); !ok || c.Driver != proto.DriverCLI || c.MaxAutonomy != proto.AutonomyFullAuto || c.Lacks(proto.AgentCapResume) {
		t.Fatalf("cli agent: %+v", c)
	}
	if code, apiErr := e.doError("POST", "/v1/api/dispatches", req("hello pi")(piFake, proto.AutonomyGated)); code != http.StatusUnprocessableEntity ||
		!strings.Contains(apiErr.Message, "cannot pause for approvals") {
		t.Fatalf("gated pi: %d %+v", code, apiErr)
	}
	dispatch := func(kind proto.AgentKind, instr string) proto.Session {
		var resp proto.CreateDispatchResponse
		e.do("POST", "/v1/api/dispatches", req(instr)(kind, proto.AutonomyFullAuto), &resp)
		return e.waitState(resp.Sessions[0].ID, proto.SessionIdle)
	}
	ps := dispatch(piFake, "hello pi")
	cs := dispatch(cliFake, "hello cli")
	if ps.Summary != "echo: hello pi" || ps.NativeSessionID == "" || ps.Usage == nil || ps.Usage.InputTokens != 10 {
		t.Fatalf("pi session: %+v", ps)
	}
	if cs.Summary != "echo: hello cli" || !strings.HasPrefix(cs.NativeSessionID, "cli-") {
		t.Fatalf("cli session: %+v", cs)
	}

	time.Sleep(4 * time.Second) // runners exit; pi reopens its session, the CLI agent gets the transcript
	follow := func(s proto.Session, text string) proto.Session {
		var tr proto.Turn
		e.do("POST", "/v1/api/sessions/"+s.ID+"/messages", proto.SendMessageRequest{Text: text}, &tr)
		e.waitTurn(s.ID, tr.ID)
		return e.waitState(s.ID, proto.SessionIdle)
	}
	if got := follow(ps, "after restart"); got.Summary != "echo: after restart" || got.NativeSessionID != ps.NativeSessionID {
		t.Fatalf("pi resumed: %+v", got)
	}
	if got := follow(cs, "and then?"); !strings.Contains(got.Summary, "User: hello cli") || !strings.HasSuffix(got.Summary, "and then?") {
		t.Fatalf("cli follow-up: %+v", got)
	}
}

// checkProfiles covers V0.8 round 4: a profile assigned to the machine
// group plus the project's instructions reach the agent; env_deny still
// applies; an edit is a new version that the next turn uses, and the
// conversation says so.
func checkProfiles(t *testing.T, e *env, groupID, projectID string, req func(string) func(proto.AgentKind, proto.Autonomy) proto.CreateDispatchRequest) {
	t.Helper()
	if code, _ := e.doError("POST", "/v1/api/profiles", proto.CreateProfileRequest{Name: "bad",
		Body: proto.ProfileBody{Env: map[string]string{"NOT-A-NAME": "x"}}}); code != http.StatusBadRequest {
		t.Fatalf("invalid env name: %d", code)
	}
	var prof proto.AgentProfile
	e.do("POST", "/v1/api/profiles", proto.CreateProfileRequest{Name: "构建", AgentKind: fake.Kind,
		Body: proto.ProfileBody{Model: "m1", Instructions: "Use Conventional Commits.",
			Env: map[string]string{"FLEET_PROFILE_MARK": "p1", "FLEET_ADMIN_TOKEN": "leak"}}, // the second is on env_deny
		Assignments: []proto.ProfileAssignment{{Scope: proto.ScopeMachineGroup, ScopeID: groupID}}}, &prof)
	if prof.Version != 1 || len(prof.Assignments) != 1 {
		t.Fatalf("profile: %+v", prof)
	}
	instr := "Tests live in ./e2e."
	e.do("PATCH", "/v1/api/projects/"+projectID, proto.UpdateProjectRequest{Instructions: &instr}, &proto.Project{})

	var pv proto.DispatchPreview
	e.do("POST", "/v1/api/dispatches/preview", req("whoami")(fake.Kind, proto.AutonomyFullAuto), &pv)
	if len(pv.Targets) != 1 || pv.Targets[0].Profile != "构建 v1 + 项目说明" {
		t.Fatalf("preview: %+v", pv.Targets)
	}
	var resp proto.CreateDispatchResponse
	e.do("POST", "/v1/api/dispatches", req("whoami")(fake.Kind, proto.AutonomyFullAuto), &resp)
	s := e.waitState(resp.Sessions[0].ID, proto.SessionIdle)
	want := `[model=m1 instructions="Use Conventional Commits.\n\nTests live in ./e2e." mark=p1 admin_token=]`
	if !strings.HasSuffix(s.Summary, want) || s.Profile != "构建 v1 + 项目说明" {
		t.Fatalf("first turn: %q (profile %q)", s.Summary, s.Profile)
	}

	m2 := proto.ProfileBody{Model: "m2", Instructions: "Use Conventional Commits.", Env: map[string]string{"FLEET_PROFILE_MARK": "p2"}}
	var upd proto.AgentProfile
	e.do("PATCH", "/v1/api/profiles/"+prof.ID, proto.UpdateProfileRequest{Body: &m2}, &upd)
	if upd.Version != 2 {
		t.Fatalf("an edited body is a new version: %+v", upd)
	}
	var tr proto.Turn
	e.do("POST", "/v1/api/sessions/"+s.ID+"/messages", proto.SendMessageRequest{Text: "whoami again"}, &tr)
	e.waitTurn(s.ID, tr.ID)
	s = e.waitState(s.ID, proto.SessionIdle)
	if !strings.Contains(s.Summary, "[model=m2 ") || !strings.Contains(s.Summary, "mark=p2") || s.Profile != "构建 v2 + 项目说明" {
		t.Fatalf("next turn uses v2: %q (profile %q)", s.Summary, s.Profile)
	}
	var msgs []proto.EventPayload
	e.do("GET", "/v1/api/sessions/"+s.ID+"/messages", nil, &msgs)
	if !hasMessage(msgs, "使用配置档：构建 v1 + 项目说明") || !hasMessage(msgs, "配置档：构建 v1 + 项目说明 → 构建 v2 + 项目说明") {
		t.Fatalf("profile notes missing from the conversation (%d events)", len(msgs))
	}
	// Other agents are not affected by a fake-only profile; clean up so
	// later steps see the project without instructions.
	empty := ""
	e.do("PATCH", "/v1/api/projects/"+projectID, proto.UpdateProjectRequest{Instructions: &empty}, &proto.Project{})
	archived := true
	e.do("PATCH", "/v1/api/profiles/"+prof.ID, proto.UpdateProfileRequest{Archived: &archived}, &proto.AgentProfile{})
}

// checkSecretsHandoffFiles covers V0.8 round 6.
//   - A secret set on the hub and named by a profile reaches the agent's
//     environment on every turn (fresh runner and live runner), and its
//     value appears in no file the hub or the node wrote, no log, no event,
//     and not in the change feed.
//   - A handoff opens a new session that starts with the package.
//   - The file panel reads and writes inside the allowed roots only and
//     refuses credential files.
func checkSecretsHandoffFiles(t *testing.T, e *env, nodeID, groupID, work string, req func(string) func(proto.AgentKind, proto.Autonomy) proto.CreateDispatchRequest) {
	t.Helper()
	secret := "sk-fleet-test-" + proto.NewMsgID() + proto.NewMsgID()
	sum := sha256.Sum256([]byte(secret))
	want := fmt.Sprintf("[secret=%d:%x]", len(secret), sum[:4])
	e.do("PUT", "/v1/api/secrets/FLEET_TEST_SECRET", proto.SetSecretRequest{Value: secret}, &proto.Secret{})
	if code, _ := e.doError("PUT", "/v1/api/secrets/bad-name", proto.SetSecretRequest{Value: "x"}); code != http.StatusBadRequest {
		t.Fatalf("bad secret name: %d", code)
	}
	var prof proto.AgentProfile
	e.do("POST", "/v1/api/profiles", proto.CreateProfileRequest{Name: "带凭据", AgentKind: fake.Kind,
		Body:        proto.ProfileBody{Secrets: []string{"FLEET_TEST_SECRET"}},
		Assignments: []proto.ProfileAssignment{{Scope: proto.ScopeMachineGroup, ScopeID: groupID}}}, &prof)

	var resp proto.CreateDispatchResponse
	e.do("POST", "/v1/api/dispatches", req("whoami with a secret")(fake.Kind, proto.AutonomyFullAuto), &resp)
	s := e.waitState(resp.Sessions[0].ID, proto.SessionIdle)
	if !strings.Contains(s.Summary, want) {
		t.Fatalf("secret not delivered on the first turn: %q", s.Summary)
	}
	follow := func(text string) proto.Session {
		var tr proto.Turn
		e.do("POST", "/v1/api/sessions/"+s.ID+"/messages", proto.SendMessageRequest{Text: text}, &tr)
		e.waitTurn(s.ID, tr.ID)
		return e.waitState(s.ID, proto.SessionIdle)
	}
	if got := follow("whoami on the live runner"); !strings.Contains(got.Summary, want) {
		t.Fatalf("secret not delivered to the live runner: %q", got.Summary)
	}
	time.Sleep(4 * time.Second) // the runner exits; the next turn starts a new one
	if got := follow("whoami on a new runner"); !strings.Contains(got.Summary, want) {
		t.Fatalf("secret not delivered to a new runner: %q", got.Summary)
	}

	// Handoff to another agent on the same machine.
	var ho proto.CreateDispatchResponse
	e.do("POST", "/v1/api/sessions/"+s.ID+"/handoff", proto.HandoffRequest{AgentKind: fakeAuto, Instruction: "continue please",
		Autonomy: proto.AutonomyFullAuto}, &ho)
	h := e.waitState(ho.Sessions[0].ID, proto.SessionIdle)
	if h.HandoffFrom != s.ID || !strings.HasPrefix(h.Title, "交接：") || h.AgentKind != fakeAuto ||
		!strings.Contains(h.Summary, "=== HANDOFF PACKAGE") || !strings.Contains(h.Summary, "Original task:\nwhoami with a secret") ||
		!strings.Contains(h.Summary, "New instruction:\ncontinue please") {
		t.Fatalf("handoff session: %+v", h)
	}
	if code, _ := e.doError("POST", "/v1/api/sessions/"+s.ID+"/handoff", proto.HandoffRequest{Instruction: "same place"}); code != http.StatusBadRequest {
		t.Fatalf("handoff to the same machine and agent: %d", code)
	}
	// Archive the profile so later steps run without it.
	yes := true
	e.do("PATCH", "/v1/api/profiles/"+prof.ID, proto.UpdateProfileRequest{Archived: &yes}, &proto.AgentProfile{})

	// The scan: the value is nowhere on disk, in logs, events or the feed.
	var msgs []proto.EventPayload
	e.do("GET", "/v1/api/sessions/"+s.ID+"/messages", nil, &msgs)
	feed := e.raw("GET", "/v1/api/sync?after=0&limit=10000")
	snap := e.raw("GET", "/v1/api/snapshot")
	secrets := e.raw("GET", "/v1/api/secrets")
	for name, body := range map[string]string{"messages": mustJSONString(msgs), "change feed": feed, "snapshot": snap, "secret list": secrets} {
		if strings.Contains(body, secret) {
			t.Fatalf("the secret value leaked into the %s", name)
		}
	}
	if !strings.Contains(secrets, "FLEET_TEST_SECRET") {
		t.Fatalf("secret list: %s", secrets)
	}
	scanned := 0
	_ = filepath.WalkDir(e.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil // a file a runner still holds open on Windows
		}
		scanned++
		if bytes.Contains(b, []byte(secret)) {
			t.Errorf("the secret value is in %s", p)
		}
		return nil
	})
	if scanned < 10 {
		t.Fatalf("scanned only %d files", scanned)
	}

	// File panel (step-up from checkTerminals is still fresh).
	notes := filepath.Join(work, "notes-for-agents.md")
	var f proto.FsFile
	e.do("GET", "/v1/api/nodes/"+nodeID+"/files?path="+url.QueryEscape(notes), nil, &f)
	if f.Exists {
		t.Fatalf("new file: %+v", f)
	}
	e.do("PUT", "/v1/api/nodes/"+nodeID+"/files", proto.FsWriteParams{Path: notes, Content: "# 说明\n"}, &f)
	if !f.Exists || f.Content != "# 说明\n" {
		t.Fatalf("written: %+v", f)
	}
	if code, apiErr := e.doError("PUT", "/v1/api/nodes/"+nodeID+"/files", proto.FsWriteParams{Path: notes, Content: "stale"}); code != http.StatusConflict {
		t.Fatalf("write without the current mod time: %d %+v", code, apiErr)
	}
	mt := f.ModTime
	e.do("PUT", "/v1/api/nodes/"+nodeID+"/files", proto.FsWriteParams{Path: notes, Content: "# 说明 v2\n", ExpectModTime: &mt}, &f)
	if b, _ := os.ReadFile(notes); string(b) != "# 说明 v2\n" {
		t.Fatalf("file on disk: %q", b)
	}
	outside := filepath.Join(filepath.Dir(e.root), "outside-"+proto.NewMsgID()+".txt")
	for _, p := range []string{outside, filepath.Join(work, ".env"), filepath.Join(work, "deploy-token.txt")} {
		if code, apiErr := e.doError("GET", "/v1/api/nodes/"+nodeID+"/files?path="+url.QueryEscape(p), nil); code != http.StatusForbidden {
			t.Fatalf("%s must be refused: %d %+v", p, code, apiErr)
		}
	}
	os.Remove(notes)
}

func mustJSONString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// raw returns a GET response body as text.
func (e *env) raw(method, path string) string {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.url+path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

// loginFake is an agent login command: it shows a link, asks for the code
// the browser login would give, and records success in a file.
func loginFake() int {
	fmt.Println("Open this link to log in: https://login.example.test/auth?state=abc")
	fmt.Print("Paste the code here: ")
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	if strings.TrimSpace(line) != "XYZ-123" {
		fmt.Println("wrong code")
		return 2
	}
	if err := os.WriteFile(os.Getenv("AGENT_FLEET_FAKE_LOGIN_FILE"), []byte("ok"), 0o600); err != nil {
		return 3
	}
	fmt.Println("Logged in.")
	return 0
}

// checkTerminals covers V0.8 round 5: a machine without allow_terminal
// refuses a shell; a terminal needs a fresh second login; the login wizard
// runs the agent's own login command in a PTY on the node, the operator
// types the code through the console's WebSocket, and the console then
// sees the agent logged in.
func checkTerminals(t *testing.T, e *env, nodeID string, req func(proto.AgentKind, proto.Autonomy) proto.CreateDispatchRequest) {
	t.Helper()
	var n proto.Node
	e.do("GET", "/v1/api/nodes/"+nodeID, nil, &n)
	if hasCapability(n.Capabilities, proto.CapTermAttach) || !hasCapability(n.Capabilities, proto.CapAgentLogin) {
		t.Fatalf("capabilities: %v", n.Capabilities)
	}
	if code, apiErr := e.doError("POST", "/v1/api/nodes/"+nodeID+"/terminals", proto.OpenTerminalRequest{Kind: proto.TermShell}); code != http.StatusForbidden ||
		!strings.Contains(apiErr.Message, "allow_terminal") {
		t.Fatalf("shell without allow_terminal: %d %+v", code, apiErr)
	}
	if code, apiErr := e.doError("POST", "/v1/api/nodes/"+nodeID+"/terminals", proto.OpenTerminalRequest{Kind: proto.TermLogin, AgentKind: fake.Kind}); code != http.StatusForbidden ||
		apiErr.Details["reason"] != "step_up_required" {
		t.Fatalf("login without step-up: %d %+v", code, apiErr)
	}
	if code, _ := e.doError("POST", "/v1/api/step-up", proto.StepUpRequest{Token: "wrong"}); code != http.StatusForbidden {
		t.Fatalf("step-up with a wrong token: %d", code)
	}
	var su proto.StepUpResponse
	e.do("POST", "/v1/api/step-up", proto.StepUpRequest{Token: token}, &su)
	if time.Until(su.ValidUntil) < 4*time.Minute {
		t.Fatalf("step-up: %+v", su)
	}

	// The fake agent gets a login command and reports itself logged out.
	exe, _ := os.Executable()
	loginFile := filepath.Join(e.root, "fake-login.ok")
	os.Setenv("AGENT_FLEET_FAKE_LOGIN", exe)
	os.Setenv("AGENT_FLEET_FAKE_LOGIN_FILE", loginFile)
	defer os.Unsetenv("AGENT_FLEET_FAKE_LOGIN")
	var resp proto.CreateDispatchResponse
	e.do("POST", "/v1/api/dispatches", req(fake.Kind, proto.AutonomyFullAuto), &resp)
	e.waitState(resp.Sessions[0].ID, proto.SessionIdle) // the end of the turn re-detects agents
	deadline := time.Now().Add(30 * time.Second)
	for {
		e.do("GET", "/v1/api/nodes/"+nodeID, nil, &n)
		if a, _ := proto.FindAgent(n.Agents, fake.Kind); a.Path == exe {
			if a.LoggedIn == nil || *a.LoggedIn {
				t.Fatalf("fake agent before login: %+v", a)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the node never re-detected the fake agent's login command")
		}
		time.Sleep(100 * time.Millisecond)
	}

	var open proto.OpenTerminalResponse
	e.do("POST", "/v1/api/nodes/"+nodeID+"/terminals", proto.OpenTerminalRequest{Kind: proto.TermLogin, AgentKind: fake.Kind, Cols: 100, Rows: 30}, &open)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(e.url, "http") + "/v1/api/terminals/" + open.TermID + "/ws?ticket=" + url.QueryEscape(open.Ticket)
	c, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	if _, _, err := websocket.Dial(ctx, wsURL, nil); err == nil {
		t.Fatal("a terminal ticket must be single use")
	}
	type msg struct {
		Type     string `json:"type"`
		Data     string `json:"data"`
		Reason   string `json:"reason"`
		ExitCode *int   `json:"exit_code"`
	}
	var screen strings.Builder
	typed := false
	for {
		_, b, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("terminal ended early: %v\nscreen: %q", err, screen.String())
		}
		var m msg
		_ = json.Unmarshal(b, &m)
		if m.Type == "output" {
			raw, _ := base64.StdEncoding.DecodeString(m.Data)
			screen.Write(raw)
		}
		if !typed && strings.Contains(screen.String(), "Paste the code here") {
			typed = true
			in, _ := json.Marshal(map[string]string{"type": "input", "data": "XYZ-123\r"})
			if err := c.Write(ctx, websocket.MessageText, in); err != nil {
				t.Fatal(err)
			}
		}
		if m.Type == "closed" {
			if m.ExitCode == nil || *m.ExitCode != 0 || !strings.Contains(screen.String(), "login.example.test") {
				t.Fatalf("login wizard: %+v\nscreen: %q", m, screen.String())
			}
			break
		}
	}
	e.waitAgentLogin(nodeID, true)
	var runs []proto.TerminalSession
	e.do("GET", "/v1/api/terminals?node="+nodeID, nil, &runs)
	if len(runs) != 1 || runs[0].Kind != proto.TermLogin || runs[0].Recorded || runs[0].ExitCode == nil || *runs[0].ExitCode != 0 {
		t.Fatalf("terminal history (login wizards are not recorded): %+v", runs)
	}
}

func hasCapability(caps []proto.Capability, c proto.Capability) bool {
	for _, x := range caps {
		if x == c {
			return true
		}
	}
	return false
}

// waitAgentLogin waits until the node reports the fake agent's login state.
func (e *env) waitAgentLogin(nodeID string, want bool) {
	e.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		var n proto.Node
		e.do("GET", "/v1/api/nodes/"+nodeID, nil, &n)
		if a, _ := proto.FindAgent(n.Agents, fake.Kind); a.LoggedIn != nil && *a.LoggedIn == want {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	e.t.Fatalf("node %s never reported the fake agent logged_in=%v", nodeID, want)
}

// doError sends a request expected to fail and returns the status and error.
func (e *env) doError(method, path string, body any) (int, proto.APIError) {
	e.t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, e.url+path, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var er proto.ErrorResponse
	_ = json.NewDecoder(resp.Body).Decode(&er)
	return resp.StatusCode, er.Error
}

func (e *env) waitMessage(sessionID, sub string) {
	e.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		var evs []proto.EventPayload
		e.do("GET", "/v1/api/sessions/"+sessionID+"/messages?limit=1000", nil, &evs)
		for _, ev := range evs {
			var m proto.SessionMessageBody
			if ev.Kind == proto.EvtSessionMessage && json.Unmarshal(ev.Body, &m) == nil && strings.Contains(m.Text, sub) {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	e.t.Fatalf("session %s: no message containing %q", sessionID, sub)
}

func (e *env) waitTranscript(sessionID string, n int) []proto.ObservedMessage {
	e.t.Helper()
	var tr []proto.ObservedMessage
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		tr = nil
		e.do("GET", "/v1/api/sessions/"+sessionID+"/transcript", nil, &tr)
		if len(tr) >= n {
			return tr
		}
	}
	e.t.Fatalf("transcript of %s: want %d lines, have %+v", sessionID, n, tr)
	return nil
}

// checkLogin covers operator accounts (SCRAM since V0.6): a wrong password
// is refused, a proof cannot be replayed, the right one yields a bearer token that works until logout revokes it.
func checkLogin(t *testing.T, base string) {
	t.Helper()
	post := func(path, tok string, body any) (int, []byte) {
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest("POST", base+path, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, out
	}
	get := func(tok string) int {
		req, _ := http.NewRequest("GET", base+"/v1/api/snapshot", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	// SCRAM: the password itself is never sent (V0.6).
	login := func(user, pw string) (int, proto.LoginResponse, []byte, proto.LoginRequest) {
		code, body := post("/v1/api/login/challenge", "", proto.LoginChallengeRequest{Username: user, ClientNonce: "e2e-client-nonce-0001"})
		var ch proto.LoginChallenge
		if code != http.StatusOK || json.Unmarshal(body, &ch) != nil || ch.Mechanism != proto.ScramMechanism {
			t.Fatalf("challenge: %d %s", code, body)
		}
		proof, sig, err := proto.ScramProve(user, pw, ch)
		if err != nil {
			t.Fatal(err)
		}
		req := proto.LoginRequest{Username: user, ChallengeID: ch.ChallengeID, ClientProof: proto.ScramB64.EncodeToString(proof)}
		code, body = post("/v1/api/login", "", req)
		var lr proto.LoginResponse
		json.Unmarshal(body, &lr)
		return code, lr, sig, req
	}
	if code, _, _, _ := login("ops", "wrong password"); code != http.StatusUnauthorized {
		t.Fatalf("bad password: want 401, got %d", code)
	}
	if code, _, _, _ := login("nobody", "correct horse 42"); code != http.StatusUnauthorized {
		t.Fatalf("unknown user: want 401, got %d", code)
	}
	code, lr, sig, req := login("ops", "correct horse 42")
	if code != http.StatusOK || lr.Token == "" || lr.ServerSignature != proto.ScramB64.EncodeToString(sig) {
		t.Fatalf("login: %d %+v", code, lr)
	}
	// A captured proof cannot be replayed: challenges are single use.
	if c, _ := post("/v1/api/login", "", req); c != http.StatusUnauthorized {
		t.Fatalf("replayed proof: want 401, got %d", c)
	}
	if c := get(lr.Token); c != http.StatusOK {
		t.Fatalf("snapshot with login token: %d", c)
	}
	if c, _ := post("/v1/api/logout", lr.Token, nil); c != http.StatusOK {
		t.Fatalf("logout: %d", c)
	}
	if c := get(lr.Token); c != http.StatusUnauthorized {
		t.Fatalf("token after logout: want 401, got %d", c)
	}
}

func (e *env) waitObserved(native string) proto.Session {
	e.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		var list []proto.Session
		e.do("GET", "/v1/api/sessions?origin=observed", nil, &list)
		for _, s := range list {
			if s.NativeSessionID == native {
				return s
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	e.t.Fatalf("observed session %s never appeared", native)
	return proto.Session{}
}

// gitInit makes dir a repo with one commit and one untracked file; it
// reports false (and the git checks are skipped) when git is unavailable.
func gitInit(t *testing.T, dir string) bool {
	if _, err := exec.LookPath("git"); err != nil {
		return false
	}
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=e2e", "-c", "user.email=e2e@example.invalid",
		"commit", "-q", "--allow-empty", "-m", "init"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Logf("git %v: %v %s (skipping git checks)", args, err, out)
			return false
		}
	}
	return os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("hi"), 0o600) == nil
}

func (e *env) checkStreamAuth(cursor uint64) {
	t := e.t
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(e.url, "http") + "/v1/api/stream"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, resp, err := websocket.Dial(ctx, fmt.Sprintf("%s?after=0&token=%s", wsURL, token), nil); err == nil ||
		resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("?token= must be rejected: %v", err)
	}
	var tk proto.WSTicketResponse
	if code := e.do("POST", "/v1/api/ws-ticket", nil, &tk); code != http.StatusCreated || tk.Ticket == "" {
		t.Fatalf("ws-ticket: %d %+v", code, tk)
	}
	url := fmt.Sprintf("%s?after=%d&ticket=%s", wsURL, cursor-1, tk.Ticket)
	c, _, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		t.Fatalf("stream with ticket: %v", err)
	}
	_, frame, err := c.Read(ctx)
	c.CloseNow()
	var page proto.SyncResponse
	if err != nil || json.Unmarshal(frame, &page) != nil || len(page.Changes) == 0 || page.Changes[0].HubSeq != cursor {
		t.Fatalf("first frame: %v %s", err, frame)
	}
	if _, _, err := websocket.Dial(ctx, url, nil); err == nil {
		t.Fatal("a ws ticket must be single-use")
	}
	// A browser on another origin cannot ride on a ticket (CSWSH guard).
	var tk2 proto.WSTicketResponse
	e.do("POST", "/v1/api/ws-ticket", nil, &tk2)
	if _, _, err := websocket.Dial(ctx, wsURL+"?ticket="+tk2.Ticket, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{"https://evil.example"}}}); err == nil {
		t.Fatal("cross-origin WebSocket must be refused")
	}
}

func (e *env) waitTurn(sessionID, turnID string) {
	e.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		var turns []proto.Turn
		e.do("GET", "/v1/api/sessions/"+sessionID+"/turns", nil, &turns)
		for _, tr := range turns {
			if tr.ID == turnID && tr.EndedAt != nil {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	e.t.Fatalf("turn %s did not finish", turnID)
}

func (e *env) waitPresence(nodeID string, want proto.NodePresence) {
	e.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		var n proto.Node
		e.do("GET", "/v1/api/nodes/"+nodeID, nil, &n)
		if n.Presence == want {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	e.t.Fatalf("node %s never became %s", nodeID, want)
}

func (e *env) waitLoggedIn(nodeID string) {
	e.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		var n proto.Node
		e.do("GET", "/v1/api/nodes/"+nodeID, nil, &n)
		if a, _ := proto.FindAgent(n.Agents, fake.Kind); a.LoggedIn != nil && *a.LoggedIn {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	e.t.Fatalf("node %s never reported its agent as logged in", nodeID)
}

func hasMessage(evs []proto.EventPayload, text string) bool {
	for _, ev := range evs {
		if ev.Kind != proto.EvtSessionMessage {
			continue
		}
		var m proto.SessionMessageBody
		if json.Unmarshal(ev.Body, &m) == nil && m.Text == text {
			return true
		}
	}
	return false
}
