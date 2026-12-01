// Package limits: Claude plan limits (5h / weekly) through the official
// statusLine mechanism, and login status via the tools' own CLIs.
// Port of matiz/claude_limits.py.
//
// Claude Code sends the status line command a JSON payload with
// rate_limits.five_hour, seven_day, etc. The wrapper ("matiz-core statusline")
// records those numbers and passes the input, unchanged, to the status line
// the user already had. Nothing is installed unless the user asks.
package limits

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"matiz/core/internal/paths"
)

// Mark identifies our wrapper in settings.json (shared with the Python version).
const Mark = "matiz-statusline"

// Names are stored in English; the apps translate them when displaying.
var Names = map[string]string{
	"five_hour": "5h", "seven_day": "Weekly", "seven_day_opus": "Weekly (Opus)",
	"seven_day_sonnet": "Weekly (Sonnet)", "seven_day_oauth_apps": "Weekly (apps)",
}
var order = []string{"five_hour", "seven_day", "seven_day_opus", "seven_day_sonnet", "seven_day_oauth_apps"}

var legacyNames = map[string]string{"5 h": "5h", "Semanal": "Weekly", "Semanal (Opus)": "Weekly (Opus)",
	"Semanal (Sonnet)": "Weekly (Sonnet)", "Semanal (apps)": "Weekly (apps)"}

func SettingsPath() string { return paths.EnvOr("MATIZ_CLAUDE_SETTINGS", ".claude", "settings.json") }
func LimitsFile() string   { return filepath.Join(paths.StateDir(), "claude-limits.json") }
func originalFile() string { return filepath.Join(paths.ConfigDir(), "statusline-original.json") }

func readSettings() map[string]any {
	var m map[string]any
	data, err := os.ReadFile(SettingsPath())
	if err != nil || json.Unmarshal(data, &m) != nil || m == nil {
		return map[string]any{}
	}
	return m
}

func writeJSON(path string, v any, newline bool) error {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	data := b.Bytes()
	if !newline {
		data = bytes.TrimSuffix(data, []byte("\n"))
	}
	return paths.AtomicWrite(path, data)
}

func statusCommand(sl any) string {
	m, _ := sl.(map[string]any)
	c, _ := m["command"].(string)
	return c
}

func IsEnabled() bool { return strings.Contains(statusCommand(readSettings()["statusLine"]), Mark) }

// Enable installs the wrapper, keeping the original status line (and a backup).
// self is the path of the matiz-core executable.
func Enable(self string) error {
	settings := readSettings()
	current := settings["statusLine"]
	if strings.Contains(statusCommand(current), Mark) {
		return nil
	}
	if data, err := os.ReadFile(SettingsPath()); err == nil {
		if err := os.WriteFile(SettingsPath()+".matiz-bak", data, 0o600); err != nil {
			return err
		}
	}
	if err := writeJSON(originalFile(), map[string]any{"statusLine": current}, false); err != nil {
		return err
	}
	nw := map[string]any{}
	if m, ok := current.(map[string]any); ok {
		for k, v := range m {
			nw[k] = v
		}
	}
	nw["type"] = "command"
	// If Matiz is moved/deleted, fall back to the original status line.
	fallback := strings.TrimSpace(statusCommand(current))
	if fallback == "" {
		fallback = "cat >/dev/null"
	} else {
		fallback = statusCommand(current)
	}
	exe := filepath.ToSlash(self) // Claude Code runs it through a POSIX shell (Git Bash on Windows)
	nw["command"] = "if [ -f '" + exe + "' ]; then exec '" + exe + "' statusline; else " + fallback + "\nfi # " + Mark
	settings["statusLine"] = nw
	return writeJSON(SettingsPath(), settings, true)
}

