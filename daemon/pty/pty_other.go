//go:build !linux && !darwin && !windows

package pty

func start([]string, string, []string, int, int) (PTY, error) { return nil, ErrUnsupported }
