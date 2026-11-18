package daemon

import (
	"bytes"
	"encoding/json"
	"net"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"matiz/core/internal/protocol"
)

func TestReplayStartsAtFullLineWhenTruncated(t *testing.T) {
	old := BufferBytes
	BufferBytes = 10
	defer func() { BufferBytes = old }()
	s := &session{buf: []byte("aaaa\x1b[31mbb\ncccc\ndd")}
	if got := string(s.replay()); got != "cccc\ndd" {
		t.Fatalf("replay = %q", got)
	}
	s = &session{buf: []byte("short")}
	if got := string(s.replay()); got != "short" {
		t.Fatalf("replay = %q", got)
	}
}

type conn struct {
	t   *testing.T
	c   net.Conn
	dec protocol.Decoder
	out bytes.Buffer
	got []protocol.Message
}

func shellArgv() []string {
	if runtime.GOOS == "windows" {
		return []string{"cmd.exe", "/q"}
	}
	return []string{"sh"}
}

func dial(t *testing.T, path, id string) *conn {
	t.Helper()
	var c net.Conn
	var err error
	for i := 0; i < 100; i++ {
		if c, err = net.Dial("unix", path); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	c.Write(protocol.JFrame('H', map[string]any{
		"op": "open", "proto": protocol.Proto, "id": id, "cwd": t.TempDir(),
		"argv": shellArgv(), "env": []string{}, "rows": 24, "cols": 80,
	}))
	return &conn{t: t, c: c}
}

func (c *conn) until(pred func(*conn) bool) {
	c.t.Helper()
	buf := make([]byte, 65536)
	end := time.Now().Add(10 * time.Second)
	for time.Now().Before(end) {
		if pred(c) {
			return
		}
		c.c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		n, _ := c.c.Read(buf)
		msgs, err := c.dec.Feed(buf[:n])
		if err != nil {
			c.t.Fatal(err)
		}
		for _, m := range msgs {
			c.got = append(c.got, m)
			if m.Kind == 'O' {
				c.out.Write(m.Payload)
			}
		}
	}
	c.t.Fatalf("timed out; output so far: %q", c.out.String())
}

func (c *conn) has(kind byte) *protocol.Message {
	for i := range c.got {
		if c.got[i].Kind == kind {
			return &c.got[i]
		}
	}
	return nil
}

// End to end through the real pseudo-terminal of this OS: create, detach,
// reattach with replay, then exit.
func TestSessionSurvivesReconnect(t *testing.T) {
	path := filepath.Join(t.TempDir(), "d.sock")
	done := make(chan error, 1)
	go func() { done <- Run(path) }()

	a := dial(t, path, "t1")
	a.until(func(c *conn) bool { return c.has('S') != nil })
	var info struct {
		Pid      int
		Attached bool
	}
	json.Unmarshal(a.has('S').Payload, &info)
	if info.Attached || info.Pid <= 0 {
		t.Fatalf("bad S: %s", a.has('S').Payload)
	}
	a.c.Write(protocol.Frame('I', []byte("echo mark-ok\r\n")))
	a.until(func(c *conn) bool { return strings.Contains(c.out.String(), "mark-ok") })
	a.c.Close()

	b := dial(t, path, "t1")
	b.until(func(c *conn) bool { return c.has('S') != nil && strings.Contains(c.out.String(), "mark-ok") })
	var info2 struct {
		Pid      int
		Attached bool
	}
	json.Unmarshal(b.has('S').Payload, &info2)
	if !info2.Attached || info2.Pid != info.Pid {
		t.Fatalf("expected reattach to pid %d, got %s", info.Pid, b.has('S').Payload)
	}
	b.c.Write(protocol.Frame('I', []byte("exit\r\n")))
	b.until(func(c *conn) bool { return c.has('X') != nil })
	b.c.Close()

	select {
	case err := <-done: // idle → exits on its own
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(IdleExit + 5*time.Second):
		t.Fatal("daemon did not exit when idle")
	}
}

func TestInfoQuery(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell job")
	}
	path := filepath.Join(t.TempDir(), "d.sock")
	go Run(path)
	a := dial(t, path, "q1")
	a.until(func(c *conn) bool { return c.has('S') != nil })
	a.c.Write(protocol.Frame('I', []byte("printf '\\033]7;file://h/osc/dir\\007'; sleep 300\n")))

	ask := func() map[string]any {
		q := &conn{t: t}
		q.c, _ = net.Dial("unix", path)
		defer q.c.Close()
		q.c.Write(protocol.JFrame('Q', map[string]any{"op": "info", "id": "q1", "rerun": [][]string{{"sleep"}}}))
		q.until(func(c *conn) bool { return c.has('A') != nil })
		var m map[string]any
		json.Unmarshal(q.has('A').Payload, &m)
		return m
	}
	var m map[string]any
	for i := 0; i < 100; i++ {
		if m = ask(); m["fg_pid"] != nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	r, _ := m["resume"].(map[string]any)
	if r == nil || r["mode"] != "run" || m["command"] != "sleep 300" || m["osc_cwd"] != "/osc/dir" {
		t.Fatalf("info = %v", m)
	}
	a.c.Write(protocol.Frame('K', nil))
}
