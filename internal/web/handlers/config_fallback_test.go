package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func putConfigBody(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/api/config", strings.NewReader(body))
	rec := httptest.NewRecorder()
	(&ConfigAPI{}).UpdateConfig(rec, req)
	return rec
}

func readStoredFallback(t *testing.T, path string) []interface{} {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	var raw map[string]interface{}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("decode stored config: %v", err)
	}
	arr, ok := raw["fallback_providers"].([]interface{})
	if !ok {
		t.Fatalf("stored fallback_providers is not an array: %v", raw["fallback_providers"])
	}
	return arr
}

func TestUpdateConfigFallbackProvidersTupleLifecycle(t *testing.T) {
	path := writeTestConfig(t, `{
		"provider": "gemini",
		"fallback_providers": [
			{"provider": "openai", "model_name": "gpt-4o", "base_url": "https://a.example/v1", "api_key": "alpha"},
			{"provider": "gemini", "model_name": "gemini-2.5-flash", "api_key": "beta"},
			"openai"
		]
	}`)
	setTestConfigPath(t, path)

	// Reorder the entries while omitting api_key: each key must follow its
	// identity tuple (provider, model_name, base_url), never its index.
	rec := putConfigBody(t, `{"fallback_providers":[
		{"provider": "gemini", "model_name": "gemini-2.5-flash"},
		{"provider": "openai", "model_name": "gpt-4o", "base_url": "https://a.example/v1"}
	]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("reorder PUT = %d: %s", rec.Code, rec.Body.String())
	}
	arr := readStoredFallback(t, path)
	if len(arr) != 2 {
		t.Fatalf("stored entries = %d, want 2", len(arr))
	}
	first, _ := arr[0].(map[string]interface{})
	second, _ := arr[1].(map[string]interface{})
	if first["provider"] != "gemini" || first["api_key"] != "beta" {
		t.Errorf("entry 0 = %v, want gemini with preserved key beta", first)
	}
	if second["provider"] != "openai" || second["api_key"] != "alpha" || second["base_url"] != "https://a.example/v1" {
		t.Errorf("entry 1 = %v, want openai with preserved key alpha and base_url", second)
	}

	// Mixed legacy string + structured set: strings stay strings and carry no
	// key; a supplied object api_key replaces the stored one.
	rec = putConfigBody(t, `{"fallback_providers":[
		"openai",
		{"provider": "gemini", "model_name": "gemini-2.5-flash", "api_key": "gamma"}
	]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("mixed PUT = %d: %s", rec.Code, rec.Body.String())
	}
	arr = readStoredFallback(t, path)
	if legacy, ok := arr[0].(string); !ok || legacy != "openai" {
		t.Errorf("legacy entry = %v (%T), want string \"openai\"", arr[0], arr[0])
	}
	obj, _ := arr[1].(map[string]interface{})
	if obj["api_key"] != "gamma" {
		t.Errorf("entry 1 api_key = %v, want gamma", obj["api_key"])
	}

	// clear_api_key wins over a supplied key and is not persisted.
	rec = putConfigBody(t, `{"fallback_providers":[
		{"provider": "gemini", "model_name": "gemini-2.5-flash", "api_key": "delta", "clear_api_key": true}
	]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("clear PUT = %d: %s", rec.Code, rec.Body.String())
	}
	arr = readStoredFallback(t, path)
	obj, _ = arr[0].(map[string]interface{})
	if _, present := obj["api_key"]; present {
		t.Errorf("clear_api_key did not clear stored key: %v", obj)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	for _, marker := range []string{"clear_api_key", "has_api_key"} {
		if strings.Contains(string(data), marker) {
			t.Errorf("stored config contains response/control marker %q: %s", marker, data)
		}
	}
}

func TestUpdateConfigFallbackProvidersRejectsInvalid(t *testing.T) {
	baseline := `{"provider":"gemini","fallback_providers":[{"provider":"openai","model_name":"m","base_url":"https://b.example/v1","api_key":"keep"}]}`
	path := writeTestConfig(t, baseline)
	setTestConfigPath(t, path)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read baseline: %v", err)
	}

	cases := map[string]string{
		"non-array string":        `{"fallback_providers":"openai"}`,
		"non-array number":        `{"fallback_providers":42}`,
		"non-array object":        `{"fallback_providers":{"provider":"openai"}}`,
		"invalid string provider": `{"fallback_providers":["bogus"]}`,
		"empty string entry":      `{"fallback_providers":[""]}`,
		"number entry":            `{"fallback_providers":[1]}`,
		"missing provider":        `{"fallback_providers":[{"model_name":"x"}]}`,
		"invalid object provider": `{"fallback_providers":[{"provider":"bogus"}]}`,
		"provider wrong type":     `{"fallback_providers":[{"provider":1}]}`,
		"unknown field":           `{"fallback_providers":[{"provider":"openai","temperature":0.5}]}`,
		"model_name wrong type":   `{"fallback_providers":[{"provider":"openai","model_name":5}]}`,
		"base_url wrong type":     `{"fallback_providers":[{"provider":"openai","base_url":false}]}`,
		"api_key wrong type":      `{"fallback_providers":[{"provider":"openai","api_key":5}]}`,
		"api_key empty string":    `{"fallback_providers":[{"provider":"openai","api_key":""}]}`,
		"clear_api_key non-bool":  `{"fallback_providers":[{"provider":"openai","clear_api_key":"yes"}]}`,
		"duplicate string/object": `{"fallback_providers":["openai",{"provider":"openai"}]}`,
		"duplicate objects":       `{"fallback_providers":[{"provider":"openai","model_name":"m"},{"provider":"openai","model_name":"m"}]}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			rec := putConfigBody(t, body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("expected 400 for %s, got %d: %s", body, rec.Code, rec.Body.String())
			}
			current, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read config: %v", err)
			}
			if !bytes.Equal(current, original) {
				t.Fatalf("rejected PUT modified config file:\nwant %s\ngot  %s", original, current)
			}
		})
	}
}

func TestUpdateConfigFallbackProvidersRejectsAmbiguousExistingTuple(t *testing.T) {
	baseline := `{"provider":"gemini","fallback_providers":[
		{"provider":"openai","model_name":"m","base_url":"https://b.example/v1","api_key":"one"},
		{"provider":"openai","model_name":"m","base_url":"https://b.example/v1","api_key":"two"}
	]}`
	path := writeTestConfig(t, baseline)
	setTestConfigPath(t, path)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read baseline: %v", err)
	}

	// Incoming update matches the duplicated identity tuple: fail closed.
	rec := putConfigBody(t, `{"fallback_providers":[{"provider":"openai","model_name":"m","base_url":"https://b.example/v1"}]}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("ambiguous existing match: expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
	current, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if !bytes.Equal(current, original) {
		t.Fatalf("rejected ambiguous PUT modified config file")
	}
}
