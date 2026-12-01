// Package procinfo finds out what is running in each tab and how to resume
// it later. Port of matiz/procinfo.py; the OS-specific parts (argv, cwd,
// process tree) live in sys_<os>.go.
package procinfo

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultRerun: programs that may be re-run automatically on restore.
// Each entry is an argv prefix (compared token by token).
var DefaultRerun = [][]string{
	{"ssh"}, {"mosh"},
	{"vim"}, {"nvim"}, {"vi"}, {"nano"}, {"micro"}, {"hx"},
	{"htop"}, {"btop"}, {"top"}, {"nvtop"},
	{"less"}, {"man"},
	{"tail", "-f"}, {"tail", "-F"}, {"journalctl", "-f"},
	{"npm", "run", "dev"}, {"npm", "start"}, {"pnpm", "dev"}, {"pnpm", "run", "dev"},
	{"yarn", "dev"}, {"bun", "dev"}, {"bun", "run", "dev"},
	{"docker", "compose", "logs"}, {"lazygit"}, {"lazydocker"},
}

// NeverRerun: never re-run automatically, even if the user adds them to the config.
var NeverRerun = set("sudo", "su", "doas", "pkexec", "rm", "dd", "mkfs", "shutdown", "reboot",
	"del", "rmdir", "format", "remove-item", "runas")

var Shells = set("bash", "zsh", "fish", "sh", "dash", "nu", "elvish", "xonsh",
	"pwsh", "powershell", "cmd", "wsl")

var (
	claudeValueFlags = set("--model", "--permission-mode", "--add-dir", "--agent", "--agents",
		"--settings", "--setting-sources", "--mcp-config", "--allowedTools",
		"--allowed-tools", "--disallowedTools", "--disallowed-tools",
		"--append-system-prompt", "--system-prompt", "--fallback-model",
		"--plugin-dir", "--effort", "--output-style")
	// flags that pick/create a session: dropped and replaced by --resume <id>
	claudeDropFlags          = set("-c", "--continue", "--fork-session")
	claudeDropValueFlags     = set("--session-id", "--from-pr", "--teleport")
	claudeOptionalValueFlags = set("-r", "--resume")
)

func set(xs ...string) map[string]bool {
	m := make(map[string]bool, len(xs))
	for _, x := range xs {
		m[x] = true
	}
	return m
}

