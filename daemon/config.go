package daemon

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"agentfleet/adapters"
	"agentfleet/daemon/runner"
	"agentfleet/proto"
)

// Config is daemon.json, written at enrollment.
type Config struct {
	HubURL       string `json:"hub_url"`
	NodeID       string `json:"node_id"`
	HeartbeatSec int    `json:"heartbeat_sec"`
	Observe      bool   `json:"observe"` // passively discover local agent sessions
}

// Policy is policy.json: local hard limits the hub cannot override (ADR D8).
type Policy struct {
	AllowedProjectRoots []string          `json:"allowed_project_roots"` // empty = any existing directory
	AllowedAgents       []proto.AgentKind `json:"allowed_agents"`        // empty = all detected
	MaxAutonomy         proto.Autonomy    `json:"max_autonomy"`          // default full_auto
	AllowTerminal       bool              `json:"allow_terminal"`        // V0.8: remote shell from the console (off by default)
	// AllowAgentLogin (V0.8): the console may run an agent's own login
	// command in a PTY (the login wizard). nil means allowed.
	AllowAgentLogin *bool `json:"allow_agent_login,omitempty"`
	// AcceptSecrets (V0.8): agent profiles may hand this node's agents
	// secrets stored on the hub (fetched online per turn, never written to
	// disk). Off by default.
	AcceptSecrets bool `json:"accept_secrets,omitempty"`
	// AllowFileEdit (V0.8): the console's file panel may read and write
	// files under allowed_project_roots and the agents' configuration
	// directories. Off by default; an explicit exception to "the daemon
	// writes only its own directories".
	AllowFileEdit bool                                  `json:"allow_file_edit,omitempty"`
	MaxConcurrent int                                   `json:"max_concurrent_sessions"` // 0 = unlimited
	AgentOptions  map[proto.AgentKind]map[string]string `json:"agent_options,omitempty"` // e.g. claude_code.full_auto_mode
	ExtraPaths    []string                              `json:"extra_paths,omitempty"`   // prepended to PATH; ~ and $VARS expand
	// EnvDeny lists environment variable names (shell globs such as "AWS_*"
	// or "*_SECRET") that runners and agents never inherit from the daemon.
	// nil means DefaultEnvDeny; an explicit [] disables filtering.
	EnvDeny []string `json:"env_deny,omitempty"`
	// Agents defines extra agents run by a registered driver (V0.8). Only
	// this local file can define a command line; the hub refers to agents
	// by kind. allowed_agents still applies to them.
	Agents []adapters.AgentSpec `json:"agents,omitempty"`
}

// DefaultEnvDeny keeps hub credentials that may sit in the same service
// environment away from agents. Agent auth variables such as
// ANTHROPIC_API_KEY are deliberately not on it.
var DefaultEnvDeny = []string{"FLEET_ADMIN_TOKEN", "AGENT_FLEET_ENROLL_TOKEN"}

// FilterEnv drops variables matching EnvDeny (case-insensitive on Windows,
// where environment names are case-insensitive).
func (p Policy) FilterEnv(env []string) []string {
	deny := p.EnvDeny
	if deny == nil {
		deny = DefaultEnvDeny
	}
	if len(deny) == 0 {
		return env
	}
	out := env[:0:0]
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if !envDenied(name, deny) {
			out = append(out, kv)
		}
	}
	return out
}

func envDenied(name string, deny []string) bool {
	n := name
	if runtime.GOOS == "windows" {
		n = strings.ToUpper(n)
	}
	for _, pat := range deny {
		if runtime.GOOS == "windows" {
			pat = strings.ToUpper(pat)
		}
		if ok, _ := path.Match(pat, n); ok {
			return true
		}
	}
	return false
}

// AgentLoginAllowed reports whether the login wizard may run here.
func (p Policy) AgentLoginAllowed() bool { return p.AllowAgentLogin == nil || *p.AllowAgentLogin }