// Upgrade re-installs the relay when it is enabled but points to another
// program (the old Python bin/matiz-statusline, or a moved matiz-core),
// keeping the original status line. Returns true if it changed settings.json.
func Upgrade(self string) (bool, error) {
	cmd := statusCommand(readSettings()["statusLine"])
	if !strings.Contains(cmd, Mark) || strings.Contains(cmd, "'"+filepath.ToSlash(self)+"' statusline") {
		return false, nil
	}
	if err := Disable(); err != nil {
		return false, err
	}
	return true, Enable(self)
}

// Disable restores the original status line.
func Disable() error {
	settings := readSettings()
	var orig map[string]any
	if data, err := os.ReadFile(originalFile()); err == nil {
		json.Unmarshal(data, &orig)
	}
	if sl := orig["statusLine"]; sl != nil {
		settings["statusLine"] = sl
	} else {
		delete(settings, "statusLine")
	}
	return writeJSON(SettingsPath(), settings, true)
}

func originalCommand() string {
	var orig map[string]any
	if data, err := os.ReadFile(originalFile()); err == nil {
		json.Unmarshal(data, &orig)
	}
	c := statusCommand(orig["statusLine"])
	if strings.TrimSpace(c) == "" {
		return ""
	}
	return c
}

type Window struct {
	Key      string   `json:"key"`
	Name     string   `json:"name"`
	Pct      float64  `json:"pct"`
	ResetsAt *float64 `json:"resets_at"`
}

type Info struct {
	Updated   float64  `json:"updated"`
	Available bool     `json:"available"`
	Windows   []Window `json:"windows"`
}

// Read returns the last recorded limits (nil if none).
func Read() *Info {
	data, err := os.ReadFile(LimitsFile())
	if err != nil {
		return nil
	}
	var raw map[string]any
	if json.Unmarshal(data, &raw) != nil {
		return nil
	}
	if js, ok := raw["janelas"].([]any); ok { // legacy file written by older versions
		info := &Info{Updated: num(raw["atualizado"]), Available: true}
		if v, ok := raw["disponivel"].(bool); ok {
			info.Available = v
		}
		for _, j := range js {
			w, _ := j.(map[string]any)
			key, _ := w["chave"].(string)
			name, _ := w["nome"].(string)
			if n, ok := Names[key]; ok {
				name = n
			} else if n, ok := legacyNames[name]; ok {
				name = n
			}
			info.Windows = append(info.Windows, Window{Key: key, Name: name, Pct: num(w["pct"]), ResetsAt: parseReset(w["reinicia"])})
		}
		return info
	}
	var info Info
	if json.Unmarshal(data, &info) != nil {
		return nil
	}
	return &info
}

func num(v any) float64 {
	f, _ := v.(float64)
	return f
}

func parseReset(v any) *float64 {
	switch x := v.(type) {
	case float64:
		if x > 1e12 {
			x /= 1000
		}
		return &x
	case string:
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05"} {
			if t, err := time.Parse(layout, x); err == nil {
				f := float64(t.UnixNano()) / 1e9
				return &f
			}
		}
	}
	return nil
}

// Extract reads the limits from a status line payload (nil: nothing to record).
func Extract(payload map[string]any) *Info {
	avail, hasAvail := payload["rate_limits_available"].(bool)
	now := float64(time.Now().UnixNano()) / 1e9
	rl, ok := payload["rate_limits"].(map[string]any)
	if !ok {
		if _, present := payload["rate_limits_available"]; present && payload["rate_limits_available"] != nil {
			return &Info{Updated: now, Available: avail, Windows: []Window{}}
		}
		return nil
	}
	ws := []Window{}
	for key, v := range rl {
		w, ok := v.(map[string]any)
		if !ok {
			continue
		}
		var pct any
		for _, k := range []string{"used_percentage", "percent", "utilization"} {
			if p, ok := w[k]; ok {
				pct = p
				break
			}
		}
		p, ok := pct.(float64)
		if !ok {
			continue
		}
		name, ok := Names[key]
		if !ok {
			name = strings.ReplaceAll(key, "_", " ")
		}
		ws = append(ws, Window{Key: key, Name: name, Pct: p, ResetsAt: parseReset(w["resets_at"])})
	}
	idx := func(k string) int {
		if i := slices.Index(order, k); i >= 0 {
			return i
		}
		return 99
	}
	slices.SortStableFunc(ws, func(a, b Window) int {
		if d := idx(a.Key) - idx(b.Key); d != 0 {
			return d
		}
		return strings.Compare(a.Key, b.Key)
	})
	return &Info{Updated: now, Available: !hasAvail || avail, Windows: ws}
}

