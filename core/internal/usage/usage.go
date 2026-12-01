// Package usage collects usage of command-line AI tools from the data they
// themselves write to disk. Read-only; nothing leaves the machine.
// Port of matiz/usage.py.
//
//	Claude Code  ~/.claude/projects/**/*.jsonl          (tokens per message)
//	OpenCode     ~/.local/share/opencode/opencode.db    (tokens + cost)
//	Codex        ~/.codex/sessions/**/*.jsonl           (tokens + % of plan limit)
//
// Notes are returned untranslated (msgid + args) so each app can translate
// them with its own catalog built from po/.
package usage

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"matiz/core/internal/accounts"
	"matiz/core/internal/limits"
	"matiz/core/internal/paths"
	"matiz/core/internal/procinfo"
)

const window7d = 7 * 24 * 3600

func claudeProjects() string { return paths.EnvOr("MATIZ_CLAUDE_PROJECTS", ".claude", "projects") }
func claudeSessions() string { return paths.EnvOr("MATIZ_CLAUDE_SESSIONS", ".claude", "sessions") }
func opencodeDB() string {
	return paths.EnvOr("MATIZ_OPENCODE_DB", ".local", "share", "opencode", "opencode.db")
}
func codexSessions() string { return paths.EnvOr("MATIZ_CODEX_SESSIONS", ".codex", "sessions") }

type rec struct {
	ts                              float64
	model                           string
	inp, out, cacheRead, cacheWrite int64
	cost                            *float64
}

func (r rec) total() int64 { return r.inp + r.out + r.cacheRead + r.cacheWrite }

type Agg struct {
	Messages   int      `json:"messages"`
	Inp        int64    `json:"inp"`
	Out        int64    `json:"out"`
	CacheRead  int64    `json:"cache_read"`
	CacheWrite int64    `json:"cache_write"`
	Total      int64    `json:"total"`
	Cost       *float64 `json:"cost"`
}

func (a *Agg) add(r rec) {
	a.Messages++
	a.Inp += r.inp
	a.Out += r.out
	a.CacheRead += r.cacheRead
	a.CacheWrite += r.cacheWrite
	a.Total += r.total()
	if r.cost != nil {
		c := *r.cost
		if a.Cost != nil {
			c += *a.Cost
		}
		a.Cost = &c
	}
}

type Note struct {
	Msgid string            `json:"msgid"`
	Args  map[string]string `json:"args,omitempty"`
}

type Limit struct {
	Name     string   `json:"name"`
	Pct      float64  `json:"pct"`
	ResetsAt *float64 `json:"resets_at"`
}

type ModelShare struct {
	Model  string `json:"model"`
	Tokens int64  `json:"tokens"`
}

type ToolUsage struct {
	ID            string             `json:"id"`
	Name          string             `json:"name"`
	Installed     bool               `json:"installed"`
	HasData       bool               `json:"has_data"`
	Windows       map[string]*Agg    `json:"windows"` // "5h", "today", "7d"
	Models        []ModelShare       `json:"models"`  // last 7 days
	Hourly        [24]int64          `json:"hourly"`  // last 24 h (tokens), oldest first
	Active        int                `json:"active"`
	Busy          int                `json:"busy"`
	Limits        []Limit            `json:"limits"`
	Note          *Note              `json:"note"`
	LastUsed      *float64           `json:"last_used"`
	Auth          *limits.Auth       `json:"auth"`
	LimitsEnabled bool               `json:"limits_enabled"`
	LimitsUpdated *float64           `json:"limits_updated"`
	LimitsSeen    bool               `json:"limits_seen"` // Claude: limits were recorded at some point (even if now disabled)
	Accounts      []accounts.Account `json:"accounts"`    // saved logins, active first (package accounts)
	AccountsNote  string             `json:"accounts_note,omitempty"`
	records       []rec
}

func newTool(id, name string, installed bool) *ToolUsage {
	return &ToolUsage{ID: id, Name: name, Installed: installed, Limits: []Limit{}, Models: []ModelShare{}}
}

func which(name string) bool { _, err := exec.LookPath(name); return err == nil }

func isDir(p string) bool { st, err := os.Stat(p); return err == nil && st.IsDir() }

func iso(s string) (float64, bool) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999"} {
		if t, err := time.Parse(layout, s); err == nil {
			return float64(t.UnixNano()) / 1e9, true
		}
	}
	return 0, false
}

