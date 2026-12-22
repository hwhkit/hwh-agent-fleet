package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"agentfleet/proto"
)

// RPC on the hub link (V0.8): the node asks the hub for secrets
// (secret.fetch) and serves the console's file panel (fs.read / fs.write).

// call sends rpc.req to the hub and waits for its rpc.res.
func (d *Daemon) call(ctx context.Context, method proto.RPCMethod, params, result any) error {
	l := d.link.Load()
	if l == nil {
		return &proto.APIError{Code: proto.ErrNodeOffline, Message: "not connected to the hub"}
	}
	p, err := json.Marshal(params)
	if err != nil {
		return err
	}
	env, err := proto.NewEnvelope(proto.MsgRPCReq, proto.RPCRequest{Method: method, Params: p})
	if err != nil {
		return err
	}
	env.Corr = env.ID
	ch := l.rpc.Add(env.Corr)
	if err := l.sendEnv(ctx, env); err != nil {
		l.rpc.Drop(env.Corr)
		return &proto.APIError{Code: proto.ErrNodeOffline, Message: err.Error()}
	}
	ctx, cancel := context.WithTimeout(ctx, proto.RPCTimeout)
	defer cancel()
	select {
	case res := <-ch:
		if res.Error != nil {
			return res.Error
		}
		if result != nil && len(res.Result) > 0 {
			return json.Unmarshal(res.Result, result)
		}
		return nil
	case <-ctx.Done():
		l.rpc.Drop(env.Corr)
		return &proto.APIError{Code: proto.ErrNodeOffline, Message: "the hub did not answer in time"}
	}
}

// fetchSecrets gets the values a turn's profile names. Nothing is written
// anywhere: the caller hands them to the runner in memory or in its
// process environment.
func (d *Daemon) fetchSecrets(sessionID string, p *proto.EffectiveProfile) (map[string]string, error) {
	if p == nil || len(p.Body.Secrets) == 0 {
		return nil, nil
	}
	if !d.policy.AcceptSecrets {
		return nil, &proto.APIError{Code: proto.ErrPolicyDenied, Message: fmt.Sprintf(
			"the agent profile needs secrets (%s) but this machine does not accept them (accept_secrets in policy.json)", strings.Join(p.Body.Secrets, ", "))}
	}
	var res proto.SecretFetchResult
	if err := d.call(context.Background(), proto.RPCSecretFetch, proto.SecretFetchParams{SessionID: sessionID, Names: p.Body.Secrets}, &res); err != nil {
		return nil, err
	}
	return res.Values, nil
}

func (l *link) serveRPC(ctx context.Context, env proto.Envelope) {
	var req proto.RPCRequest
	var res proto.RPCResponse
	if err := env.Decode(&req); err != nil {
		res.Error = &proto.APIError{Code: proto.ErrBadRequest, Message: err.Error()}
	} else {
		v, err := l.d.serveRPC(req)
		if err != nil {
			var ae *proto.APIError
			if !errors.As(err, &ae) {
				ae = &proto.APIError{Code: proto.ErrInternal, Message: err.Error()}
			}
			res.Error = ae
		} else if b, err := json.Marshal(v); err == nil {
			res.Result = b
		}
	}
	out, err := proto.NewEnvelope(proto.MsgRPCRes, res)
	if err != nil {
		return
	}
	out.Corr = env.Corr
	_ = l.sendEnv(ctx, out)
}

func (d *Daemon) serveRPC(req proto.RPCRequest) (any, error) {
	switch req.Method {
	case proto.RPCFsRead:
		var p proto.FsReadParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, &proto.APIError{Code: proto.ErrBadRequest, Message: err.Error()}
		}
		return d.fsRead(p.Path)
	case proto.RPCFsWrite:
		var p proto.FsWriteParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, &proto.APIError{Code: proto.ErrBadRequest, Message: err.Error()}
		}
		return d.fsWrite(p)
	}
	return nil, &proto.APIError{Code: proto.ErrUnsupported, Message: fmt.Sprintf("unknown rpc method %q", req.Method)}
}

// ---------------------------------------------------------------- file panel

// agentConfigPaths are the agents' own configuration locations the file
// panel may open (besides allowed_project_roots).
var agentConfigPaths = []string{"~/.claude", "~/.claude.json", "~/.codex", "~/.gemini", "~/.qwen", "~/.config/opencode",
	"~/.config/goose", "~/.pi", "~/.aider.conf.yml"}

// credentialName matches files the file panel never opens: the daemon does
// not read agents' credentials (CLAUDE.md), with or without the panel.
func credentialName(base string) bool {
	b := strings.ToLower(base)
	switch b {
	case ".credentials.json", "credentials.json", "auth.json", "oauth_creds.json", "google_accounts.json":
		return true
	}
	for _, s := range []string{"credential", "token", "secret", "password"} {
		if strings.Contains(b, s) {
			return true
		}
	}
	return strings.HasPrefix(b, ".env") || strings.HasSuffix(b, ".pem") || strings.HasSuffix(b, ".key")
}

func fsErr(code proto.ErrorCode, format string, a ...any) error {
	return &proto.APIError{Code: code, Message: fmt.Sprintf(format, a...)}
}

