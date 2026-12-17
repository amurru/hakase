package mcp

import (
	"amurru/hakase/internal/config"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	mcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/tool"
)

// mcpRunTestCtx is the real-context-backed agent.Context parent required by
// timeout tests: agent.ContextMock panics on Deadline/Done and its
// WithAgentTimeout returns nil, so wrapping it in agent.NewContext with a
// real context.Context behind Deadline/Done/Err/Value is required for
// Context.WithAgentTimeout to work.
type mcpRunTestCtx struct {
	agent.ContextMock
	ctx context.Context
}

func (c *mcpRunTestCtx) Deadline() (time.Time, bool) { return c.ctx.Deadline() }
func (c *mcpRunTestCtx) Done() <-chan struct{}       { return c.ctx.Done() }
func (c *mcpRunTestCtx) Err() error                  { return c.ctx.Err() }
func (c *mcpRunTestCtx) Value(key any) any           { return c.ctx.Value(key) }

func newMCPRunContext(ctx context.Context) agent.Context {
	return agent.NewContext(&mcpRunTestCtx{ctx: ctx})
}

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

// stubCallTool is a minimal tool.Tool + Run implementation for unit-testing
// namedMCPTool.Run without a transport.
type stubCallTool struct {
	name string
	run  func(ctx agent.Context, args any) (map[string]any, error)
}

func (s *stubCallTool) Name() string        { return s.name }
func (s *stubCallTool) Description() string { return "stub" }
func (s *stubCallTool) IsLongRunning() bool { return false }
func (s *stubCallTool) Run(ctx agent.Context, args any) (map[string]any, error) {
	if s.run == nil {
		return map[string]any{"ok": true}, nil
	}
	return s.run(ctx, args)
}