// FilterProfile drops profile environment variables that env_deny forbids:
// a hub-side profile cannot hand agents what the node keeps from them.
func (p Policy) FilterProfile(ep *proto.EffectiveProfile) *proto.EffectiveProfile {
	if ep == nil || len(ep.Body.Env) == 0 {
		return ep
	}
	out := *ep
	out.Body.Env = map[string]string{}
	for k, v := range ep.Body.Env {
		if len(p.FilterEnv([]string{k + "=" + v})) == 1 {
			out.Body.Env[k] = v
		}
	}
	return &out
}

// PathAllowed reports whether dir is under one of the allowed roots.
func (p Policy) PathAllowed(dir string) bool {
	if len(p.AllowedProjectRoots) == 0 {
		return true
	}
	clean := filepath.Clean(dir)
	for _, root := range p.AllowedProjectRoots {
		rel, err := filepath.Rel(filepath.Clean(root), clean)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func (p Policy) AgentAllowed(k proto.AgentKind) bool {
	if len(p.AllowedAgents) == 0 {
		return true
	}
	for _, a := range p.AllowedAgents {
		if a == k {
			return true
		}
	}
	return false
}

func loadJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// writeFileAtomic writes via temp file + fsync + rename so readers never see
// partial data, even across a power loss.
func writeFileAtomic(path string, b []byte, mode os.FileMode) error {
	return runner.WriteFileAtomic(path, b, mode)
}

// ApplyExtraPaths prepends policy.extra_paths to PATH. Daemons started by
// systemd / launchd / Task Scheduler do not get the login shell's PATH, so
// agent CLIs installed under ~/.local/bin, nvm, Homebrew etc. would be
// invisible (review U-13). Runners inherit the result.
func (p Policy) ApplyExtraPaths() {
	if len(p.ExtraPaths) == 0 {
		return
	}
	cur := filepath.SplitList(os.Getenv("PATH"))
	seen := map[string]bool{}
	for _, d := range cur {
		seen[d] = true
	}
	var add []string
	for _, d := range p.ExtraPaths {
		d = os.ExpandEnv(d)
		if strings.HasPrefix(d, "~") {
			if home, err := os.UserHomeDir(); err == nil {
				d = filepath.Join(home, d[1:])
			}
		}
		if d != "" && !seen[d] {
			seen[d] = true
			add = append(add, d)
		}
	}
	if len(add) > 0 {
		_ = os.Setenv("PATH", strings.Join(append(add, cur...), string(os.PathListSeparator)))
	}
}

func LoadConfig(p Paths) (Config, error) {
	var c Config
	err := loadJSON(p.DaemonConfig(), &c)
	if c.HeartbeatSec <= 0 {
		c.HeartbeatSec = proto.DefaultHeartbeatSec
	}
	return c, err
}

func LoadPolicy(p Paths) (Policy, error) {
	pol := Policy{MaxAutonomy: proto.AutonomyFullAuto}
	err := loadJSON(p.Policy(), &pol)
	if errors.Is(err, os.ErrNotExist) {
		return pol, nil
	}
	return pol, err
}

// Identity is the node's Ed25519 key.
type Identity struct{ priv ed25519.PrivateKey }

// LoadOrCreateIdentity reads node.key or creates one (0600).
func LoadOrCreateIdentity(p Paths) (*Identity, error) {
	if b, err := os.ReadFile(p.NodeKey()); err == nil {
		seed, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(string(b)))
		if err != nil || len(seed) != ed25519.SeedSize {
			return nil, errors.New("node.key is corrupt")
		}
		return &Identity{priv: ed25519.NewKeyFromSeed(seed)}, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	enc := base64.RawURLEncoding.EncodeToString(priv.Seed())
	if err := writeFileAtomic(p.NodeKey(), []byte(enc), 0o600); err != nil {
		return nil, err
	}
	return &Identity{priv: priv}, nil
}

func (i *Identity) PublicKey() string {
	return base64.RawURLEncoding.EncodeToString(i.priv.Public().(ed25519.PublicKey))
}

// SignChallenge produces hello.auth.sig (protocol.md §3).
func (i *Identity) SignChallenge(nonce, nodeID string, hubTime time.Time) string {
	return base64.RawURLEncoding.EncodeToString(ed25519.Sign(i.priv, proto.AuthSigningPayload(nonce, nodeID, hubTime)))
}
