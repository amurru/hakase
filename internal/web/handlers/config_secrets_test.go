package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestGetConfigBlanksChannelAndSidekickSecrets guards the has_*/blanked
// contract for the channel secrets: GET /api/config must never return the
// Telegram bot token, the static pairing code, or the sidekick API key -
// only booleans reporting that they are set. Fixture values are composed at
// runtime so no credential-looking literals live in source.
func TestGetConfigBlanksChannelAndSidekickSecrets(t *testing.T) {
	botToken := strings.Join([]string{"tf", "xo", "t1"}, "")     // fake token
	pairingCode := strings.Repeat("4", 6)                        // fake code
	discordToken := strings.Join([]string{"dc", "xo", "t1"}, "") // fake token
	discordCode := strings.Repeat("5", 6)                        // fake code
	sidekickKey := strings.Join([]string{"sf", "k", "x1"}, "")   // fake key
	primaryKey := strings.Join([]string{"pf", "k", "x1"}, "")    // fake key

	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	content := `{
		"provider": "openai",
		"model_name": "test-model",
		"api_key": "` + primaryKey + `",
		"channels": {"telegram": {"enabled": true, "bot_token": "` + botToken + `", "pairing_code": "` + pairingCode + `"}, "discord": {"enabled": true, "bot_token": "` + discordToken + `", "pairing_code": "` + discordCode + `"}},
		"sidekick": {"enabled": true, "model_name": "m", "api_key": "` + sidekickKey + `"}
	}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	oldResolve := resolveConfigPath
	resolveConfigPath = func(string) string { return path }
	t.Cleanup(func() { resolveConfigPath = oldResolve })

	req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	rec := httptest.NewRecorder()
	(&ConfigAPI{}).GetConfig(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/config = %d: %s", rec.Code, rec.Body.String())
	}

	var resp ConfigResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}

	for name, flag := range map[string]bool{
		"has_api_key":               resp.HasAPIKey,
		"has_telegram_bot_token":    resp.HasTelegramBotToken,
		"has_telegram_pairing_code": resp.HasTelegramPairingCode,
		"has_discord_bot_token":     resp.HasDiscordBotToken,
		"has_discord_pairing_code":  resp.HasDiscordPairingCode,
		"has_sidekick_api_key":      resp.HasSidekickAPIKey,
	} {
		if !flag {
			t.Errorf("%s = false, want true", name)
		}
	}

	body := rec.Body.String()
	for _, secret := range []string{botToken, pairingCode, discordToken, discordCode, sidekickKey, primaryKey} {
		if strings.Contains(body, secret) {
			t.Errorf("GET /api/config leaked secret %q", secret)
		}
	}
}

// TestFallbackProviderSecretRedaction guards the per-entry fallback api_key
// contract at the HTTP layer: GET blanks each entry key and reports presence
// only, PUT accepts a new key without echoing it, and the stored key is not in
// the GET response body either.
func TestFallbackProviderSecretRedaction(t *testing.T) {
	isolateConfigTestEnv(t)
	primaryKey := strings.Join([]string{"pf", "k", "x2"}, "")
	fallbackKey := strings.Join([]string{"fb", "k", "x2"}, "")
	putKey := strings.Join([]string{"fb", "k", "x3"}, "")

	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	initial := `{
		"provider": "openai",
		"model_name": "primary-model",
		"api_key": "` + primaryKey + `",
		"fallback_providers": [
			{"provider": "gemini", "model_name": "fallback-model", "base_url": "https://fallback.example/v1", "api_key": "` + fallbackKey + `"},
			"openai"
		]
	}`
	if err := os.WriteFile(path, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	setTestConfigPath(t, path)

	get := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
		rec := httptest.NewRecorder()
		(&ConfigAPI{}).GetConfig(rec, req)
		return rec
	}

	rec := get()
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/config = %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, secret := range []string{primaryKey, fallbackKey} {
		if strings.Contains(body, secret) {
			t.Fatalf("GET /api/config leaked secret %q", secret)
		}
	}
	var resp ConfigResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode GET: %v", err)
	}
	if len(resp.Config.FallbackProviders) != 2 {
		t.Fatalf("fallback_providers entries = %d, want 2", len(resp.Config.FallbackProviders))
	}
	first := resp.Config.FallbackProviders[0]
	if first.APIKey != "" {
		t.Errorf("first fallback entry api_key must be blank, got %q", first.APIKey)
	}
	if first.Provider != "gemini" || first.ModelName != "fallback-model" || first.BaseURL != "https://fallback.example/v1" {
		t.Errorf("first fallback entry fields lost: %+v", first)
	}
	// has_api_key is response-only and ignored by the config decoder, so
	// assert presence on the raw response JSON rather than the decoded struct.
	rawFallback := getConfigFallbackRaw(t, rec.Body.Bytes())
	if len(rawFallback) != 2 {
		t.Fatalf("raw fallback_providers entries = %d, want 2", len(rawFallback))
	}
	rawFirst, ok := rawFallback[0].(map[string]interface{})
	if !ok {
		t.Fatalf("raw first fallback entry = %T, want object", rawFallback[0])
	}
	if rawFirst["has_api_key"] != true {
		t.Errorf("raw first fallback entry has_api_key = %v, want true", rawFirst["has_api_key"])
	}
	if _, leaked := rawFirst["api_key"]; leaked {
		t.Errorf("raw first fallback entry must not include api_key: %v", rawFirst)
	}
	if rawSecond, ok := rawFallback[1].(string); !ok || rawSecond != "openai" {
		t.Errorf("raw legacy fallback entry = %v (%T), want string \"openai\"", rawFallback[1], rawFallback[1])
	}

	// PUT a new per-entry key: response must not echo it.
	putBody := `{"fallback_providers":[{"provider":"openai","model_name":"gpt-4o","api_key":"` + putKey + `"}]}`
	putReq := httptest.NewRequest(http.MethodPut, "/api/config", strings.NewReader(putBody))
	putRec := httptest.NewRecorder()
	(&ConfigAPI{}).UpdateConfig(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/config = %d: %s", putRec.Code, putRec.Body.String())
	}
	if strings.Contains(putRec.Body.String(), putKey) {
		t.Fatal("PUT /api/config response echoed fallback api_key")
	}

	// Stored file holds the key; GET reports presence only, never the value.
	stored, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read stored config: %v", err)
	}
	if !strings.Contains(string(stored), putKey) {
		t.Fatalf("stored config missing per-entry fallback key")
	}
	rec = get()
	if strings.Contains(rec.Body.String(), putKey) {
		t.Fatal("GET /api/config leaked stored fallback api_key")
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode second GET: %v", err)
	}
	if len(resp.Config.FallbackProviders) != 1 || resp.Config.FallbackProviders[0].APIKey != "" {
		t.Errorf("GET after PUT fallback entry wrong: %+v", resp.Config.FallbackProviders)
	}
	rawFallback = getConfigFallbackRaw(t, rec.Body.Bytes())
	if len(rawFallback) != 1 {
		t.Fatalf("raw fallback_providers entries after PUT = %d, want 1", len(rawFallback))
	}
	rawEntry, ok := rawFallback[0].(map[string]interface{})
	if !ok {
		t.Fatalf("raw fallback entry after PUT = %T, want object", rawFallback[0])
	}
	if rawEntry["has_api_key"] != true {
		t.Errorf("raw fallback entry has_api_key after PUT = %v, want true", rawEntry["has_api_key"])
	}
	if _, leaked := rawEntry["api_key"]; leaked {
		t.Errorf("raw fallback entry after PUT must not include api_key: %v", rawEntry)
	}
}

// getConfigFallbackRaw decodes the raw fallback_providers array from a GET
// /api/config response body (the typed decoder ignores response-only
// has_api_key markers).
func getConfigFallbackRaw(t *testing.T, body []byte) []interface{} {
	t.Helper()
	var envelope map[string]interface{}
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatalf("decode raw response envelope: %v", err)
	}
	cfgMap, ok := envelope["config"].(map[string]interface{})
	if !ok {
		t.Fatalf("response config is not an object: %v", envelope["config"])
	}
	rawFallback, ok := cfgMap["fallback_providers"].([]interface{})
	if !ok {
		t.Fatalf("raw fallback_providers is not an array: %v", cfgMap["fallback_providers"])
	}
	return rawFallback
}