func TestManagedServerCallTimeout(t *testing.T) {
	cases := []struct {
		name string
		cfg  *config.MCPServerConfig
		want time.Duration
	}{
		{"nil cfg", nil, defaultCallTimeout},
		{"zero", &config.MCPServerConfig{}, defaultCallTimeout},
		{"negative", &config.MCPServerConfig{CallTimeoutMs: -5}, defaultCallTimeout},
		{"explicit", &config.MCPServerConfig{CallTimeoutMs: 1500}, 1500 * time.Millisecond},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ms := &managedServer{cfg: tc.cfg}
			if got := ms.callTimeout(); got != tc.want {
				t.Fatalf("callTimeout() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestManagedServerCallTimeoutClampsOverflow(t *testing.T) {
	if strconv.IntSize < 64 {
		t.Skip("int cannot represent a millisecond value above maxCallTimeoutMs on 32-bit")
	}
	overflow := int64(maxCallTimeoutMs) + 1
	ms := &managedServer{cfg: &config.MCPServerConfig{CallTimeoutMs: int(overflow)}}
	want := time.Duration(maxCallTimeoutMs) * time.Millisecond
	if got := ms.callTimeout(); got != want {
		t.Fatalf("callTimeout() = %v, want clamped %v", got, want)
	}
}

func TestNamedMCPToolRunTimesOutHangingTool(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	stub := &stubCallTool{
		name: "hang",
		run: func(agent.Context, any) (map[string]any, error) {
			<-release
			return map[string]any{"ok": true}, nil
		},
	}
	w := &namedMCPTool{Tool: stub, name: "mcp_web_hang", timeout: 50 * time.Millisecond}

	start := time.Now()
	res, err := w.Run(newMCPRunContext(context.Background()), map[string]any{})
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("expected timeout error, got nil")
	}
	want := `mcp tool "mcp_web_hang" exceeded 50ms`
	if err.Error() != want {
		t.Fatalf("error = %q, want %q", err.Error(), want)
	}
	if res != nil {
		t.Fatalf("result = %v, want nil on timeout", res)
	}
	if elapsed > time.Second {
		t.Fatalf("hanging call took %v, want bounded near 50ms", elapsed)
	}
}

func TestNamedMCPToolRunFastToolSucceeds(t *testing.T) {
	stub := &stubCallTool{
		name: "echo",
		run: func(agent.Context, any) (map[string]any, error) {
			time.Sleep(10 * time.Millisecond)
			return map[string]any{"output": "pong"}, nil
		},
	}
	w := &namedMCPTool{Tool: stub, name: "mcp_web_echo", timeout: 500 * time.Millisecond}
	res, err := w.Run(newMCPRunContext(context.Background()), map[string]any{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res["output"] != "pong" {
		t.Fatalf("result = %v, want output pong", res)
	}
}

func TestNamedMCPToolRunPreservesOtherErrors(t *testing.T) {
	sentinel := errors.New("boom")
	stub := &stubCallTool{
		name: "fail",
		run: func(agent.Context, any) (map[string]any, error) {
			return nil, sentinel
		},
	}
	w := &namedMCPTool{Tool: stub, name: "mcp_web_fail", timeout: time.Second}
	_, err := w.Run(newMCPRunContext(context.Background()), map[string]any{})
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want sentinel", err)
	}
	if strings.Contains(err.Error(), "exceeded") {
		t.Fatalf("ordinary error mislabeled as timeout: %v", err)
	}
}

func TestNamedMCPToolRunDoesNotMislabelLowerDeadline(t *testing.T) {
	original := fmt.Errorf("http client timeout: %w", context.DeadlineExceeded)
	stub := &stubCallTool{
		name: "slow-http",
		run: func(agent.Context, any) (map[string]any, error) {
			return nil, original
		},
	}
	w := &namedMCPTool{Tool: stub, name: "mcp_web_slow_http", timeout: 2 * time.Second}
	_, err := w.Run(newMCPRunContext(context.Background()), map[string]any{})
	if err == nil {
		t.Fatal("expected original error")
	}
	if err.Error() != original.Error() {
		t.Fatalf("error = %q, want original %q", err.Error(), original.Error())
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error should still wrap DeadlineExceeded: %v", err)
	}
	if strings.Contains(err.Error(), "mcp tool") {
		t.Fatalf("inner deadline mislabeled as wrapper timeout: %v", err)
	}
}

func TestNamedMCPToolRunParentCancelNotTimeout(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	stub := &stubCallTool{
		name: "hang",
		run: func(agent.Context, any) (map[string]any, error) {
			<-release
			return map[string]any{"ok": true}, nil
		},
	}
	w := &namedMCPTool{Tool: stub, name: "mcp_web_hang", timeout: 2 * time.Second}
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()

	start := time.Now()
	_, err := w.Run(newMCPRunContext(parent), map[string]any{})
	elapsed := time.Since(start)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if strings.Contains(err.Error(), "exceeded") {
		t.Fatalf("parent cancellation mislabeled as timeout: %v", err)
	}
	if elapsed >= time.Second {
		t.Fatalf("parent cancel took %v, want prompt return well under 2s timeout", elapsed)
	}
}

// nilTimeoutContext is a ContextMock-like agent.Context whose WithAgentTimeout
// returns nil (matching agent.ContextMock) while Deadline/Done/Err/Value
// delegate to a real context so the fallback path is testable.
type nilTimeoutContext struct {
	agent.ContextMock
	ctx context.Context
}

func (c *nilTimeoutContext) Deadline() (time.Time, bool) { return c.ctx.Deadline() }
func (c *nilTimeoutContext) Done() <-chan struct{}       { return c.ctx.Done() }
func (c *nilTimeoutContext) Err() error                  { return c.ctx.Err() }
func (c *nilTimeoutContext) Value(key any) any           { return c.ctx.Value(key) }
func (c *nilTimeoutContext) WithAgentTimeout(time.Duration) (agent.Context, context.CancelFunc) {
	return nil, nil
}

func TestNamedMCPToolRunNilDerivedContextFallsBack(t *testing.T) {
	t.Run("fast tool succeeds", func(t *testing.T) {
		stub := &stubCallTool{
			name: "echo",
			run: func(agent.Context, any) (map[string]any, error) {
				return map[string]any{"output": "pong"}, nil
			},
		}
		w := &namedMCPTool{Tool: stub, name: "mcp_web_echo", timeout: time.Second}
		res, err := w.Run(&nilTimeoutContext{ctx: context.Background()}, map[string]any{})
		if err != nil {
			t.Fatalf("Run with nil derived context: %v", err)
		}
		if res["output"] != "pong" {
			t.Fatalf("result = %v, want output pong", res)
		}
	})

	t.Run("hanging tool times out", func(t *testing.T) {
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		stub := &stubCallTool{
			name: "hang",
			run: func(agent.Context, any) (map[string]any, error) {
				<-release
				return map[string]any{"ok": true}, nil
			},
		}
		w := &namedMCPTool{Tool: stub, name: "mcp_web_hang", timeout: 50 * time.Millisecond}

		start := time.Now()
		res, err := w.Run(&nilTimeoutContext{ctx: context.Background()}, map[string]any{})
		elapsed := time.Since(start)

		if err == nil {
			t.Fatal("expected timeout error, got nil")
		}
		want := `mcp tool "mcp_web_hang" exceeded 50ms`
		if err.Error() != want {
			t.Fatalf("error = %q, want %q", err.Error(), want)
		}
		if res != nil {
			t.Fatalf("result = %v, want nil on timeout", res)
		}
		if elapsed > time.Second {
			t.Fatalf("hanging call took %v, want bounded near 50ms", elapsed)
		}
	})
}

func TestNamedMCPToolRunZeroTimeoutUsesDefault(t *testing.T) {
	orig := defaultCallTimeout
	defaultCallTimeout = 200 * time.Millisecond
	t.Cleanup(func() { defaultCallTimeout = orig })

	stub := &stubCallTool{
		name: "echo",
		run: func(agent.Context, any) (map[string]any, error) {
			time.Sleep(30 * time.Millisecond)
			return map[string]any{"output": "ok"}, nil
		},
	}
	w := &namedMCPTool{Tool: stub, name: "mcp_web_echo"}
	res, err := w.Run(newMCPRunContext(context.Background()), map[string]any{})
	if err != nil {
		t.Fatalf("zero timeout should use defaultCallTimeout, got err: %v", err)
	}
	if res["output"] != "ok" {
		t.Fatalf("result = %v, want output ok", res)
	}
}

func TestRawToolsCarriesCallTimeout(t *testing.T) {
	mcpTestIsolate(t)
	cfg := mcpTestConfig(map[string]*config.MCPServerConfig{
		"web": {Type: "http", URL: "http://localhost:9999/mcp", CallTimeoutMs: 1234},
	})
	m, err := NewMCPServerManager(cfg, nil)
	if err != nil {
		t.Fatalf("NewMCPServerManager: %v", err)
	}
	setStubToolset := func(tools []tool.Tool) {
		m.mu.Lock()
		m.servers["web"].toolset = stubProbeToolset{tools: tools}
		m.mu.Unlock()
	}
	setStubToolset([]tool.Tool{&stubCallTool{name: "tool"}})

	raw, err := m.rawTools(mcpTestCtx{Context: context.Background()})
	if err != nil {
		t.Fatalf("rawTools: %v", err)
	}
	if len(raw) != 1 {
		t.Fatalf("rawTools returned %d tools, want 1", len(raw))
	}
	wrapped, ok := raw[0].(*namedMCPTool)
	if !ok {
		t.Fatalf("tool type = %T, want *namedMCPTool", raw[0])
	}
	if wrapped.Name() != "mcp_web_tool" {
		t.Fatalf("name = %q, want mcp_web_tool", wrapped.Name())
	}
	if wrapped.timeout != 1234*time.Millisecond {
		t.Fatalf("timeout = %v, want 1234ms", wrapped.timeout)
	}

	// A config reload changes the timeout on the next rawTools call.
	if err := m.UpsertServer("web", &config.MCPServerConfig{
		Type: "http", URL: "http://localhost:9999/mcp", CallTimeoutMs: 4321,
	}); err != nil {
		t.Fatalf("UpsertServer: %v", err)
	}
	setStubToolset([]tool.Tool{&stubCallTool{name: "tool"}})
	raw, err = m.rawTools(mcpTestCtx{Context: context.Background()})
	if err != nil {
		t.Fatalf("rawTools after reload: %v", err)
	}
	wrapped, ok = raw[0].(*namedMCPTool)
	if !ok {
		t.Fatalf("reloaded tool type = %T, want *namedMCPTool", raw[0])
	}
	if wrapped.timeout != 4321*time.Millisecond {
		t.Fatalf("reloaded timeout = %v, want 4321ms", wrapped.timeout)
	}
}

// addTimeoutTestTools registers the shared hang/echo tools on an MCP server.
// release may be nil (helper stdio server); hanging handlers also exit on
// their request context or a bounded fallback timer so test cleanup cannot
// hang forever.
func addTimeoutTestTools(srv *mcp.Server, release <-chan struct{}) {
	srv.AddTool(&mcp.Tool{
		Name:        "hang",
		Description: "blocks until canceled",
		InputSchema: &jsonschema.Schema{Type: "object"},
	}, func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		select {
		case <-ctx.Done():
		case <-release:
		case <-time.After(5 * time.Second):
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "done"}},
		}, nil
	})
	srv.AddTool(&mcp.Tool{
		Name:        "echo",
		Description: "returns pong",
		InputSchema: &jsonschema.Schema{Type: "object"},
	}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "pong"}},
		}, nil
	})
}