func fp(f float64) *float64 { return &f }

// ---------- incremental .jsonl reader ----------

type jsonlTail struct {
	pos     map[string]int64
	records map[string][]rec
}

func newTail() *jsonlTail { return &jsonlTail{pos: map[string]int64{}, records: map[string][]rec{}} }

type parseFn func(raw []byte, ctx map[string]string) *rec

func (t *jsonlTail) scan(root string, since float64, parse parseFn) []rec {
	seen := map[string]bool{}
	filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		st, err := d.Info()
		if err != nil || float64(st.ModTime().UnixNano())/1e9 < since {
			return nil
		}
		seen[path] = true
		start := t.pos[path]
		if st.Size() < start { // file was rewritten
			start, t.records[path] = 0, nil
		}
		if st.Size() == start {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return nil
		}
		defer f.Close()
		f.Seek(start, io.SeekStart)
		data, _ := io.ReadAll(f)
		end := bytes.LastIndexByte(data, '\n') + 1 // complete lines only
		ctx := map[string]string{}
		for _, raw := range bytes.Split(data[:end], []byte("\n")) {
			if len(raw) == 0 {
				continue
			}
			if r := parse(raw, ctx); r != nil {
				t.records[path] = append(t.records[path], *r)
			}
		}
		t.pos[path] = start + int64(end)
		return nil
	})
	var out []rec
	for f, rs := range t.records {
		if !seen[f] {
			delete(t.records, f)
			delete(t.pos, f)
			continue
		}
		kept := rs[:0]
		for _, r := range rs {
			if r.ts >= since {
				kept = append(kept, r)
			}
		}
		t.records[f] = kept
		out = append(out, kept...)
	}
	return out
}

func i64(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case string:
		n, _ := strconv.ParseInt(x, 10, 64)
		return n
	}
	return 0
}

