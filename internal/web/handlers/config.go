// Package handlers provides HTTP handlers for the hakase web API.
package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"

	hakaseagent "amurru/hakase/internal/agent"
	"amurru/hakase/internal/config"
)

// ConfigRouter is the minimum interface needed by RegisterConfigRoutes.
type ConfigRouter interface {
	Get(pattern string, handlerFn http.HandlerFunc)
	Put(pattern string, handlerFn http.HandlerFunc)
}

// resolveConfigPath resolves the config file path. It is a var so tests can
// redirect it to a temp file.
var resolveConfigPath = func(local string) string {
	return config.ResolveConfigPath(local)
}

// ConfigAPI exposes the config.json file for reading and editing over HTTP.
type ConfigAPI struct{}

// RegisterConfigRoutes registers the config API routes on the given router.
// Routes are relative to /api (the caller places them inside the /api group).
func RegisterConfigRoutes(r ConfigRouter) {
	api := &ConfigAPI{}
	r.Get("/config", api.GetConfig)
	r.Put("/config", api.UpdateConfig)
}

// ConfigResponse is the sanitized config returned to the web UI. API keys are
// never returned - only a boolean flag reporting whether one is set.
type ConfigResponse struct {
	// Path is the config file the server reads/writes (resolved via
	// config.ResolveConfigPath, so it may be a project or user-level file).
	Path string `json:"path"`
	// Writable reports whether the resolved config file exists on disk. When
	// false (config came entirely from environment variables) the UI shows a
	// read-only notice.
	Writable bool `json:"writable"`
	// HasAPIKey reports whether an api_key is configured (the value itself is
	// never returned).
	HasAPIKey bool `json:"has_api_key"`
	// HasVisionAPIKey reports whether a vision_api_key is configured.
	HasVisionAPIKey   bool `json:"has_vision_api_key"`
	HasFalKey         bool `json:"has_fal_key"`
	HasOpenAIImageKey bool `json:"has_openai_image_key"`
	HasOpenAIVideoKey bool `json:"has_openai_video_key"`
	// HasTelegramBotToken / HasTelegramPairingCode report channel secrets
	// (values never returned). HasSidekickAPIKey reports the sidekick key.
	HasTelegramBotToken    bool `json:"has_telegram_bot_token"`
	HasTelegramPairingCode bool `json:"has_telegram_pairing_code"`
	// HasDiscordBotToken / HasDiscordPairingCode mirror the Telegram flags
	// for the Discord DM transport.
	HasDiscordBotToken    bool `json:"has_discord_bot_token"`
	HasDiscordPairingCode bool `json:"has_discord_pairing_code"`
	HasSidekickAPIKey     bool `json:"has_sidekick_api_key"`
	// EffectiveModel is the model the agent will actually use, resolved from the
	// configured model_name or the provider default. Exposed so the web UI can
	// label the active model without recomputing provider defaults client-side.
	EffectiveModel string `json:"effective_model"`
	// Config holds the sanitized config values (api keys blanked).
	Config config.Config `json:"config"`
}

