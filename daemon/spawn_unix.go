//go:build !windows

package daemon

import (
	"os/exec"
	"syscall"
)

// startDetached starts cmd in its own session so it survives the daemon
// (and the daemon's process group / controlling terminal).
func startDetached(cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd.Start()
}
