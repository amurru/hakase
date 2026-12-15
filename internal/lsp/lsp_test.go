package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"amurru/hakase/internal/config"

	adkagent "google.golang.org/adk/v2/agent"
)

// testAgentContext adapts a context.Context to adkagent.Context for tool
// tests that exercise invocation cancellation.
type testAgentContext struct {
	adkagent.Context
	ctx context.Context
}

func (c testAgentContext) Deadline() (time.Time, bool) { return c.ctx.Deadline() }
func (c testAgentContext) Done() <-chan struct{}       { return c.ctx.Done() }
func (c testAgentContext) Err() error                  { return c.ctx.Err() }
func (c testAgentContext) Value(key any) any           { return c.ctx.Value(key) }

// blockingWriteCloser lets calls succeed until allow writes have passed,
// then blocks every further Write until Close unblocks the reader.
type blockingWriteCloser struct {
	mu      sync.Mutex
	writes  int
	allow   int
	unblock chan struct{}
	once    sync.Once
}

func newBlockingWriteCloser(allow int) *blockingWriteCloser {
	return &blockingWriteCloser{allow: allow, unblock: make(chan struct{})}
}

func (w *blockingWriteCloser) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.writes++
	n := w.writes
	w.mu.Unlock()
	if n > w.allow {
		<-w.unblock
		return 0, io.ErrClosedPipe
	}
	return len(p), nil
}

func (w *blockingWriteCloser) Close() error {
	w.once.Do(func() { close(w.unblock) })
	return nil
}

// fakeProcess is an in-process Process: the client talks over one pipe
// pair, the fake server over the same pair from the other side.
type fakeProcess struct {
	stdin   io.WriteCloser // client -> server
	stdout  io.ReadCloser  // server -> client
	stderr  io.ReadCloser
	mu      sync.Mutex
	killed  bool
	waitErr error
	waited  chan struct{}
	once    sync.Once
}

func (p *fakeProcess) Stdin() io.WriteCloser { return p.stdin }

func (p *fakeProcess) Stdout() io.ReadCloser { return p.stdout }

func (p *fakeProcess) Stderr() io.ReadCloser { return p.stderr }

func (p *fakeProcess) Wait() error {
	<-p.waited
	return p.waitErr
}

func (p *fakeProcess) Kill() error {
	p.mu.Lock()
	p.killed = true
	p.mu.Unlock()
	p.once.Do(func() { close(p.waited) })
	return nil
}

func (p *fakeProcess) wasKilled() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.killed
}

// newPipePair wires a fakeProcess plus the server side of both pipes.
func newPipePair() (*fakeProcess, io.ReadCloser, io.WriteCloser) {
	clientToServerR, clientToServerW, err := os.Pipe()
	if err != nil {
		panic(err)
	}
	serverToClientR, serverToClientW, err := os.Pipe()
	if err != nil {
		panic(err)
	}
	p := &fakeProcess{
		stdin:   clientToServerW,
		stdout:  serverToClientR,
		stderr:  nil,
		waited:  make(chan struct{}),
		waitErr: nil,
	}
	return p, clientToServerR, serverToClientW
}

// fakeServer is a scripted LSP server: handlers map method -> response
// builder; unlisted request methods get a generic empty result. The
// initialize/shutdown/exit lifecycle is always implemented.
type fakeServer struct {
	t        *testing.T
	proc     *fakeProcess
	writer   *messageWriter
	reader   *bufio.Reader
	mu       sync.Mutex
	methods  []string
	handlers map[string]func(id int64, params json.RawMessage) (any, *responseError)
	exitNow  chan struct{}
	done     chan struct{}
	shutdown bool
}

// startFakeServer runs a fake server and returns its process handle for
// StartClient.
func startFakeServer(t *testing.T, handlers map[string]func(id int64, params json.RawMessage) (any, *responseError)) *fakeServer {
	t.Helper()
	proc, serverRead, serverWrite := newPipePair()
	if handlers == nil {
		handlers = map[string]func(int64, json.RawMessage) (any, *responseError){}
	}
	s := &fakeServer{
		t:        t,
		proc:     proc,
		writer:   newMessageWriter(serverWrite),
		reader:   bufio.NewReader(serverRead),
		handlers: handlers,
		exitNow:  make(chan struct{}),
		done:     make(chan struct{}),
	}
	go s.serve()
	// Once serve returns (the client closed its stdin), close the
	// server-side pipe ends so the client's read loop unblocks too and no
	// pipe-backed goroutine outlives the test.
	go func() {
		<-s.done
		serverRead.Close()
		serverWrite.Close()
	}()
	return s
}

// serve reads framed messages until exit or stream end.
func (s *fakeServer) serve() {
	defer close(s.done)
	for {
		msg, err := readMessage(s.reader)
		if err != nil {
			close(s.exitNow)
			return
		}
		if msg.ID != nil && msg.Method == "" {
			continue // response to client: not expected here
		}
		s.mu.Lock()
		s.methods = append(s.methods, msg.Method)
		_, shutdownRequested := s.handlers[methodShutdown]
		s.mu.Unlock()
		if msg.ID == nil {
			if msg.Method == methodExit {
				close(s.exitNow)
				return
			}
			s.mu.Lock()
			handler, ok := s.handlers[msg.Method]
			s.mu.Unlock()
			if ok {
				handler(0, msg.Params)
			}
			continue
		}
		s.mu.Lock()
		handler, ok := s.handlers[msg.Method]
		s.mu.Unlock()
		if !ok {
			switch msg.Method {
			case methodInitialize:
				_ = s.reply(*msg.ID, initializeResult{
					Capabilities: serverCapabilities{
						PositionEncoding:       positionEncodingUTF8,
						TextDocumentSync:       textDocumentSyncFull,
						DocumentSymbolProvider: true,
					},
					ServerInfo: struct {
						Name    string `json:"name"`
						Version string `json:"version,omitempty"`
					}{Name: "fake-lsp"},
				}, nil)
			case methodShutdown:
				s.mu.Lock()
				s.shutdown = true
				s.mu.Unlock()
				_ = s.reply(*msg.ID, nil, nil)
			default:
				_ = s.reply(*msg.ID, nil, nil)
			}
			continue
		}
		result, rerr := handler(*msg.ID, msg.Params)
		_ = s.reply(*msg.ID, result, rerr)
		_ = shutdownRequested
	}
}

// reply writes one response.
func (s *fakeServer) reply(id int64, result any, rerr *responseError) error {
	body, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return s.writer.write(&message{JSONRPC: "2.0", ID: &id, Result: body, Error: rerr})
}

// notify pushes one notification to the client.
func (s *fakeServer) notify(method string, params any) error {
	body, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return s.writer.write(&message{JSONRPC: "2.0", Method: method, Params: body})
}

// received reports whether the server saw a method, in order.
func (s *fakeServer) received(method string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.methods {
		if m == method {
			return true
		}
	}
	return false
}

// sawShutdown reports the shutdown handshake completed.
func (s *fakeServer) sawShutdown() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.shutdown
}

// waitExit blocks until the server loop ended (with a test bound).
func (s *fakeServer) waitExit() bool {
	select {
	case <-s.exitNow:
		return true
	case <-time.After(5 * time.Second):
		return false
	}
}