func obj(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

// ---------- Claude Code ----------

type claudeSource struct {
	tail *jsonlTail
	seen map[string]bool
}

func (s *claudeSource) parse(raw []byte, _ map[string]string) *rec {
	if !bytes.Contains(raw, []byte(`"usage"`)) || !bytes.Contains(raw, []byte(`"assistant"`)) {
		return nil
	}
	var d map[string]any
	if json.Unmarshal(raw, &d) != nil || d["type"] != "assistant" {
		return nil
	}
	m := obj(d["message"])
	u := obj(m["usage"])
	model := str(m["model"])
	if model == "" {
		model = "?"
	}
	if len(u) == 0 || model == "<synthetic>" {
		return nil
	}
	// Claude Code writes one line per content block with the same usage: dedupe
	key := jsonString(m["id"]) + ":" + jsonString(d["requestId"])
	if s.seen[key] {
		return nil
	}
	s.seen[key] = true
	ts, ok := iso(str(d["timestamp"]))
	if !ok {
		return nil
	}
	return &rec{ts: ts, model: model, inp: i64(u["input_tokens"]), out: i64(u["output_tokens"]),
		cacheRead: i64(u["cache_read_input_tokens"]), cacheWrite: i64(u["cache_creation_input_tokens"])}
}

// jsonString mimics Python's f"{value}" for the dedupe key (None → "None").
func jsonString(v any) string {
	if v == nil {
		return "None"
	}
	if s, ok := v.(string); ok {
		return s
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func (s *claudeSource) collect(now float64) *ToolUsage {
	t := newTool("claude", "Claude Code", which("claude") || isDir(claudeProjects()))
	t.records = s.tail.scan(claudeProjects(), now-window7d, s.parse)
	if len(s.seen) > 500_000 {
		s.seen = map[string]bool{}
	}
	files, _ := filepath.Glob(filepath.Join(claudeSessions(), "*.json"))
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var d map[string]any
		if json.Unmarshal(data, &d) != nil {
			continue
		}
		kind := str(d["kind"])
		pid := int(i64(d["pid"]))
		if (kind == "" || kind == "interactive") && pid > 0 && procinfo.Alive(pid) {
			t.Active++
			if d["status"] == "busy" {
				t.Busy++
			}
		}
	}
	t.Auth = limits.AuthStatus("claude")
	t.LimitsEnabled = limits.IsEnabled()
	lim := limits.Read()
	t.LimitsSeen = lim != nil
	if t.LimitsEnabled {
		if lim != nil {
			t.LimitsUpdated = fp(lim.Updated)
			for _, w := range lim.Windows {
				t.Limits = append(t.Limits, Limit{Name: w.Name, Pct: w.Pct, ResetsAt: w.ResetsAt})
			}
			if !lim.Available {
				t.Note = &Note{Msgid: "Plan limits do not apply to this login (API key, Bedrock or Vertex)."}
			}
		}
	}
	return t
}

// ---------- OpenCode ----------

type opencodeSource struct{}

func (opencodeSource) collect(now float64) *ToolUsage {
	db := opencodeDB()
	_, statErr := os.Stat(db)
	t := newTool("opencode", "OpenCode", which("opencode") || statErr == nil)
	if statErr == nil {
		if err := readOpenCode(db, now, t); err != nil {
			t.Note = &Note{Msgid: "Could not read the database: {error}", Args: map[string]string{"error": err.Error()}}
			t.records = nil
		}
	}
	t.Active = procinfo.ProcsNamed("opencode")
	return t
}

func readOpenCode(db string, now float64, t *ToolUsage) error {
	con, err := sql.Open("sqlite", "file:"+filepath.ToSlash(db)+"?mode=ro&_pragma=busy_timeout(2000)")
	if err != nil {
		return err
	}
	defer con.Close()
	rows, err := con.Query("select time_created, data from message where time_created >= ?", int64((now-window7d)*1000))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var ms int64
		var data string
		if rows.Scan(&ms, &data) != nil {
			continue
		}
		var d map[string]any
		if json.Unmarshal([]byte(data), &d) != nil {
			continue
		}
		tok := obj(d["tokens"])
		if d["role"] != "assistant" || len(tok) == 0 {
			continue
		}
		cache := obj(tok["cache"])
		model := str(d["modelID"])
		if model == "" {
			model = "?"
		}
		r := rec{ts: float64(ms) / 1000, model: model, inp: i64(tok["input"]),
			out: i64(tok["output"]) + i64(tok["reasoning"]), cacheRead: i64(cache["read"]), cacheWrite: i64(cache["write"])}
		if c, ok := d["cost"].(float64); ok {
			r.cost = fp(c)
		}
		t.records = append(t.records, r)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var last sql.NullInt64
	if con.QueryRow("select max(time_created) from message").Scan(&last) == nil && last.Valid && last.Int64 != 0 {
		t.LastUsed = fp(float64(last.Int64) / 1000)
	}
	return nil
}

// ---------- Codex ----------

type codexSource struct {
	tail       *jsonlTail
	lastTS     float64
	lastLimits map[string]any
}

func (s *codexSource) parse(raw []byte, ctx map[string]string) *rec {
	if !bytes.Contains(raw, []byte("token_count")) && !bytes.Contains(raw, []byte("turn_context")) {
		return nil
	}
	var d map[string]any
	if json.Unmarshal(raw, &d) != nil {
		return nil
	}
	p := obj(d["payload"])
	if d["type"] == "turn_context" || p["type"] == "turn_context" {
		if m := str(p["model"]); m != "" {
			ctx["model"] = m
		}
		return nil
	}
	if p["type"] != "token_count" {
		return nil
	}
	ts, ok := iso(str(d["timestamp"]))
	if !ok {
		ts = float64(time.Now().UnixNano()) / 1e9
	}
	if rl := obj(p["rate_limits"]); len(rl) > 0 && (s.lastLimits == nil || ts >= s.lastTS) {
		s.lastTS, s.lastLimits = ts, rl
	}
	u := obj(obj(p["info"])["last_token_usage"])
	if len(u) == 0 {
		return nil
	}
	model := ctx["model"]
	if model == "" {
		model = "?"
	}
	cached := i64(u["cached_input_tokens"])
	return &rec{ts: ts, model: model, inp: i64(u["input_tokens"]) - cached,
		out: i64(u["output_tokens"]) + i64(u["reasoning_output_tokens"]), cacheRead: cached}
}

func (s *codexSource) collect(now float64) *ToolUsage {
	t := newTool("codex", "Codex", which("codex"))
	t.records = s.tail.scan(codexSessions(), now-window7d, s.parse)
	if s.lastLimits != nil {
		// Names are in English and translated when displayed.
		for _, kn := range [][2]string{{"primary", "Short window"}, {"secondary", "Weekly"}} {
			w := obj(s.lastLimits[kn[0]])
			pct, ok := w["used_percent"].(float64)
			if !ok {
				continue
			}
			name := kn[1]
			if mins, ok := w["window_minutes"].(float64); ok && mins != 0 {
				switch {
				case mins < 1440:
					name = strconv.Itoa(int(mins)/60) + "h"
				case mins >= 10080:
					name = "Weekly"
				default:
					name = strconv.Itoa(int(mins)/1440) + "d"
				}
			}
			var reset *float64
			if r, ok := w["resets_at"].(float64); ok {
				reset = fp(r)
			} else if in, ok := w["resets_in_seconds"].(float64); ok {
				reset = fp(s.lastTS + in)
			}
			t.Limits = append(t.Limits, Limit{Name: name, Pct: pct, ResetsAt: reset})
		}
		t.LimitsUpdated = fp(s.lastTS)
	}
	t.Active = procinfo.ProcsNamed("codex")
	if t.Installed {
		t.Auth = limits.AuthStatus("codex")
	}
	return t
}

// ---------- collector ----------

type source interface{ collect(now float64) *ToolUsage }

// Collector keeps the incremental state between calls (keep one around).
type Collector struct {
	mu      sync.Mutex
	sources []source
	names   [][2]string
}

func NewCollector() *Collector {
	return &Collector{
		sources: []source{
			&claudeSource{tail: newTail(), seen: map[string]bool{}},
			opencodeSource{},
			&codexSource{tail: newTail()},
		},
		names: [][2]string{{"claude", "Claude Code"}, {"opencode", "OpenCode"}, {"codex", "Codex"}},
	}
}

// Collect gathers everything. Repeated calls are incremental (fast).
func (c *Collector) Collect(now time.Time) []*ToolUsage {
	c.mu.Lock()
	defer c.mu.Unlock()
	nowf := float64(now.UnixNano()) / 1e9
	y, m, d := now.Date()
	midnight := float64(time.Date(y, m, d, 0, 0, 0, 0, now.Location()).Unix())
	out := []*ToolUsage{}
	for i, src := range c.sources {
		t := safeCollect(src, nowf, c.names[i])
		recs := t.records
		t.records = nil
		t.HasData = len(recs) > 0
		t.Windows = map[string]*Agg{"5h": {}, "today": {}, "7d": {}}
		models := map[string]int64{}
		for _, r := range recs {
			if t.LastUsed == nil || r.ts > *t.LastUsed {
				t.LastUsed = fp(r.ts)
			}
			t.Windows["7d"].add(r)
			if r.ts >= midnight {
				t.Windows["today"].add(r)
			}
			if r.ts >= nowf-5*3600 {
				t.Windows["5h"].add(r)
			}
			models[r.model] += r.total()
			if age := int(math.Floor((nowf - r.ts) / 3600)); age >= 0 && age < 24 {
				t.Hourly[23-age] += r.total()
			}
		}
		for m, n := range models {
			t.Models = append(t.Models, ModelShare{m, n})
		}
		sort.SliceStable(t.Models, func(a, b int) bool {
			if t.Models[a].Tokens != t.Models[b].Tokens {
				return t.Models[a].Tokens > t.Models[b].Tokens
			}
			return t.Models[a].Model < t.Models[b].Model
		})
		if t.Installed || t.HasData {
			t.Accounts = []accounts.Account{}
			if accounts.Supported(t.ID) && t.Installed {
				list, err := accounts.List(t.ID)
				if list != nil {
					t.Accounts = list
				}
				if err != nil {
					t.AccountsNote = err.Error()
				}
			}
			out = append(out, t)
		}
	}
	return out
}

// safeCollect: one broken source does not take down the others.
func safeCollect(src source, now float64, name [2]string) (t *ToolUsage) {
	defer func() {
		if e := recover(); e != nil {
			t = newTool(name[0], name[1], true)
			t.Note = &Note{Msgid: "Read error: {error}", Args: map[string]string{"error": toString(e)}}
		}
	}()
	return src.collect(now)
}

func toString(v any) string {
	if e, ok := v.(error); ok {
		return e.Error()
	}
	b, _ := json.Marshal(v)
	return string(b)
}
