package accounts

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func setup(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	t.Setenv("MATIZ_CONFIG_DIR", filepath.Join(d, "matiz"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(d, "claude"))
	t.Setenv("CODEX_HOME", filepath.Join(d, "codex"))
	t.Setenv("MATIZ_OPENCODE_DATA", filepath.Join(d, "opencode"))
	return d
}

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o700)
	data, _ := json.Marshal(v)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func readJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func claudeLogin(t *testing.T, uuid, email, token string) {
	t.Helper()
	creds := map[string]any{"mcpOAuth": map[string]any{"srv": map[string]any{"accessToken": "mcp"}}}
	if c, err := os.ReadFile(claudeCreds()); err == nil {
		json.Unmarshal(c, &creds)
	}
	creds["claudeAiOauth"] = map[string]any{"accountUuid": uuid, "organizationUuid": "org-" + uuid,
		"refreshToken": token, "subscriptionType": "pro"}
	writeJSON(t, claudeCreds(), creds)
	global := map[string]any{"numStartups": 7.0, "projects": map[string]any{"/x": map[string]any{}}}
	if g, err := os.ReadFile(claudeGlobal()); err == nil {
		json.Unmarshal(g, &global)
	}
	global["oauthAccount"] = map[string]any{"accountUuid": uuid, "emailAddress": email, "organizationName": email + "'s Organization"}
	writeJSON(t, claudeGlobal(), global)
}

func activeID(t *testing.T, tool string) (string, []Account) {
	t.Helper()
	list, err := List(tool)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range list {
		if a.Active {
			return a.ID, list
		}
	}
	return "", list
}

func TestClaudeSwitchKeepsSharedData(t *testing.T) {
	setup(t)
	claudeLogin(t, "A", "a@x.com", "tokA")
	idA, _ := activeID(t, "claude")
	if err := Logout("claude"); err != nil {
		t.Fatal(err)
	}
	if id, _ := activeID(t, "claude"); id != "" {
		t.Fatalf("still logged in after Logout: %s", id)
	}
	claudeLogin(t, "B", "b@x.com", "tokB")
	idB, list := activeID(t, "claude")
	if idA == "" || idB == "" || idA == idB || len(list) != 2 {
		t.Fatalf("accounts: %+v", list)
	}
	if list[0].Label != "b@x.com" || list[0].Detail != "pro" {
		t.Errorf("label/detail: %+v", list[0])
	}

	// the token of A was refreshed meanwhile? Switch must keep B's latest token
	creds := readJSON(t, claudeCreds())
	creds["claudeAiOauth"].(map[string]any)["refreshToken"] = "tokB2"
	writeJSON(t, claudeCreds(), creds)

	if err := Switch("claude", idA); err != nil {
		t.Fatal(err)
	}
	creds = readJSON(t, claudeCreds())
	if creds["claudeAiOauth"].(map[string]any)["refreshToken"] != "tokA" || creds["mcpOAuth"] == nil {
		t.Fatalf("credentials after switch: %v", creds)
	}
	global := readJSON(t, claudeGlobal())
	if global["oauthAccount"].(map[string]any)["emailAddress"] != "a@x.com" || global["numStartups"] != 7.0 || global["projects"] == nil {
		t.Fatalf("global config after switch: %v", global)
	}
	if err := Switch("claude", idB); err != nil {
		t.Fatal(err)
	}
	if tok := readJSON(t, claudeCreds())["claudeAiOauth"].(map[string]any)["refreshToken"]; tok != "tokB2" {
		t.Fatalf("refreshed token of B lost: %v", tok)
	}
	if st, _ := os.Stat(claudeCreds()); st.Mode().Perm() != 0o644 {
		t.Errorf("permissions changed: %v", st.Mode().Perm()) // kept as the tool left them
	}
	files, _ := os.ReadDir(dir("claude"))
	for _, f := range files {
		if st, _ := os.Stat(filepath.Join(dir("claude"), f.Name())); st.Mode().Perm() != 0o600 {
			t.Errorf("saved login %s is not private", f.Name())
		}
	}
}

func TestRemoveAndRename(t *testing.T) {
	setup(t)
	claudeLogin(t, "A", "a@x.com", "tokA")
	idA, _ := activeID(t, "claude")
	if err := Remove("claude", idA); err == nil {
		t.Fatal("removed the active account")
	}
	if err := Rename("claude", idA, "Work"); err != nil {
		t.Fatal(err)
	}
	if _, list := activeID(t, "claude"); list[0].Label != "Work" {
		t.Fatalf("rename lost on capture: %+v", list)
	}
	Logout("claude")
	if err := Remove("claude", idA); err != nil {
		t.Fatal(err)
	}
	if _, list := activeID(t, "claude"); len(list) != 0 {
		t.Fatalf("not removed: %+v", list)
	}
}

func TestCodex(t *testing.T) {
	setup(t)
	claims, _ := json.Marshal(map[string]any{"email": "c@x.com",
		"https://api.openai.com/auth": map[string]any{"chatgpt_plan_type": "plus"}})
	idTok := "h." + base64.RawURLEncoding.EncodeToString(claims) + ".s"
	writeJSON(t, codexAuth(), map[string]any{"OPENAI_API_KEY": nil,
		"tokens": map[string]any{"id_token": idTok, "refresh_token": "r", "account_id": "acc1"}})
	id1, list := activeID(t, "codex")
	if id1 != "codex:acct:acc1" || list[0].Label != "c@x.com" || list[0].Detail != "ChatGPT plus" {
		t.Fatalf("codex: %+v", list)
	}
	Logout("codex")
	writeJSON(t, codexAuth(), map[string]any{"OPENAI_API_KEY": "test-api-key-1234"})
	id2, list := activeID(t, "codex")
	if id2 == "" || list[0].Detail != "…1234" || len(list) != 2 {
		t.Fatalf("codex api key: %+v", list)
	}
	if err := Switch("codex", id1); err != nil {
		t.Fatal(err)
	}
	if readJSON(t, codexAuth())["tokens"] == nil {
		t.Fatal("codex login not restored")
	}
}

func TestOpenCode(t *testing.T) {
	setup(t)
	writeJSON(t, opencodeAuth(), map[string]any{"anthropic": map[string]any{"type": "api", "key": "k1"}})
	id1, _ := activeID(t, "opencode")
	Logout("opencode")
	if id, _ := activeID(t, "opencode"); id != "" {
		t.Fatal("still logged in")
	}
	writeJSON(t, opencodeAuth(), map[string]any{"openai": map[string]any{"type": "api", "key": "k2"}})
	id2, list := activeID(t, "opencode")
	if id1 == id2 || len(list) != 2 || list[0].Label != "openai" {
		t.Fatalf("opencode: %+v", list)
	}
	if err := Switch("opencode", id1); err != nil {
		t.Fatal(err)
	}
	if readJSON(t, opencodeAuth())["anthropic"] == nil {
		t.Fatal("opencode login not restored")
	}
}

func TestUnknown(t *testing.T) {
	setup(t)
	if _, err := List("nope"); err != ErrUnknownTool {
		t.Fatal(err)
	}
	if err := Switch("claude", "missing"); err == nil {
		t.Fatal("switched to a missing account")
	}
}
