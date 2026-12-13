//go:build windows

package daemon

import (
	"os/exec"
	"syscall"
)

const (
	detachedProcess        = 0x00000008
	createNewProcessGroup  = 0x00000200
	createBreakawayFromJob = 0x01000000
	createNoWindow         = 0x08000000
)

// startDetached starts cmd outside the daemon's console and process group.
// It first tries to break away from the daemon's job object (so a service
// manager killing the daemon's job does not take runners with it); if the job
// forbids breakaway, it falls back to a plain detached start.
func startDetached(cmd *exec.Cmd) error {
	base := uint32(detachedProcess | createNewProcessGroup | createNoWindow)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: base | createBreakawayFromJob, HideWindow: true}
	if err := cmd.Start(); err == nil {
		return nil
	}
	retry := exec.Command(cmd.Path, cmd.Args[1:]...)
	retry.Dir, retry.Env = cmd.Dir, cmd.Env
	retry.Stdin, retry.Stdout, retry.Stderr = cmd.Stdin, cmd.Stdout, cmd.Stderr
	retry.SysProcAttr = &syscall.SysProcAttr{CreationFlags: base, HideWindow: true}
	if err := retry.Start(); err != nil {
		return err
	}
	*cmd = *retry //nolint:govet // hand the started process back to the caller
	return nil
}
