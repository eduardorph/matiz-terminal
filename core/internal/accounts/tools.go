package accounts

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"matiz/core/internal/paths"
)

// ---------------- Claude Code ----------------
//
// The login is the "claudeAiOauth" entry of <config>/.credentials.json (the
// same file keeps MCP tokens, which stay shared) plus "oauthAccount" in the
// global config (~/.claude.json, or <config>/.claude.json with
// CLAUDE_CONFIG_DIR). On macOS Claude Code keeps it in the Keychain instead.

type claudeTool struct{}

func claudeDir() string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d
	}
	return paths.EnvOr("", ".claude")
}

func claudeCreds() string { return filepath.Join(claudeDir(), ".credentials.json") }

func claudeGlobal() string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return filepath.Join(d, ".claude.json")
	}
	return paths.EnvOr("", ".claude.json")
}

var errKeychain = errors.New("on macOS the Claude Code login is in the Keychain; switching accounts is not supported there yet")

type claudeData struct {
	OAuth   json.RawMessage `json:"claudeAiOauth"`
	Account json.RawMessage `json:"oauthAccount,omitempty"`
}

func (claudeTool) live() (*stored, error) {
	creds, err := readObject(claudeCreds())
	if err != nil {
		return nil, err
	}
	oauth := creds["claudeAiOauth"]
	if !present(oauth) {
		if runtime.GOOS == "darwin" {
			return nil, errKeychain
		}
		return nil, nil
	}
	var o struct {
		AccountUUID      string `json:"accountUuid"`
		OrganizationUUID string `json:"organizationUuid"`
		SubscriptionType string `json:"subscriptionType"`
		RefreshToken     string `json:"refreshToken"`
	}
	json.Unmarshal(oauth, &o)
	global, _ := readObject(claudeGlobal())
	acct := global["oauthAccount"]
	var a struct {
		AccountUUID      string `json:"accountUuid"`
		Email            string `json:"emailAddress"`
		OrganizationUUID string `json:"organizationUuid"`
		OrganizationName string `json:"organizationName"`
	}
	if present(acct) {
		json.Unmarshal(acct, &a)
	}
	// oauthAccount must describe the same account as the token, or it is stale
	if a.AccountUUID != "" && o.AccountUUID != "" && a.AccountUUID != o.AccountUUID {
		acct, a.Email, a.OrganizationName = nil, "", ""
	}
	id := "claude:" + o.AccountUUID + ":" + o.OrganizationUUID
	if o.AccountUUID == "" {
		id = "claude:token:" + shortHash(o.RefreshToken)
	}
	label := a.Email
	if label == "" {
		label = "Claude"
	}
	var detail []string
	if a.OrganizationName != "" && !strings.Contains(a.OrganizationName, a.Email) {
		detail = append(detail, a.OrganizationName)
	}
	if o.SubscriptionType != "" {
		detail = append(detail, o.SubscriptionType)
	}
	data, err := json.Marshal(claudeData{OAuth: oauth, Account: acct})
	if err != nil {
		return nil, err
	}
	return &stored{ID: id, Label: label, Detail: strings.Join(detail, " · "), Data: data}, nil
}

func (claudeTool) apply(raw json.RawMessage) error {
	var d claudeData
	if err := json.Unmarshal(raw, &d); err != nil || !present(d.OAuth) {
		return errors.New("saved Claude login is damaged")
	}
	creds, err := readObject(claudeCreds())
	if err != nil {
		return err
	}
	creds["claudeAiOauth"] = d.OAuth
	if err := writeObject(claudeCreds(), creds, 0o600); err != nil {
		return err
	}
	return setGlobalAccount(d.Account)
}

func (claudeTool) logout() error {
	creds, err := readObject(claudeCreds())
	if err != nil {
		return err
	}
	if _, ok := creds["claudeAiOauth"]; ok {
		delete(creds, "claudeAiOauth")
		if err := writeObject(claudeCreds(), creds, 0o600); err != nil {
			return err
		}
	}
	return setGlobalAccount(nil)
}

func setGlobalAccount(acct json.RawMessage) error {
	global, err := readObject(claudeGlobal())
	if err != nil {
		return err
	}
	if present(acct) {
		global["oauthAccount"] = acct
	} else if _, ok := global["oauthAccount"]; ok {
		delete(global, "oauthAccount")
	} else {
		return nil
	}
	return writeObject(claudeGlobal(), global, 0o600)
}

// ---------------- Codex ----------------
//
// The whole login is $CODEX_HOME/auth.json (default ~/.codex).

