package daemon

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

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
	AllowedProjectRoots []string                              `json:"allowed_project_roots"` // empty = any existing directory
	AllowedAgents       []proto.AgentKind                     `json:"allowed_agents"`        // empty = all detected
	MaxAutonomy         proto.Autonomy                        `json:"max_autonomy"`          // default full_auto
	AllowTerminal       bool                                  `json:"allow_terminal"`
	MaxConcurrent       int                                   `json:"max_concurrent_sessions"` // 0 = unlimited
	AgentOptions        map[proto.AgentKind]map[string]string `json:"agent_options,omitempty"` // e.g. claude_code.full_auto_mode
	ExtraPaths          []string                              `json:"extra_paths,omitempty"`   // prepended to PATH; ~ and $VARS expand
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
	if c.HeartbeatSec == 0 {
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