// newTestClient starts a client against a fake server with a short default
// timeout for snappy tests.
func newTestClient(t *testing.T, handlers map[string]func(id int64, params json.RawMessage) (any, *responseError)) (*Client, *fakeServer) {
	t.Helper()
	s := startFakeServer(t, handlers)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, err := StartClient(ctx, "fake-lsp", s.proc, t.TempDir(), nil, 2*time.Second)
	if err != nil {
		t.Fatalf("StartClient: %v", err)
	}
	return client, s
}

// TestFramingRoundTrip pins Content-Length framing.
func TestFramingRoundTrip(t *testing.T) {
	var buf strings.Builder
	want := &message{JSONRPC: "2.0", Method: "textDocument/hover", Params: json.RawMessage(`{"a":1}`)}
	if err := writeMessage(&buf, want); err != nil {
		t.Fatalf("writeMessage: %v", err)
	}
	got, err := readMessage(bufio.NewReader(strings.NewReader(buf.String())))
	if err != nil {
		t.Fatalf("readMessage: %v", err)
	}
	if got.Method != want.Method || string(got.Params) != string(want.Params) {
		t.Fatalf("round trip mismatch: %+v", got)
	}
}

// TestFramingRejectsBadLength pins malformed-header failure.
func TestFramingRejectsBadLength(t *testing.T) {
	_, err := readMessage(bufio.NewReader(strings.NewReader("Content-Length: banana\r\n\r\n{}")))
	if err == nil || !strings.Contains(err.Error(), "bad Content-Length") {
		t.Fatalf("want bad Content-Length error, got %v", err)
	}
}

// TestHandshakeAndDiagnostics covers initialize/initialized, didOpen, and
// the publishDiagnostics capture path.
func TestHandshakeAndDiagnostics(t *testing.T) {
	dir := t.TempDir()
	file := dir + "/main.go"
	os.WriteFile(file, []byte("package main\nfunc main() {}\n"), 0o600)
	uri := pathToURI(file)

	published := make(chan struct{}, 4)
	handlers := map[string]func(int64, json.RawMessage) (any, *responseError){}
	s := startFakeServer(t, handlers)
	// Push diagnostics right after didOpen: hook via method tracking is
	// simpler with a custom handler on didOpen.
	s.mu.Lock()
	s.handlers[methodDidOpen] = func(id int64, params json.RawMessage) (any, *responseError) {
		var p didOpenTextDocumentParams
		_ = json.Unmarshal(params, &p)
		if p.TextDocument.URI == "" {
			s.t.Errorf("didOpen: empty uri")
		}
		if p.TextDocument.LanguageID != "go" {
			s.t.Errorf("didOpen: languageId = %q, want go", p.TextDocument.LanguageID)
		}
		go func() {
			_ = s.notify(methodPublishDiagnostics, publishDiagnosticsParams{
				URI: p.TextDocument.URI,
				Diagnostics: []diagnostic{
					{Range: rangeSpan{Start: position{Line: 1, Character: 5}, End: position{Line: 1, Character: 9}}, Severity: severityError, Source: "go build", Message: "undefined: foo"},
				},
			})
			published <- struct{}{}
		}()
		return nil, nil
	}
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, err := StartClient(ctx, "fake-lsp", s.proc, dir, nil, 2*time.Second)
	if err != nil {
		t.Fatalf("StartClient: %v", err)
	}
	if got := client.PositionEncoding(); got != positionEncodingUTF8 {
		t.Fatalf("positionEncoding = %q, want utf-8", got)
	}
	data, _ := os.ReadFile(file)
	if err := client.SyncDocument(uri, "go", string(data)); err != nil {
		t.Fatalf("SyncDocument: %v", err)
	}
	select {
	case <-published:
	case <-time.After(5 * time.Second):
		t.Fatal("publishDiagnostics never arrived")
	}
	diags := waitDiagnostics(t, client, uri)
	if len(diags) != 1 || diags[0].Message != "undefined: foo" {
		t.Fatalf("diagnostics = %+v", diags)
	}
}

// TestRequestTimeout pins the per-request timeout path: a server that
// never answers produces a timeout error naming the method.
func TestRequestTimeout(t *testing.T) {
	proc, serverRead, _ := newPipePair()
	// Eat client writes server-side without ever replying.
	go func() {
		r := bufio.NewReader(serverRead)
		for {
			if _, err := readMessage(r); err != nil {
				return
			}
		}
	}()
	c := &Client{
		name:        "silent",
		proc:        proc,
		timeout:     100 * time.Millisecond,
		pending:     make(map[int64]*pendingCall),
		diagnostics: make(map[string][]diagnostic),
		docs:        make(map[string]*document),
		positionEnc: positionEncodingUTF16,
	}
	c.writer = newMessageWriter(proc.stdin)
	go c.readLoop()
	err := c.Request(context.Background(), methodHover, textDocumentPositionParams{}, nil)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("want timeout error, got %v", err)
	}
}

