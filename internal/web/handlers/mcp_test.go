package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amurru/hakase/internal/config"
	"amurru/hakase/internal/mcp"
)

// setupMCPHandlerTest isolates the MCP user registry and installs a fresh
// manager as the package global.
func setupMCPHandlerTest(t *testing.T, servers map[string]*config.MCPServerConfig) *mcp.MCPServerManager {
	t.Helper()
	t.Setenv("HAKASE_HOME", t.TempDir())
	config.MCPRegistryFile = ""
	t.Cleanup(func() { config.MCPRegistryFile = "" })

	cfg := &config.Config{MCPServers: config.MCPConfig{Servers: servers}}
	mg, err := mcp.NewMCPServerManager(cfg, nil)
	if err != nil {
		t.Fatalf("NewMCPServerManager: %v", err)
	}
	old := mcp.MCPManager
	mcp.MCPManager = mg
	t.Cleanup(func() { mcp.MCPManager = old })
	return mg
}

func TestMCPServerList(t *testing.T) {
	setupMCPHandlerTest(t, map[string]*config.MCPServerConfig{
		"lightpanda": {Type: "http", URL: "http://localhost:9223/mcp"},
	})

	handler := (&MCPAPI{}).ListServers
	req := httptest.NewRequest("GET", "/mcp/servers", nil)
	w := httptest.NewRecorder()
	handler(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var servers []MCPServerDTO
	if err := json.NewDecoder(w.Body).Decode(&servers); err != nil {
		t.Fatalf("failed to decode: %v", err)
	}
	if len(servers) != 1 || servers[0].Name != "lightpanda" {
		t.Fatalf("expected lightpanda, got %+v", servers)
	}
	if servers[0].Config == nil || servers[0].Config.URL != "http://localhost:9223/mcp" {
		t.Fatalf("expected config in DTO, got %+v", servers[0])
	}
	// Env and Headers must always be write-only (no value echo on read).
	if len(servers[0].Config.Env) != 0 {
		t.Fatalf("env must be empty in read DTO, got %v", servers[0].Config.Env)
	}
	if len(servers[0].Config.Headers) != 0 {
		t.Fatalf("headers must be empty in read DTO, got %v", servers[0].Config.Headers)
	}
}

func TestMCPServerListStripsEnvHeaders(t *testing.T) {
	setupMCPHandlerTest(t, map[string]*config.MCPServerConfig{
		"github": {
			Type:    "stdio",
			Command: []string{"npx", "@github/mcp-server"},
			Env:     map[string]string{"GITHUB_PAT": "ghp_secret_token"},
			Headers: map[string]string{"Authorization": "Bearer abc123"},
		},
	})

	handler := (&MCPAPI{}).ListServers
	req := httptest.NewRequest("GET", "/mcp/servers", nil)
	w := httptest.NewRecorder()
	handler(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	// Verify the raw JSON body does not contain the secret values.
	body := w.Body.String()
	if strings.Contains(body, "ghp_secret_token") {
		t.Fatal("response must not contain env value")
	}
	if strings.Contains(body, "abc123") {
		t.Fatal("response must not contain headers value")
	}

	var servers []MCPServerDTO
	if err := json.NewDecoder(w.Body).Decode(&servers); err != nil {
		t.Fatalf("failed to decode: %v", err)
	}
	if len(servers) != 1 || servers[0].Name != "github" {
		t.Fatalf("expected github server, got %+v", servers)
	}
	// Env and Headers must be empty maps (structure present, values stripped).
	if servers[0].Config == nil {
		t.Fatal("Config must not be nil")
	}
	if len(servers[0].Config.Env) != 0 {
		t.Fatalf("env must be empty after stripping, got %v", servers[0].Config.Env)
	}
	if len(servers[0].Config.Headers) != 0 {
		t.Fatalf("headers must be empty after stripping, got %v", servers[0].Config.Headers)
	}
	// Other config fields must still be present.
	if servers[0].Config.Type != "stdio" {
		t.Fatalf("expected type=stdio, got %q", servers[0].Config.Type)
	}
}

func TestMCPServerCreate(t *testing.T) {
	setupMCPHandlerTest(t, nil)

	body := `{"name": "web", "type": "http", "url": "http://localhost:9333/mcp"}`
	handler := (&MCPAPI{}).CreateServer
	req := httptest.NewRequest("POST", "/mcp/servers", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	servers := mcp.MCPManager.ListServers()
	if len(servers) != 1 || servers[0].Name != "web" {
		t.Fatalf("expected web server, got %+v", servers)
	}
}

func TestMCPServerCreateStoresCallTimeout(t *testing.T) {
	setupMCPHandlerTest(t, nil)

	body := `{"name": "web", "type": "http", "url": "http://localhost:9333/mcp", "call_timeout_ms": 45000}`
	handler := (&MCPAPI{}).CreateServer
	req := httptest.NewRequest("POST", "/mcp/servers", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	got, ok := mcp.MCPManager.ServerConfig("web")
	if !ok || got.CallTimeoutMs != 45000 {
		t.Fatalf("expected CallTimeoutMs=45000, got %+v ok=%v", got, ok)
	}
}

func TestMCPServerListIncludesCallTimeout(t *testing.T) {
	setupMCPHandlerTest(t, map[string]*config.MCPServerConfig{
		"web": {
			Type:          "http",
			URL:           "http://localhost:9333/mcp",
			CallTimeoutMs: 45000,
			Env:           map[string]string{"TOKEN": "secret_env_value"},
			Headers:       map[string]string{"Authorization": "Bearer secret_header_value"},
			OAuth:         &config.MCPOAuthConfig{ClientID: "cid", ClientSecret: "secret_oauth_value"},
		},
	})

	handler := (&MCPAPI{}).ListServers
	req := httptest.NewRequest("GET", "/mcp/servers", nil)
	w := httptest.NewRecorder()
	handler(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if strings.Contains(body, "secret_env_value") || strings.Contains(body, "secret_header_value") || strings.Contains(body, "secret_oauth_value") {
		t.Fatalf("read API must keep env/headers/oauth secrets redacted, got %s", body)
	}
	if !strings.Contains(body, `"call_timeout_ms":45000`) {
		t.Fatalf("read API must include call_timeout_ms, got %s", body)
	}
	var servers []MCPServerDTO
	if err := json.NewDecoder(w.Body).Decode(&servers); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(servers) != 1 || servers[0].Config == nil || servers[0].Config.CallTimeoutMs != 45000 {
		t.Fatalf("expected call_timeout_ms=45000 in config, got %+v", servers)
	}
	if servers[0].Config.OAuth == nil || servers[0].Config.OAuth.ClientSecret != "" {
		t.Fatalf("expected oauth client_secret redacted, got %+v", servers[0].Config.OAuth)
	}
}

func TestMCPServerUpdateCallTimeoutPersists(t *testing.T) {
	setupMCPHandlerTest(t, map[string]*config.MCPServerConfig{
		"web": {Type: "http", URL: "http://localhost:9000/mcp", CallTimeoutMs: 10000},
	})

	handler := (&MCPAPI{}).UpdateServer
	body := `{"type": "http", "url": "http://localhost:9000/mcp", "call_timeout_ms": 45000}`
	req := httptest.NewRequest("PUT", "/mcp/servers/web", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	// Rebuild manager from the same project config - the user registry must
	// carry the updated call timeout.
	m2, err := mcp.NewMCPServerManager(&config.Config{MCPServers: config.MCPConfig{
		Servers: map[string]*config.MCPServerConfig{
			"web": {Type: "http", URL: "http://localhost:9000/mcp", CallTimeoutMs: 10000},
		},
	}}, nil)
	if err != nil {
		t.Fatalf("reload manager: %v", err)
	}
	got, ok := m2.ServerConfig("web")
	if !ok || got.CallTimeoutMs != 45000 {
		t.Fatalf("expected persisted CallTimeoutMs=45000, got %+v ok=%v", got, ok)
	}

	// Negative value is rejected and leaves the stored config unchanged.
	badBody := `{"type": "http", "url": "http://localhost:9000/mcp", "call_timeout_ms": -1}`
	req = httptest.NewRequest("PUT", "/mcp/servers/web", strings.NewReader(badBody))
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	handler(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "call_timeout_ms") {
		t.Fatalf("error should name call_timeout_ms, got %s", w.Body.String())
	}
	got, ok = mcp.MCPManager.ServerConfig("web")
	if !ok || got.CallTimeoutMs != 45000 {
		t.Fatalf("stored config must be unchanged after rejected update, got %+v ok=%v", got, ok)
	}
}

func TestMCPServerUpdateCallTimeoutOmittedZeroAndSet(t *testing.T) {
	cases := []struct {
		name string
		body string
		want int
	}{
		{"omitted preserves stored", `{"type": "http", "url": "http://localhost:9001/mcp"}`, 45000},
		{"explicit zero resets to default", `{"type": "http", "url": "http://localhost:9001/mcp", "call_timeout_ms": 0}`, 0},
		{"positive sets value", `{"type": "http", "url": "http://localhost:9001/mcp", "call_timeout_ms": 60000}`, 60000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setupMCPHandlerTest(t, map[string]*config.MCPServerConfig{
				"web": {Type: "http", URL: "http://localhost:9000/mcp", CallTimeoutMs: 45000},
			})

			handler := (&MCPAPI{}).UpdateServer
			req := httptest.NewRequest("PUT", "/mcp/servers/web", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			handler(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
			}

			got, ok := mcp.MCPManager.ServerConfig("web")
			if !ok || got.CallTimeoutMs != tc.want {
				t.Fatalf("CallTimeoutMs = %+v ok=%v, want %d", got, ok, tc.want)
			}
		})
	}
}

func TestMCPServerCreateCallTimeoutOmittedOrZero(t *testing.T) {
	setupMCPHandlerTest(t, nil)

	handler := (&MCPAPI{}).CreateServer
	for _, tc := range []struct {
		name string
		body string
	}{
		{"omitted", `{"name": "a", "type": "http", "url": "http://localhost:9333/mcp"}`},
		{"explicit zero", `{"name": "b", "type": "http", "url": "http://localhost:9334/mcp", "call_timeout_ms": 0}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/mcp/servers", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			handler(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
			}
		})
	}
	for _, name := range []string{"a", "b"} {
		got, ok := mcp.MCPManager.ServerConfig(name)
		if !ok || got.CallTimeoutMs != 0 {
			t.Fatalf("server %q CallTimeoutMs = %+v ok=%v, want 0", name, got, ok)
		}
	}
}

func TestMCPServerCreateRejectsNegativeCallTimeout(t *testing.T) {
	setupMCPHandlerTest(t, nil)

	body := `{"name": "bad", "type": "http", "url": "http://localhost:9333/mcp", "call_timeout_ms": -1}`
	handler := (&MCPAPI{}).CreateServer
	req := httptest.NewRequest("POST", "/mcp/servers", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "call_timeout_ms") {
		t.Fatalf("error should name call_timeout_ms, got %s", w.Body.String())
	}
	if len(mcp.MCPManager.ListServers()) != 0 {
		t.Fatalf("no server should have been added, got %+v", mcp.MCPManager.ListServers())
	}
}

func TestMCPServerCreateEmptyName(t *testing.T) {
	setupMCPHandlerTest(t, nil)

	body := `{"name": "", "type": "http", "url": "http://localhost:9333/mcp"}`
	handler := (&MCPAPI{}).CreateServer
	req := httptest.NewRequest("POST", "/mcp/servers", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
}

func TestMCPServerCreateInvalidConfig(t *testing.T) {
	setupMCPHandlerTest(t, nil)

	// No url and no command - validation must reject.
	body := `{"name": "bad", "type": "http"}`
	handler := (&MCPAPI{}).CreateServer
	req := httptest.NewRequest("POST", "/mcp/servers", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "needs command") {
		t.Fatalf("expected validation error message, got: %s", w.Body.String())
	}
}

func TestMCPServerUpdate(t *testing.T) {
	setupMCPHandlerTest(t, map[string]*config.MCPServerConfig{
		"web": {Type: "http", URL: "http://localhost:9000/mcp"},
	})

	body := `{"type": "http", "url": "http://localhost:9001/mcp"}`
	handler := (&MCPAPI{}).UpdateServer
	req := httptest.NewRequest("PUT", "/mcp/servers/web", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	if got, ok := mcp.MCPManager.ServerConfig("web"); !ok || got.URL != "http://localhost:9001/mcp" {
		t.Fatalf("expected updated URL, got %+v ok=%v", got, ok)
	}
}

// TestMCPServerUpdatePreservesOAuth pins the edit-flow contract: the read
// API strips OAuth secrets and the UI sends no oauth block, so an omitted
// oauth on update must keep the stored registration (secret included);
// an explicit oauth object still replaces it.
func TestMCPServerUpdatePreservesOAuth(t *testing.T) {
	setupMCPHandlerTest(t, map[string]*config.MCPServerConfig{
		"remote": {
			Type:  "http",
			URL:   "http://localhost:9000/mcp",
			OAuth: &config.MCPOAuthConfig{ClientID: "cid", ClientSecret: "sekrit"},
		},
	})

	handler := (&MCPAPI{}).UpdateServer
	body := `{"type": "http", "url": "http://localhost:9001/mcp"}`
	req := httptest.NewRequest("PUT", "/mcp/servers/remote", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	got, ok := mcp.MCPManager.ServerConfig("remote")
	if !ok || got.URL != "http://localhost:9001/mcp" {
		t.Fatalf("expected updated URL, got %+v ok=%v", got, ok)
	}
	if got.OAuth == nil || got.OAuth.ClientID != "cid" || got.OAuth.ClientSecret != "sekrit" {
		t.Fatalf("omitted oauth must preserve the stored registration, got %+v", got.OAuth)
	}

	// An explicit oauth block replaces the stored one.
	body = `{"type": "http", "url": "http://localhost:9001/mcp", "oauth": {"client_id": "cid2"}}`
	req = httptest.NewRequest("PUT", "/mcp/servers/remote", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	handler(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	got, _ = mcp.MCPManager.ServerConfig("remote")
	if got.OAuth == nil || got.OAuth.ClientID != "cid2" || got.OAuth.ClientSecret != "" {
		t.Fatalf("explicit oauth must replace the stored registration, got %+v", got.OAuth)
	}
}

func TestMCPServerDelete(t *testing.T) {
	setupMCPHandlerTest(t, map[string]*config.MCPServerConfig{
		"web": {Type: "http", URL: "http://localhost:9000/mcp"},
	})

	handler := (&MCPAPI{}).DeleteServer
	req := httptest.NewRequest("DELETE", "/mcp/servers/web", nil)
	w := httptest.NewRecorder()
	handler(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	if len(mcp.MCPManager.ListServers()) != 0 {
		t.Fatalf("expected server removed, got %+v", mcp.MCPManager.ListServers())
	}
}

func TestMCPServerDeleteProjectServerPersists(t *testing.T) {
	setupMCPHandlerTest(t, map[string]*config.MCPServerConfig{
		"github": {Type: "stdio", Command: []string{"npx", "@github/mcp-server"}},
	})

	handler := (&MCPAPI{}).DeleteServer
	req := httptest.NewRequest("DELETE", "/mcp/servers/github", nil)
	w := httptest.NewRecorder()
	handler(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	// Rebuild a manager from the same config - the deletion must persist.
	m2, err := mcp.NewMCPServerManager(&config.Config{MCPServers: config.MCPConfig{
		Servers: map[string]*config.MCPServerConfig{
			"github": {Type: "stdio", Command: []string{"npx", "@github/mcp-server"}},
		},
	}}, nil)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if len(m2.ListServers()) != 0 {
		t.Fatalf("project server deletion should persist, got %+v", m2.ListServers())
	}
}

func TestMCPServerManagerUnavailable(t *testing.T) {
	old := mcp.MCPManager
	mcp.MCPManager = nil
	t.Cleanup(func() { mcp.MCPManager = old })

	handler := (&MCPAPI{}).ListServers
	req := httptest.NewRequest("GET", "/mcp/servers", nil)
	w := httptest.NewRecorder()
	handler(w, req)

	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d: %s", w.Code, w.Body.String())
	}
}

func TestMCPRouterRegistration(t *testing.T) {
	// Verify the router wires the new routes by exercising them through a
	// minimal fake router that records patterns.
	var patterns []string
	fr := &recordingMCPRouter{patterns: &patterns}

	RegisterMCPRoutes(fr)

	want := []string{
		"GET /mcp/servers",
		"POST /mcp/servers",
		"PUT /mcp/servers/{name}",
		"DELETE /mcp/servers/{name}",
		"POST /mcp/servers/{name}/enable",
		"POST /mcp/servers/{name}/disable",
		"POST /mcp/servers/{name}/reconnect",
	}
	for _, w := range want {
		found := false
		for _, p := range patterns {
			if p == w {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("route %q not registered; got %v", w, patterns)
		}
	}
}

type recordingMCPRouter struct {
	patterns *[]string
}

func (r *recordingMCPRouter) Get(pattern string, h http.HandlerFunc) {
	*r.patterns = append(*r.patterns, "GET "+pattern)
}
func (r *recordingMCPRouter) Post(pattern string, h http.HandlerFunc) {
	*r.patterns = append(*r.patterns, "POST "+pattern)
}
func (r *recordingMCPRouter) Put(pattern string, h http.HandlerFunc) {
	*r.patterns = append(*r.patterns, "PUT "+pattern)
}
func (r *recordingMCPRouter) Delete(pattern string, h http.HandlerFunc) {
	*r.patterns = append(*r.patterns, "DELETE "+pattern)
}

// ensure imports stay used when running only these tests
var _ = os.Getenv
var _ = filepath.Join

func TestMCPServerReconnectUnknown(t *testing.T) {
	setupMCPHandlerTest(t, map[string]*config.MCPServerConfig{
		"web": {Type: "http", URL: "http://localhost:9000/mcp"},
	})

	handler := (&MCPAPI{}).ReconnectServer
	req := httptest.NewRequest("POST", "/mcp/servers/nope/reconnect", nil)
	w := httptest.NewRecorder()
	handler(w, req)

	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "no mcp server") {
		t.Fatalf("error should name the problem, got %s", w.Body.String())
	}
}

func TestMCPServerReconnectDisabled(t *testing.T) {
	setupMCPHandlerTest(t, map[string]*config.MCPServerConfig{
		"web": {Type: "http", URL: "http://localhost:9000/mcp", Disabled: true},
	})

	handler := (&MCPAPI{}).ReconnectServer
	req := httptest.NewRequest("POST", "/mcp/servers/web/reconnect", nil)
	w := httptest.NewRecorder()
	handler(w, req)

	if w.Code != http.StatusConflict {
		t.Fatalf("expected 409, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "disabled") {
		t.Fatalf("error should mention disabled, got %s", w.Body.String())
	}
}

func TestMCPServerEnableUnknownProbes(t *testing.T) {
	setupMCPHandlerTest(t, map[string]*config.MCPServerConfig{
		"web": {Type: "http", URL: "http://localhost:9000/mcp"},
	})

	// Enabling a name with no server must fail honestly instead of
	// reporting success for a server that can never dial.
	handler := (&MCPAPI{}).EnableServer
	req := httptest.NewRequest("POST", "/mcp/servers/nope/enable", nil)
	w := httptest.NewRecorder()
	handler(w, req)

	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d: %s", w.Code, w.Body.String())
	}
}