// GetConfig handles GET /api/config. It returns the current config file
// contents with API keys blanked, so the web UI can render an editor without
// ever receiving a secret.
func (api *ConfigAPI) GetConfig(w http.ResponseWriter, r *http.Request) {
	path := resolveConfigPath("config.json")
	tightenUserConfigMode(path)

	cfg, err := config.LoadConfig(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// No file: return a fresh zero config (config built from env).
			cfg = &config.Config{}
		} else {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load config: " + err.Error()})
			return
		}
	}

	hasKey := cfg.APIKey != ""
	hasVisionKey := cfg.VisionAPIKey != ""
	hasFalKey := cfg.Media.FalKey != ""
	hasOpenAIImageKey := cfg.Media.OpenAIImageKey != ""
	hasOpenAIVideoKey := cfg.Media.OpenAIVideoKey != ""
	hasTelegramToken := cfg.Channels.Telegram.BotToken != ""
	hasTelegramPairingCode := cfg.Channels.Telegram.PairingCode != ""
	hasDiscordToken := cfg.Channels.Discord.BotToken != ""
	hasDiscordPairingCode := cfg.Channels.Discord.PairingCode != ""
	hasSidekickKey := cfg.Sidekick.APIKey != ""
	// Blank secrets before returning.
	cfg.APIKey = ""
	cfg.VisionAPIKey = ""
	cfg.Media.FalKey = ""
	cfg.Media.OpenAIImageKey = ""
	cfg.Media.OpenAIVideoKey = ""
	cfg.Channels.Telegram.BotToken = ""
	cfg.Channels.Telegram.PairingCode = ""
	cfg.Channels.Discord.BotToken = ""
	cfg.Channels.Discord.PairingCode = ""
	cfg.Sidekick.APIKey = ""
	// Fallback entries carry their own write-only api_key: report presence and
	// blank the value. Config.MarshalJSON also deep-copies and redacts.
	for i := range cfg.FallbackProviders {
		if cfg.FallbackProviders[i].APIKey != "" {
			cfg.FallbackProviders[i].HasAPIKey = true
		}
		cfg.FallbackProviders[i].APIKey = ""
	}

	_, statErr := os.Stat(path)
	writable := statErr == nil

	writeJSON(w, http.StatusOK, ConfigResponse{
		Path:                   path,
		Writable:               writable,
		HasAPIKey:              hasKey,
		HasVisionAPIKey:        hasVisionKey,
		HasFalKey:              hasFalKey,
		HasOpenAIImageKey:      hasOpenAIImageKey,
		HasOpenAIVideoKey:      hasOpenAIVideoKey,
		HasTelegramBotToken:    hasTelegramToken,
		HasTelegramPairingCode: hasTelegramPairingCode,
		HasDiscordBotToken:     hasDiscordToken,
		HasDiscordPairingCode:  hasDiscordPairingCode,
		HasSidekickAPIKey:      hasSidekickKey,
		EffectiveModel:         cfg.EffectiveModelName(),
		Config:                 *cfg,
	})
}

// editableConfigKeys is the allowlist of top-level config.json keys the web UI
// may edit. Everything else in the file (mcp servers, provider_options,
// unknown/custom keys) is preserved untouched on save.
var editableConfigKeys = []string{
	"provider",
	"model_name",
	"base_url",
	"instruction",
	"knowledge_dir",
	"summary_model",
	"vision_model",
	"vision_base_url",
	"vision_provider",
	"model_vision",
	"thinking_level",
	"fallback_providers",
	"skill_dirs",
	"chat_buffer_size",
	"task_checkpoint",
	"search_expansion",
	"debug",
	"show_thinking",
	"system_env",
	"context_files",
	"units",
	"sandbox",
	"loop_guard",
	"approval",
	"clarify",
	"media",
	"channels",
}

// apiKeyControlKeys are write-only keys for managing secrets in config.json.
// Unlike editableConfigKeys their values are never returned by GET and never
// echoed back by PUT. A non-empty string replaces the stored key;
// clear_<key> removes it. This lets the web UI add or remove API keys without
// ever exposing them.
var apiKeyControlKeys = []string{
	"api_key",
	"clear_api_key",
	"vision_api_key",
	"clear_vision_api_key",
	"fal_key",
	"clear_fal_key",
	"openai_image_key",
	"clear_openai_image_key",
	"openai_video_key",
	"clear_openai_video_key",
	"telegram_bot_token",
	"clear_telegram_bot_token",
	"telegram_pairing_code",
	"clear_telegram_pairing_code",
	"discord_bot_token",
	"clear_discord_bot_token",
	"discord_pairing_code",
	"clear_discord_pairing_code",
}