// newTimeoutHTTPServer starts an httptest MCP server with hang/echo tools.
// Cleanup closes the httptest server; callers register unblock after their
// toolset cleanup so cleanup order is unblock -> close toolset -> close server.
func newTimeoutHTTPServer(t *testing.T) (*httptest.Server, string, func()) {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: "timeout-test", Version: "0"}, nil)
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	addTimeoutTestTools(srv, release)
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv },
		&mcp.StreamableHTTPOptions{Stateless: true})
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)
	return ts, ts.URL, unblock
}

// closeManagerToolsetsOnCleanup closes every server toolset (satisfying
// io.Closer) when the test ends, before any earlier-registered httptest
// server closes.
func closeManagerToolsetsOnCleanup(t *testing.T, m *MCPServerManager) {
	t.Helper()
	t.Cleanup(func() {
		m.mu.Lock()
		list := make([]*managedServer, 0, len(m.servers))
		for _, ms := range m.servers {
			list = append(list, ms)
		}
		m.mu.Unlock()
		for _, ms := range list {
			if ms.toolset == nil {
				continue
			}
			if c, ok := ms.toolset.(io.Closer); ok {
				_ = c.Close()
			}
		}
	})
}

func findMCPTool(t *testing.T, tools []tool.Tool, name string) tool.Tool {
	t.Helper()
	for _, tl := range tools {
		if tl.Name() == name {
			return tl
		}
	}
	names := make([]string, 0, len(tools))
	for _, tl := range tools {
		names = append(names, tl.Name())
	}
	t.Fatalf("tool %q not found among %v", name, names)
	return nil
}

