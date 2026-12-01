package usage

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestClaudeAndCodexLogs(t *testing.T) {
	d := t.TempDir()
	t.Setenv("MATIZ_CLAUDE_PROJECTS", filepath.Join(d, "projects"))
	t.Setenv("MATIZ_CLAUDE_SESSIONS", filepath.Join(d, "sessions"))
	t.Setenv("MATIZ_CODEX_SESSIONS", filepath.Join(d, "codex"))
	t.Setenv("MATIZ_OPENCODE_DB", filepath.Join(d, "none.db"))
	t.Setenv("MATIZ_CLAUDE_SETTINGS", filepath.Join(d, "settings.json"))
	t.Setenv("MATIZ_CONFIG_DIR", filepath.Join(d, "config")) // saved accounts
	t.Setenv("MATIZ_STATE_DIR", filepath.Join(d, "state"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(d, "claude"))
	t.Setenv("CODEX_HOME", filepath.Join(d, "codexhome"))
	t.Setenv("MATIZ_OPENCODE_DATA", filepath.Join(d, "opencode"))
	t.Setenv("PATH", d) // no claude/codex binaries → no auth calls

	now := time.Now()
	ts := func(ago time.Duration) string { return now.Add(-ago).UTC().Format(time.RFC3339Nano) }
	line := func(id, req string, ago time.Duration, in, out int) string {
		return fmt.Sprintf(`{"type":"assistant","requestId":"%s","timestamp":"%s","message":{"id":"%s","model":"claude-x","usage":{"input_tokens":%d,"output_tokens":%d,"cache_read_input_tokens":10,"cache_creation_input_tokens":0}}}`+"\n", req, ts(ago), id, in, out)
	}
	os.MkdirAll(filepath.Join(d, "projects", "p"), 0o700)
	f := filepath.Join(d, "projects", "p", "s.jsonl")
	os.WriteFile(f, []byte(
		line("m1", "r1", time.Hour, 100, 5)+
			line("m1", "r1", time.Hour, 100, 5)+ // same message, another content block: deduped
			line("m2", "r2", 6*time.Hour, 1, 1)+
			line("m3", "r3", 8*24*time.Hour, 9, 9)+ // older than 7 days
			`{"type":"user"}`+"\n"), 0o600)

	os.MkdirAll(filepath.Join(d, "codex", "2026"), 0o700)
	os.WriteFile(filepath.Join(d, "codex", "2026", "c.jsonl"), []byte(
		`{"type":"turn_context","payload":{"model":"gpt-x"}}`+"\n"+
			`{"timestamp":"`+ts(time.Minute)+`","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":50,"cached_input_tokens":20,"output_tokens":3,"reasoning_output_tokens":2}},"rate_limits":{"primary":{"used_percent":12,"window_minutes":300,"resets_in_seconds":60},"secondary":{"used_percent":40,"window_minutes":10080}}}}`+"\n"), 0o600)

	c := NewCollector()
	byID := map[string]*ToolUsage{}
	for _, tu := range c.Collect(now) {
		byID[tu.ID] = tu
	}
	cl := byID["claude"]
	if cl == nil || cl.Windows["7d"].Messages != 2 || cl.Windows["5h"].Messages != 1 || cl.Windows["5h"].Inp != 100 {
		t.Fatalf("claude: %+v", cl)
	}
	if cl.Hourly[22] != 115 || cl.Models[0].Model != "claude-x" {
		t.Fatalf("hourly/models: %v %v", cl.Hourly, cl.Models)
	}
	cx := byID["codex"]
	if cx == nil || cx.Windows["7d"].Inp != 30 || cx.Windows["7d"].CacheRead != 20 || cx.Windows["7d"].Out != 5 ||
		len(cx.Limits) != 2 || cx.Limits[0].Name != "5h" || cx.Limits[1].Name != "Weekly" || cx.Models[0].Model != "gpt-x" {
		t.Fatalf("codex: %+v", cx)
	}

	// incremental: only appended lines are read; still deduped
	fh, _ := os.OpenFile(f, os.O_APPEND|os.O_WRONLY, 0)
	fh.WriteString(line("m4", "r4", time.Minute, 7, 7) + line("m1", "r1", time.Hour, 100, 5))
	fh.Close()
	for _, tu := range c.Collect(now) {
		if tu.ID == "claude" && tu.Windows["7d"].Messages != 3 {
			t.Fatalf("after append: %d messages", tu.Windows["7d"].Messages)
		}
	}
}