// UpdateConfig handles PUT /api/config. The request body is a partial JSON
// object containing only the keys the user wants to change. Editable keys are
// merged into the existing file; non-editable keys (mcp, secrets) are
// rejected with 400. API keys are write-only: a non-empty api_key /
// vision_api_key replaces the stored value, and clear_api_key /
// clear_vision_api_key removes it. The file is written atomically (tmp + rename).
func (api *ConfigAPI) UpdateConfig(w http.ResponseWriter, r *http.Request) {
	var req map[string]interface{}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	if err := validateConfigUpdate(req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	path := resolveConfigPath("config.json")
	tightenUserConfigMode(path)

	// Load the existing file as a generic map so untouched keys are preserved.
	raw := map[string]interface{}{}
	if data, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(data, &raw); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "existing config is not valid JSON: " + err.Error()})
			return
		}
	} else if !os.IsNotExist(err) {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to read config: " + err.Error()})
		return
	}

	// Reject any key outside the editable + api-key allowlists so a typo (or
	// an attempt to change an unrelated secret) fails loudly instead of being
	// silently dropped.
	for key := range req {
		if !editableKey(key) && !apiKeyControlKey(key) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("config key %q is not editable via the web UI", key)})
			return
		}
	}

	// Secret fields are never accepted through nested media objects - only
	// the write-only top-level control keys may change them - so a partial
	// patch cannot blank or replace stored credentials via deepMergeValue.
	if m, ok := req["media"].(map[string]interface{}); ok {
		for _, secret := range []string{"fal_key", "openai_image_key", "openai_video_key"} {
			delete(m, secret)
		}
	}
	// Same guard for the channels block (bot tokens, static pairing codes).
	// Both transports are write-only through top-level control keys.
	if m, ok := req["channels"].(map[string]interface{}); ok {
		for _, transport := range []string{"telegram", "discord"} {
			if tg, ok := m[transport].(map[string]interface{}); ok {
				delete(tg, "bot_token")
				delete(tg, "pairing_code")
			}
		}
	}

	// Apply only the allowlisted keys, deep-merging nested object blocks so a
	// partial update to e.g. loop_guard preserves its sibling fields.
	// fallback_providers is handled separately below: its per-entry api_key is
	// preserved/cleared by identity tuple, never by array index or deep merge.
	for _, key := range editableConfigKeys {
		if key == "fallback_providers" {
			continue
		}
		if v, ok := req[key]; ok {
			raw[key] = deepMergeValue(raw[key], v)
		}
	}
	if v, ok := req["fallback_providers"]; ok {
		if err := applyFallbackProvidersUpdate(raw, v); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
	}

	// Write-only API key handling. clear_* takes precedence: when both a
	// clear flag and a new value arrive, the stored key is cleared. Values
	// are never echoed back in the response.
	if clear, ok := req["clear_api_key"].(bool); ok && clear {
		delete(raw, "api_key")
	} else if v, ok := req["api_key"].(string); ok && v != "" {
		raw["api_key"] = v
	}
	if clear, ok := req["clear_vision_api_key"].(bool); ok && clear {
		delete(raw, "vision_api_key")
	} else if v, ok := req["vision_api_key"].(string); ok && v != "" {
		raw["vision_api_key"] = v
	}
	// Media secrets live nested under media in config.json but are managed
	// through write-only top-level control keys.
	for _, k := range []string{"fal_key", "openai_image_key", "openai_video_key"} {
		if clear, ok := req["clear_"+k].(bool); ok && clear {
			clearMediaSecret(raw, k)
		} else if v, ok := req[k].(string); ok && v != "" {
			setMediaSecret(raw, k, v)
		}
	}
	// Telegram and Discord channel secrets live nested under
	// channels.<transport> and are managed through the same write-only
	// control-key pattern.
	for _, k := range []string{"bot_token", "pairing_code"} {
		if clear, ok := req["clear_telegram_"+k].(bool); ok && clear {
			clearChannelSecret(raw, "telegram", k)
		} else if v, ok := req["telegram_"+k].(string); ok && v != "" {
			setChannelSecret(raw, "telegram", k, v)
		}
		if clear, ok := req["clear_discord_"+k].(bool); ok && clear {
			clearChannelSecret(raw, "discord", k)
		} else if v, ok := req["discord_"+k].(string); ok && v != "" {
			setChannelSecret(raw, "discord", k, v)
		}
	}

	// The merged result must still parse into a typed Config.
	mergedJSON, err := json.Marshal(raw)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to serialize config: " + err.Error()})
		return
	}
	var typed config.Config
	if err := json.Unmarshal(mergedJSON, &typed); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid config value: " + err.Error()})
		return
	}

	if err := writeConfigFileAtomic(path, mergedJSON); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to save config: " + err.Error()})
		return
	}

	log.Printf("config: updated %s", path)
	writeJSON(w, http.StatusOK, map[string]string{"status": "saved", "path": path})
}

