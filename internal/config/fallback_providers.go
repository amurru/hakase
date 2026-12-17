package config

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// FallbackProviderConfig is one entry in the ordered provider fallback chain.
// It decodes from either a legacy provider-name string ("openai") or a
// structured object ({provider, model_name, base_url, api_key}). The
// response-only HasAPIKey reports key presence and is never marshaled as a
// secret; MarshalJSON never emits api_key.
type FallbackProviderConfig struct {
	Provider  string `json:"provider"`
	ModelName string `json:"model_name,omitempty"`
	BaseURL   string `json:"base_url,omitempty"`
	APIKey    string `json:"api_key,omitempty"`
	// HasAPIKey is response-only: it reports whether an api_key was present
	// without revealing the value. It is ignored on decode from stored files.
	HasAPIKey bool `json:"has_api_key,omitempty"`
}

// UnmarshalJSON accepts a JSON string (legacy provider name) or a structured
// object with provider/model_name/base_url/api_key. Unknown object fields and
// non-string/non-object shapes (number, boolean, null, array) are rejected.
func (e *FallbackProviderConfig) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return fmt.Errorf("fallback provider entry: empty JSON value")
	}
	switch trimmed[0] {
	case '"':
		var name string
		if err := json.Unmarshal(trimmed, &name); err != nil {
			return fmt.Errorf("fallback provider entry: %w", err)
		}
		*e = FallbackProviderConfig{Provider: name}
		return nil
	case '{':
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &raw); err != nil {
			return fmt.Errorf("fallback provider entry: %w", err)
		}
		var out FallbackProviderConfig
		for key, val := range raw {
			switch key {
			case "provider":
				s, err := decodeFallbackString(val)
				if err != nil {
					return fmt.Errorf("fallback provider entry: provider: %w", err)
				}
				out.Provider = s
			case "model_name":
				s, err := decodeFallbackString(val)
				if err != nil {
					return fmt.Errorf("fallback provider entry: model_name: %w", err)
				}
				out.ModelName = s
			case "base_url":
				s, err := decodeFallbackString(val)
				if err != nil {
					return fmt.Errorf("fallback provider entry: base_url: %w", err)
				}
				out.BaseURL = s
			case "api_key":
				s, err := decodeFallbackString(val)
				if err != nil {
					return fmt.Errorf("fallback provider entry: api_key: %w", err)
				}
				out.APIKey = s
			case "has_api_key":
				// Response-only marker: validate the shape but never trust
				// or store it from input JSON (a hand-edited config must not
				// claim a key exists).
				if _, err := decodeFallbackBool(val); err != nil {
					return fmt.Errorf("fallback provider entry: has_api_key: %w", err)
				}
			default:
				return fmt.Errorf("fallback provider entry: unknown field %q", key)
			}
		}
		*e = out
		return nil
	default:
		return fmt.Errorf("fallback provider entry must be a provider name string or an object")
	}
}

// fallbackProviderWire is the redacted object shape emitted by MarshalJSON.
// It deliberately has no api_key field.
type fallbackProviderWire struct {
	Provider  string `json:"provider"`
	ModelName string `json:"model_name,omitempty"`
	BaseURL   string `json:"base_url,omitempty"`
	HasAPIKey bool   `json:"has_api_key,omitempty"`
}

// MarshalJSON never emits api_key. A provider-only entry with no key presence
// marshals as the legacy provider string; anything else marshals as an object
// carrying has_api_key when a key is present.
func (e FallbackProviderConfig) MarshalJSON() ([]byte, error) {
	hasKey := e.HasAPIKey || e.APIKey != ""
	if e.ModelName == "" && e.BaseURL == "" && !hasKey {
		return json.Marshal(e.Provider)
	}
	return json.Marshal(fallbackProviderWire{
		Provider:  e.Provider,
		ModelName: e.ModelName,
		BaseURL:   e.BaseURL,
		HasAPIKey: hasKey,
	})
}

func decodeFallbackString(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", fmt.Errorf("must be a string")
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return "", err
	}
	return s, nil
}

func decodeFallbackBool(raw json.RawMessage) (bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if string(trimmed) == "true" {
		return true, nil
	}
	if string(trimmed) == "false" {
		return false, nil
	}
	return false, fmt.Errorf("must be a boolean")
}

// redactFallbackProviders returns a deep copy of entries with api_key cleared
// and has_api_key set to original key presence. The input slice and entries
// are never mutated.
func redactFallbackProviders(entries []FallbackProviderConfig) []FallbackProviderConfig {
	if entries == nil {
		return nil
	}
	out := make([]FallbackProviderConfig, len(entries))
	for i, e := range entries {
		e.HasAPIKey = e.HasAPIKey || e.APIKey != ""
		e.APIKey = ""
		out[i] = e
	}
	return out
}
