//go:build unix

package ptyproc

import (
	"errors"
	"os"
	"os/exec"
	"sync"
	"syscall"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

type unixProc struct {
	cmd    *exec.Cmd
	master *os.File
	fd     int
	exited chan struct{}
	code   int

	mu     sync.Mutex
	groups []int // process groups targeted by Hangup
}

// Start runs opts.Argv in a new session whose controlling terminal is a fresh PTY.
// Go resets caught signals to their defaults on exec and the daemon ignores
// none, so Ctrl+C, SIGHUP and SIGPIPE work normally for the programs in the tab.
func Start(opts Options) (Process, error) {
	opts.normalize()
	cmd := exec.Command(lookPath(opts.Argv[0], opts.Env))
	cmd.Args = opts.Argv
	cmd.Env = opts.Env
	cmd.Dir = opts.Dir
	master, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: uint16(opts.Rows), Cols: uint16(opts.Cols)})
	if err != nil {
		return nil, err
	}
	p := &unixProc{cmd: cmd, master: master, fd: int(master.Fd()), exited: make(chan struct{})}
	go func() {
		err := cmd.Wait()
		p.code = 0
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
				p.code = -int(ws.Signal())
			} else {
				p.code = ee.ExitCode()
			}
		} else if err != nil {
			p.code = -1
		}
		close(p.exited)
	}()
	return p, nil
}

func (p *unixProc) Read(b []byte) (int, error) {
	n, err := p.master.Read(b)
	if err != nil && errors.Is(err, syscall.EIO) {
		// Linux: EIO once every process closed the terminal = end of output.
		return n, errors.New("EOF")
	}
	return n, err
}

func (p *unixProc) Write(b []byte) (int, error) { return p.master.Write(b) }

func (p *unixProc) Resize(rows, cols int) error {
	return pty.Setsize(p.master, &pty.Winsize{Rows: uint16(max(1, rows)), Cols: uint16(max(1, cols))})
}

func (p *unixProc) foreground() int {
	pg, err := unix.IoctlGetInt(p.fd, unix.TIOCGPGRP)
	if err != nil {
		return 0
	}
	return pg
}

func (p *unixProc) Nudge(rows, cols int) {
	_ = p.Resize(rows, max(1, cols-1))
	_ = p.Resize(rows, cols)
	if pg := p.foreground(); pg > 0 {
		_ = unix.Kill(-pg, unix.SIGWINCH)
	}
}

func (p *unixProc) Pid() int { return p.cmd.Process.Pid }

func (p *unixProc) Foreground() int {
	if pg := p.foreground(); pg > 0 && pg != p.Pid() {
		return pg
	}
	return 0
}

func (p *unixProc) Hangup() {
	groups := []int{p.Pid()} // the shell leads its own session/group
	if pg := p.foreground(); pg > 0 && pg != p.Pid() {
		groups = append(groups, pg)
	}
	p.mu.Lock()
	p.groups = groups
	p.mu.Unlock()
	for _, g := range groups {
		_ = unix.Kill(-g, unix.SIGHUP)
		_ = unix.Kill(-g, unix.SIGCONT)
	}
}

func (p *unixProc) alive() []int {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []int
	for _, g := range p.groups {
		if unix.Kill(-g, 0) == nil {
			out = append(out, g)
		}
	}
	return out
}

func (p *unixProc) Gone() bool { return len(p.alive()) == 0 }

func (p *unixProc) ForceKill() {
	for _, g := range p.alive() {
		_ = unix.Kill(-g, unix.SIGKILL)
	}
}

func (p *unixProc) Exited() <-chan struct{} { return p.exited }
func (p *unixProc) ExitCode() int           { return p.code }
func (p *unixProc) Close() error            { return p.master.Close() }