// setMediaSecret stores v under raw["media"][key], creating the nested media
// object when it is absent or not an object.
func setMediaSecret(raw map[string]interface{}, key, v string) {
	m, ok := raw["media"].(map[string]interface{})
	if !ok {
		m = map[string]interface{}{}
	}
	m[key] = v
	raw["media"] = m
}

// clearMediaSecret removes key from raw["media"] and from the legacy
// top-level location.
func clearMediaSecret(raw map[string]interface{}, key string) {
	if m, ok := raw["media"].(map[string]interface{}); ok {
		delete(m, key)
	}
	delete(raw, key)
}

// setChannelSecret stores v under raw["channels"][channel][key], creating
// the nested objects when absent or not objects.
func setChannelSecret(raw map[string]interface{}, channel, key, v string) {
	ch, ok := raw["channels"].(map[string]interface{})
	if !ok {
		ch = map[string]interface{}{}
	}
	tr, ok := ch[channel].(map[string]interface{})
	if !ok {
		tr = map[string]interface{}{}
	}
	tr[key] = v
	ch[channel] = tr
	raw["channels"] = ch
}

// clearChannelSecret removes key from raw["channels"][channel].
func clearChannelSecret(raw map[string]interface{}, channel, key string) {
	if ch, ok := raw["channels"].(map[string]interface{}); ok {
		if tr, ok := ch[channel].(map[string]interface{}); ok {
			delete(tr, key)
		}
	}
}

// setTelegramSecret stores v under raw["channels"]["telegram"][key], creating
// the nested objects when absent or not objects.
func setTelegramSecret(raw map[string]interface{}, key, v string) {
	setChannelSecret(raw, "telegram", key, v)
}

// clearTelegramSecret removes key from raw["channels"]["telegram"].
func clearTelegramSecret(raw map[string]interface{}, key string) {
	clearChannelSecret(raw, "telegram", key)
}

