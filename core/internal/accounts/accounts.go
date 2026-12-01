// Package accounts keeps several logins of each AI tool (Claude Code, Codex,
// OpenCode) and switches the active one by swapping the files where the tool
// itself keeps its login. Everything else (history, settings, MCP servers)
// stays shared.
//
// Every login seen is saved automatically, keyed by the account's identity,
// so the active one can always be switched back to. Saved logins live in
// <config>/accounts/<tool>/ with 0600 permissions; nothing leaves the machine.
package accounts

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"matiz/core/internal/paths"
)

// Account is what the apps show; it never carries tokens.
type Account struct {
	ID      string  `json:"id"`
	Label   string  `json:"label"`
	Detail  string  `json:"detail,omitempty"`
	Active  bool    `json:"active"`
	SavedAt float64 `json:"saved_at"`
}

type stored struct {
	ID      string          `json:"id"`
	Label   string          `json:"label"`
	Renamed bool            `json:"renamed,omitempty"` // label chosen by the user: keep it
	Detail  string          `json:"detail,omitempty"`
	SavedAt float64         `json:"saved_at"`
	Data    json.RawMessage `json:"data"` // tool-specific login
}

// tool reads, writes and clears the live login of one program.
type tool interface {
	live() (*stored, error) // nil when logged out
	apply(data json.RawMessage) error
	logout() error
}

var tools = map[string]tool{"claude": claudeTool{}, "codex": codexTool{}, "opencode": opencodeTool{}}

var ErrUnknownTool = errors.New("unknown tool")

var mu sync.Mutex

func Supported(name string) bool { _, ok := tools[name]; return ok }

func dir(name string) string { return filepath.Join(paths.ConfigDir(), "accounts", name) }

func fileFor(name, id string) string {
	h := sha256.Sum256([]byte(id))
	return filepath.Join(dir(name), hex.EncodeToString(h[:8])+".json")
}

func load(name string) []*stored {
	entries, _ := os.ReadDir(dir(name))
	var out []*stored
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir(name), e.Name()))
		if err != nil {
			continue
		}
		var s stored
		if json.Unmarshal(data, &s) == nil && s.ID != "" {
			out = append(out, &s)
		}
	}
	return out
}

func save(name string, s *stored) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir(name), 0o700); err != nil {
		return err
	}
	return writePrivate(fileFor(name, s.ID), data)
}

// capture saves the live login (refreshed tokens included). Returns its id, or "".
func capture(name string, t tool) (string, error) {
	cur, err := t.live()
	if err != nil || cur == nil {
		return "", err
	}
	for _, s := range load(name) {
		if s.ID == cur.ID && s.Renamed {
			cur.Label, cur.Renamed = s.Label, true
		}
	}
	cur.SavedAt = float64(time.Now().UnixNano()) / 1e9
	return cur.ID, save(name, cur)
}

// List saves the live login and returns every saved one, active first.
func List(name string) ([]Account, error) {
	t, ok := tools[name]
	if !ok {
		return nil, ErrUnknownTool
	}
	mu.Lock()
	defer mu.Unlock()
	active, err := capture(name, t)
	out := []Account{}
	for _, s := range load(name) {
		out = append(out, Account{ID: s.ID, Label: s.Label, Detail: s.Detail, Active: s.ID == active, SavedAt: s.SavedAt})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Active != out[j].Active {
			return out[i].Active
		}
		return strings.ToLower(out[i].Label) < strings.ToLower(out[j].Label)
	})
	return out, err
}

// Switch saves the live login and puts the saved one with that id in its place.
func Switch(name, id string) error {
	t, ok := tools[name]
	if !ok {
		return ErrUnknownTool
	}
	mu.Lock()
	defer mu.Unlock()
	data, err := os.ReadFile(fileFor(name, id))
	if err != nil {
		return errors.New("no such account")
	}
	var target stored
	if err := json.Unmarshal(data, &target); err != nil || target.ID != id {
		return errors.New("no such account")
	}
	if _, err := capture(name, t); err != nil {
		return err
	}
	return t.apply(target.Data)
}

// Logout saves the live login and clears it, so the tool's own login command
// can add another account.
func Logout(name string) error {
	t, ok := tools[name]
	if !ok {
		return ErrUnknownTool
	}
	mu.Lock()
	defer mu.Unlock()
	if _, err := capture(name, t); err != nil {
		return err
	}
	return t.logout()
}

// Remove forgets a saved login (not the active one: it would be saved again).
func Remove(name, id string) error {
	t, ok := tools[name]
	if !ok {
		return ErrUnknownTool
	}
	mu.Lock()
	defer mu.Unlock()
	if cur, _ := t.live(); cur != nil && cur.ID == id {
		return errors.New("cannot remove the active account")
	}
	if err := os.Remove(fileFor(name, id)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// Rename sets the label shown for a saved login.
func Rename(name, id, label string) error {
	if _, ok := tools[name]; !ok {
		return ErrUnknownTool
	}
	mu.Lock()
	defer mu.Unlock()
	for _, s := range load(name) {
		if s.ID == id {
			if label = strings.TrimSpace(label); label == "" {
				return errors.New("empty name")
			}
			s.Label, s.Renamed = label, true
			return save(name, s)
		}
	}
	return errors.New("no such account")
}

// ---------------- file helpers ----------------

// writePrivate writes atomically with 0600 permissions.
func writePrivate(path string, data []byte) error {
	return writeMode(path, data, 0o600)
}

// writeMode writes atomically and leaves the file with perm.
func writeMode(path string, data []byte, perm os.FileMode) error {
	if err := paths.AtomicWrite(path, data); err != nil {
		return err
	}
	return os.Chmod(path, perm)
}

// modeOf: the current permissions of path, or def when it does not exist.
func modeOf(path string, def os.FileMode) os.FileMode {
	if st, err := os.Stat(path); err == nil {
		return st.Mode().Perm()
	}
	return def
}

// readObject reads a JSON object keeping every value as it is.
func readObject(path string) (map[string]json.RawMessage, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]json.RawMessage{}, nil
	}
	if err != nil {
		return nil, err
	}
	m := map[string]json.RawMessage{}
	if len(strings.TrimSpace(string(data))) == 0 {
		return m, nil
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	return m, nil
}

func writeObject(path string, m map[string]json.RawMessage, perm os.FileMode) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return writeMode(path, data, modeOf(path, perm))
}

func shortHash(parts ...string) string {
	h := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(h[:6])
}

func present(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null"
}