func runWrappedMCPTool(t *testing.T, tl tool.Tool, args map[string]any) (map[string]any, error) {
	t.Helper()
	runner, ok := tl.(interface {
		Run(ctx agent.Context, args any) (map[string]any, error)
	})
	if !ok {
		t.Fatalf("tool %q (%T) does not implement Run", tl.Name(), tl)
	}
	return runner.Run(newMCPRunContext(context.Background()), args)
}

func assertServerHealthyAfterTimeout(t *testing.T, m *MCPServerManager, serverName string) {
	t.Helper()
	st, ok := m.ServerStatus(serverName)
	if !ok {
		t.Fatalf("ServerStatus(%q) not found", serverName)
	}
	if st.Status != "connected" {
		t.Fatalf("status after tool timeout = %q, want connected (err=%q)", st.Status, st.Error)
	}
	m.mu.Lock()
	ms := m.servers[serverName]
	m.mu.Unlock()
	ms.mu.Lock()
	consec, failedUntil := ms.consecFails, ms.failedUntil
	ms.mu.Unlock()
	if consec != 0 {
		t.Fatalf("tool timeout armed consecFails = %d, want 0", consec)
	}
	if !failedUntil.IsZero() {
		t.Fatalf("tool timeout armed failedUntil = %v, want zero", failedUntil)
	}
}

