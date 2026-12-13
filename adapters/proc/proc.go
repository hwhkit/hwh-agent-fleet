// Package proc gives adapters process-tree semantics for agent CLIs: an
// interrupt must also stop the shells, test runners and dev servers the agent
// spawned, not only the top-level process (review U-06).
package proc

import "os/exec"

// Prepare configures cmd so that KillTree can reach every descendant. For a
// cmd built with exec.CommandContext it also makes cancellation kill the
// whole tree (pass withContext=true). Call before cmd.Start.
func Prepare(cmd *exec.Cmd, withContext bool) {
	prepare(cmd)
	if withContext {
		cmd.Cancel = func() error { return KillTree(cmd) }
	}
}

// KillTree forcibly terminates cmd's process and its descendants.
func KillTree(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return killTree(cmd)
}
