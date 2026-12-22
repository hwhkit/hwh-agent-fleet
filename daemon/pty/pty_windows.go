package pty

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// conPTY is a ConPTY session (Windows 10 1809+ / Server 2019+).
type conPTY struct {
	hpc     windows.Handle
	in      *os.File // we write: the program's input
	out     *os.File // we read: the program's output
	proc    windows.Handle
	pid     int
	once    sync.Once
	hpcOnce sync.Once
	waitErr error
	code    int
	waited  chan struct{}
}

func start(argv []string, dir string, env []string, cols, rows int) (PTY, error) {
	path, err := exec.LookPath(argv[0])
	if err != nil {
		return nil, err
	}
	var inR, inW, outR, outW windows.Handle
	if err := windows.CreatePipe(&inR, &inW, nil, 0); err != nil {
		return nil, err
	}
	if err := windows.CreatePipe(&outR, &outW, nil, 0); err != nil {
		windows.CloseHandle(inR)
		windows.CloseHandle(inW)
		return nil, err
	}
	var hpc windows.Handle
	if err := windows.CreatePseudoConsole(windows.Coord{X: int16(cols), Y: int16(rows)}, inR, outW, 0, &hpc); err != nil {
		for _, h := range []windows.Handle{inR, inW, outR, outW} {
			windows.CloseHandle(h)
		}
		return nil, err
	}
	// The pseudo console holds its own copies of these ends.
	windows.CloseHandle(inR)
	windows.CloseHandle(outW)
	p := &conPTY{hpc: hpc, in: os.NewFile(uintptr(inW), "pty-in"), out: os.NewFile(uintptr(outR), "pty-out"), waited: make(chan struct{})}

	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		p.Close()
		return nil, err
	}
	defer attrs.Delete()
	// The attribute value is the HPCON itself, not a pointer to it.
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, *(*unsafe.Pointer)(unsafe.Pointer(&hpc)), unsafe.Sizeof(hpc)); err != nil {
		p.Close()
		return nil, err
	}
	si := windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(si))
	// No inherited std handles: everything goes through the pseudo console
	// even when the daemon's own stdio are pipes or files.
	si.Flags = windows.STARTF_USESTDHANDLES

	cmdline, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(append([]string{path}, argv[1:]...)))
	if err != nil {
		p.Close()
		return nil, err
	}
	var dirp *uint16
	if dir != "" {
		if dirp, err = windows.UTF16PtrFromString(dir); err != nil {
			p.Close()
			return nil, err
		}
	}
	block := envBlock(env)
	var pi windows.ProcessInformation
	err = windows.CreateProcess(nil, cmdline, nil, nil, false,
		windows.EXTENDED_STARTUPINFO_PRESENT|windows.CREATE_UNICODE_ENVIRONMENT, &block[0], dirp, &si.StartupInfo, &pi)
	if err != nil {
		p.Close()
		return nil, err
	}
	windows.CloseHandle(pi.Thread)
	p.proc, p.pid = pi.Process, int(pi.ProcessId)
	go p.wait()
	return p, nil
}

// envBlock builds a CREATE_UNICODE_ENVIRONMENT block: "k=v\0...\0\0".
func envBlock(env []string) []uint16 {
	var b []uint16
	for _, kv := range env {
		b = append(b, utf16.Encode([]rune(kv))...)
		b = append(b, 0)
	}
	if len(b) == 0 {
		b = append(b, 0)
	}
	return append(b, 0)
}

func (p *conPTY) wait() {
	_, err := windows.WaitForSingleObject(p.proc, windows.INFINITE)
	var code uint32
	if err == nil {
		err = windows.GetExitCodeProcess(p.proc, &code)
	}
	p.code, p.waitErr = int(code), err
	close(p.waited)
	// The program is gone: closing the pseudo console ends the output
	// stream, so a reader sees EOF.
	go p.closeConsole()
}

// closeConsole closes the pseudo console once. It can block until the
// output is drained, so callers run it on its own goroutine.
func (p *conPTY) closeConsole() {
	p.hpcOnce.Do(func() { windows.ClosePseudoConsole(p.hpc) })
}

func (p *conPTY) Read(b []byte) (int, error)  { return p.out.Read(b) }
func (p *conPTY) Write(b []byte) (int, error) { return p.in.Write(b) }
func (p *conPTY) Pid() int                    { return p.pid }

func (p *conPTY) Resize(cols, rows int) error {
	return windows.ResizePseudoConsole(p.hpc, windows.Coord{X: int16(cols), Y: int16(rows)})
}

func (p *conPTY) Wait() (int, error) {
	<-p.waited
	return p.code, p.waitErr
}

// Kill stops the program's whole process tree (taskkill /T walks the
// parent-pid tree, like adapters/proc).
func (p *conPTY) Kill() error {
	if p.pid == 0 {
		return errors.New("pty: not started")
	}
	err := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(p.pid)).Run()
	if err != nil {
		err = windows.TerminateProcess(p.proc, 1)
	}
	return err
}

func (p *conPTY) Close() error {
	p.once.Do(func() {
		if p.proc != 0 {
			select {
			case <-p.waited:
			default:
				_ = p.Kill()
			}
		}
		_ = p.in.Close()
		// ClosePseudoConsole can block until the output is drained, so it
		// runs while the reader is still being closed.
		go p.closeConsole()
		_ = p.out.Close()
		if p.proc != 0 {
			go func() {
				<-p.waited
				windows.CloseHandle(p.proc)
			}()
		}
	})
	return nil
}
