//go:build windows

package ipc

import (
	"net"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

func address(stateDir, sessionID string) string {
	return `\\.\pipe\agent-fleet-` + shortHash(stateDir) + "-" + sessionID
}

// listen creates a named pipe that only the current user and SYSTEM can open.
func listen(addr string) (net.Listener, error) {
	sddl := "D:P(A;;GA;;;SY)"
	if tok := windows.GetCurrentProcessToken(); tok != 0 {
		if u, err := tok.GetTokenUser(); err == nil {
			sddl += "(A;;GA;;;" + u.User.Sid.String() + ")"
		}
	}
	return winio.ListenPipe(addr, &winio.PipeConfig{SecurityDescriptor: sddl, InputBufferSize: 64 << 10, OutputBufferSize: 64 << 10})
}

func dial(addr string, timeout time.Duration) (net.Conn, error) {
	return winio.DialPipe(addr, &timeout)
}

func cleanup(string) {} // pipes vanish with their last handle