// validateConfigUpdate checks enum-constrained fields before they hit disk.
func validateConfigUpdate(req map[string]interface{}) error {
	if v, ok := req["provider"].(string); ok && v != "" {
		switch v {
		case "gemini", "openai", "openai-compatible":
		default:
			return fmt.Errorf("invalid provider %q: must be gemini, openai, or openai-compatible", v)
		}
	}
	if v, ok := req["model_vision"].(string); ok && v != "" {
		switch v {
		case "auto", "yes", "no":
		default:
			return fmt.Errorf("invalid model_vision %q: must be auto, yes, or no", v)
		}
	}
	if v, ok := req["thinking_level"].(string); ok && v != "" {
		if _, err := hakaseagent.NormalizeThinkingLevel(v); err != nil {
			return err
		}
	}
	if v, ok := req["system_env"].(map[string]interface{}); ok {
		if enabled, ok := v["enabled"]; ok {
			if _, ok := enabled.(bool); !ok {
				return fmt.Errorf("system_env.enabled must be a boolean")
			}
		}
	}
	if raw, present := req["units"]; present {
		v, ok := raw.(map[string]interface{})
		if !ok {
			return fmt.Errorf("units must be an object")
		}
		if rawSystem, present := v["system"]; present {
			sys, ok := rawSystem.(string)
			if !ok {
				return fmt.Errorf("units.system must be a string")
			}
			if sys != "" {
				switch sys {
				case "metric", "imperial":
				default:
					return fmt.Errorf("units.system must be metric or imperial")
				}
			}
		}
	}
	if v, ok := req["sandbox"].(map[string]interface{}); ok {
		if mode, ok := v["mode"].(string); ok && mode != "" {
			switch mode {
			case "paths", "bubblewrap", "off":
			case "landlock":
				return fmt.Errorf("invalid sandbox.mode %q: landlock confinement is not yet implemented (Phase 3 planned); use paths, bubblewrap, or off", mode)
			default:
				return fmt.Errorf("invalid sandbox.mode %q: must be paths, bubblewrap, or off", mode)
			}
		}
	}
	if v, ok := req["approval"].(map[string]interface{}); ok {
		if mode, ok := v["mode"].(string); ok && mode != "" {
			switch mode {
			case "interactive", "deny", "allow":
			default:
				return fmt.Errorf("invalid approval.mode %q: must be interactive, deny, or allow", mode)
			}
		}
	}
	// API key controls: set values must be strings (non-empty replaces the
	// stored key), clear flags must be booleans.
	if v, ok := req["api_key"]; ok {
		if s, ok := v.(string); !ok || s == "" {
			return fmt.Errorf("api_key must be a non-empty string to set a new key")
		}
	}
	if v, ok := req["vision_api_key"]; ok {
		if s, ok := v.(string); !ok || s == "" {
			return fmt.Errorf("vision_api_key must be a non-empty string to set a new key")
		}
	}
	if v, ok := req["clear_api_key"]; ok {
		if _, ok := v.(bool); !ok {
			return fmt.Errorf("clear_api_key must be a boolean")
		}
	}
	if v, ok := req["clear_vision_api_key"]; ok {
		if _, ok := v.(bool); !ok {
			return fmt.Errorf("clear_vision_api_key must be a boolean")
		}
	}
	if v, present := req["fallback_providers"]; present {
		if _, err := parseFallbackProvidersUpdate(v); err != nil {
			return err
		}
	}
	// Media secret controls follow the same contract as api_key: values must
	// be non-empty strings, clear flags must be booleans - otherwise the
	// handler would silently no-op and report success.
	for _, k := range []string{"fal_key", "openai_image_key", "openai_video_key"} {
		if v, ok := req[k]; ok {
			if s, isStr := v.(string); !isStr || s == "" {
				return fmt.Errorf("%s must be a non-empty string to set a new key", k)
			}
		}
		if v, ok := req["clear_"+k]; ok {
			if _, isBool := v.(bool); !isBool {
				return fmt.Errorf("clear_%s must be a boolean", k)
			}
		}
	}
	// Channel secret controls (telegram_* / discord_*) follow the same
	// contract: values must be non-empty strings, clear flags booleans.
	for _, prefix := range []string{"telegram_", "discord_"} {
		for _, k := range []string{"bot_token", "pairing_code"} {
			if v, ok := req[prefix+k]; ok {
				if s, isStr := v.(string); !isStr || s == "" {
					return fmt.Errorf("%s%s must be a non-empty string to set a new key", prefix, k)
				}
			}
			if v, ok := req["clear_"+prefix+k]; ok {
				if _, isBool := v.(bool); !isBool {
					return fmt.Errorf("clear_%s%s must be a boolean", prefix, k)
				}
			}
		}
	}
	return nil
}

