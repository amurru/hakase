package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// isolateHome redirects HOME/XDG_CONFIG_HOME/USERPROFILE to a fresh temp dir
// so tests never inherit the developer's user-home state.
func isolateHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("USERPROFILE", home)
	return home
}

func setupMCPConfigTest(t *testing.T) {
	t.Helper()
	isolateHome(t)
	// Isolate ~/.hakase so user mcp.json does not leak.
	t.Setenv("HAKASE_HOME", t.TempDir())
	// Reset the cached mcp registry file path between tests.
	MCPRegistryFile = ""
	t.Cleanup(func() { MCPRegistryFile = "" })
}

func TestLoadMCPRegistryLegacyMigration(t *testing.T) {
	setupMCPConfigTest(t)

	cfg := &Config{
		MCPServerURL: "http://localhost:9223/mcp",
	}
	reg, err := LoadMCPRegistry(cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if reg == nil || reg.Servers == nil {
		t.Fatal("registry or servers map is nil")
	}
	srv, ok := reg.Servers["lightpanda"]
	if !ok {
		t.Fatal("expected lightpanda server from legacy migration")
	}
	if srv.Type != "http" {
		t.Errorf("Type = %q, want %q", srv.Type, "http")
	}
	if srv.URL != "http://localhost:9223/mcp" {
		t.Errorf("URL = %q, want %q", srv.URL, "http://localhost:9223/mcp")
	}
}

func TestLoadMCPRegistryLegacyNotDuplicated(t *testing.T) {
	setupMCPConfigTest(t)

	cfg := &Config{
		MCPServerURL: "http://localhost:9223/mcp",
		MCPServers: MCPConfig{
			Servers: map[string]*MCPServerConfig{
				"lightpanda": {
					Type: "http",
					URL:  "http://other:8080/mcp",
				},
			},
		},
	}
	reg, err := LoadMCPRegistry(cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	srv := reg.Servers["lightpanda"]
	if srv.URL != "http://other:8080/mcp" {
		t.Errorf("URL = %q, want user entry %q", srv.URL, "http://other:8080/mcp")
	}
}

func TestLoadMCPRegistryUserWinsOnCollision(t *testing.T) {
	setupMCPConfigTest(t)

	// Seed a user registry with a same-name server.
	userReg := MCPUserRegistry{
		Servers: map[string]*MCPServerConfig{
			"github": {
				Type:    "stdio",
				Command: []string{"npx", "-y", "@user/mcp-server"},
			},
		},
	}
	if err := saveMCPUserRegistry(userReg); err != nil {
		t.Fatalf("save user registry: %v", err)
	}

	cfg := &Config{
		MCPServers: MCPConfig{
			Servers: map[string]*MCPServerConfig{
				"github": {
					Type:    "stdio",
					Command: []string{"npx", "-y", "@project/mcp-server"},
				},
			},
		},
	}
	reg, err := LoadMCPRegistry(cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	srv := reg.Servers["github"]
	if srv.Command[0] != "npx" || srv.Command[2] != "@user/mcp-server" {
		t.Errorf("Command = %v, want user entry to win", srv.Command)
	}
}

func TestLoadMCPRegistryUserOnlyServer(t *testing.T) {
	setupMCPConfigTest(t)

	userReg := MCPUserRegistry{
		Servers: map[string]*MCPServerConfig{
			"user-only": {
				Type:    "stdio",
				Command: []string{"my-server"},
			},
		},
	}
	if err := saveMCPUserRegistry(userReg); err != nil {
		t.Fatalf("save user registry: %v", err)
	}

	cfg := &Config{}
	reg, err := LoadMCPRegistry(cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := reg.Servers["user-only"]; !ok {
		t.Fatal("expected user-only server to appear in merged registry")
	}
}

func TestLoadMCPRegistryDisabledApplies(t *testing.T) {
	setupMCPConfigTest(t)

	userReg := MCPUserRegistry{
		Disabled: []string{"disabled-one"},
	}
	if err := saveMCPUserRegistry(userReg); err != nil {
		t.Fatalf("save user registry: %v", err)
	}

	cfg := &Config{
		MCPServers: MCPConfig{
			Servers: map[string]*MCPServerConfig{
				"disabled-one": {
					Type:    "stdio",
					Command: []string{"npx", "-y", "some-server"},
				},
				"enabled-one": {
					Type:    "stdio",
					Command: []string{"npx", "-y", "another-server"},
				},
			},
		},
	}
	reg, err := LoadMCPRegistry(cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !reg.Servers["disabled-one"].Disabled {
		t.Error("expected disabled-one to be marked Disabled")
	}
	if reg.Servers["enabled-one"].Disabled {
		t.Error("expected enabled-one to NOT be marked Disabled")
	}
}

func TestLoadMCPRegistryRemovedHidesProjectServer(t *testing.T) {
	setupMCPConfigTest(t)

	userReg := MCPUserRegistry{
		Removed: []string{"gone"},
	}
	if err := saveMCPUserRegistry(userReg); err != nil {
		t.Fatalf("save user registry: %v", err)
	}

	cfg := &Config{
		MCPServers: MCPConfig{
			Servers: map[string]*MCPServerConfig{
				"gone": {
					Type:    "stdio",
					Command: []string{"npx", "-y", "gone-server"},
				},
				"kept": {
					Type:    "stdio",
					Command: []string{"npx", "-y", "kept-server"},
				},
			},
		},
	}
	reg, err := LoadMCPRegistry(cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := reg.Servers["gone"]; ok {
		t.Error("removed project server should be hidden")
	}
	if _, ok := reg.Servers["kept"]; !ok {
		t.Error("non-removed project server should remain")
	}
}

func TestLoadMCPRegistryRemovedButUserReaddWins(t *testing.T) {
	setupMCPConfigTest(t)

	userReg := MCPUserRegistry{
		Removed: []string{"github"},
		Servers: map[string]*MCPServerConfig{
			"github": {
				Type:    "stdio",
				Command: []string{"npx", "-y", "re-added-server"},
			},
		},
	}
	if err := saveMCPUserRegistry(userReg); err != nil {
		t.Fatalf("save user registry: %v", err)
	}

	cfg := &Config{
		MCPServers: MCPConfig{
			Servers: map[string]*MCPServerConfig{
				"github": {
					Type:    "stdio",
					Command: []string{"npx", "-y", "project-server"},
				},
			},
		},
	}
	reg, err := LoadMCPRegistry(cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	srv, ok := reg.Servers["github"]
	if !ok {
		t.Fatal("re-added user server should win over the removed list")
	}
	if srv.Command[2] != "re-added-server" {
		t.Errorf("expected user re-add to win, got %v", srv.Command)
	}
}

func TestLoadMCPRegistryValidationBadType(t *testing.T) {
	setupMCPConfigTest(t)

	cfg := &Config{
		MCPServers: MCPConfig{
			Servers: map[string]*MCPServerConfig{
				"bad": {
					Type:    "ssh",
					Command: []string{"echo"},
				},
			},
		},
	}
	_, err := LoadMCPRegistry(cfg)
	if err == nil {
		t.Fatal("expected validation error for bad type")
	}
	if !strings.Contains(err.Error(), "invalid mcp server") {
		t.Errorf("error should mention invalid server: %v", err)
	}
}

func TestLoadMCPRegistryValidationEmptyCommandAndURL(t *testing.T) {
	setupMCPConfigTest(t)

	cfg := &Config{
		MCPServers: MCPConfig{
			Servers: map[string]*MCPServerConfig{
				"empty": {},
			},
		},
	}
	_, err := LoadMCPRegistry(cfg)
	if err == nil {
		t.Fatal("expected validation error for empty command and url")
	}
	if !strings.Contains(err.Error(), "command (stdio) or url (http)") {
		t.Errorf("error should mention command or url: %v", err)
	}
}

func TestLoadMCPRegistryValidationBadURLScheme(t *testing.T) {
	setupMCPConfigTest(t)

	cfg := &Config{
		MCPServers: MCPConfig{
			Servers: map[string]*MCPServerConfig{
				"bad-url": {
					URL: "ftp://example.com/mcp",
				},
			},
		},
	}
	_, err := LoadMCPRegistry(cfg)
	if err == nil {
		t.Fatal("expected validation error for bad URL scheme")
	}
	if !strings.Contains(err.Error(), "http or https") {
		t.Errorf("error should mention http or https: %v", err)
	}
}

func TestLoadMCPRegistryValidationEmptyCommandFirstElement(t *testing.T) {
	setupMCPConfigTest(t)

	cfg := &Config{
		MCPServers: MCPConfig{
			Servers: map[string]*MCPServerConfig{
				"bad-cmd": {
					Command: []string{"", "arg"},
				},
			},
		},
	}
	_, err := LoadMCPRegistry(cfg)
	if err == nil {
		t.Fatal("expected validation error for empty first command element")
	}
	if !strings.Contains(err.Error(), "non-empty") {
		t.Errorf("error should mention non-empty: %v", err)
	}
}

func TestExpandEnvVarSet(t *testing.T) {
	t.Setenv("MY_VAR", "hello")
	got := ExpandEnv("prefix-${MY_VAR}-suffix")
	if got != "prefix-hello-suffix" {
		t.Errorf("ExpandEnv = %q, want %q", got, "prefix-hello-suffix")
	}
}

func TestExpandEnvVarUnset(t *testing.T) {
	t.Setenv("MY_VAR", "")
	os.Unsetenv("UNSET_VAR")
	got := ExpandEnv("prefix-${UNSET_VAR}-suffix")
	if got != "prefix--suffix" {
		t.Errorf("ExpandEnv = %q, want %q", got, "prefix--suffix")
	}
}

func TestExpandEnvVarDefault(t *testing.T) {
	t.Setenv("MY_VAR", "")
	os.Unsetenv("UNSET_VAR")
	got := ExpandEnv("${UNSET_VAR:-fallback}")
	if got != "fallback" {
		t.Errorf("ExpandEnv = %q, want %q", got, "fallback")
	}
}

func TestExpandEnvMultiple(t *testing.T) {
	t.Setenv("A", "1")
	t.Setenv("B", "2")
	got := ExpandEnv("${A}-${B}-${C:-3}")
	if got != "1-2-3" {
		t.Errorf("ExpandEnv = %q, want %q", got, "1-2-3")
	}
}

func TestExpandEnvMalformed(t *testing.T) {
	tests := []struct {
		in  string
		out string
	}{
		{"${UNCLOSED", "${UNCLOSED"},
		{"${", "${"},
		{"${}emptyvar", "${}emptyvar"},
		{"plain text", "plain text"},
	}
	for _, tc := range tests {
		got := ExpandEnv(tc.in)
		if got != tc.out {
			t.Errorf("ExpandEnv(%q) = %q, want %q", tc.in, got, tc.out)
		}
	}
}

func TestExpandEnvMap(t *testing.T) {
	t.Setenv("MY_KEY", "secret")
	in := map[string]string{
		"key1": "${MY_KEY}",
		"key2": "static",
	}
	out := ExpandEnvMap(in)
	if out["key1"] != "secret" {
		t.Errorf("ExpandEnvMap key1 = %q, want %q", out["key1"], "secret")
	}
	if out["key2"] != "static" {
		t.Errorf("ExpandEnvMap key2 = %q, want %q", out["key2"], "static")
	}
	if in["key1"] != "${MY_KEY}" {
		t.Error("ExpandEnvMap mutated input")
	}
}

func TestExpandEnvMapNil(t *testing.T) {
	if out := ExpandEnvMap(nil); out != nil {
		t.Errorf("ExpandEnvMap(nil) = %v, want nil", out)
	}
}

func TestSanitizeMCPServerName(t *testing.T) {
	tests := []struct {
		in  string
		out string
	}{
		{"my-server", "my-server"},
		{"My_Server", "My_Server"},
		{"my.server", "my_server"},
		{"name with spaces", "name_with_spaces"},
		{"日本語", "___"},
		{"a/b", "a_b"},
		{"valid_name-123", "valid_name-123"},
	}
	for _, tc := range tests {
		got := SanitizeMCPServerName(tc.in)
		if got != tc.out {
			t.Errorf("SanitizeMCPServerName(%q) = %q, want %q", tc.in, got, tc.out)
		}
	}
}

func TestMCPOAuthValidate(t *testing.T) {
	t.Setenv("MCP_TEST_CIMD", "https://hakase.example.com/.well-known/oauth-client.json")
	t.Setenv("MCP_TEST_SECRET", "s3cr3t")
	t.Setenv("MCP_TEST_HOST", "x")
	cases := []struct {
		name    string
		oauth   MCPOAuthConfig
		wantErr bool
	}{
		{"empty", MCPOAuthConfig{}, true},
		{"cimd", MCPOAuthConfig{ClientIDURL: "https://hakase.example.com/.well-known/oauth-client.json"}, false},
		{"cimd root refused", MCPOAuthConfig{ClientIDURL: "https://hakase.example.com/"}, true},
		{"cimd http refused", MCPOAuthConfig{ClientIDURL: "http://hakase.example.com/client.json"}, true},
		{"preregistered", MCPOAuthConfig{ClientID: "abc"}, false},
		{"preregistered with secret", MCPOAuthConfig{ClientID: "abc", ClientSecret: "s3cr3t"}, false},
		{"secret without id", MCPOAuthConfig{ClientSecret: "s3cr3t"}, true},
		{"bad redirect", MCPOAuthConfig{ClientID: "abc", RedirectURL: "ftp://x/cb"}, true},
		{"expanded cimd valid", MCPOAuthConfig{ClientIDURL: "${MCP_TEST_CIMD}"}, false},
		{"expanded secret needs id", MCPOAuthConfig{ClientSecret: "${MCP_TEST_SECRET}"}, true},
		{"expanded redirect refused", MCPOAuthConfig{ClientID: "abc", RedirectURL: "ftp://${MCP_TEST_HOST}/cb"}, true},
	}
	for _, tc := range cases {
		err := tc.oauth.Validate()
		if (err != nil) != tc.wantErr {
			t.Errorf("%s: Validate() = %v, wantErr %v", tc.name, err, tc.wantErr)
		}
	}
}

func TestMCPServerConfigOAuthWiredThroughValidate(t *testing.T) {
	srv := &MCPServerConfig{Type: "http", URL: "https://mcp.example.com/mcp", OAuth: &MCPOAuthConfig{}}
	if err := srv.Validate(); err == nil {
		t.Error("empty oauth block must fail server validation")
	}
	srv.OAuth = &MCPOAuthConfig{ClientIDURL: "https://h.example.com/client.json"}
	if err := srv.Validate(); err != nil {
		t.Errorf("valid oauth rejected: %v", err)
	}
}

func TestMCPServerConfigCallTimeoutJSONRoundTrip(t *testing.T) {
	in := `{"type":"http","url":"https://mcp.example.com/mcp","call_timeout_ms":45000}`
	var srv MCPServerConfig
	if err := json.Unmarshal([]byte(in), &srv); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if srv.CallTimeoutMs != 45000 {
		t.Fatalf("CallTimeoutMs = %d, want 45000", srv.CallTimeoutMs)
	}
	out, err := json.Marshal(srv)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(out), `"call_timeout_ms":45000`) {
		t.Fatalf("marshaled = %s, want call_timeout_ms preserved", out)
	}
	zeroOut, err := json.Marshal(&MCPServerConfig{Type: "http", URL: "https://mcp.example.com/mcp"})
	if err != nil {
		t.Fatalf("marshal zero: %v", err)
	}
	if strings.Contains(string(zeroOut), "call_timeout_ms") {
		t.Fatalf("zero CallTimeoutMs must be omitted, got %s", zeroOut)
	}
}

func TestMCPServerConfigValidateCallTimeout(t *testing.T) {
	cases := []struct {
		name    string
		timeout int
		wantErr string
	}{
		{"negative rejected", -1, "call_timeout_ms"},
		{"zero accepted", 0, ""},
		{"positive accepted", 30000, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := &MCPServerConfig{Type: "http", URL: "https://mcp.example.com/mcp", CallTimeoutMs: tc.timeout}
			err := srv.Validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Validate() = nil, want error containing %q", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Validate() = %v, want error containing %q", err, tc.wantErr)
			}
		})
	}

	if strconv.IntSize == 64 {
		overflow := int64(maxCallTimeoutMs) + 1
		srv := &MCPServerConfig{Type: "http", URL: "https://mcp.example.com/mcp", CallTimeoutMs: int(overflow)}
		err := srv.Validate()
		if err == nil {
			t.Fatal("Validate() = nil for overflowing call_timeout_ms, want error")
		}
		if !strings.Contains(err.Error(), "call_timeout_ms") {
			t.Fatalf("Validate() = %v, want error naming call_timeout_ms", err)
		}
	}
}

func TestLoadMCPRegistryCallTimeoutPreserved(t *testing.T) {
	setupMCPConfigTest(t)

	// Project config value survives with no user override.
	cfg := &Config{
		MCPServers: MCPConfig{
			Servers: map[string]*MCPServerConfig{
				"web": {Type: "http", URL: "https://project.example.com/mcp", CallTimeoutMs: 12000},
			},
		},
	}
	reg, err := LoadMCPRegistry(cfg)
	if err != nil {
		t.Fatalf("LoadMCPRegistry: %v", err)
	}
	if got := reg.Servers["web"].CallTimeoutMs; got != 12000 {
		t.Fatalf("project CallTimeoutMs = %d, want 12000", got)
	}

	// A user-registry full-entry override wins, including call_timeout_ms.
	if err := saveMCPUserRegistry(MCPUserRegistry{
		Servers: map[string]*MCPServerConfig{
			"web": {Type: "http", URL: "https://user.example.com/mcp", CallTimeoutMs: 45000},
		},
	}); err != nil {
		t.Fatalf("save user registry: %v", err)
	}
	reg, err = LoadMCPRegistry(cfg)
	if err != nil {
		t.Fatalf("LoadMCPRegistry with user override: %v", err)
	}
	if got := reg.Servers["web"].CallTimeoutMs; got != 45000 {
		t.Fatalf("user CallTimeoutMs = %d, want 45000", got)
	}
	if reg.Servers["web"].URL != "https://user.example.com/mcp" {
		t.Fatalf("user override URL = %q, want user entry", reg.Servers["web"].URL)
	}

	// Persistence round-trip of the user registry preserves the field.
	loaded, err := loadMCPUserRegistry()
	if err != nil {
		t.Fatalf("load user registry: %v", err)
	}
	if got := loaded.Servers["web"].CallTimeoutMs; got != 45000 {
		t.Fatalf("persisted CallTimeoutMs = %d, want 45000", got)
	}
}

func TestMCPServerConfigOAuthJSONRoundTrip(t *testing.T) {
	in := `{"type":"http","url":"https://mcp.example.com/mcp","oauth":{"client_id":"abc","client_secret":"s","scopes":["mcp:read"]}}`
	var srv MCPServerConfig
	if err := json.Unmarshal([]byte(in), &srv); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if srv.OAuth == nil || srv.OAuth.ClientID != "abc" || srv.OAuth.ClientSecret != "s" || len(srv.OAuth.Scopes) != 1 {
		t.Fatalf("round trip = %+v", srv.OAuth)
	}
	out, err := json.Marshal(srv.OAuth)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(out), `"client_id":"abc"`) {
		t.Fatalf("marshaled = %s", out)
	}
}
