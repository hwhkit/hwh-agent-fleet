package pty

import (
	"bytes"
	"io"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// collect reads p into a buffer until it ends.
type collector struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (c *collector) run(r io.Reader) {
	buf := make([]byte, 4096)
	for {
		n, err := r.Read(buf)
		c.mu.Lock()
		c.b.Write(buf[:n])
		c.mu.Unlock()
		if err != nil {
			return
		}
	}
}

func (c *collector) waitFor(t *testing.T, s string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		ok := strings.Contains(c.b.String(), s)
		c.mu.Unlock()
		if ok {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	t.Fatalf("no %q in output:\n%q", s, c.b.String())
}

func shell() ([]string, string) {
	if runtime.GOOS == "windows" {
		return []string{"cmd.exe", "/q", "/k"}, "\r"
	}
	return []string{"sh"}, "\n"
}

func TestInteractive(t *testing.T) {
	argv, nl := shell()
	p, err := Start(argv, t.TempDir(), os.Environ(), 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	var c collector
	go c.run(p)
	if err := p.Resize(120, 40); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(p, "echo typed-"+"x42"+nl); err != nil {
		t.Fatal(err)
	}
	c.waitFor(t, "typed-x42")
	io.WriteString(p, "exit 3"+nl)
	done := make(chan int, 1)
	go func() { code, _ := p.Wait(); done <- code }()
	select {
	case code := <-done:
		if code != 3 {
			t.Fatalf("exit code %d, want 3", code)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("shell did not exit")
	}
}

func TestKill(t *testing.T) {
	argv := []string{"sh", "-c", "sleep 60"}
	if runtime.GOOS == "windows" {
		argv = []string{"cmd.exe", "/c", "ping -n 60 127.0.0.1 > nul"}
	}
	p, err := Start(argv, "", os.Environ(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	go (&collector{}).run(p)
	time.Sleep(300 * time.Millisecond)
	if err := p.Kill(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { p.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("killed program did not exit")
	}
	p.Close()
}
