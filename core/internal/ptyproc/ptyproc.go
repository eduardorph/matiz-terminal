// Package ptyproc starts a program attached to a pseudo-terminal:
// a Unix PTY on Linux/macOS and ConPTY on Windows.
package ptyproc

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Process is a program running in a pseudo-terminal.
type Process interface {
	// Read returns terminal output; io.EOF (or any error) once the terminal is gone.
	Read(p []byte) (int, error)
	// Write sends keyboard input.
	Write(p []byte) (int, error)
	Resize(rows, cols int) error
	// Nudge forces full-screen programs to redraw (resize jiggle + SIGWINCH).
	Nudge(rows, cols int)
	Pid() int
	// Foreground is the terminal's foreground process group leader, or 0
	// when it is the shell itself (or unknown, e.g. on Windows).
	Foreground() int
	// Hangup asks the program and the terminal's foreground job to exit,
	// like a terminal does when a tab is closed.
	Hangup()
	// Gone reports whether everything Hangup targeted has exited.
	Gone() bool
	// ForceKill kills whatever Hangup targeted that is still alive.
	ForceKill()
	// Exited is closed when the main process exits; ExitCode is valid after that.
	Exited() <-chan struct{}
	// ExitCode follows Python's os.waitstatus_to_exitcode: -signal when killed.
	ExitCode() int
	// Close releases the terminal.
	Close() error
}

// Options for Start.
type Options struct {
	Argv []string
	Env  []string // "K=V"; empty → the daemon's environment
	Dir  string
	Rows int
	Cols int
}

func (o *Options) normalize() {
	if len(o.Env) == 0 {
		o.Env = os.Environ()
	}
	if runtime.GOOS != "windows" && lookupEnv(o.Env, "TERM") == "" {
		o.Env = append(o.Env, "TERM=xterm-256color")
	}
	if st, err := os.Stat(o.Dir); o.Dir == "" || err != nil || !st.IsDir() {
		o.Dir, _ = os.UserHomeDir()
	}
	if o.Rows < 1 {
		o.Rows = 1
	}
	if o.Cols < 1 {
		o.Cols = 1
	}
}

func lookupEnv(env []string, key string) string {
	for i := len(env) - 1; i >= 0; i-- {
		k, v, ok := strings.Cut(env[i], "=")
		if ok && (k == key || runtime.GOOS == "windows" && strings.EqualFold(k, key)) {
			return v
		}
	}
	return ""
}

// lookPath resolves name using the PATH of the child's environment (like execvpe).
func lookPath(name string, env []string) string {
	if strings.ContainsAny(name, `/\`) {
		return name
	}
	exts := []string{""}
	if runtime.GOOS == "windows" {
		if filepath.Ext(name) == "" {
			exts = strings.Split(strings.ToLower(lookupEnv(env, "PATHEXT")), ";")
			if len(exts) == 1 && exts[0] == "" {
				exts = []string{".com", ".exe", ".bat", ".cmd"}
			}
		}
	}
	path := lookupEnv(env, "PATH")
	if path == "" {
		path = os.Getenv("PATH")
	}
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			dir = "."
		}
		for _, ext := range exts {
			p := filepath.Join(dir, name+ext)
			if st, err := os.Stat(p); err == nil && !st.IsDir() && (runtime.GOOS == "windows" || st.Mode()&0o111 != 0) {
				return p
			}
		}
	}
	return name
}
