// Package ipc is the local daemon<->runner control channel. It never opens a
// network port: AF_UNIX sockets on Linux/macOS, named pipes on Windows
// (AF_UNIX on Windows proved unreliable: connects fail and socket files cannot
// be removed on some builds).
package ipc

import (
	"crypto/sha256"
	"encoding/hex"
	"net"
	"time"
)

// Address returns the control address for a session. stateDir namespaces it
// so several daemons on one machine never collide.
func Address(stateDir, sessionID string) string { return address(stateDir, sessionID) }

// Listen serves on addr, replacing a stale endpoint if one is left over.
func Listen(addr string) (net.Listener, error) { return listen(addr) }

// Dial connects to addr.
func Dial(addr string, timeout time.Duration) (net.Conn, error) { return dial(addr, timeout) }

// Cleanup removes a leftover endpoint after the listener closed.
func Cleanup(addr string) { cleanup(addr) }

func shortHash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:6])
}