func TestMCPToolCallTimeoutHTTP(t *testing.T) {
	mcpTestIsolate(t)
	_, url, unblock := newTimeoutHTTPServer(t)

	m, err := NewMCPServerManager(mcpTestConfig(map[string]*config.MCPServerConfig{
		"web": {Type: "http", URL: url, TimeoutMs: 5000, CallTimeoutMs: 150},
	}), nil)
	if err != nil {
		t.Fatalf("NewMCPServerManager: %v", err)
	}
	closeManagerToolsetsOnCleanup(t, m)
	t.Cleanup(unblock)

	tools, err := m.Tools(mcpTestCtx{Context: context.Background()})
	if err != nil {
		t.Fatalf("Tools: %v", err)
	}
	hangTool := findMCPTool(t, tools, "mcp_web_hang")

	start := time.Now()
	res, err := runWrappedMCPTool(t, hangTool, map[string]any{})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected timeout error, got nil")
	}
	want := `mcp tool "mcp_web_hang" exceeded 150ms`
	if err.Error() != want {
		t.Fatalf("error = %q, want %q", err.Error(), want)
	}
	if res != nil {
		t.Fatalf("result = %v, want nil on timeout", res)
	}
	if elapsed > 150*time.Millisecond+time.Second {
		t.Fatalf("hanging HTTP call took %v, want bounded near 150ms", elapsed)
	}

	assertServerHealthyAfterTimeout(t, m, "web")

	// The fast tool still works on the same server after a timeout.
	echoTool := findMCPTool(t, tools, "mcp_web_echo")
	echoRes, err := runWrappedMCPTool(t, echoTool, map[string]any{})
	if err != nil {
		t.Fatalf("echo after timeout: %v", err)
	}
	if echoRes["output"] != "pong" {
		t.Fatalf("echo output = %v, want pong", echoRes["output"])
	}
}

func TestMCPToolCallTimeoutStdio(t *testing.T) {
	mcpTestIsolate(t)

	m, err := NewMCPServerManager(mcpTestConfig(map[string]*config.MCPServerConfig{
		"local": {
			Type:          "stdio",
			Command:       []string{os.Args[0]},
			Env:           map[string]string{mcpTestStdioServerEnv: "1"},
			CallTimeoutMs: 150,
		},
	}), nil)
	if err != nil {
		t.Fatalf("NewMCPServerManager: %v", err)
	}
	closeManagerToolsetsOnCleanup(t, m)

	tools, err := m.Tools(mcpTestCtx{Context: context.Background()})
	if err != nil {
		t.Fatalf("Tools: %v", err)
	}
	hangTool := findMCPTool(t, tools, "mcp_local_hang")

	start := time.Now()
	res, err := runWrappedMCPTool(t, hangTool, map[string]any{})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected timeout error, got nil")
	}
	want := `mcp tool "mcp_local_hang" exceeded 150ms`
	if err.Error() != want {
		t.Fatalf("error = %q, want %q", err.Error(), want)
	}
	if res != nil {
		t.Fatalf("result = %v, want nil on timeout", res)
	}
	if elapsed > 150*time.Millisecond+time.Second {
		t.Fatalf("hanging stdio call took %v, want bounded near 150ms", elapsed)
	}

	assertServerHealthyAfterTimeout(t, m, "local")

	// The fast tool still works on the same child server after a timeout.
	echoTool := findMCPTool(t, tools, "mcp_local_echo")
	echoRes, err := runWrappedMCPTool(t, echoTool, map[string]any{})
	if err != nil {
		t.Fatalf("echo after timeout: %v", err)
	}
	if echoRes["output"] != "pong" {
		t.Fatalf("echo output = %v, want pong", echoRes["output"])
	}
}

func TestMCPToolCallFastNotCutOff(t *testing.T) {
	cases := []struct {
		name          string
		transport     string
		callTimeoutMs int
	}{
		{"http explicit timeout", "http", 2000},
		{"http default timeout", "http", 0},
		{"stdio explicit timeout", "stdio", 2000},
		{"stdio default timeout", "stdio", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mcpTestIsolate(t)

			var srvCfg *config.MCPServerConfig
			var unblock func()
			serverName := "srv"
			if tc.transport == "http" {
				var url string
				_, url, unblock = newTimeoutHTTPServer(t)
				srvCfg = &config.MCPServerConfig{
					Type: "http", URL: url, TimeoutMs: 5000, CallTimeoutMs: tc.callTimeoutMs,
				}
			} else {
				srvCfg = &config.MCPServerConfig{
					Type:          "stdio",
					Command:       []string{os.Args[0]},
					Env:           map[string]string{mcpTestStdioServerEnv: "1"},
					CallTimeoutMs: tc.callTimeoutMs,
				}
			}

			m, err := NewMCPServerManager(mcpTestConfig(map[string]*config.MCPServerConfig{
				serverName: srvCfg,
			}), nil)
			if err != nil {
				t.Fatalf("NewMCPServerManager: %v", err)
			}
			closeManagerToolsetsOnCleanup(t, m)
			if unblock != nil {
				t.Cleanup(unblock)
			}

			tools, err := m.Tools(mcpTestCtx{Context: context.Background()})
			if err != nil {
				t.Fatalf("Tools: %v", err)
			}
			echoTool := findMCPTool(t, tools, "mcp_"+serverName+"_echo")

			start := time.Now()
			res, err := runWrappedMCPTool(t, echoTool, map[string]any{})
			elapsed := time.Since(start)
			if err != nil {
				t.Fatalf("fast tool errored: %v", err)
			}
			if res["output"] != "pong" {
				t.Fatalf("fast tool output = %v, want pong", res["output"])
			}
			if elapsed > time.Second {
				t.Fatalf("fast tool took %v, want prompt return", elapsed)
			}
		})
	}
}

