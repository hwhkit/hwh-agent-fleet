// Package daemon is the node agent. It never listens on a network port and
// never writes inside project directories (docs/architecture.md §6).
package daemon

import (
	"os"
	"path/filepath"
	"runtime"

	"agentfleet/daemon/ipc"
)

const appDir = "agent-fleet"

// Paths are the only locations the daemon may write to.
type Paths struct {
	Config string // daemon.json, node.key, policy.json
	State  string // outbox/, inbox.json, sessions/<id>/, s/<short>.sock
	Data   string // worktrees/, upgrade staging
}

// DefaultPaths resolves per-OS user-level directories (docs/architecture.md §8).
//
// AGENT_FLEET_HOME overrides everything with <home>/{config,state,data}; it is
// meant for running several daemons on one machine (tests, demos).
func DefaultPaths() (Paths, error) {
	if home := os.Getenv("AGENT_FLEET_HOME"); home != "" {
		return Paths{Config: filepath.Join(home, "config"), State: filepath.Join(home, "state"),
			Data: filepath.Join(home, "data")}, nil
	}
	cfg, err := os.UserConfigDir()
	if err != nil {
		return Paths{}, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return Paths{}, err
	}
	p := Paths{Config: filepath.Join(cfg, appDir)}
	switch runtime.GOOS {
	case "windows":
		local := os.Getenv("LOCALAPPDATA")
		if local == "" {
			local = filepath.Join(home, "AppData", "Local")
		}
		p.State = filepath.Join(local, appDir, "state")
		p.Data = filepath.Join(local, appDir, "data")
	case "darwin":
		p.State = filepath.Join(p.Config, "state")
		p.Data = filepath.Join(p.Config, "data")
	default:
		state := os.Getenv("XDG_STATE_HOME")
		if state == "" {
			state = filepath.Join(home, ".local", "state")
		}
		data := os.Getenv("XDG_DATA_HOME")
		if data == "" {
			data = filepath.Join(home, ".local", "share")
		}
		p.State = filepath.Join(state, appDir)
		p.Data = filepath.Join(data, appDir)
	}
	return p, nil
}

func (p Paths) DaemonConfig() string     { return filepath.Join(p.Config, "daemon.json") }
func (p Paths) NodeKey() string          { return filepath.Join(p.Config, "node.key") }
func (p Paths) Policy() string           { return filepath.Join(p.Config, "policy.json") }
func (p Paths) Outbox() string           { return filepath.Join(p.State, "outbox") }
func (p Paths) Inbox() string            { return filepath.Join(p.State, "inbox.json") }
func (p Paths) Session(id string) string { return filepath.Join(p.State, "sessions", id) }
func (p Paths) Worktree(project, session string) string {
	return filepath.Join(p.Data, "worktrees", project, session)
}

// ControlSocket returns the runner control address (AF_UNIX path or named pipe).
func (p Paths) ControlSocket(sessionID string) string { return ipc.Address(p.State, sessionID) }

// EnsureDirs creates all directories with user-only permissions.
func (p Paths) EnsureDirs() error {
	for _, d := range []string{p.Config, p.State, p.Data, p.Outbox(),
		filepath.Join(p.State, "sessions"), filepath.Join(p.State, "s")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	return nil
}
