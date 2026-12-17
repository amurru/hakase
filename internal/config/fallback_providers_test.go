package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestFallbackProviderConfigDecodeShapes(t *testing.T) {
	// Legacy string entry.
	var single []FallbackProviderConfig
	if err := json.Unmarshal([]byte(`["openai"]`), &single); err != nil {
		t.Fatalf("decode legacy string: %v", err)
	}
	if len(single) != 1 || single[0].Provider != "openai" {
		t.Fatalf("expected one openai entry, got %+v", single)
	}

	// Mixed string and structured entries preserve order.
	var mixed []FallbackProviderConfig
	body := `[
		"gemini",
		{"provider":"openai","model_name":"gpt-4o-mini","base_url":"https://example.com/v1","api_key":"` + cfgFixtureRedactValue + `"},
		{"provider":"openai-compatible","model_name":"llama3"}
	]`
	if err := json.Unmarshal([]byte(body), &mixed); err != nil {
		t.Fatalf("decode mixed: %v", err)
	}
	if len(mixed) != 3 {
		t.Fatalf("expected 3 entries, got %d", len(mixed))
	}
	if mixed[0].Provider != "gemini" {
		t.Errorf("entry 0 provider = %q, want gemini", mixed[0].Provider)
	}
	if mixed[1].Provider != "openai" || mixed[1].ModelName != "gpt-4o-mini" ||
		mixed[1].BaseURL != "https://example.com/v1" || mixed[1].APIKey != cfgFixtureRedactValue {
		t.Errorf("entry 1 = %+v, want full structured fields", mixed[1])
	}
	if mixed[1].HasAPIKey {
		t.Error("decoded HasAPIKey must be cleared (response-only)")
	}
	if mixed[2].Provider != "openai-compatible" || mixed[2].ModelName != "llama3" {
		t.Errorf("entry 2 = %+v, want openai-compatible/llama3", mixed[2])
	}
}

// has_api_key is a response-only marker: decoding a hand-edited config that
// sets it must not claim a key exists, and marshaling must not emit it when no
// key is present.
func TestFallbackProviderConfigIgnoresResponseOnlyHasAPIKey(t *testing.T) {
	var e FallbackProviderConfig
	if err := json.Unmarshal([]byte(`{"provider":"openai","has_api_key":true}`), &e); err != nil {
		t.Fatalf("decode has_api_key entry: %v", err)
	}
	if e.HasAPIKey {
		t.Error("decoded HasAPIKey = true, want false (response-only marker ignored)")
	}
	if e.Provider != "openai" {
		t.Errorf("Provider = %q, want openai", e.Provider)
	}
	data, err := json.Marshal(e)
	if err != nil {
		t.Fatalf("marshal decoded entry: %v", err)
	}
	if string(data) != `"openai"` {
		t.Errorf("marshaled entry = %s, want legacy string \"openai\" without has_api_key", data)
	}
}

func TestFallbackProviderConfigDecodeRejectsBadShapes(t *testing.T) {
	cases := map[string]string{
		"number":           `[1]`,
		"boolean":          `[true]`,
		"null":             `[null]`,
		"array":            `[["openai"]]`,
		"provider not str": `[{"provider": 1}]`,
		"model not str":    `[{"provider":"openai","model_name":true}]`,
		"base_url not str": `[{"provider":"openai","base_url":[]}]`,
		"api_key not str":  `[{"provider":"openai","api_key":null}]`,
		"unknown field":    `[{"provider":"openai","thinking":true}]`,
		"has_api_key bool": `[{"provider":"openai","has_api_key":"yes"}]`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			var out []FallbackProviderConfig
			if err := json.Unmarshal([]byte(body), &out); err == nil {
				t.Fatalf("expected error for %s, got %+v", body, out)
			}
		})
	}
}

