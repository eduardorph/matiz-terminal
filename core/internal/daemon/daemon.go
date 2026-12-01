// Package daemon keeps the shells alive when the Matiz window closes.
//
// Each pane is a session with its own pseudo-terminal. The daemon keeps the
// most recent output bytes of each session to replay them when the window
// reconnects. It exits on its own when there are no sessions or clients left.
// Port of matiz/daemon.py; the wire protocol is the same.
package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"

	"matiz/core/internal/limits"
	"matiz/core/internal/protocol"
	"matiz/core/internal/ptyproc"
)

var (
	BufferBytes      = envInt("MATIZ_BUFFER_BYTES", 4*1024*1024)
	IdleExit         = 5 * time.Second // no sessions or clients for this long → exit
	ClientMaxPending = 32 * 1024 * 1024
	KillGrace        = 3 * time.Second // SIGHUP → SIGKILL
)

func envInt(name string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil && n > 0 {
		return n
	}
	return def
}

type Daemon struct {
	path string

	mu       sync.Mutex
	sessions map[string]*session
	clients  map[*client]struct{}
	pending  map[ptyproc.Process]time.Time // hung up, waiting to die (deadline for SIGKILL)
	stopping bool
}

type session struct {
	id        string
	proc      ptyproc.Process
	buf       []byte // most recent output (up to 2×BufferBytes before trimming)
	truncated bool
	clients   map[*client]struct{}
	rows      int
	cols      int
	input     chan []byte
	done      chan struct{}
	osc       cwdTracker
}

// ---------- sessions ----------

func (d *Daemon) startSession(id string, req *openReq) (*session, error) {
	argv := req.Argv
	if len(argv) == 0 {
		argv = []string{defaultShell()}
	}
	rows, cols := orDefault(req.Rows, 24), orDefault(req.Cols, 80)
	p, err := ptyproc.Start(ptyproc.Options{Argv: argv, Env: req.Env, Dir: req.Cwd, Rows: rows, Cols: cols})
	if err != nil {
		return nil, err
	}
	s := &session{
		id: id, proc: p, clients: map[*client]struct{}{}, rows: rows, cols: cols,
		input: make(chan []byte, 256), done: make(chan struct{}),
	}
	go s.writeLoop()
	return s, nil
}

func defaultShell() string {
	if runtime.GOOS == "windows" {
		return "powershell.exe"
	}
	if sh := os.Getenv("SHELL"); sh != "" {
		return sh
	}
	return "/bin/bash"
}

func orDefault(v, def int) int {
	if v <= 0 {
		return def
	}
	return v
}

func (s *session) writeLoop() {
	for {
		select {
		case data := <-s.input:
			if _, err := s.proc.Write(data); err != nil {
				return
			}
		case <-s.done:
			return
		}
	}
}

// readLoop runs once the session is registered; it ends when the terminal closes.
func (d *Daemon) readLoop(s *session) {
	buf := make([]byte, 65536)
	for {
		n, err := s.proc.Read(buf)
		if n > 0 {
			data := append([]byte(nil), buf[:n]...)
			d.mu.Lock()
			s.buf = append(s.buf, data...)
			s.osc.feed(data)
			if len(s.buf) > 2*BufferBytes {
				s.buf = append([]byte(nil), s.buf[len(s.buf)-BufferBytes:]...)
				s.truncated = true
			}
			msg := protocol.Frame('O', data)
			for c := range s.clients {
				c.send(msg)
			}
			d.mu.Unlock()
		}
		if err != nil {
			d.finish(s)
			return
		}
	}
}

func (s *session) replay() []byte {
	data := s.buf
	trunc := s.truncated
	if len(data) > BufferBytes {
		data, trunc = data[len(data)-BufferBytes:], true
	}
	if trunc {
		// start at a full line so escape sequences are not cut
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			data = data[i+1:]
		} else {
			data = nil
		}
	}
	return append([]byte(nil), data...)
}

// finish removes the session and tells its clients the shell exited.
func (d *Daemon) finish(s *session) {
	d.mu.Lock()
	if d.sessions[s.id] != s {
		d.mu.Unlock()
		return
	}
	delete(d.sessions, s.id)
	clients := s.clients
	s.clients = map[*client]struct{}{}
	d.mu.Unlock()

	close(s.done)
	_ = s.proc.Close()
	var status any // null when the shell has not exited yet
	select {
	case <-s.proc.Exited():
		status = s.proc.ExitCode()
	case <-time.After(200 * time.Millisecond):
	}
	msg := protocol.JFrame('X', map[string]any{"status": status})
	d.mu.Lock()
	for c := range clients {
		if c.session == s {
			c.send(msg)
			c.session = nil
		}
	}
	d.mu.Unlock()
}

