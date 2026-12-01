package limits

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const sample = `{"model":{"display_name":"Opus"},"rate_limits_available":true,"rate_limits":{
 "five_hour":{"used_percentage":42.5,"resets_at":"2026-11-12T03:00:00Z"},
 "seven_day":{"used_percentage":71,"resets_at":"2026-11-15T12:00:00Z"},
 "seven_day_opus":null}}`

func setup(t *testing.T) (settings string, original map[string]any) {
	d := t.TempDir()
	settings = filepath.Join(d, "settings.json")
	original = map[string]any{"type": "command", "command": "cat >/dev/null; echo ORIGINAL-STATUSLINE", "padding": float64(1)}
	data, _ := json.Marshal(map[string]any{"model": "opus", "statusLine": original})
	os.WriteFile(settings, data, 0o600)
	t.Setenv("MATIZ_CLAUDE_SETTINGS", settings)
	t.Setenv("MATIZ_STATE_DIR", filepath.Join(d, "state"))
	t.Setenv("MATIZ_CONFIG_DIR", filepath.Join(d, "config"))
	return
}

func readJSON(t *testing.T, p string) map[string]any {
	var m map[string]any
	data, _ := os.ReadFile(p)
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestCycle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("runs the status line through /bin/sh")
	}
	settings, original := setup(t)
	if err := Enable("/nonexistent/matiz-core"); err != nil {
		t.Fatal(err)
	}
	s := readJSON(t, settings)
	sl := s["statusLine"].(map[string]any)
	if !strings.Contains(sl["command"].(string), Mark) || sl["padding"] != float64(1) || s["model"] != "opus" {
		t.Fatalf("settings after enable: %v", s)
	}
	if _, err := os.Stat(settings + ".matiz-bak"); err != nil {
		t.Fatal("no backup")
	}
	if !IsEnabled() {
		t.Fatal("IsEnabled = false")
	}
	// matiz-core missing → the command falls back to the original status line
	out, _ := exec.Command("/bin/sh", "-c", sl["command"].(string)).Output()
	if strings.TrimSpace(string(out)) != "ORIGINAL-STATUSLINE" {
		t.Fatalf("fallback output %q", out)
	}
	// the relay itself records the limits and runs the original
	var buf bytes.Buffer
	if code := Statusline(strings.NewReader(sample), &buf); code != 0 || strings.TrimSpace(buf.String()) != "ORIGINAL-STATUSLINE" {
		t.Fatalf("Statusline = %d %q", code, buf.String())
	}
	lim := Read()
	if lim == nil || len(lim.Windows) != 2 || lim.Windows[0].Name != "5h" || lim.Windows[0].Pct != 42.5 ||
		lim.Windows[1].Name != "Weekly" || lim.Windows[0].ResetsAt == nil {
		t.Fatalf("limits = %+v", lim)
	}
	Enable("/x") // idempotent
	if err := Disable(); err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(readJSON(t, settings)["statusLine"])
	want, _ := json.Marshal(original)
	if string(got) != string(want) {
		t.Fatalf("restored %s, want %s", got, want)
	}
}

func TestLegacyPortugueseFile(t *testing.T) {
	setup(t)
	os.MkdirAll(os.Getenv("MATIZ_STATE_DIR"), 0o700)
	os.WriteFile(LimitsFile(), []byte(`{"atualizado":1,"disponivel":true,"janelas":[{"chave":"seven_day","nome":"Semanal","pct":5,"reinicia":null}]}`), 0o600)
	lim := Read()
	if lim == nil || lim.Windows[0].Name != "Weekly" || lim.Updated != 1 {
		t.Fatalf("got %+v", lim)
	}
}

func TestAPIKeyLoginHasNoLimits(t *testing.T) {
	info := Extract(map[string]any{"rate_limits_available": false, "rate_limits": nil})
	if info == nil || info.Available || len(info.Windows) != 0 {
		t.Fatalf("got %+v", info)
	}
	if Extract(map[string]any{}) != nil {
		t.Fatal("empty payload must record nothing")
	}
}

func TestUpgradeReplacesOtherRelay(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MATIZ_CLAUDE_SETTINGS", filepath.Join(dir, "settings.json"))
	t.Setenv("MATIZ_CONFIG_DIR", dir)
	orig := map[string]any{"type": "command", "command": "orca-statusline"}
	if err := writeJSON(originalFile(), map[string]any{"statusLine": orig}, false); err != nil {
		t.Fatal(err)
	}
	old := map[string]any{"type": "command", "command": "if [ -f '/x/bin/matiz-statusline' ]; then exec python3 '/x/bin/matiz-statusline'; else orca-statusline\nfi"}
	if err := writeJSON(SettingsPath(), map[string]any{"statusLine": old, "other": 1}, true); err != nil {
		t.Fatal(err)
	}
	changed, err := Upgrade("/opt/matiz-core")
	if err != nil || !changed {
		t.Fatalf("Upgrade: changed=%v err=%v", changed, err)
	}
	s := readSettings()
	cmd := statusCommand(s["statusLine"])
	if !strings.Contains(cmd, "'/opt/matiz-core' statusline") || !strings.Contains(cmd, "orca-statusline") || s["other"] == nil {
		t.Fatalf("unexpected settings after upgrade: %v", s)
	}
	if changed, _ := Upgrade("/opt/matiz-core"); changed {
		t.Fatal("second Upgrade should be a no-op")
	}
}