func TestFallbackProviderConfigMarshalShapes(t *testing.T) {
	legacy := FallbackProviderConfig{Provider: "openai"}
	data, err := json.Marshal(legacy)
	if err != nil {
		t.Fatalf("marshal legacy: %v", err)
	}
	if string(data) != `"openai"` {
		t.Errorf("provider-only entry = %s, want \"openai\"", data)
	}

	structured := FallbackProviderConfig{Provider: "openai", ModelName: "gpt-4o", BaseURL: "https://example.com/v1"}
	data, err = json.Marshal(structured)
	if err != nil {
		t.Fatalf("marshal structured: %v", err)
	}
	var wire map[string]interface{}
	if err := json.Unmarshal(data, &wire); err != nil {
		t.Fatalf("unmarshal structured output: %v", err)
	}
	if wire["provider"] != "openai" || wire["model_name"] != "gpt-4o" || wire["base_url"] != "https://example.com/v1" {
		t.Errorf("structured output = %v", wire)
	}
	if _, ok := wire["has_api_key"]; ok {
		t.Errorf("has_api_key should be omitted when no key: %v", wire)
	}
	if _, ok := wire["api_key"]; ok {
		t.Errorf("api_key must never be marshaled: %v", wire)
	}

	withKey := FallbackProviderConfig{Provider: "openai", APIKey: cfgFixtureRedactValue}
	data, err = json.Marshal(withKey)
	if err != nil {
		t.Fatalf("marshal with key: %v", err)
	}
	if strings.Contains(string(data), cfgFixtureRedactValue) {
		t.Fatalf("marshal leaked api_key: %s", data)
	}
	wire = nil
	if err := json.Unmarshal(data, &wire); err != nil {
		t.Fatalf("unmarshal keyed output: %v", err)
	}
	if wire["has_api_key"] != true {
		t.Errorf("has_api_key = %v, want true", wire["has_api_key"])
	}
	if _, ok := wire["api_key"]; ok {
		t.Errorf("api_key must never be marshaled: %v", wire)
	}
}

func TestConfigMarshalJSONRedactsFallbackProvidersDeeply(t *testing.T) {
	cfg := Config{
		Provider:  "gemini",
		ModelName: "gemini-2.5-flash",
		APIKey:    cfgFixtureRedactValue,
		FallbackProviders: []FallbackProviderConfig{
			{Provider: "openai", ModelName: "gpt-4o", BaseURL: "https://example.com/v1", APIKey: cfgFixtureGithubValue},
			{Provider: "gemini"},
		},
	}

	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("MarshalJSON: %v", err)
	}
	raw := string(data)
	if strings.Contains(raw, cfgFixtureGithubValue) {
		t.Fatalf("config JSON leaked fallback api_key: %s", raw)
	}

	var out map[string]interface{}
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("unmarshal output: %v", err)
	}
	fb, ok := out["fallback_providers"].([]interface{})
	if !ok || len(fb) != 2 {
		t.Fatalf("fallback_providers = %v, want 2 entries", out["fallback_providers"])
	}
	first, ok := fb[0].(map[string]interface{})
	if !ok {
		t.Fatalf("structured entry marshal shape = %T, want object", fb[0])
	}
	if first["provider"] != "openai" || first["model_name"] != "gpt-4o" || first["base_url"] != "https://example.com/v1" {
		t.Errorf("first entry fields = %v", first)
	}
	if first["has_api_key"] != true {
		t.Errorf("first entry has_api_key = %v, want true", first["has_api_key"])
	}
	if _, present := first["api_key"]; present {
		t.Errorf("first entry must not include api_key: %v", first)
	}
	// Provider-only entry with no key keeps the legacy string shape.
	if second, ok := fb[1].(string); !ok || second != "gemini" {
		t.Errorf("provider-only entry = %v, want legacy string \"gemini\"", fb[1])
	}

	// Original config must not be mutated by MarshalJSON, including entries
	// and the slice backing array.
	if cfg.FallbackProviders[0].APIKey != cfgFixtureGithubValue {
		t.Error("original fallback entry api_key was mutated")
	}
	if cfg.FallbackProviders[0].HasAPIKey {
		t.Error("original fallback entry HasAPIKey was mutated")
	}
	if cfg.FallbackProviders[1].Provider != "gemini" {
		t.Error("original fallback slice was mutated")
	}
	// Marshaling again must stay stable (no accumulated mutation).
	again, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("second MarshalJSON: %v", err)
	}
	if string(again) != raw {
		t.Errorf("second marshal differs from first:\n%s\n%s", again, raw)
	}
}