// TestContextCancellation pins $/cancelRequest delivery on ctx cancel.
func TestContextCancellation(t *testing.T) {
	client, s := newTestClient(t, map[string]func(int64, json.RawMessage) (any, *responseError){
		methodHover: func(id int64, params json.RawMessage) (any, *responseError) {
			time.Sleep(2 * time.Second) // outlives the caller's ctx
			return hoverResult{Contents: "late"}, nil
		},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	err := client.Request(ctx, methodHover, textDocumentPositionParams{}, nil)
	if err == nil {
		t.Fatal("want cancellation error, got nil")
	}
	deadline := time.Now().Add(2 * time.Second)
	for !s.received(methodCancelRequest) {
		if time.Now().After(deadline) {
			t.Fatalf("server never received $/cancelRequest; methods=%v", s.methodsSnapshot())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// methodsSnapshot copies the seen method list.
func (s *fakeServer) methodsSnapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.methods...)
}

// TestShutdownSequence pins shutdown -> exit -> kill with no zombie.
func TestShutdownSequence(t *testing.T) {
	client, s := newTestClient(t, nil)
	client.Shutdown()
	// The kill fires before the fake server drains the exit notification
	// from the pipe, so poll briefly instead of asserting inline.
	deadline := time.Now().Add(2 * time.Second)
	for !s.sawShutdown() || !s.received(methodExit) {
		if time.Now().After(deadline) {
			t.Fatalf("shutdown handshake incomplete: shutdown=%v exit=%v methods=%v",
				s.sawShutdown(), s.received(methodExit), s.methodsSnapshot())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !s.proc.wasKilled() {
		t.Fatal("process was not killed after shutdown")
	}
	client.Shutdown() // idempotent
}

// TestMissingBinaryError pins actionable degradation.
func TestMissingBinaryError(t *testing.T) {
	_, err := spawn(context.Background(), "definitely-not-a-real-lsp-binary-42", nil)
	var mbe *MissingBinaryError
	if err == nil || !errors.As(err, &mbe) {
		t.Fatalf("want MissingBinaryError, got %v", err)
	}
	if !strings.Contains(err.Error(), "lsp.servers") || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("error not actionable: %v", err)
	}
}

// TestConfinementRejectsOutsidePaths pins root enforcement.
func TestConfinementRejectsOutsidePaths(t *testing.T) {
	dir := t.TempDir()
	sb := testSandbox(dir)
	if _, err := resolveInRoots(sb, dir, "/etc/hosts", false); err == nil {
		t.Fatal("path outside roots accepted")
	}
	if _, err := resolveInRoots(sb, dir, "../../secrets.txt", false); err == nil {
		t.Fatal("traversal outside roots accepted")
	}
	inside := dir + "/main.go"
	os.WriteFile(inside, []byte("package main\n"), 0o600)
	if _, err := resolveInRoots(sb, dir, "main.go", false); err != nil {
		t.Fatalf("path inside roots rejected: %v", err)
	}
}

// TestURIRoundTrip pins file URI conversion with spaces and unicode, on
// the running platform's path shape (drive paths on Windows).
func TestURIRoundTrip(t *testing.T) {
	base := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "with space"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "é中文"), 0o700); err != nil {
		t.Fatal(err)
	}
	cases := []string{
		filepath.Join(base, "simple.go"),
		filepath.Join(base, "with space", "file name.py"),
		filepath.Join(base, "é中文", "cjk.rs"),
	}
	for _, p := range cases {
		uri := pathToURI(p)
		if got := uriToPath(uri); got != p {
			t.Errorf("round trip %q -> %q -> %q", p, uri, got)
		}
	}
	if got := uriToPath("https://example.com/x.go"); got != "" {
		t.Errorf("non-file scheme decoded: %q", got)
	}
}

// TestPositionConversion pins UTF-16 vs UTF-8 handling (emoji, CJK).
func TestPositionConversion(t *testing.T) {
	// Line: "😀" is 1 rune / 2 UTF-16 units / 4 UTF-8 bytes; "中" is 1 rune
	// / 1 UTF-16 unit / 3 UTF-8 bytes.
	text := "x😀中\nsecond\n"
	// UTF-8 negotiation: byte offsets. Line is "x😀中": 1+4+3 = 8 bytes.
	if got := toServerPosition(text, 0, 3, positionEncodingUTF8); got.Character != 8 {
		t.Errorf("utf-8: character = %d, want 8 (byte offset)", got.Character)
	}
	// UTF-16 fallback: emoji costs 2 units.
	if got := toServerPosition(text, 0, 2, positionEncodingUTF16); got.Character != 3 {
		t.Errorf("utf-16: character = %d, want 3 (x + 2 units)", got.Character)
	}
	// Round-trip back to rune indices.
	if got := fromServerPosition(text, 0, 3, positionEncodingUTF16); got != 2 {
		t.Errorf("fromServerPosition utf-16: got %d, want rune index 2", got)
	}
	// Byte offset 3 lands inside the emoji (bytes 1-4): it resolves to the
	// rune containing it.
	if got := fromServerPosition(text, 0, 3, positionEncodingUTF8); got != 1 {
		t.Errorf("fromServerPosition utf-8: got %d, want 1 (rune index)", got)
	}
	if got := fromServerPosition(text, 0, 5, positionEncodingUTF8); got != 2 {
		t.Errorf("fromServerPosition utf-8: got %d, want 2 (start of CJK rune)", got)
	}
}

// TestDetectLanguage pins the extension map.
func TestDetectLanguage(t *testing.T) {
	cases := map[string]string{
		"main.go":       "go",
		"app.d.ts":      "typescript",
		"Component.tsx": "typescript",
		"index.js":      "javascript",
		"script.py":     "python",
		"lib.rs":        "rust",
		"notes.txt":     "",
	}
	for name, want := range cases {
		if got := DetectLanguage(name); got != want {
			t.Errorf("DetectLanguage(%q) = %q, want %q", name, got, want)
		}
	}
}

// TestManagerLazyStartAndClose pins one-client-per-language, restart after
// death, and idempotent Close.
func TestManagerLazyStartAndClose(t *testing.T) {
	starts := 0
	m := &Manager{
		cfg:     configLSPEnabled(),
		roots:   []string{t.TempDir()},
		clients: make(map[string]*Client),
		logf:    func(string, ...any) {},
		startProc: func(ctx context.Context, command string, args []string, opts ...SpawnOption) (Process, error) {
			starts++
			s := startFakeServer(t, nil)
			return s.proc, nil
		},
	}
	ctx := context.Background()
	c1, err := m.ClientFor(ctx, "go", "")
	if err != nil {
		t.Fatalf("ClientFor: %v", err)
	}
	c2, err := m.ClientFor(ctx, "go", "")
	if err != nil {
		t.Fatalf("ClientFor again: %v", err)
	}
	if c1 != c2 || starts != 1 {
		t.Fatalf("expected cached client, starts=%d", starts)
	}
	c3, err := m.ClientFor(ctx, "python", "")
	if err != nil {
		t.Fatalf("ClientFor python: %v", err)
	}
	if c3 == c1 {
		t.Fatal("python client should be distinct")
	}
	m.Close()
	m.Close()
	m.mu.Lock()
	remaining := len(m.clients)
	closed := m.closed
	m.mu.Unlock()
	if remaining != 0 || !closed {
		t.Fatalf("Close state: remaining=%d closed=%v", remaining, closed)
	}
	if !c1.alive() {
		// The kill path marked the client dead; nothing further to assert.
		_ = c1
	}
}

// TestManagerRestartAfterDeath pins lazy restart of a dead server.
func TestManagerRestartAfterDeath(t *testing.T) {
	starts := 0
	m := &Manager{
		cfg:     configLSPEnabled(),
		roots:   []string{t.TempDir()},
		clients: make(map[string]*Client),
		startProc: func(ctx context.Context, command string, args []string, opts ...SpawnOption) (Process, error) {
			starts++
			s := startFakeServer(t, nil)
			return s.proc, nil
		},
	}
	c1, err := m.ClientFor(context.Background(), "go", "")
	if err != nil {
		t.Fatalf("ClientFor: %v", err)
	}
	c1.markDead(fmt.Errorf("test death"))
	if _, err := m.ClientFor(context.Background(), "go", ""); err != nil {
		t.Fatalf("restart ClientFor: %v", err)
	}
	if starts != 2 {
		t.Fatalf("expected restart, starts=%d", starts)
	}
}

// TestDisabledManagerRefuses pins the config gate.
func TestDisabledManagerRefuses(t *testing.T) {
	m := &Manager{cfg: config.LSPConfig{Enabled: false}, clients: make(map[string]*Client)}
	if _, err := m.ClientFor(context.Background(), "go", ""); err == nil || !strings.Contains(err.Error(), "lsp.enabled") {
		t.Fatalf("disabled manager must refuse with lsp.enabled hint, got %v", err)
	}
}

// TestUnconfiguredLanguage pins the per-language degradation message.
func TestUnconfiguredLanguage(t *testing.T) {
	m := &Manager{cfg: configLSPEnabled(), clients: make(map[string]*Client)}
	m.cfg.Servers = map[string]config.LSPServerConfig{"go": {Command: "gopls"}}
	_, err := m.ClientFor(context.Background(), "rust", "")
	if err == nil || !strings.Contains(err.Error(), "lsp.servers.rust") {
		t.Fatalf("want lsp.servers.rust hint, got %v", err)
	}
}

// TestDiagnosticsToolRendering drives lsp_diagnostics end-to-end through
// the tool handler.
func TestDiagnosticsToolRendering(t *testing.T) {
	dir := t.TempDir()
	file := dir + "/main.go"
	os.WriteFile(file, []byte("package main\nfunc main() { undefined() }\n"), 0o600)

	m := newManagerForTools(t, dir)
	lt := &lspTools{m: m, sb: nil, base: dir}
	out, err := lt.diagnostics(nil, DiagnosticsToolInput{Path: "main.go", SettleMS: 50})
	if err != nil {
		t.Fatalf("diagnostics: %v", err)
	}
	if out.Total != 4 || len(out.Files) != 1 || len(out.Files[0].Diagnostics) != 4 {
		t.Fatalf("output = %+v", out)
	}
	item := out.Files[0].Diagnostics[0]
	if item.Line != 2 || item.Severity != "error" || item.Message != "undefined: foo" {
		t.Fatalf("item = %+v", item)
	}
	if out.Files[0].Diagnostics[1].Severity != "warning" || out.Files[0].Diagnostics[3].Severity != "info" {
		t.Fatalf("severities = %+v", out.Files[0].Diagnostics)
	}
	if !strings.HasSuffix(item.Path, "main.go") {
		t.Fatalf("path = %q", item.Path)
	}
}

// TestDefinitionToolRendering drives lsp_definition end-to-end.
func TestDefinitionToolRendering(t *testing.T) {
	dir := t.TempDir()
	file := dir + "/main.go"
	os.WriteFile(file, []byte("package main\nfunc main() { helper() }\nfunc helper() {}\n"), 0o600)
	target := dir + "/helper.go"
	os.WriteFile(target, []byte("package main\nfunc helper() {}\n"), 0o600)

	m := newManagerForTools(t, dir)
	lt := &lspTools{m: m, sb: nil, base: dir}
	out, err := lt.definition(nil, DefinitionToolInput{Path: "main.go", Line: 2, Character: 22})
	if err != nil {
		t.Fatalf("definition: %v", err)
	}
	if len(out.Locations) != 1 || !strings.HasSuffix(out.Locations[0].Path, "helper.go") || out.Locations[0].Line != 2 {
		t.Fatalf("locations = %+v", out.Locations)
	}
	if out.Locations[0].Snippet == "" {
		t.Fatal("snippet missing")
	}
}

// TestSymbolsToolHierarchical drives lsp_symbols with nested DocumentSymbols.
func TestSymbolsToolHierarchical(t *testing.T) {
	dir := t.TempDir()
	file := dir + "/main.go"
	os.WriteFile(file, []byte("package main\nfunc main() {}\n"), 0o600)

	m := newManagerForTools(t, dir)
	lt := &lspTools{m: m, sb: nil, base: dir}
	out, err := lt.symbols(nil, SymbolsToolInput{Path: "main.go"})
	if err != nil {
		t.Fatalf("symbols: %v", err)
	}
	if len(out.Symbols) != 1 || out.Symbols[0].Name != "main" || len(out.Symbols[0].Children) != 1 {
		t.Fatalf("symbols = %+v", out.Symbols)
	}
	if out.Symbols[0].Kind != "function" || out.Symbols[0].Children[0].Name != "closure" {
		t.Fatalf("symbol detail = %+v", out.Symbols[0])
	}
}

// TestWorkspaceSymbolsTool drives the query path with flat SymbolInformation.
func TestWorkspaceSymbolsTool(t *testing.T) {
	dir := t.TempDir()
	file := dir + "/main.go"
	os.WriteFile(file, []byte("package main\nfunc main() {}\n"), 0o600)
	m := newManagerForTools(t, dir)
	lt := &lspTools{m: m, sb: nil, base: dir}
	// A server must be running before workspace/symbol can be routed.
	if _, err := lt.symbols(nil, SymbolsToolInput{Path: "main.go"}); err != nil {
		t.Fatalf("document symbols: %v", err)
	}
	out, err := lt.symbols(nil, SymbolsToolInput{Query: "main"})
	if err != nil {
		t.Fatalf("workspace symbols: %v", err)
	}
	if len(out.Symbols) != 1 || out.Symbols[0].Name != "main" || out.Symbols[0].Line != 2 {
		t.Fatalf("symbols = %+v", out.Symbols)
	}
}

// TestMaxResultsCap pins the result cap and truncation note.
func TestMaxResultsCap(t *testing.T) {
	dir := t.TempDir()
	file := dir + "/main.go"
	os.WriteFile(file, []byte("package main\nfunc main() {}\n"), 0o600)
	m := newManagerForTools(t, dir)
	m.cfg.MaxResults = 2
	lt := &lspTools{m: m, sb: nil, base: dir}
	out, err := lt.diagnostics(nil, DiagnosticsToolInput{Path: "main.go", SettleMS: 50})
	if err != nil {
		t.Fatalf("diagnostics: %v", err)
	}
	if !out.Truncated || len(out.Files[0].Diagnostics) != 2 {
		t.Fatalf("cap not applied: %+v", out)
	}
	if out.Note == "" {
		t.Fatal("truncation note missing")
	}
}

// TestReferencesToolCapAndDeclaration drives lsp_references end-to-end.
func TestReferencesToolCapAndDeclaration(t *testing.T) {
	dir := t.TempDir()
	file := dir + "/main.go"
	os.WriteFile(file, []byte("package main\nfunc main() { helper(); helper() }\nfunc helper() {}\n"), 0o600)
	other := dir + "/use.go"
	os.WriteFile(other, []byte("package main\nfunc use() { helper() }\n"), 0o600)

	m := newManagerForTools(t, dir)
	lt := &lspTools{m: m, sb: nil, base: dir}
	out, err := lt.references(nil, ReferencesToolInput{Path: "main.go", Line: 2, Character: 22})
	if err != nil {
		t.Fatalf("references: %v", err)
	}
	if len(out.Locations) != 3 {
		t.Fatalf("locations = %+v", out.Locations)
	}
	if !strings.HasSuffix(out.Locations[2].Path, "use.go") {
		t.Fatalf("cross-file reference missing: %+v", out.Locations)
	}
}

// TestHoverToolMarkdown drives lsp_hover end-to-end.
func TestHoverToolMarkdown(t *testing.T) {
	dir := t.TempDir()
	file := dir + "/main.go"
	os.WriteFile(file, []byte("package main\nfunc main() { helper() }\n"), 0o600)
	m := newManagerForTools(t, dir)
	lt := &lspTools{m: m, sb: nil, base: dir}
	out, err := lt.hover(nil, PositionToolInput{Path: "main.go", Line: 2, Character: 22})
	if err != nil {
		t.Fatalf("hover: %v", err)
	}
	if !out.Found || !strings.Contains(out.Contents, "func helper()") {
		t.Fatalf("hover = %+v", out)
	}
}

// TestHoverDecodeVariants pins MarkedString[] flattening.
func TestHoverDecodeVariants(t *testing.T) {
	var h hoverResult
	if err := json.Unmarshal([]byte(`{"contents":[{"language":"go","value":"helper()"},{"language":"go","value":"second"}]}`), &h); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !strings.Contains(h.Contents, "helper()") || !strings.Contains(h.Contents, "second") {
		t.Fatalf("contents = %q", h.Contents)
	}
	var h2 hoverResult
	if err := json.Unmarshal([]byte(`{"contents":{"kind":"markdown","value":"**bold**"}}`), &h2); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if h2.Contents != "**bold**" {
		t.Fatalf("contents = %q", h2.Contents)
	}
}

// TestLocationDecodeVariants pins Location | Location[] | null decoding.
func TestLocationDecodeVariants(t *testing.T) {
	var single locationOrLocations
	if err := json.Unmarshal([]byte(`{"uri":"file:///a.go","range":{"start":{"line":1,"character":0},"end":{"line":1,"character":3}}}`), &single); err != nil {
		t.Fatalf("single: %v", err)
	}
	if len(single.Locations) != 1 {
		t.Fatalf("single = %+v", single)
	}
	var none locationOrLocations
	if err := json.Unmarshal([]byte(`null`), &none); err != nil {
		t.Fatalf("null: %v", err)
	}
	if none.Locations != nil {
		t.Fatalf("null should decode to nil: %+v", none)
	}
	var many locationOrLocations
	if err := json.Unmarshal([]byte(`[{"uri":"file:///a.go","range":{"start":{"line":0,"character":0},"end":{"line":0,"character":1}}},{"uri":"file:///b.go","range":{"start":{"line":2,"character":0},"end":{"line":2,"character":1}}}]`), &many); err != nil {
		t.Fatalf("many: %v", err)
	}
	if len(many.Locations) != 2 {
		t.Fatalf("many = %+v", many)
	}
}

// TestSymbolDecodeVariants pins DocumentSymbol[] and SymbolInformation[].
func TestSymbolDecodeVariants(t *testing.T) {
	var hierarchical symbolResult
	if err := json.Unmarshal([]byte(`[{"name":"main","kind":12,"range":{"start":{"line":1,"character":0},"end":{"line":2,"character":1}},"selectionRange":{"start":{"line":1,"character":5},"end":{"line":1,"character":9}},"children":[{"name":"closure","kind":13,"range":{"start":{"line":1,"character":10},"end":{"line":1,"character":20}},"selectionRange":{"start":{"line":1,"character":11},"end":{"line":1,"character":12}}}]}]`), &hierarchical); err != nil {
		t.Fatalf("hierarchical: %v", err)
	}
	if len(hierarchical.Symbols) != 1 || len(hierarchical.Symbols[0].Children) != 1 {
		t.Fatalf("hierarchical = %+v", hierarchical.Symbols)
	}
	var flat symbolResult
	if err := json.Unmarshal([]byte(`[{"name":"helper","kind":12,"location":{"uri":"file:///h.go","range":{"start":{"line":4,"character":0},"end":{"line":4,"character":11}}}}]`), &flat); err != nil {
		t.Fatalf("flat: %v", err)
	}
	if len(flat.Symbols) != 1 || flat.Symbols[0].Range.Start.Line != 4 {
		t.Fatalf("flat = %+v", flat.Symbols)
	}
}

// TestWorkspaceRootMarkerDiscovery pins that marker search starts at the
// requested directory, finds its nearest marker, and never escapes the
// approved root.
func TestWorkspaceRootMarkerDiscovery(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "project")
	sub := filepath.Join(project, "sub")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{filepath.Join(project, "go.mod"), filepath.Join(sub, "go.mod")} {
		if err := os.WriteFile(f, []byte("module x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m := &Manager{roots: []string{root}}
	if got := m.workspaceRoot(sub, []string{"go.mod"}); got != sub {
		t.Errorf("workspaceRoot(sub) = %q, want %q (nearest marker)", got, sub)
	}
	if got := m.workspaceRoot(project, []string{"go.mod"}); got != project {
		t.Errorf("workspaceRoot(project) = %q, want %q", got, project)
	}
	// A marker above the approved root must not pull the workspace out.
	outside := filepath.Dir(root)
	if err := os.WriteFile(filepath.Join(outside, "go.work"), []byte("go 1.26\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := m.workspaceRoot(sub, []string{"go.work"}); got != root {
		t.Errorf("workspaceRoot with outside marker = %q, want clamped %q", got, root)
	}
}

// TestReferencesPagination drives offset paging on lsp_references: two
// consecutive pages tile the full location list.
func TestReferencesPagination(t *testing.T) {
	dir := t.TempDir()
	file := dir + "/main.go"
	os.WriteFile(file, []byte("package main\nfunc main() { helper(); helper() }\nfunc helper() {}\n"), 0o600)
	os.WriteFile(dir+"/use.go", []byte("package main\nfunc use() { helper() }\n"), 0o600)

	m := newManagerForTools(t, dir)
	t.Cleanup(func() { m.Close() })
	m.cfg.MaxResults = 2
	lt := &lspTools{m: m, sb: nil, base: dir}
	page1, err := lt.references(nil, ReferencesToolInput{Path: "main.go", Line: 2, Character: 22})
	if err != nil {
		t.Fatalf("references: %v", err)
	}
	if page1.Total != 3 || !page1.HasMore || page1.NextOffset != 2 || len(page1.Locations) != 2 {
		t.Fatalf("page1 = %+v", page1)
	}
	page2, err := lt.references(nil, ReferencesToolInput{Path: "main.go", Line: 2, Character: 22, Offset: page1.NextOffset})
	if err != nil {
		t.Fatalf("references page2: %v", err)
	}
	if page2.Total != 3 || page2.HasMore || page2.NextOffset != 0 || len(page2.Locations) != 1 {
		t.Fatalf("page2 = %+v", page2)
	}
	if !strings.HasSuffix(page2.Locations[0].Path, "use.go") {
		t.Fatalf("page2 content = %+v", page2.Locations)
	}
	if page1.Locations[0].Path == page2.Locations[0].Path && page1.Locations[0].Line == page2.Locations[0].Line {
		t.Fatal("pages overlap")
	}
}

// TestDiagnosticsPagination drives offset paging on lsp_diagnostics for a
// single file.
func TestDiagnosticsPagination(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(dir+"/main.go", []byte("package main\nfunc main() { helper() }\n"), 0o600)
	m := newManagerForTools(t, dir)
	t.Cleanup(func() { m.Close() })
	m.cfg.MaxResults = 2
	lt := &lspTools{m: m, sb: nil, base: dir}
	page1, err := lt.diagnostics(nil, DiagnosticsToolInput{Path: "main.go", SettleMS: 50})
	if err != nil {
		t.Fatalf("diagnostics: %v", err)
	}
	if page1.Total != 4 || !page1.HasMore || page1.NextOffset != 2 || len(page1.Files[0].Diagnostics) != 2 || page1.Note == "" {
		t.Fatalf("page1 = %+v", page1)
	}
	page2, err := lt.diagnostics(nil, DiagnosticsToolInput{Path: "main.go", SettleMS: 50, Offset: page1.NextOffset})
	if err != nil {
		t.Fatalf("diagnostics page2: %v", err)
	}
	if page2.Total != 4 || page2.HasMore || page2.NextOffset != 0 || len(page2.Files[0].Diagnostics) != 2 {
		t.Fatalf("page2 = %+v", page2)
	}
}

// TestWorkspaceSymbolsPagination drives offset paging on the workspace
// symbol search.
func TestWorkspaceSymbolsPagination(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(dir+"/main.go", []byte("package main\nfunc main() {}\n"), 0o600)
	m := &Manager{
		cfg:     configLSPEnabled(),
		roots:   []string{dir},
		clients: make(map[string]*Client),
		startProc: func(ctx context.Context, command string, args []string, opts ...SpawnOption) (Process, error) {
			s := startFakeServer(t, nil)
			s.mu.Lock()
			s.handlers[methodWorkspaceSymbol] = func(id int64, params json.RawMessage) (any, *responseError) {
				loc := location{URI: pathToURI(dir + "/main.go"), Range: rangeSpan{Start: position{Line: 1, Character: 0}, End: position{Line: 1, Character: 4}}}
				return []symbolInformation{
					{Name: "alpha", Kind: 12, Location: loc},
					{Name: "beta", Kind: 12, Location: loc},
					{Name: "gamma", Kind: 12, Location: loc},
				}, nil
			}
			s.mu.Unlock()
			return s.proc, nil
		},
	}
	t.Cleanup(func() { m.Close() })
	m.cfg.MaxResults = 2
	lt := &lspTools{m: m, sb: nil, base: dir}
	if _, err := lt.symbols(nil, SymbolsToolInput{Path: "main.go"}); err != nil {
		t.Fatalf("start server: %v", err)
	}
	page1, err := lt.symbols(nil, SymbolsToolInput{Query: "sym"})
	if err != nil {
		t.Fatalf("symbols: %v", err)
	}
	if page1.Total != 3 || !page1.HasMore || page1.NextOffset != 2 || len(page1.Symbols) != 2 || page1.Symbols[0].Name != "alpha" {
		t.Fatalf("page1 = %+v", page1)
	}
	page2, err := lt.symbols(nil, SymbolsToolInput{Query: "sym", Offset: page1.NextOffset})
	if err != nil {
		t.Fatalf("symbols page2: %v", err)
	}
	if page2.Total != 3 || page2.HasMore || len(page2.Symbols) != 1 || page2.Symbols[0].Name != "gamma" {
		t.Fatalf("page2 = %+v", page2)
	}
}

// TestDocumentSymbolsPagination pages over top-level document symbols;
// children of a returned entry always come whole.
func TestDocumentSymbolsPagination(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(dir+"/main.go", []byte("package main\nfunc main() {}\n"), 0o600)
	m := &Manager{
		cfg:     configLSPEnabled(),
		roots:   []string{dir},
		clients: make(map[string]*Client),
		startProc: func(ctx context.Context, command string, args []string, opts ...SpawnOption) (Process, error) {
			s := startFakeServer(t, nil)
			s.mu.Lock()
			s.handlers[methodDocumentSymbol] = func(id int64, params json.RawMessage) (any, *responseError) {
				top := func(name string, line int) documentSymbolItem {
					return documentSymbolItem{
						Name: name, Kind: 12,
						Range:    rangeSpan{Start: position{Line: line, Character: 0}, End: position{Line: line, Character: 10}},
						Children: []documentSymbolItem{{Name: name + ".inner", Kind: 13, Range: rangeSpan{Start: position{Line: line, Character: 2}, End: position{Line: line, Character: 8}}}},
					}
				}
				return []documentSymbolItem{top("first", 1), top("second", 2), top("third", 3)}, nil
			}
			s.mu.Unlock()
			return s.proc, nil
		},
	}
	t.Cleanup(func() { m.Close() })
	m.cfg.MaxResults = 2
	lt := &lspTools{m: m, sb: nil, base: dir}
	page1, err := lt.symbols(nil, SymbolsToolInput{Path: "main.go"})
	if err != nil {
		t.Fatalf("symbols: %v", err)
	}
	if page1.Total != 3 || !page1.HasMore || page1.NextOffset != 2 || len(page1.Symbols) != 2 || page1.Symbols[0].Name != "first" {
		t.Fatalf("page1 = %+v", page1)
	}
	if len(page1.Symbols[0].Children) != 1 {
		t.Fatalf("children must not be paged: %+v", page1.Symbols[0])
	}
	page2, err := lt.symbols(nil, SymbolsToolInput{Path: "main.go", Offset: page1.NextOffset})
	if err != nil {
		t.Fatalf("symbols page2: %v", err)
	}
	if page2.Total != 3 || page2.HasMore || len(page2.Symbols) != 1 || page2.Symbols[0].Name != "third" {
		t.Fatalf("page2 = %+v", page2)
	}
}

func goSymbols(dir string) []symbolInformation {
	loc := location{URI: pathToURI(dir + "/main.go"), Range: rangeSpan{Start: position{Line: 1, Character: 0}, End: position{Line: 1, Character: 4}}}
	return []symbolInformation{
		{Name: "go-a", Kind: 12, Location: loc},
		{Name: "go-b", Kind: 12, Location: loc},
	}
}

func pySymbols(dir string) []symbolInformation {
	loc := location{URI: pathToURI(dir + "/main.py"), Range: rangeSpan{Start: position{Line: 0, Character: 0}, End: position{Line: 0, Character: 4}}}
	return []symbolInformation{
		{Name: "py-a", Kind: 12, Location: loc},
		{Name: "py-b", Kind: 12, Location: loc},
	}
}

// TestPaginateLimitOverflow pins that a huge configured limit cannot
// overflow the end-index arithmetic.
func TestPaginateLimitOverflow(t *testing.T) {
	items := []int{1, 2, 3}
	window, total, next, hasMore := paginate(items, 1, math.MaxInt)
	if total != 3 || hasMore || next != 0 || len(window) != 2 || window[0] != 2 || window[1] != 3 {
		t.Fatalf("paginate(MaxInt) = %v total %d next %d hasMore %v", window, total, next, hasMore)
	}
	window, total, next, hasMore = paginate(items, 0, math.MaxInt)
	if total != 3 || hasMore || next != 0 || len(window) != 3 {
		t.Fatalf("paginate(MaxInt, 0) = %v total %d next %d hasMore %v", window, total, next, hasMore)
	}
}

// TestWorkspaceSymbolsMultiServerOrder pins deterministic merge order
// across two live servers: pages tile every symbol exactly once.
func TestWorkspaceSymbolsMultiServerOrder(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(dir+"/main.go", []byte("package main\nfunc main() {}\n"), 0o600)
	m := &Manager{
		cfg:     configLSPEnabled(),
		roots:   []string{dir},
		clients: make(map[string]*Client),
		startProc: func(ctx context.Context, command string, args []string, opts ...SpawnOption) (Process, error) {
			s := startFakeServer(t, nil)
			s.mu.Lock()
			if strings.Contains(command, "pyright") {
				s.handlers[methodWorkspaceSymbol] = func(id int64, params json.RawMessage) (any, *responseError) {
					return pySymbols(dir), nil
				}
			} else {
				s.handlers[methodWorkspaceSymbol] = func(id int64, params json.RawMessage) (any, *responseError) {
					return goSymbols(dir), nil
				}
			}
			s.mu.Unlock()
			return s.proc, nil
		},
	}
	t.Cleanup(func() { m.Close() })
	m.cfg.MaxResults = 2
	ctx := context.Background()
	if _, err := m.ClientFor(ctx, "go", dir); err != nil {
		t.Fatalf("ClientFor go: %v", err)
	}
	if _, err := m.ClientFor(ctx, "python", dir); err != nil {
		t.Fatalf("ClientFor python: %v", err)
	}
	lt := &lspTools{m: m, sb: nil, base: dir}
	page1, err := lt.symbols(nil, SymbolsToolInput{Query: "sym"})
	if err != nil {
		t.Fatalf("symbols: %v", err)
	}
	if page1.Total != 4 || !page1.HasMore || page1.NextOffset != 2 || len(page1.Symbols) != 2 ||
		page1.Symbols[0].Name != "go-a" || page1.Symbols[1].Name != "go-b" {
		t.Fatalf("page1 = %+v", page1)
	}
	page2, err := lt.symbols(nil, SymbolsToolInput{Query: "sym", Offset: page1.NextOffset})
	if err != nil {
		t.Fatalf("symbols page2: %v", err)
	}
	if page2.Total != 4 || page2.HasMore || len(page2.Symbols) != 2 ||
		page2.Symbols[0].Name != "py-a" || page2.Symbols[1].Name != "py-b" {
		t.Fatalf("page2 = %+v", page2)
	}
}

// TestWriteContextCancellation pins that a blocked transport write releases
// the caller when its context ends instead of wedging on the writer mutex.
func TestWriteContextCancellation(t *testing.T) {
	w := newBlockingWriteCloser(0)
	defer w.Close()
	mw := newMessageWriter(w)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := mw.writeContext(ctx, &message{JSONRPC: "2.0", Method: "x"})
	if err == nil || !strings.Contains(err.Error(), "write abandoned") {
		t.Fatalf("writeContext error = %v, want write abandoned", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("writeContext waited %v after ctx expiry", elapsed)
	}
}

// TestRequestTimeoutDoesNotWaitForCancelWrite pins that timeout/cancel
// handling returns without waiting for the asynchronous $/cancelRequest
// notification to finish writing.
func TestRequestTimeoutDoesNotWaitForCancelWrite(t *testing.T) {
	w := newBlockingWriteCloser(1)
	proc := &fakeProcess{stdin: w, waited: make(chan struct{})}
	c := &Client{
		name:        "blocked",
		proc:        proc,
		timeout:     100 * time.Millisecond,
		pending:     make(map[int64]*pendingCall),
		diagnostics: make(map[string][]diagnostic),
		docs:        make(map[string]*document),
		positionEnc: positionEncodingUTF16,
	}
	c.writer = newMessageWriter(proc.stdin)
	start := time.Now()
	err := c.Request(context.Background(), methodHover, textDocumentPositionParams{}, nil)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("Request error = %v, want timed out", err)
	}
	if elapsed := time.Since(start); elapsed > 750*time.Millisecond {
		t.Fatalf("timeout handling waited %v for cancellation write", elapsed)
	}
	// Release the abandoned cancel write and let the cleanup owner finish.
	w.Close()
	deadline := time.Now().Add(2 * time.Second)
	for !proc.wasKilled() {
		if time.Now().After(deadline) {
			t.Fatal("client cleanup did not kill the process")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestBlockedRequestWriteTimesOutAndKills pins that a request whose write
// is blocked by a stopped reader times out and tears the process down.
func TestBlockedRequestWriteTimesOutAndKills(t *testing.T) {
	w := newBlockingWriteCloser(0)
	proc := &fakeProcess{stdin: w, waited: make(chan struct{})}
	c := &Client{
		name:        "blocked",
		proc:        proc,
		timeout:     100 * time.Millisecond,
		pending:     make(map[int64]*pendingCall),
		diagnostics: make(map[string][]diagnostic),
		docs:        make(map[string]*document),
		positionEnc: positionEncodingUTF16,
	}
	c.writer = newMessageWriter(proc.stdin)
	start := time.Now()
	err := c.Request(context.Background(), methodHover, textDocumentPositionParams{}, nil)
	if err == nil || !strings.Contains(err.Error(), "write abandoned") {
		t.Fatalf("Request error = %v, want write abandoned", err)
	}
	if elapsed := time.Since(start); elapsed > 750*time.Millisecond {
		t.Fatalf("blocked write took %v", elapsed)
	}
	deadline := time.Now().Add(2 * time.Second)
	for !proc.wasKilled() {
		if time.Now().After(deadline) {
			t.Fatal("blocked write did not trigger process cleanup")
		}
		time.Sleep(10 * time.Millisecond)
	}
	w.Close()
}

// TestDocumentSyncSerialized pins that concurrent SyncDocument calls for
// one URI emit exactly one didOpen and strictly increasing wire versions
// whose final text agrees with the client cache.
func TestDocumentSyncSerialized(t *testing.T) {
	type note struct {
		method  string
		version int
		text    string
	}
	const n = 12
	var mu sync.Mutex
	var notes []note
	got := make(chan struct{}, n)
	record := func(method string, version int, text string) {
		mu.Lock()
		notes = append(notes, note{method: method, version: version, text: text})
		mu.Unlock()
		got <- struct{}{}
	}
	handlers := map[string]func(int64, json.RawMessage) (any, *responseError){
		methodDidOpen: func(_ int64, params json.RawMessage) (any, *responseError) {
			var p didOpenTextDocumentParams
			_ = json.Unmarshal(params, &p)
			record(methodDidOpen, p.TextDocument.Version, p.TextDocument.Text)
			return nil, nil
		},
		methodDidChange: func(_ int64, params json.RawMessage) (any, *responseError) {
			var p didChangeTextDocumentParams
			_ = json.Unmarshal(params, &p)
			text := ""
			if len(p.ContentChanges) > 0 {
				text = p.ContentChanges[0].Text
			}
			record(methodDidChange, p.TextDocument.Version, text)
			return nil, nil
		},
	}
	client, _ := newTestClient(t, handlers)
	t.Cleanup(client.Shutdown)
	uri := pathToURI(filepath.Join(t.TempDir(), "main.go"))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			if err := client.SyncDocument(uri, "go", fmt.Sprintf("text-%d", i)); err != nil {
				t.Errorf("SyncDocument(%d): %v", i, err)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	for i := 0; i < n; i++ {
		select {
		case <-got:
		case <-time.After(5 * time.Second):
			t.Fatalf("only %d document notifications received", i)
		}
	}
	mu.Lock()
	gotNotes := append([]note(nil), notes...)
	mu.Unlock()
	if len(gotNotes) != n {
		t.Fatalf("notifications = %d, want %d", len(gotNotes), n)
	}
	if gotNotes[0].method != methodDidOpen || gotNotes[0].version != 1 {
		t.Fatalf("first notification = %+v, want didOpen v1", gotNotes[0])
	}
	for i := 1; i < len(gotNotes); i++ {
		if gotNotes[i].method != methodDidChange || gotNotes[i].version != i+1 {
			t.Fatalf("notification %d = %+v, want didChange v%d", i, gotNotes[i], i+1)
		}
	}
	client.mu.Lock()
	cached := ""
	if doc := client.docs[uri]; doc != nil {
		cached = doc.text
	}
	client.mu.Unlock()
	if cached != gotNotes[len(gotNotes)-1].text {
		t.Fatalf("cached text %q != last wire text %q", cached, gotNotes[len(gotNotes)-1].text)
	}
}

// TestJavaScriptAliasesTypeScriptServer pins that .js files use the
// typescript server config when no dedicated javascript entry is set.
func TestJavaScriptAliasesTypeScriptServer(t *testing.T) {
	var commands []string
	m := &Manager{
		cfg:     configLSPEnabled(),
		roots:   []string{t.TempDir()},
		clients: make(map[string]*Client),
		startProc: func(ctx context.Context, command string, args []string, opts ...SpawnOption) (Process, error) {
			commands = append(commands, command)
			s := startFakeServer(t, nil)
			return s.proc, nil
		},
	}
	t.Cleanup(m.Close)
	if _, err := m.ClientFor(context.Background(), "javascript", m.roots[0]); err != nil {
		t.Fatalf("ClientFor javascript: %v", err)
	}
	if len(commands) != 1 || commands[0] != "typescript-language-server" {
		t.Fatalf("javascript command = %v, want typescript-language-server", commands)
	}
}

// TestStartClientMissingRootKillsProcess pins that a root check failure
// reaps the spawned process instead of leaking it.
func TestStartClientMissingRootKillsProcess(t *testing.T) {
	s := startFakeServer(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	if _, err := StartClient(ctx, "fake-lsp", s.proc, missing, nil, time.Second); err == nil {
		t.Fatal("StartClient with missing root succeeded")
	}
	if !s.proc.wasKilled() {
		t.Fatal("process was not killed/reaped on root error")
	}
}

// TestDiagnosticsSettleHonorsCancellation pins that the diagnostics settle
// wait stops when the invocation context ends.
func TestDiagnosticsSettleHonorsCancellation(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o600)
	m := newManagerForTools(t, dir)
	t.Cleanup(m.Close)
	if _, err := m.ClientFor(context.Background(), "go", dir); err != nil {
		t.Fatalf("ClientFor: %v", err)
	}
	lt := &lspTools{m: m, sb: testSandbox(dir), base: dir}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := lt.diagnostics(testAgentContext{ctx: ctx}, DiagnosticsToolInput{Path: "main.go", SettleMS: 5000})
	if err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("diagnostics error = %v, want cancellation", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("diagnostics settle took %v after cancellation", elapsed)
	}
}

// TestToolRequestHonorsCancellation pins that a navigation tool request is
// cancelled by the invocation context rather than its own timeout.
func TestToolRequestHonorsCancellation(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o600)
	release := make(chan struct{})
	m := &Manager{
		cfg:     configLSPEnabled(),
		roots:   []string{dir},
		clients: make(map[string]*Client),
		startProc: func(ctx context.Context, command string, args []string, opts ...SpawnOption) (Process, error) {
			s := startFakeServer(t, nil)
			s.mu.Lock()
			s.handlers[methodHover] = func(id int64, params json.RawMessage) (any, *responseError) {
				<-release
				return hoverResult{Contents: "late"}, nil
			}
			s.mu.Unlock()
			return s.proc, nil
		},
	}
	m.cfg.TimeoutSeconds = 1
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
		m.Close()
	})
	lt := &lspTools{m: m, sb: testSandbox(dir), base: dir}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := lt.hover(testAgentContext{ctx: ctx}, PositionToolInput{Path: "main.go", Line: 1, Character: 1}); err == nil {
		t.Fatal("hover succeeded after context cancellation")
	}
	if elapsed := time.Since(start); elapsed > 750*time.Millisecond {
		t.Fatalf("hover took %v; invocation cancellation not propagated", elapsed)
	}
}

// TestWorkspaceSymbolsHonorsCancellation pins that an already-cancelled
// invocation returns the context error instead of an empty result list.
func TestWorkspaceSymbolsHonorsCancellation(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o600)
	m := newManagerForTools(t, dir)
	t.Cleanup(m.Close)
	if _, err := m.ClientFor(context.Background(), "go", dir); err != nil {
		t.Fatalf("ClientFor: %v", err)
	}
	lt := &lspTools{m: m, sb: testSandbox(dir), base: dir}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := lt.workspaceSymbols(ctx, "x", 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("workspaceSymbols error = %v, want context.Canceled", err)
	}
}

// TestReturnedPathsConfined pins that every server-returned path is
// confinement-checked before snippet/column reads: outside, symlink-escape,
// and traversal paths must not be read and keep the server's column.
func TestReturnedPathsConfined(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o600)
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "outside.go")
	os.WriteFile(outsideFile, []byte("const 中 = 0;\n"), 0o600)
	const serverChar = 9 // byte offset after "const 中" (rune index 7 if read)

	outsideURI := pathToURI(outsideFile)
	uris := []string{outsideURI}
	if err := os.Symlink(outsideFile, filepath.Join(dir, "escape.go")); err == nil {
		uris = append(uris, pathToURI(filepath.Join(dir, "escape.go")))
	}
	// Traversal through .. must also fail closed (cleaned outside the root).
	traversal := pathToURI(dir) + "/../" + filepath.Base(outsideDir) + "/outside.go"
	uris = append(uris, traversal)

	locs := make([]location, 0, len(uris))
	for _, uri := range uris {
		locs = append(locs, location{URI: uri, Range: rangeSpan{Start: position{Line: 0, Character: serverChar}, End: position{Line: 0, Character: serverChar + 1}}})
	}

	m := &Manager{
		cfg:     configLSPEnabled(),
		roots:   []string{dir},
		clients: make(map[string]*Client),
		startProc: func(ctx context.Context, command string, args []string, opts ...SpawnOption) (Process, error) {
			s := startFakeServer(t, nil)
			s.mu.Lock()
			s.handlers[methodDidOpen] = func(id int64, params json.RawMessage) (any, *responseError) {
				go s.notify(methodPublishDiagnostics, publishDiagnosticsParams{
					URI: outsideURI,
					Diagnostics: []diagnostic{{
						Range:    rangeSpan{Start: position{Line: 0, Character: serverChar}, End: position{Line: 0, Character: serverChar + 1}},
						Severity: severityError, Message: "outside",
					}},
				})
				return nil, nil
			}
			s.handlers[methodDefinition] = func(id int64, params json.RawMessage) (any, *responseError) {
				return locs, nil
			}
			s.handlers[methodWorkspaceSymbol] = func(id int64, params json.RawMessage) (any, *responseError) {
				return []symbolInformation{{Name: "outside", Kind: 12, Location: locs[0]}}, nil
			}
			s.mu.Unlock()
			return s.proc, nil
		},
	}
	t.Cleanup(m.Close)
	lt := &lspTools{m: m, sb: testSandbox(dir), base: dir}

	defOut, err := lt.definition(nil, DefinitionToolInput{Path: "main.go", Line: 1, Character: 1})
	if err != nil {
		t.Fatalf("definition: %v", err)
	}
	if len(defOut.Locations) != len(locs) {
		t.Fatalf("definition locations = %d, want %d", len(defOut.Locations), len(locs))
	}
	for _, loc := range defOut.Locations {
		if loc.Snippet != "" {
			t.Fatalf("outside path %q snippet leaked: %q", loc.Path, loc.Snippet)
		}
		if loc.Column != serverChar+1 {
			t.Fatalf("outside path %q column = %d, want server fallback %d", loc.Path, loc.Column, serverChar+1)
		}
	}

	symOut, err := lt.symbols(nil, SymbolsToolInput{Query: "outside"})
	if err != nil {
		t.Fatalf("workspace symbols: %v", err)
	}
	if len(symOut.Symbols) != 1 {
		t.Fatalf("workspace symbols = %+v", symOut.Symbols)
	}
	if symOut.Symbols[0].Column != serverChar+1 {
		t.Fatalf("workspace symbol column = %d, want server fallback %d", symOut.Symbols[0].Column, serverChar+1)
	}

	client := m.clientForPath(filepath.Join(dir, "main.go"))
	if client == nil {
		t.Fatal("expected running go client")
	}
	waitDiagnostics(t, client, outsideURI)
	diagOut, err := lt.diagnostics(nil, DiagnosticsToolInput{})
	if err != nil {
		t.Fatalf("all diagnostics: %v", err)
	}
	if len(diagOut.Files) != 1 || len(diagOut.Files[0].Diagnostics) != 1 {
		t.Fatalf("all diagnostics = %+v", diagOut)
	}
	if got := diagOut.Files[0].Diagnostics[0].Column; got != serverChar+1 {
		t.Fatalf("workspace diagnostic column = %d, want server fallback %d", got, serverChar+1)
	}
}
