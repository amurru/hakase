// lsp_config.go - the `lsp` config section gating the LSP-backed code
// intelligence tools (docs/lsp-tools/spec.md, issue #217). Default off:
// when Enabled is false no language-server process is ever started and
// no lsp_* tool is exposed to the agent.
package config

import "encoding/json"

// LSPConfig configures the optional language-server integration
// (docs/lsp-tools/spec.md). Zero value = disabled with default server
// table, 30s timeout, 100 result cap.
type LSPConfig struct {
	// Enabled gates the whole feature. Default false: nothing spawns,
	// nothing is exposed.
	Enabled bool `json:"enabled"`
	// Servers maps a language id (go, typescript, python, ...) to its
	// language-server launch config. Entries here override the built-in
	// defaults for that language; an empty map keeps the defaults.
	Servers map[string]LSPServerConfig `json:"servers,omitempty"`
	// TimeoutSeconds is the per-request timeout for every LSP call
	// (0 = default 30).
	TimeoutSeconds int `json:"timeout_seconds,omitempty"`
	// MaxResults caps locations/diagnostics/symbols per tool result
	// (0 = default 100).
	MaxResults int `json:"max_results,omitempty"`
}

// LSPServerConfig is one language server's launch configuration.
type LSPServerConfig struct {
	// Command is the server binary. Resolved via exec.LookPath before
	// spawn so a missing binary degrades with an actionable message.
	Command string `json:"command"`
	// Args are passed to the command verbatim (e.g. ["--stdio"]).
	Args []string `json:"args,omitempty"`
	// Env adds KEY=VALUE entries on top of the inherited environment.
	Env []string `json:"env,omitempty"`
	// RootMarkers are directory-entry names (go.mod, package.json, ...)
	// used to pick the workspace root the server is initialized against;
	// nearest ancestor containing a marker wins, workspace root fallback.
	RootMarkers []string `json:"root_markers,omitempty"`
	// InitializationOptions is passed verbatim as
	// initializeParams.initializationOptions for this server.
	InitializationOptions json.RawMessage `json:"initialization_options,omitempty"`
}

// Defaults for the lsp section (docs/lsp-tools/spec.md LT-003).
const (
	// DefaultLSPTimeoutSeconds bounds every LSP request.
	DefaultLSPTimeoutSeconds = 30
	// DefaultLSPMaxResults caps tool result lists.
	DefaultLSPMaxResults = 100
)

// defaultLSPServers is the built-in server table (issue #217 config shape).
// Users override entries per language via lsp.servers; a language absent
// from both degrades with an actionable error naming the config knob.
func defaultLSPServers() map[string]LSPServerConfig {
	return map[string]LSPServerConfig{
		"go": {
			Command:     "gopls",
			RootMarkers: []string{"go.mod", "go.sum"},
		},
		"typescript": {
			Command:     "typescript-language-server",
			Args:        []string{"--stdio"},
			RootMarkers: []string{"package.json", "tsconfig.json"},
		},
		"python": {
			Command:     "pyright-langserver",
			Args:        []string{"--stdio"},
			RootMarkers: []string{"pyproject.toml", "setup.py", "requirements.txt"},
		},
	}
}

// ApplyDefaults fills zero values with defaults. Servers keeps the built-in
// table when unset; user entries merge over it per language.
func (c *LSPConfig) ApplyDefaults() {
	if c.TimeoutSeconds <= 0 {
		c.TimeoutSeconds = DefaultLSPTimeoutSeconds
	}
	if c.MaxResults <= 0 {
		c.MaxResults = DefaultLSPMaxResults
	}
	defaults := defaultLSPServers()
	for lang, sc := range defaults {
		if _, ok := c.Servers[lang]; !ok {
			if c.Servers == nil {
				c.Servers = make(map[string]LSPServerConfig, len(defaults))
			}
			c.Servers[lang] = sc
		}
	}
}

// LSPTimeout returns the per-request timeout, falling back to the default
// when unset or invalid.
func (c *LSPConfig) LSPTimeout() int {
	if c == nil || c.TimeoutSeconds <= 0 {
		return DefaultLSPTimeoutSeconds
	}
	return c.TimeoutSeconds
}

// LSPMaxResults returns the per-result cap, falling back to the default.
func (c *LSPConfig) LSPMaxResults() int {
	if c == nil || c.MaxResults <= 0 {
		return DefaultLSPMaxResults
	}
	return c.MaxResults
}
