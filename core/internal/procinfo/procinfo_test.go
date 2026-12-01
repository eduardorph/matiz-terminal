package procinfo

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestClaudeResumeArgv(t *testing.T) {
	cases := []struct{ in, want []string }{
		{[]string{"claude", "--model", "opus", "fix the bug"}, []string{"claude", "--model", "opus", "--resume", "SID"}},
		{[]string{"claude", "-c", "--model=opus"}, []string{"claude", "--model=opus", "--resume", "SID"}},
		{[]string{"claude", "--resume", "OLD", "--dangerously-skip-permissions"}, []string{"claude", "--dangerously-skip-permissions", "--resume", "SID"}},
		{[]string{"claude", "-r"}, []string{"claude", "--resume", "SID"}},
		{[]string{"claude", "--session-id", "X", "--permission-mode", "plan"}, []string{"claude", "--permission-mode", "plan", "--resume", "SID"}},
		{[]string{"/usr/bin/node", "/x/claude-code/cli.js", "--model", "opus"}, []string{"claude", "--model", "opus", "--resume", "SID"}},
	}
	for _, c := range cases {
		if got := ClaudeResumeArgv(c.in, "SID"); !slices.Equal(got, c.want) {
			t.Errorf("ClaudeResumeArgv(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if !IsClaude([]string{"/usr/bin/node", "/x/@anthropic-ai/claude-code/cli.js"}) {
		t.Error("node install not detected")
	}
}

func TestCommandLine(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX quoting")
	}
	got := CommandLine([]string{"claude", "--append-system-prompt", "it's ok", "--resume", "a-1"})
	if want := `claude --append-system-prompt 'it'"'"'s ok' --resume a-1`; got != want {
		t.Errorf("got %s", got)
	}
}

// spawn starts argv in dir and waits until its exec is visible.
func spawn(t *testing.T, dir string, wantArgv0 string, argv ...string) int {
	t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	for i := 0; i < 200; i++ {
		if a := Cmdline(cmd.Process.Pid); len(a) > 0 && Basename(a[0]) == wantArgv0 {
			return cmd.Process.Pid
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("process did not exec %s", wantArgv0)
	return 0
}

func sleeper() []string {
	if runtime.GOOS == "windows" {
		return []string{"ping", "-n", "300", "127.0.0.1"}
	}
	return []string{"sleep", "300"}
}

func TestResumeFor(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	argv := sleeper()
	pid := spawn(t, dir, argv[0], argv...)

	r := ResumeFor(pid, nil)
	if r == nil || r.Mode != "suggest" || !slices.Equal(r.Argv[1:], argv[1:]) || Basename(r.Argv[0]) != argv[0] {
		t.Fatalf("unknown command: %+v", r)
	}
	if runtime.GOOS != "windows" && (r.Cwd == nil || *r.Cwd != dir) {
		t.Errorf("cwd = %v, want %s", r.Cwd, dir)
	}
	if r := ResumeFor(pid, [][]string{{argv[0]}}); r.Mode != "run" {
		t.Errorf("whitelisted: %+v", r)
	}
	NeverRerun[argv[0]] = true
	defer delete(NeverRerun, argv[0])
	if r := ResumeFor(pid, [][]string{{argv[0]}}); r.Mode != "suggest" {
		t.Errorf("NeverRerun must win: %+v", r)
	}
}

func TestShellIsIgnored(t *testing.T) {
	if runtime.GOOS == "windows" {
		pid := spawn(t, "", "cmd", "cmd.exe", "/c", "ping -n 300 127.0.0.1")
		if r := ResumeFor(pid, nil); r != nil {
			t.Fatalf("shell resumed: %+v", r)
		}
		return
	}
	pid := spawn(t, "", "sh", "sh", "-c", "sleep 300; true")
	if r := ResumeFor(pid, nil); r != nil {
		t.Fatalf("shell resumed: %+v", r)
	}
	if !slices.Contains(Children(pid), childOf(t, pid)) {
		t.Error("Children did not find the sleep")
	}
}

func childOf(t *testing.T, pid int) int {
	for i := 0; i < 200; i++ {
		if c := Children(pid); len(c) > 0 {
			return c[0]
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no child")
	return 0
}

func TestClaudeSessionFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs exec -a")
	}
	d := t.TempDir()
	t.Setenv("MATIZ_CLAUDE_SESSIONS", d)
	pid := spawn(t, "", "claude", "bash", "-c", "exec -a claude sleep 300")
	data, _ := json.Marshal(map[string]any{"pid": pid, "sessionId": "abc-123", "cwd": "/srv/proj", "kind": "interactive"})
	os.WriteFile(filepath.Join(d, itoa(pid)+".json"), data, 0o600)
	r := ResumeFor(pid, nil)
	if r == nil || r.Kind != "claude" || r.Mode != "run" || *r.Cwd != "/srv/proj" ||
		!slices.Equal(r.Argv[len(r.Argv)-2:], []string{"--resume", "abc-123"}) {
		t.Fatalf("got %+v", r)
	}
}

func TestProcsNamed(t *testing.T) {
	argv := sleeper()
	spawn(t, "", argv[0], argv...)
	if n := ProcsNamed(argv[0]); n < 1 {
		t.Fatalf("ProcsNamed(%s) = %d", argv[0], n)
	}
}

func TestResumedSessionID(t *testing.T) {
	id := "6cf55d7c-e9ca-447d-8f96-de0e919f28f9"
	for argv, want := range map[string]string{
		"claude --model fable --resume " + id: id,
		"claude -r " + id:                     id,
		"claude --resume=" + id:               id,
		"claude --resume":                     "",
		"claude --resume fix-the-bug":         "",
		"claude " + id:                        "",
	} {
		if got := ResumedSessionID(strings.Fields(argv)); got != want {
			t.Errorf("%q: got %q, want %q", argv, got, want)
		}
	}
	got := ClaudeResumeArgv(strings.Fields("claude --model fable --resume "+id), id)
	if strings.Join(got, " ") != "claude --model fable --resume "+id {
		t.Errorf("resume argv not stable: %v", got)
	}
}

func TestClaudeStatus(t *testing.T) {
	d := t.TempDir()
	t.Setenv("MATIZ_CLAUDE_SESSIONS", filepath.Join(d, "sessions"))
	t.Setenv("MATIZ_CLAUDE_PROJECTS", filepath.Join(d, "projects"))
	os.MkdirAll(filepath.Join(d, "sessions"), 0o700)
	const id = "6cf55d7c-e9ca-447d-8f96-de0e919f28f9"
	const pid = 999999 // no such process: only the files matter
	now := time.Now()
	old := now.Add(-10 * time.Minute)

	if s := ClaudeStatus(pid, id, now); s != "unknown" {
		t.Fatalf("no signal: %s", s)
	}
	main := filepath.Join(d, "projects", "-home-x-app", id+".jsonl")
	os.MkdirAll(filepath.Dir(main), 0o700)
	os.WriteFile(main, []byte("{}\n"), 0o600)
	if s := ClaudeStatus(pid, id, now); s != "busy" {
		t.Fatalf("transcript just written: %s", s)
	}
	os.Chtimes(main, old, old)
	if s := ClaudeStatus(pid, id, now); s != "unknown" {
		t.Fatalf("old transcript, no pid file: %s", s)
	}
	sub := filepath.Join(d, "projects", "-home-x-app", id, "subagents", "agent-a.jsonl")
	os.MkdirAll(filepath.Dir(sub), 0o700)
	os.WriteFile(sub, []byte("{}\n"), 0o600)
	if s := ClaudeStatus(pid, id, now); s != "busy" {
		t.Fatalf("subagent working: %s", s)
	}
	os.Chtimes(sub, old, old)

	pidFile := filepath.Join(d, "sessions", strconv.Itoa(pid)+".json")
	os.WriteFile(pidFile, []byte(`{"sessionId":"`+id+`","status":"idle"}`), 0o600)
	if s := ClaudeStatus(pid, "", now); s != "idle" {
		t.Fatalf("pid file idle, old transcript: %s", s)
	}
	os.Chtimes(main, now, now)
	if s := ClaudeStatus(pid, "", now); s != "busy" {
		t.Fatalf("pid file idle but transcript just written: %s", s)
	}
	os.Chtimes(main, old, old)
	os.WriteFile(pidFile, []byte(`{"sessionId":"`+id+`","status":"busy"}`), 0o600)
	if s := ClaudeStatus(pid, "", now); s != "busy" {
		t.Fatalf("pid file busy: %s", s)
	}
}
