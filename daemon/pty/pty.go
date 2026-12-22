// Package pty runs a program in a pseudo terminal (V0.8 design §5.4): the
// login wizard and the remote terminal. Windows uses ConPTY, Linux and
// macOS /dev/ptmx; no CGO, so all three still cross-compile statically.
package pty

import (
	"errors"
	"io"
)

// ErrUnsupported is returned on platforms without a PTY implementation.
var ErrUnsupported = errors.New("pty: not supported on this platform")

// PTY is a running program attached to a pseudo terminal. Read returns the
// terminal's output (with escape sequences), Write types into it.
type PTY interface {
	io.Reader
	io.Writer
	// Resize changes the terminal size in character cells.
	Resize(cols, rows int) error
	// Wait blocks until the program exits and returns its exit code.
	Wait() (int, error)
	// Kill stops the program and everything it started.
	Kill() error
	// Close releases the terminal; Read then returns an error.
	Close() error
	Pid() int
}

// Start runs argv in a new pseudo terminal of cols x rows cells. env is
// the complete environment ("KEY=VALUE").
func Start(argv []string, dir string, env []string, cols, rows int) (PTY, error) {
	if len(argv) == 0 {
		return nil, errors.New("pty: empty command")
	}
	if cols <= 0 {
		cols = 100
	}
	if rows <= 0 {
		rows = 30
	}
	return start(argv, dir, env, cols, rows)
}