// fsRoots lists where the file panel may go.
func (d *Daemon) fsRoots() []string {
	home, _ := os.UserHomeDir()
	var out []string
	for _, r := range d.policy.AllowedProjectRoots {
		out = append(out, filepath.Clean(r))
	}
	for _, p := range agentConfigPaths {
		if home != "" {
			out = append(out, filepath.Join(home, filepath.FromSlash(strings.TrimPrefix(p, "~/"))))
		}
	}
	return out
}

// fsCheck resolves path and refuses anything outside the roots, through a
// symlink included, or credential-like.
func (d *Daemon) fsCheck(path string) (string, error) {
	if !d.policy.AllowFileEdit {
		return "", fsErr(proto.ErrPolicyDenied, "this machine does not allow the file panel (allow_file_edit in policy.json)")
	}
	if path == "" || !filepath.IsAbs(path) {
		return "", fsErr(proto.ErrBadRequest, "an absolute path is required")
	}
	clean := filepath.Clean(path)
	if credentialName(filepath.Base(clean)) {
		return "", fsErr(proto.ErrPolicyDenied, "%s looks like a credential file; the daemon never opens those", filepath.Base(clean))
	}
	// Resolve symlinks of the file (or, for a new file, of its directory).
	real := clean
	if r, err := filepath.EvalSymlinks(clean); err == nil {
		real = r
	} else if r, err := filepath.EvalSymlinks(filepath.Dir(clean)); err == nil {
		real = filepath.Join(r, filepath.Base(clean))
	} else {
		return "", fsErr(proto.ErrNotFound, "%s: the directory does not exist", filepath.Dir(clean))
	}
	for _, root := range d.fsRoots() {
		rr := root
		if r, err := filepath.EvalSymlinks(root); err == nil {
			rr = r
		}
		if within(rr, real) {
			return real, nil
		}
	}
	return "", fsErr(proto.ErrPolicyDenied, "%s is outside the directories the file panel may open (allowed_project_roots and the agents' configuration directories)", clean)
}

func within(root, p string) bool {
	if runtime.GOOS == "windows" {
		root, p = strings.ToLower(root), strings.ToLower(p)
	}
	if root == p {
		return true
	}
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func (d *Daemon) fsRead(path string) (proto.FsFile, error) {
	real, err := d.fsCheck(path)
	if err != nil {
		return proto.FsFile{}, err
	}
	out := proto.FsFile{Path: path}
	fi, err := os.Stat(real)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil // a new file the panel may create
	} else if err != nil {
		return out, err
	}
	if fi.IsDir() {
		return out, fsErr(proto.ErrBadRequest, "%s is a directory", path)
	}
	if fi.Size() > proto.MaxFsFileBytes {
		return out, fsErr(proto.ErrBadRequest, "%s is larger than %d KiB", path, proto.MaxFsFileBytes>>10)
	}
	b, err := os.ReadFile(real)
	if err != nil {
		return out, err
	}
	if bytes.IndexByte(b, 0) >= 0 || !utf8.Valid(b) {
		return out, fsErr(proto.ErrBadRequest, "%s is not a text file", path)
	}
	out.Content, out.Size, out.ModTime, out.Exists = string(b), fi.Size(), fi.ModTime().UTC(), true
	return out, nil
}

func (d *Daemon) fsWrite(p proto.FsWriteParams) (proto.FsFile, error) {
	real, err := d.fsCheck(p.Path)
	if err != nil {
		return proto.FsFile{}, err
	}
	if len(p.Content) > proto.MaxFsFileBytes {
		return proto.FsFile{}, fsErr(proto.ErrBadRequest, "content is larger than %d KiB", proto.MaxFsFileBytes>>10)
	}
	mode := os.FileMode(0o644)
	fi, err := os.Stat(real)
	switch {
	case err == nil:
		if fi.IsDir() {
			return proto.FsFile{}, fsErr(proto.ErrBadRequest, "%s is a directory", p.Path)
		}
		if p.ExpectModTime == nil || !fi.ModTime().UTC().Truncate(time.Millisecond).Equal(p.ExpectModTime.UTC().Truncate(time.Millisecond)) {
			return proto.FsFile{}, fsErr(proto.ErrConflict, "%s changed on the machine since it was opened; reload it first", p.Path)
		}
		mode = fi.Mode().Perm()
	case errors.Is(err, os.ErrNotExist):
		if p.ExpectModTime != nil {
			return proto.FsFile{}, fsErr(proto.ErrConflict, "%s was deleted on the machine since it was opened", p.Path)
		}
	default:
		return proto.FsFile{}, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(real), ".fleet-edit-*")
	if err != nil {
		return proto.FsFile{}, err
	}
	_, werr := tmp.WriteString(p.Content)
	cerr := tmp.Close()
	if werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp.Name(), mode)
	}
	if werr == nil {
		werr = os.Rename(tmp.Name(), real)
	}
	if werr != nil {
		os.Remove(tmp.Name())
		return proto.FsFile{}, werr
	}
	d.log.Info("file panel wrote a file", "path", real, "bytes", len(p.Content))
	return d.fsRead(p.Path)
}

// sortedKeys is used by callers that log secret names (never values).
func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