// Statusline is run by Claude Code on every status line update.
func Statusline(stdin io.Reader, stdout io.Writer) int {
	data, _ := io.ReadAll(stdin)
	func() {
		defer func() { recover() }() // never break the status line
		var payload map[string]any
		if len(bytes.TrimSpace(data)) == 0 {
			payload = map[string]any{}
		} else if json.Unmarshal(data, &payload) != nil {
			return
		}
		if info := Extract(payload); info != nil {
			out, _ := json.Marshal(info)
			paths.AtomicWrite(LimitsFile(), out)
		}
	}()
	orig := originalCommand()
	if orig == "" {
		return 0
	}
	cmd := exec.Command("/bin/sh", "-c", orig)
	if runtime.GOOS == "windows" {
		cmd = exec.Command("sh", "-c", orig) // Git Bash, which Claude Code itself requires on Windows
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(data), stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode()
		}
		return 1
	}
	return 0
}

// ---------------- login (official commands) ----------------

type Auth struct {
	LoggedIn bool    `json:"logged_in"`
	Plan     *string `json:"plan"`
}

var (
	authMu    sync.Mutex
	authCache = map[string]struct {
		at  time.Time
		val *Auth
	}{}
)

// AuthStatus asks the tool's own CLI. Never returns e-mail or tokens.
// Results are cached for 5 minutes.
func AuthStatus(tool string) *Auth {
	authMu.Lock()
	if hit, ok := authCache[tool]; ok && time.Since(hit.at) < 5*time.Minute {
		authMu.Unlock()
		return hit.val
	}
	authMu.Unlock()
	out := authStatus(tool)
	authMu.Lock()
	authCache[tool] = struct {
		at  time.Time
		val *Auth
	}{time.Now(), out}
	authMu.Unlock()
	return out
}

func ForgetAuthCache() {
	authMu.Lock()
	clear(authCache)
	authMu.Unlock()
}

func strp(s string) *string { return &s }

func authStatus(tool string) *Auth {
	bin, err := exec.LookPath(tool)
	if err != nil {
		return nil
	}
	run := func(args ...string) (string, string, int, bool) {
		cmd := exec.Command(bin, args...)
		var so, se bytes.Buffer
		cmd.Stdout, cmd.Stderr = &so, &se
		if err := cmd.Start(); err != nil {
			return "", "", -1, false
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			cmd.Process.Kill()
			<-done
			return "", "", -1, false
		}
		return so.String(), se.String(), cmd.ProcessState.ExitCode(), true
	}
	switch tool {
	case "claude":
		so, _, _, ok := run("auth", "status", "--json")
		if !ok {
			return nil
		}
		var d map[string]any
		if strings.TrimSpace(so) == "" {
			so = "{}"
		}
		if json.Unmarshal([]byte(so), &d) != nil {
			return nil
		}
		a := &Auth{}
		a.LoggedIn, _ = d["loggedIn"].(bool)
		if p, _ := d["subscriptionType"].(string); p != "" {
			a.Plan = strp(p)
		} else if d["authMethod"] == "apiKey" {
			a.Plan = strp("API")
		}
		return a
	case "codex":
		so, se, code, ok := run("login", "status")
		if !ok {
			return nil
		}
		txt := strings.ToLower(so + se)
		a := &Auth{LoggedIn: code == 0 && !strings.Contains(txt, "not logged")}
		if strings.Contains(txt, "chatgpt") {
			a.Plan = strp("ChatGPT")
		} else if strings.Contains(txt, "api key") {
			a.Plan = strp("API")
		}
		return a
	}
	return nil
}
