package daemon

import (
	"fmt"
	"os"
	"sync"
)

// RotatingFile is an append-only log file that rotates by size:
// path -> path.1 -> ... -> path.<keep>, the oldest being dropped.
type RotatingFile struct {
	mu     sync.Mutex
	path   string
	max    int64
	keep   int
	f      *os.File
	size   int64
	closed bool
}

// OpenRotatingFile opens (appends to) path, rotating once it exceeds
// maxBytes and keeping up to keep old files.
func OpenRotatingFile(path string, maxBytes int64, keep int) (*RotatingFile, error) {
	r := &RotatingFile{path: path, max: maxBytes, keep: keep}
	if err := r.open(); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *RotatingFile) open() error {
	f, err := os.OpenFile(r.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	r.f, r.size = f, 0
	if fi, err := f.Stat(); err == nil {
		r.size = fi.Size()
	}
	return nil
}

func (r *RotatingFile) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		if r.closed {
			return 0, os.ErrClosed
		}
		if err := r.open(); err != nil {
			return 0, err
		}
	}
	if r.max > 0 && r.size > 0 && r.size+int64(len(p)) > r.max {
		r.rotate()
		if r.f == nil {
			return 0, fmt.Errorf("reopen %s after rotation failed", r.path)
		}
	}
	n, err := r.f.Write(p)
	r.size += int64(n)
	return n, err
}

// rotate shifts the old files. If renaming fails (Windows: another process
// holds the file) logging simply continues in the current file.
func (r *RotatingFile) rotate() {
	r.f.Close()
	if r.keep <= 0 {
		_ = os.Remove(r.path)
	} else {
		_ = os.Remove(fmt.Sprintf("%s.%d", r.path, r.keep))
		for i := r.keep - 1; i >= 1; i-- {
			_ = os.Rename(fmt.Sprintf("%s.%d", r.path, i), fmt.Sprintf("%s.%d", r.path, i+1))
		}
		_ = os.Rename(r.path, r.path+".1")
	}
	if err := r.open(); err != nil {
		r.f = nil
		return
	}
	if r.size >= r.max {
		r.size = 0 // rename failed: try again after another max bytes, not on every write
	}
}

func (r *RotatingFile) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	if r.f == nil {
		return nil
	}
	err := r.f.Close()
	r.f = nil
	return err
}
