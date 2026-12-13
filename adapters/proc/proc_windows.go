//go:build windows

package proc

import (
	"os/exec"
	"strconv"
	"syscall"
)

func prepare(*exec.Cmd) {}

// taskkill /T walks the parent-pid tree, which covers what agents spawn
// (cmd.exe, node, python, ...). It ships with every supported Windows.
func killTree(cmd *exec.Cmd) error {
	k := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
	k.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
	if err := k.Run(); err != nil {
		return cmd.Process.Kill()
	}
	return nil
}