// kill is an explicit tab close: hang up the shell and its foreground job.
func (d *Daemon) kill(s *session) {
	s.proc.Hangup()
	d.mu.Lock()
	d.pending[s.proc] = time.Now().Add(KillGrace)
	d.mu.Unlock()
	d.finish(s)
}

// ---------- clients ----------

type client struct {
	d    *Daemon
	conn net.Conn

	// guarded by d.mu
	session *session

	qmu     sync.Mutex
	qcond   *sync.Cond
	queue   [][]byte
	pending int
	closed  bool
}

func newClient(d *Daemon, conn net.Conn) *client {
	c := &client{d: d, conn: conn}
	c.qcond = sync.NewCond(&c.qmu)
	go c.writeLoop()
	return c
}

// send queues a message without blocking; a client that stops reading is dropped.
func (c *client) send(msg []byte) {
	c.qmu.Lock()
	defer c.qmu.Unlock()
	if c.closed {
		return
	}
	c.queue = append(c.queue, msg)
	c.pending += len(msg)
	if c.pending > ClientMaxPending {
		c.closeLocked()
		return
	}
	c.qcond.Signal()
}

func (c *client) writeLoop() {
	for {
		c.qmu.Lock()
		for len(c.queue) == 0 && !c.closed {
			c.qcond.Wait()
		}
		if c.closed {
			c.qmu.Unlock()
			return
		}
		batch := net.Buffers(c.queue)
		for _, m := range c.queue {
			c.pending -= len(m)
		}
		c.queue = nil
		c.qmu.Unlock()
		if _, err := batch.WriteTo(c.conn); err != nil {
			c.close()
			return
		}
	}
}

func (c *client) closeLocked() {
	if !c.closed {
		c.closed = true
		c.queue = nil
		_ = c.conn.Close()
		c.qcond.Broadcast()
	}
}

func (c *client) close() {
	c.qmu.Lock()
	c.closeLocked()
	c.qmu.Unlock()
}

// detach removes the client from the daemon (caller holds d.mu).
func (c *client) detachLocked() {
	if c.session != nil {
		delete(c.session.clients, c)
		c.session = nil
	}
	delete(c.d.clients, c)
}

type openReq struct {
	Op    string   `json:"op"`
	Proto int      `json:"proto"`
	ID    string   `json:"id"`
	Cwd   string   `json:"cwd"`
	Argv  []string `json:"argv"`
	Env   []string `json:"env"`
	Rows  int      `json:"rows"`
	Cols  int      `json:"cols"`
}