// Basename is the program name used for matching: no directory and, on
// Windows, no ".exe" and case-insensitive.
func Basename(arg0 string) string {
	b := filepath.Base(strings.ReplaceAll(arg0, `\`, "/"))
	if runtime.GOOS == "windows" {
		b = strings.ToLower(b)
		for _, ext := range []string{".exe", ".cmd", ".bat", ".com"} {
			b = strings.TrimSuffix(b, ext)
		}
	}
	return b
}

func IsClaude(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	if Basename(argv[0]) == "claude" {
		return true
	}
	// npm install: node .../@anthropic-ai/claude-code/cli.js
	if strings.HasPrefix(Basename(argv[0]), "node") && len(argv) > 1 {
		return strings.Contains(argv[1], "claude-code") || Basename(argv[1]) == "claude"
	}
	return false
}

// ClaudeResumeArgv rebuilds the Claude command keeping useful flags and
// replacing the session selection with --resume <id>. Positional prompts are
// dropped so messages are not sent again.
func ClaudeResumeArgv(argv []string, sessionID string) []string {
	out := []string{"claude"}
	var args []string
	if Basename(argv[0]) == "claude" {
		out[0] = argv[0]
		args = argv[1:]
	} else if len(argv) > 2 { // node cli.js ...
		args = argv[2:]
	}
	for i := 0; i < len(args); {
		a := args[i]
		key, _, hasEq := strings.Cut(a, "=")
		inline := hasEq && strings.HasPrefix(a, "--")
		switch {
		case claudeDropFlags[key]:
			i++
		case claudeDropValueFlags[key]:
			if inline {
				i++
			} else {
				i += 2
			}
		case claudeOptionalValueFlags[key]:
			if !inline && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i += 2
			} else {
				i++
			}
		case claudeValueFlags[key]:
			if inline {
				out = append(out, a)
				i++
			} else {
				out = append(out, args[i:min(i+2, len(args))]...)
				i += 2
			}
		case strings.HasPrefix(a, "-"):
			out = append(out, a)
			i++
		default:
			i++ // positional (prompt) — drop it
		}
	}
	return append(out, "--resume", sessionID)
}

// ClaudeSessionsDir is where Claude Code writes <pid>.json for each running session.
func ClaudeSessionsDir() string {
	if d := os.Getenv("MATIZ_CLAUDE_SESSIONS"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude", "sessions")
}

// ClaudeProjectsDir is where Claude Code keeps the conversation transcripts.
func ClaudeProjectsDir() string {
	if d := os.Getenv("MATIZ_CLAUDE_PROJECTS"); d != "" {
		return d
	}
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return filepath.Join(d, "projects")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude", "projects")
}

// ActiveWindow: a conversation whose transcript (or a subagent's) was written
// this recently is taken as working.
var ActiveWindow = 60 * time.Second

var (
	transcriptMu    sync.Mutex
	transcriptCache = map[string]string{} // session id → path of its .jsonl
)

func transcriptOf(sessionID string) string {
	transcriptMu.Lock()
	p, ok := transcriptCache[sessionID]
	transcriptMu.Unlock()
	if ok {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	matches, _ := filepath.Glob(filepath.Join(ClaudeProjectsDir(), "*", sessionID+".jsonl"))
	if len(matches) == 0 {
		return ""
	}
	transcriptMu.Lock()
	transcriptCache[sessionID] = matches[0]
	transcriptMu.Unlock()
	return matches[0]
}

// ClaudeLastWrite is when the conversation's transcript, or one of its
// subagents' transcripts, was last written (zero if unknown).
func ClaudeLastWrite(sessionID string) time.Time {
	var last time.Time
	main := transcriptOf(sessionID)
	if main == "" {
		return last
	}
	if st, err := os.Stat(main); err == nil {
		last = st.ModTime()
	}
	sub := filepath.Join(strings.TrimSuffix(main, ".jsonl"), "subagents")
	entries, _ := os.ReadDir(sub)
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().After(last) {
			last = info.ModTime()
		}
	}
	return last
}

// ClaudeStatus: "busy", "idle" or "unknown" for a Claude Code process.
// Claude Code reports its state in <sessions>/<pid>.json, but does not always
// write that file (e.g. for a resumed conversation), so a transcript written
// in the last ActiveWindow also counts as busy. Without either signal the
// answer is "unknown": it may be thinking or running a long tool, so callers
// must not treat it as idle before ending the process.
func ClaudeStatus(pid int, sessionID string, now time.Time) string {
	status := ""
	if sess := ClaudeSession(pid); sess != nil {
		status, _ = sess["status"].(string)
		if id, _ := sess["sessionId"].(string); id != "" {
			sessionID = id
		}
	}
	if status == "busy" {
		return "busy"
	}
	if sessionID != "" {
		if w := ClaudeLastWrite(sessionID); !w.IsZero() && now.Sub(w) < ActiveWindow {
			return "busy"
		}
	}
	if status == "" {
		return "unknown"
	}
	return status
}

// ClaudeSession reads <sessions>/<pid>.json (or a direct child's).
func ClaudeSession(pid int) map[string]any {
	for _, p := range append([]int{pid}, Children(pid)...) {
		data, err := os.ReadFile(filepath.Join(ClaudeSessionsDir(), itoa(p)+".json"))
		if err != nil {
			continue
		}
		var m map[string]any
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		if id, _ := m["sessionId"].(string); id != "" {
			return m
		}
	}
	return nil
}

var sessionIDRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// ResumedSessionID is the conversation id in "claude --resume <id>" (or
// -r <id>, --resume=<id>); "" without one (e.g. the bare --resume picker).
func ResumedSessionID(argv []string) string {
	for i, a := range argv {
		var v string
		switch {
		case strings.HasPrefix(a, "--resume="):
			v = strings.TrimPrefix(a, "--resume=")
		case (a == "--resume" || a == "-r") && i+1 < len(argv):
			v = argv[i+1]
		}
		if sessionIDRe.MatchString(v) {
			return v
		}
	}
	return ""
}

func matches(argv, prefix []string) bool {
	return len(argv) >= len(prefix) && Basename(argv[0]) == prefix[0] && slices.Equal(argv[1:len(prefix)], prefix[1:])
}

// Resume describes how to bring back the foreground program of a tab.
type Resume struct {
	Argv      []string `json:"argv"`
	Mode      string   `json:"mode"` // "run" | "suggest"
	Kind      string   `json:"kind"` // "claude" | "generic"
	Label     string   `json:"label"`
	Cwd       *string  `json:"cwd"`
	SessionID string   `json:"session_id,omitempty"`
}

func strp(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// ResumeFor decides how to resume the foreground process pid (nil: nothing
// worth resuming, e.g. it is a shell). rerun nil → DefaultRerun.
func ResumeFor(pid int, rerun [][]string) *Resume {
	argv := Cmdline(pid)
	if len(argv) == 0 {
		return nil
	}
	// Node (npm, pnpm…) rewrites the process title: "npm run dev" as a single argument.
	if len(argv) == 1 && strings.Contains(argv[0], " ") {
		if _, err := os.Stat(argv[0]); err != nil {
			argv = strings.Fields(argv[0])
		}
	}
	cwd := Cwd(pid)
	name := Basename(argv[0])
	if Shells[name] || Shells[strings.TrimLeft(name, "-")] {
		return nil
	}
	if IsClaude(argv) && !slices.Contains(argv, "-p") && !slices.Contains(argv, "--print") {
		if sess := ClaudeSession(pid); sess != nil {
			kind, _ := sess["kind"].(string)
			if kind == "" || kind == "interactive" {
				id := sess["sessionId"].(string)
				c, _ := sess["cwd"].(string)
				if c == "" {
					c = cwd
				}
				return &Resume{Argv: ClaudeResumeArgv(argv, id), Mode: "run", Kind: "claude",
					Label: "Claude Code", Cwd: strp(c), SessionID: id}
			}
		} else if id := ResumedSessionID(argv); id != "" {
			// Claude Code only writes <pid>.json once the session is used: a
			// conversation Matiz has just resumed is still known by its argv.
			return &Resume{Argv: ClaudeResumeArgv(argv, id), Mode: "run", Kind: "claude",
				Label: "Claude Code", Cwd: strp(cwd), SessionID: id}
		}
	}
	if rerun == nil {
		rerun = DefaultRerun
	}
	mode := "suggest"
	if !NeverRerun[name] && slices.ContainsFunc(rerun, func(r []string) bool { return len(r) > 0 && matches(argv, r) }) {
		mode = "run"
	}
	return &Resume{Argv: argv, Mode: mode, Kind: "generic", Label: name, Cwd: strp(cwd)}
}

// CommandLine renders argv as text to type at the prompt.
func CommandLine(argv []string) string {
	parts := make([]string, len(argv))
	for i, a := range argv {
		parts[i] = quote(a)
	}
	return strings.Join(parts, " ")
}

// quote: POSIX shells (like Python's shlex.quote); PowerShell on Windows.
func quote(s string) string {
	if s == "" {
		return "''"
	}
	safe := func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			strings.ContainsRune("@%+=:,./-_", r) || runtime.GOOS == "windows" && r == '\\'
	}
	if strings.IndexFunc(s, func(r rune) bool { return !safe(r) }) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

// ProcsNamed counts running processes whose program name is name.
func ProcsNamed(name string) int {
	n := 0
	for _, p := range listProcs() {
		if Basename(p.name) == name {
			n++
		}
	}
	return n
}

// Children lists the direct children of pid.
func Children(pid int) []int {
	var out []int
	for _, p := range listProcs() {
		if p.ppid == pid {
			out = append(out, p.pid)
		}
	}
	return out
}

type proc struct {
	pid, ppid int
	name      string // program name or path
}

func itoa(n int) string { return strconv.Itoa(n) }

// Alive reports whether pid exists.
func Alive(pid int) bool { return alive(pid) }

// Terminate asks the process to end (SIGTERM; TerminateProcess on Windows).
func Terminate(pid int) error { return terminate(pid) }
