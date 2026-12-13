//go:build !windows

package ipc

import (
	"net"
	"os"
	"path/filepath"
	"time"
)

// address keeps the path short (< 100 bytes; macOS limit is 104).
func address(stateDir, sessionID string) string {
	short := sessionID
	if len(short) > 12 {
		short = short[len(short)-12:]
	}
	return filepath.Join(stateDir, "s", short+".sock")
}

func listen(addr string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(addr), 0o700); err != nil {
		return nil, err
	}
	_ = os.Remove(addr)
	ln, err := net.Listen("unix", addr)
	if err != nil {
		return nil, err
	}
	_ = os.Chmod(addr, 0o600)
	return ln, nil
}

func dial(addr string, timeout time.Duration) (net.Conn, error) {
	return net.DialTimeout("unix", addr, timeout)
}

func cleanup(addr string) { _ = os.Remove(addr) }