func (c *client) readLoop() {
	defer func() {
		c.d.mu.Lock()
		c.detachLocked()
		c.d.mu.Unlock()
		c.close()
	}()
	var dec protocol.Decoder
	buf := make([]byte, 65536)
	for {
		n, err := c.conn.Read(buf)
		if n > 0 {
			msgs, derr := dec.Feed(buf[:n])
			for _, m := range msgs {
				c.handle(m)
			}
			if derr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (c *client) handle(m protocol.Message) {
	d := c.d
	if m.Kind == 'H' {
		var req openReq
		if err := json.Unmarshal(m.Payload, &req); err != nil {
			c.send(protocol.JFrame('E', map[string]string{"error": err.Error()}))
			return
		}
		if req.Proto != protocol.Proto {
			c.send(protocol.JFrame('E', map[string]string{"error": "protocol version mismatch"}))
			return
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.stopping {
			return
		}
		s := d.sessions[req.ID]
		attached := s != nil
		if s == nil {
			var err error
			if s, err = d.startSession(req.ID, &req); err != nil {
				c.send(protocol.JFrame('E', map[string]string{"error": err.Error()}))
				return
			}
			d.sessions[req.ID] = s
			defer func() { go d.readLoop(s) }() // after the client is attached
		}
		if c.session != nil && c.session != s {
			delete(c.session.clients, c)
		}
		c.session = s
		s.clients[c] = struct{}{}
		c.send(protocol.JFrame('S', map[string]any{"id": req.ID, "pid": s.proc.Pid(), "attached": attached}))
		if attached {
			c.send(protocol.Frame('O', s.replay()))
			s.rows, s.cols = orDefault(req.Rows, 24), orDefault(req.Cols, 80)
			_ = s.proc.Resize(s.rows, s.cols)
			s.proc.Nudge(s.rows, s.cols)
		}
		return
	}

	if m.Kind == 'Q' {
		c.send(protocol.JFrame('A', d.query(m.Payload)))
		return
	}

	d.mu.Lock()
	s := c.session
	switch m.Kind {
	case 'I':
		d.mu.Unlock()
		if s != nil {
			select {
			case s.input <- m.Payload:
			case <-s.done:
			}
		}
		return
	case 'R':
		var r struct{ Rows, Cols int }
		if s != nil && json.Unmarshal(m.Payload, &r) == nil {
			s.rows, s.cols = max(1, r.Rows), max(1, r.Cols)
			_ = s.proc.Resize(s.rows, s.cols)
		}
	case 'C':
		if s != nil {
			s.buf, s.truncated = nil, false
		}
	case 'K':
		d.mu.Unlock()
		if s != nil {
			d.kill(s)
		}
		return
	}
	d.mu.Unlock()
}

// ---------- server ----------

// Run serves until SIGTERM or until idle. It returns nil if another daemon
// already owns the socket.
func Run(path string) error {
	if c, err := net.Dial("unix", path); err == nil {
		c.Close()
		return nil // a daemon is already answering
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(dir, 0o700)
	unlock, ok, err := lock(filepath.Join(dir, "daemon.lock"))
	if err != nil {
		return err
	}
	if !ok {
		return nil // another daemon is starting
	}
	defer unlock()

	if self, err := os.Executable(); err == nil {
		if changed, err := limits.Upgrade(self); err != nil {
			log.Printf("limits relay upgrade: %v", err)
		} else if changed {
			log.Printf("limits relay now runs %s statusline", self)
		}
	}

	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = os.Chmod(path, 0o600)
	ourSock, _ := os.Stat(path)

	d := &Daemon{
		path: path, sessions: map[string]*session{}, clients: map[*client]struct{}{},
		pending: map[ptyproc.Process]time.Time{},
	}
	stop := make(chan struct{})
	notifyStop(stop)

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				if errors.Is(err, net.ErrClosed) {
					return
				}
				continue
			}
			c := newClient(d, conn)
			d.mu.Lock()
			if d.stopping {
				d.mu.Unlock()
				c.close()
				continue
			}
			d.clients[c] = struct{}{}
			d.mu.Unlock()
			go c.readLoop()
		}
	}()

	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	idleSince := time.Now()
loop:
	for {
		select {
		case <-stop:
			break loop
		case <-tick.C:
		}
		d.reap(false)
		d.mu.Lock()
		busy := len(d.sessions) > 0 || len(d.clients) > 0
		pending := len(d.pending) > 0
		d.mu.Unlock()
		if busy {
			idleSince = time.Now()
		} else if time.Since(idleSince) > IdleExit && !pending {
			break
		}
	}

	ln.Close()
	if st, err := os.Stat(path); err == nil && ourSock != nil && os.SameFile(st, ourSock) {
		_ = os.Remove(path)
	}
	d.shutdown()
	return nil
}

// shutdown (e.g. powering off): close the terminals without telling clients
// "shell exited" — for the window this is a disconnect, and the saved tab
// state is preserved.
func (d *Daemon) shutdown() {
	d.mu.Lock()
	d.stopping = true
	clients := d.clients
	d.clients = map[*client]struct{}{}
	sessions := d.sessions
	d.sessions = map[string]*session{}
	for _, s := range sessions {
		s.clients = map[*client]struct{}{}
	}
	d.mu.Unlock()
	for c := range clients {
		c.close()
	}
	for _, s := range sessions {
		s.proc.Hangup()
		d.mu.Lock()
		d.pending[s.proc] = time.Now().Add(KillGrace)
		d.mu.Unlock()
		close(s.done)
		_ = s.proc.Close()
	}
	// give them up to 1 s to exit on SIGHUP; anything left gets SIGKILL
	end := time.Now().Add(time.Second)
	for time.Now().Before(end) {
		d.reap(false)
		d.mu.Lock()
		n := len(d.pending)
		d.mu.Unlock()
		if n == 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	d.reap(true)
}

func (d *Daemon) reap(force bool) {
	now := time.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	for p, deadline := range d.pending {
		if p.Gone() {
			delete(d.pending, p)
		} else if force || now.After(deadline) {
			p.ForceKill()
			delete(d.pending, p)
		}
	}
}

var _ io.Reader = ptyproc.Process(nil)