func TestMCPToolCallTimeoutPreservesStatusAndCooldown(t *testing.T) {
	mcpTestIsolate(t)
	_, url, unblock := newTimeoutHTTPServer(t)

	m, err := NewMCPServerManager(mcpTestConfig(map[string]*config.MCPServerConfig{
		"web": {Type: "http", URL: url, TimeoutMs: 5000, CallTimeoutMs: 100},
	}), nil)
	if err != nil {
		t.Fatalf("NewMCPServerManager: %v", err)
	}
	closeManagerToolsetsOnCleanup(t, m)
	t.Cleanup(unblock)

	tools, err := m.Tools(mcpTestCtx{Context: context.Background()})
	if err != nil {
		t.Fatalf("Tools: %v", err)
	}
	hangTool := findMCPTool(t, tools, "mcp_web_hang")
	if _, err := runWrappedMCPTool(t, hangTool, map[string]any{}); err == nil {
		t.Fatal("expected timeout error")
	}

	assertServerHealthyAfterTimeout(t, m, "web")

	// The tool-list cache must not be invalidated by a call timeout, and the
	// next Tools() call must still expose the server's tools.
	m.mu.Lock()
	ms := m.servers["web"]
	m.mu.Unlock()
	ms.mu.Lock()
	cached := ms.toolsCachedOnce
	ms.mu.Unlock()
	if !cached {
		t.Fatal("tool timeout invalidated the tool-list cache")
	}

	nextTools, err := m.Tools(mcpTestCtx{Context: context.Background()})
	if err != nil {
		t.Fatalf("Tools after timeout: %v", err)
	}
	if len(nextTools) == 0 {
		t.Fatal("server skipped after tool timeout; tools must remain exposed")
	}
	findMCPTool(t, nextTools, "mcp_web_hang")
	findMCPTool(t, nextTools, "mcp_web_echo")
}

func TestMCPGatewayCallToolTimeout(t *testing.T) {
	isolateHome(t)
	SetGatewayPreToolUseCheck(nil)
	SetGatewayPostToolUseCheck(nil)
	SetGatewayAuditHook(nil)
	t.Cleanup(func() {
		SetGatewayPreToolUseCheck(nil)
		SetGatewayPostToolUseCheck(nil)
		SetGatewayAuditHook(nil)
	})

	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	hanging := &namedMCPTool{
		Tool: &stubCallTool{
			name: "hang",
			run: func(agent.Context, any) (map[string]any, error) {
				<-release
				return map[string]any{"ok": true}, nil
			},
		},
		name:    "mcp_s1_hang",
		timeout: 50 * time.Millisecond,
	}

	callTool := findGatewayCallTool(t, newGatewayToolset(nil, nil), []tool.Tool{hanging})
	runner, ok := callTool.(interface {
		Run(ctx agent.Context, args any) (map[string]any, error)
	})
	if !ok {
		t.Fatalf("callTool does not implement Run")
	}

	start := time.Now()
	res, err := runner.Run(newMCPRunContext(context.Background()), map[string]any{
		"server": "s1",
		"tool":   "hang",
	})
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("expected gateway dispatch timeout error, got nil")
	}
	want := `mcp tool "mcp_s1_hang" exceeded 50ms`
	if err.Error() != want {
		t.Fatalf("error = %q, want %q", err.Error(), want)
	}
	if res != nil {
		t.Fatalf("result = %v, want nil on timeout", res)
	}
	if elapsed > time.Second {
		t.Fatalf("gateway call took %v, want bounded near 50ms", elapsed)
	}
}