// writeConfigFileAtomic writes data to path via a temp file + rename so a
// crash mid-write cannot leave a truncated config behind. The temp file is
// created 0600 (and explicitly chmod'd in case a stale .tmp already existed)
// because config.json carries provider/channel secrets; the rename preserves
// that mode on the final file.
func writeConfigFileAtomic(path string, data []byte) error {
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// isUserConfigPath reports whether path is the user-level
// <HAKASE_HOME>/config.json file that the server owns. Project-scoped
// ./config.json is deliberately excluded on load because it may be a
// checked-in repository file shared by the project.
func isUserConfigPath(path string) bool {
	home := config.HakaseHome()
	if home == "" {
		return false
	}
	userCfg, err := filepath.Abs(filepath.Join(home, "config.json"))
	if err != nil {
		return false
	}
	target, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	return filepath.Clean(target) == filepath.Clean(userCfg)
}

// tightenUserConfigMode removes group/other (and owner-exec) permission bits
// from an existing user-level config file before it is loaded/saved, restoring
// 0600 when a user's manual hardening was lost or an old file was created
// world-readable. Project-scoped config files are left untouched on load (a
// save still replaces them 0600 via writeConfigFileAtomic).
func tightenUserConfigMode(path string) {
	if !isUserConfigPath(path) {
		return
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	if info.Mode().Perm()&^os.FileMode(0o600) == 0 {
		return
	}
	if err := os.Chmod(path, 0o600); err != nil {
		log.Printf("config: warning: could not tighten permissions on %s: %v", path, err)
	}
}

// editableKey reports whether key is in the editable allowlist.
func editableKey(key string) bool {
	for _, k := range editableConfigKeys {
		if k == key {
			return true
		}
	}
	return false
}

// apiKeyControlKey reports whether key is a write-only API key control
// (set/clear). These are accepted by PUT but never returned by GET.
func apiKeyControlKey(key string) bool {
	for _, k := range apiKeyControlKeys {
		if k == key {
			return true
		}
	}
	return false
}

// deepMergeValue merges a request value into an existing config value. Maps
// are merged key-by-key (a partial nested update preserves sibling fields);
// every other value type replaces the existing value outright.
func deepMergeValue(existing, incoming interface{}) interface{} {
	existingMap, okE := existing.(map[string]interface{})
	incomingMap, okI := incoming.(map[string]interface{})
	if !okE || !okI {
		return incoming
	}
	merged := make(map[string]interface{}, len(existingMap)+len(incomingMap))
	for k, v := range existingMap {
		merged[k] = v
	}
	for k, v := range incomingMap {
		merged[k] = deepMergeValue(merged[k], v)
	}
	return merged
}

// fallbackProviderNames is the provider enum accepted in fallback_providers
// entries (matches config.DefaultModelForProvider's supported providers).
var fallbackProviderNames = map[string]bool{
	"gemini":            true,
	"openai":            true,
	"openai-compatible": true,
}

// fallbackIdentity is the identity tuple used to preserve or clear a stored
// per-entry api_key. Matching is exact on these normalized strings (omitted
// and explicit-empty model_name/base_url both normalize to ""); array index is
// never used.
type fallbackIdentity struct {
	provider  string
	modelName string
	baseURL   string
}

type fallbackUpdateEntry struct {
	isString  bool
	provider  string
	modelName string
	baseURL   string
	apiKey    string
	hasAPIKey bool // an api_key field was supplied (non-empty)
	clearKey  bool
	key       fallbackIdentity
}

// parseFallbackProvidersUpdate validates a fallback_providers request value:
// it must be an array of provider-name strings or structured objects with only
// provider/model_name/base_url/api_key/clear_api_key. Unknown fields, wrong
// types, missing/unknown providers, explicit empty api_key, and duplicate
// incoming identity tuples are rejected fail-closed.
func parseFallbackProvidersUpdate(v interface{}) ([]fallbackUpdateEntry, error) {
	arr, ok := v.([]interface{})
	if !ok {
		return nil, fmt.Errorf("fallback_providers must be an array")
	}
	entries := make([]fallbackUpdateEntry, 0, len(arr))
	seen := make(map[fallbackIdentity]bool, len(arr))
	for i, item := range arr {
		e, err := parseFallbackProviderEntry(item)
		if err != nil {
			return nil, fmt.Errorf("fallback_providers[%d]: %w", i, err)
		}
		if seen[e.key] {
			return nil, fmt.Errorf("fallback_providers[%d]: duplicate entry for provider %q", i, e.provider)
		}
		seen[e.key] = true
		entries = append(entries, e)
	}
	return entries, nil
}

func parseFallbackProviderEntry(item interface{}) (fallbackUpdateEntry, error) {
	switch t := item.(type) {
	case string:
		if t == "" || !fallbackProviderNames[t] {
			return fallbackUpdateEntry{}, fmt.Errorf("invalid fallback provider %q: must be gemini, openai, or openai-compatible", t)
		}
		return fallbackUpdateEntry{
			isString: true,
			provider: t,
			key:      fallbackIdentity{provider: t},
		}, nil
	case map[string]interface{}:
		var e fallbackUpdateEntry
		providerSeen := false
		for k, val := range t {
			switch k {
			case "provider":
				s, ok := val.(string)
				if !ok {
					return fallbackUpdateEntry{}, fmt.Errorf("provider must be a string")
				}
				if s == "" || !fallbackProviderNames[s] {
					return fallbackUpdateEntry{}, fmt.Errorf("invalid fallback provider %q: must be gemini, openai, or openai-compatible", s)
				}
				e.provider = s
				providerSeen = true
			case "model_name":
				s, ok := val.(string)
				if !ok {
					return fallbackUpdateEntry{}, fmt.Errorf("model_name must be a string")
				}
				e.modelName = s
			case "base_url":
				s, ok := val.(string)
				if !ok {
					return fallbackUpdateEntry{}, fmt.Errorf("base_url must be a string")
				}
				e.baseURL = s
			case "api_key":
				s, ok := val.(string)
				if !ok {
					return fallbackUpdateEntry{}, fmt.Errorf("api_key must be a non-empty string to set a new key")
				}
				if s == "" {
					return fallbackUpdateEntry{}, fmt.Errorf("api_key must be a non-empty string to set a new key")
				}
				e.apiKey = s
				e.hasAPIKey = true
			case "clear_api_key":
				b, ok := val.(bool)
				if !ok {
					return fallbackUpdateEntry{}, fmt.Errorf("clear_api_key must be a boolean")
				}
				e.clearKey = b
			default:
				return fallbackUpdateEntry{}, fmt.Errorf("unknown field %q", k)
			}
		}
		if !providerSeen {
			return fallbackUpdateEntry{}, fmt.Errorf("provider is required")
		}
		e.key = fallbackIdentity{provider: e.provider, modelName: e.modelName, baseURL: e.baseURL}
		return e, nil
	default:
		return fallbackUpdateEntry{}, fmt.Errorf("entry must be a provider name string or an object")
	}
}

// existingFallbackEntry is the stored shape of one raw config.json
// fallback_providers element, used only for tuple-based key matching.
type existingFallbackEntry struct {
	apiKey string
	key    fallbackIdentity
}

func existingFallbackEntries(raw interface{}) []existingFallbackEntry {
	arr, ok := raw.([]interface{})
	if !ok {
		return nil
	}
	out := make([]existingFallbackEntry, 0, len(arr))
	for _, item := range arr {
		switch t := item.(type) {
		case string:
			out = append(out, existingFallbackEntry{key: fallbackIdentity{provider: t}})
		case map[string]interface{}:
			provider, _ := t["provider"].(string)
			modelName, _ := t["model_name"].(string)
			baseURL, _ := t["base_url"].(string)
			apiKey, _ := t["api_key"].(string)
			out = append(out, existingFallbackEntry{
				apiKey: apiKey,
				key:    fallbackIdentity{provider: provider, modelName: modelName, baseURL: baseURL},
			})
		}
	}
	return out
}

// applyFallbackProvidersUpdate replaces raw["fallback_providers"] with the
// validated incoming entries, preserving/clearing per-entry api_key by exact
// identity tuple (provider, model_name, base_url). Legacy string entries stay
// strings and carry no key. clear_api_key and has_api_key are never persisted.
// Ambiguous matches against duplicate stored tuples fail closed.
func applyFallbackProvidersUpdate(raw map[string]interface{}, v interface{}) error {
	entries, err := parseFallbackProvidersUpdate(v)
	if err != nil {
		return err
	}
	matches := make(map[fallbackIdentity][]existingFallbackEntry)
	for _, ex := range existingFallbackEntries(raw["fallback_providers"]) {
		matches[ex.key] = append(matches[ex.key], ex)
	}
	out := make([]interface{}, 0, len(entries))
	for i, e := range entries {
		matched := matches[e.key]
		if len(matched) > 1 {
			return fmt.Errorf("fallback_providers[%d]: ambiguous existing entries for provider %q (duplicate identity tuple)", i, e.provider)
		}
		if e.isString {
			out = append(out, e.provider)
			continue
		}
		obj := map[string]interface{}{"provider": e.provider}
		if e.modelName != "" {
			obj["model_name"] = e.modelName
		}
		if e.baseURL != "" {
			obj["base_url"] = e.baseURL
		}
		storedKey := ""
		if !e.clearKey {
			if e.hasAPIKey {
				storedKey = e.apiKey
			} else if len(matched) == 1 {
				storedKey = matched[0].apiKey
			}
		}
		if storedKey != "" {
			obj["api_key"] = storedKey
		}
		out = append(out, obj)
	}
	raw["fallback_providers"] = out
	return nil
}