type codexTool struct{}

func codexAuth() string {
	if d := os.Getenv("CODEX_HOME"); d != "" {
		return filepath.Join(d, "auth.json")
	}
	return paths.EnvOr("", ".codex", "auth.json")
}

func (codexTool) live() (*stored, error) {
	data, err := os.ReadFile(codexAuth())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var a struct {
		APIKey string `json:"OPENAI_API_KEY"`
		Tokens *struct {
			IDToken      string `json:"id_token"`
			RefreshToken string `json:"refresh_token"`
			AccountID    string `json:"account_id"`
		} `json:"tokens"`
	}
	if err := json.Unmarshal(data, &a); err != nil {
		return nil, err
	}
	s := &stored{Data: json.RawMessage(data)}
	switch {
	case a.Tokens != nil && (a.Tokens.AccountID != "" || a.Tokens.RefreshToken != ""):
		claims := jwtClaims(a.Tokens.IDToken)
		email, _ := claims["email"].(string)
		s.ID = "codex:acct:" + a.Tokens.AccountID
		if a.Tokens.AccountID == "" {
			s.ID = "codex:token:" + shortHash(a.Tokens.RefreshToken)
		}
		s.Label = email
		if s.Label == "" {
			s.Label = "ChatGPT"
		}
		if auth, ok := claims["https://api.openai.com/auth"].(map[string]any); ok {
			if plan, _ := auth["chatgpt_plan_type"].(string); plan != "" {
				s.Detail = "ChatGPT " + plan
			}
		}
		if s.Detail == "" {
			s.Detail = "ChatGPT"
		}
	case a.APIKey != "":
		s.ID = "codex:key:" + shortHash(a.APIKey)
		s.Label, s.Detail = "API key", "…"+tail(a.APIKey, 4)
	default:
		return nil, nil
	}
	return s, nil
}

func (codexTool) apply(raw json.RawMessage) error {
	if !json.Valid(raw) {
		return errors.New("saved Codex login is damaged")
	}
	if err := os.MkdirAll(filepath.Dir(codexAuth()), 0o700); err != nil {
		return err
	}
	return writePrivate(codexAuth(), raw)
}

func (codexTool) logout() error {
	if err := os.Remove(codexAuth()); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// jwtClaims decodes a JWT payload without verifying it (display only).
func jwtClaims(tok string) map[string]any {
	parts := strings.Split(tok, ".")
	if len(parts) < 2 {
		return nil
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return nil
	}
	var m map[string]any
	json.Unmarshal(b, &m)
	return m
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

// ---------------- OpenCode ----------------
//
// The login is auth.json in OpenCode's data folder: one entry per provider.
// An "account" is the whole set of providers and keys.

type opencodeTool struct{}

func opencodeAuth() string {
	if d := os.Getenv("MATIZ_OPENCODE_DATA"); d != "" {
		return filepath.Join(d, "auth.json")
	}
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		return filepath.Join(d, "opencode", "auth.json")
	}
	return paths.EnvOr("", ".local", "share", "opencode", "auth.json")
}

func (opencodeTool) live() (*stored, error) {
	m, err := readObject(opencodeAuth())
	if err != nil || len(m) == 0 {
		return nil, err
	}
	providers := make([]string, 0, len(m))
	var ident []string
	for p, raw := range m {
		providers = append(providers, p)
		var e struct {
			Type      string `json:"type"`
			Key       string `json:"key"`
			AccountID string `json:"accountId"`
			Refresh   string `json:"refresh"`
		}
		json.Unmarshal(raw, &e)
		id := e.Key
		if id == "" {
			id = e.AccountID
		}
		if id == "" {
			id = e.Refresh
		}
		ident = append(ident, p+"="+id)
	}
	sort.Strings(providers)
	sort.Strings(ident)
	h := shortHash(ident...)
	data, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	return &stored{ID: "opencode:" + h, Label: strings.Join(providers, ", "), Detail: "#" + h[:6], Data: data}, nil
}

func (opencodeTool) apply(raw json.RawMessage) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return errors.New("saved OpenCode login is damaged")
	}
	if err := os.MkdirAll(filepath.Dir(opencodeAuth()), 0o700); err != nil {
		return err
	}
	return writeObject(opencodeAuth(), m, 0o600)
}

func (opencodeTool) logout() error {
	if _, err := os.Stat(opencodeAuth()); err != nil {
		return nil
	}
	return writeObject(opencodeAuth(), map[string]json.RawMessage{}, 0o600)
}
