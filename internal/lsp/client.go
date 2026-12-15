// client.go - the LSP client: process lifecycle, request routing with
// per-request timeouts and cancellation, document sync, diagnostics capture
// (docs/lsp-tools/spec.md LT-002). The Process interface keeps the client
// testable against an in-process fake server over os.Pipe.
package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Process abstracts the spawned language-server process so tests can drive
// the client over pipes without a real binary.
type Process interface {
	Stdin() io.WriteCloser
	Stdout() io.ReadCloser
	Stderr() io.ReadCloser
	// Wait blocks until the process exits.
	Wait() error
	// Kill terminates the process (whole tree where the platform allows).
	Kill() error
}

// ErrClientDead reports the server process exited or the stream broke.
var ErrClientDead = errors.New("lsp: language server is not running")

// document is the client's copy of an open document, kept for position
// encoding conversion.
type document struct {
	text    string
	version int
}

// pendingCall is one in-flight request.
type pendingCall struct {
	ch   chan *message
	text string
}

// Client is one initialized language-server connection. Safe for
// concurrent use.
type Client struct {
	name     string
	proc     Process
	writer   *messageWriter
	initOpts json.RawMessage
	timeout  time.Duration

	mu           sync.Mutex
	nextID       int64
	pending      map[int64]*pendingCall
	diagnostics  map[string][]diagnostic
	docs         map[string]*document
	positionEnc  string
	capabilities serverCapabilities
	dead         bool
	deadReason   string
	shutdown     bool
}

// StartClient runs the initialize handshake against an already-spawned
// process and returns the client. initOpts goes through as
// initializationOptions; rootURI is the workspace root. The handshake uses
// the caller's context plus the same per-request timeout as later calls.
func StartClient(ctx context.Context, name string, proc Process, rootURI string, initOpts json.RawMessage, timeout time.Duration) (*Client, error) {
	c := &Client{
		name:        name,
		proc:        proc,
		initOpts:    initOpts,
		timeout:     timeout,
		pending:     make(map[int64]*pendingCall),
		diagnostics: make(map[string][]diagnostic),
		docs:        make(map[string]*document),
		positionEnc: positionEncodingUTF16,
	}
	c.writer = newMessageWriter(proc.Stdin())
	go c.readLoop()

	if _, err := os.Stat(rootURI); err != nil {
		return nil, fmt.Errorf("lsp: root %q: %w", rootURI, err)
	}

	params := initializeParams{
		ProcessID: os.Getpid(),
		RootURI:   pathToURI(rootURI),
		Capabilities: clientCapabilities{
			TextDocument: clientTextDocumentCapabilities{
				Synchronization: clientSynchronizationCapabilities{DidSave: true},
				Hover: struct {
					ContentFormat []string `json:"contentFormat"`
				}{ContentFormat: []string{"markdown", "plaintext"}},
			},
			General: clientGeneralCapabilities{
				PositionEncodings: []string{positionEncodingUTF8, positionEncodingUTF16},
			},
		},
		InitializationOptions: initOpts,
		WorkspaceFolders:      []workspaceFolder{{URI: pathToURI(rootURI), Name: rootURI}},
	}
	var result initializeResult
	if err := c.Request(ctx, methodInitialize, params, &result); err != nil {
		c.kill()
		return nil, fmt.Errorf("lsp: %s initialize: %w", name, err)
	}
	if result.Capabilities.PositionEncoding != "" {
		c.positionEnc = result.Capabilities.PositionEncoding
	}
	c.capabilities = result.Capabilities
	if err := c.Notify(methodInitialized, struct{}{}); err != nil {
		c.kill()
		return nil, fmt.Errorf("lsp: %s initialized: %w", name, err)
	}
	return c, nil
}

// Name returns the server name this client was started with.
func (c *Client) Name() string { return c.name }

// alive reports whether the client's stream is still healthy.
func (c *Client) alive() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.dead
}

// PositionEncoding reports the negotiated character offset encoding.
func (c *Client) PositionEncoding() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.positionEnc
}

// readLoop is the single reader goroutine: it frames messages, routes
// responses to pending calls and notifications to the diagnostics store,
// and marks the client dead on EOF or framing failure.
func (c *Client) readLoop() {
	r := bufio.NewReader(c.proc.Stdout())
	for {
		msg, err := readMessage(r)
		if err != nil {
			c.markDead(fmt.Errorf("lsp: %s stream: %w", c.name, err))
			return
		}
		if msg.ID != nil && msg.Method == "" {
			c.deliverResponse(*msg.ID, msg)
			continue
		}
		if msg.Method != "" {
			c.handleNotification(msg)
			continue
		}
		// A response with neither result nor error: still resolve it.
		if msg.ID != nil {
			c.deliverResponse(*msg.ID, msg)
		}
	}
}

// deliverResponse resolves one pending call.
func (c *Client) deliverResponse(id int64, msg *message) {
	c.mu.Lock()
	call, ok := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()
	if !ok {
		return
	}
	call.ch <- msg
}

// handleNotification stores publishDiagnostics payloads; others are dropped
// (this client makes no server→client requests, so it must not answer).
func (c *Client) handleNotification(msg *message) {
	if msg.Method != methodPublishDiagnostics {
		return
	}
	var params publishDiagnosticsParams
	if err := json.Unmarshal(msg.Params, &params); err != nil {
		return
	}
	c.mu.Lock()
	c.diagnostics[params.URI] = params.Diagnostics
	c.mu.Unlock()
}

// markDead fails every pending call and poisons later calls.
func (c *Client) markDead(reason error) {
	c.mu.Lock()
	if c.dead {
		c.mu.Unlock()
		return
	}
	c.dead = true
	c.deadReason = reason.Error()
	pending := c.pending
	c.pending = make(map[int64]*pendingCall)
	c.mu.Unlock()
	for id, call := range pending {
		_ = id
		call.ch <- &message{Error: &responseError{Code: codeInternalError, Message: c.deadReason}}
	}
}

// request sends a request and waits for its response. ctx cancellation and
// the per-request timeout both cancel the call and notify the server with
// $/cancelRequest.
func (c *Client) request(ctx context.Context, method string, params any, result any) error {
	c.mu.Lock()
	if c.dead {
		reason := c.deadReason
		c.mu.Unlock()
		if reason != "" {
			return fmt.Errorf("%s: %s", ErrClientDead, reason)
		}
		return ErrClientDead
	}
	c.nextID++
	id := c.nextID
	call := &pendingCall{ch: make(chan *message, 1)}
	c.pending[id] = call
	c.mu.Unlock()

	body, err := json.Marshal(params)
	if err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return fmt.Errorf("lsp: marshal %s params: %w", method, err)
	}

	timeout := c.timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if err := c.writer.write(&message{JSONRPC: "2.0", ID: &id, Method: method, Params: body}); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		c.markDead(fmt.Errorf("lsp: write failed: %w", err))
		return fmt.Errorf("lsp: %s: %w", method, err)
	}

	select {
	case msg := <-call.ch:
		if msg.Error != nil {
			return fmt.Errorf("lsp: %s: %w", method, msg.Error)
		}
		if result != nil && len(msg.Result) > 0 {
			if err := json.Unmarshal(msg.Result, result); err != nil {
				return fmt.Errorf("lsp: %s: decode result: %w", method, err)
			}
		}
		return nil
	case <-callCtx.Done():
		c.mu.Lock()
		_, stillPending := c.pending[id]
		delete(c.pending, id)
		c.mu.Unlock()
		// Cancel server-side work when the request is still outstanding.
		if stillPending {
			cancelParams, _ := json.Marshal(struct {
				ID int64 `json:"id"`
			}{ID: id})
			_ = c.writer.write(&message{JSONRPC: "2.0", Method: methodCancelRequest, Params: cancelParams})
		}
		if errors.Is(callCtx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("lsp: %s: timed out after %s", method, timeout)
		}
		return fmt.Errorf("lsp: %s: %w", method, callCtx.Err())
	}
}

// Request sends a request with the client's per-request timeout.
func (c *Client) Request(ctx context.Context, method string, params any, result any) error {
	return c.request(ctx, method, params, result)
}

// notify sends a notification (no response expected).
func (c *Client) notify(method string, params any) error {
	body, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("lsp: marshal %s params: %w", method, err)
	}
	if err := c.writer.write(&message{JSONRPC: "2.0", Method: method, Params: body}); err != nil {
		c.markDead(fmt.Errorf("lsp: write failed: %w", err))
		return fmt.Errorf("lsp: %s: %w", method, err)
	}
	return nil
}

// Notify sends a notification.
func (c *Client) Notify(method string, params any) error {
	return c.notify(method, params)
}

// DidOpen registers a document with the server (full sync). The text is
// retained for position-encoding conversion.
func (c *Client) DidOpen(uri, languageID, text string) error {
	c.mu.Lock()
	c.docs[uri] = &document{text: text, version: 1}
	version := 1
	c.mu.Unlock()
	return c.notify(methodDidOpen, didOpenTextDocumentParams{
		TextDocument: textDocumentItem{
			URI:        uri,
			LanguageID: languageID,
			Version:    version,
			Text:       text,
		},
	})
}

// DidChange pushes the new full text (this client always syncs full
// documents, avoiding incremental diff bugs).
func (c *Client) DidChange(uri, text string) error {
	c.mu.Lock()
	doc, ok := c.docs[uri]
	if !ok {
		doc = &document{version: 0}
		c.docs[uri] = doc
	}
	doc.version++
	doc.text = text
	version := doc.version
	c.mu.Unlock()
	return c.notify(methodDidChange, didChangeTextDocumentParams{
		TextDocument:   versionedTextDocumentIdentifier{URI: uri, Version: version},
		ContentChanges: []didChangeTextDocumentContent{{Text: text}},
	})
}

// DidSave tells the server the document was persisted.
func (c *Client) DidSave(uri string) error {
	return c.notify(methodDidSave, struct {
		TextDocument textDocumentIdentifier `json:"textDocument"`
	}{TextDocument: textDocumentIdentifier{URI: uri}})
}

// DidClose drops the document from the client cache and tells the server.
func (c *Client) DidClose(uri string) error {
	c.mu.Lock()
	delete(c.docs, uri)
	c.mu.Unlock()
	return c.notify(methodDidClose, didCloseTextDocumentParams{
		TextDocument: textDocumentIdentifier{URI: uri},
	})
}

// Diagnostics returns the diagnostics last published for a URI.
func (c *Client) Diagnostics(uri string) []diagnostic {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.diagnostics[uri]
	if out == nil {
		return nil
	}
	cp := make([]diagnostic, len(out))
	copy(cp, out)
	return cp
}

// AllDiagnostics returns every published diagnostic keyed by URI.
func (c *Client) AllDiagnostics() map[string][]diagnostic {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string][]diagnostic, len(c.diagnostics))
	for uri, list := range c.diagnostics {
		cp := make([]diagnostic, len(list))
		copy(cp, list)
		out[uri] = cp
	}
	return out
}

// SyncDocument opens or updates a document from disk text and returns its
// URI. version 1 on first open, incrementing after.
func (c *Client) SyncDocument(uri, languageID, text string) error {
	c.mu.Lock()
	_, open := c.docs[uri]
	c.mu.Unlock()
	if open {
		return c.DidChange(uri, text)
	}
	return c.DidOpen(uri, languageID, text)
}

// convertPosition converts a zero-based UTF-8 line/column into the server's
// negotiated encoding. Unknown documents pass the column through unchanged
// (callers own the failure mode).
func (c *Client) convertPosition(uri string, line, col int) position {
	c.mu.Lock()
	doc := c.docs[uri]
	enc := c.positionEnc
	c.mu.Unlock()
	if doc == nil {
		return position{Line: line, Character: col}
	}
	return toServerPosition(doc.text, line, col, enc)
}

// toServerPosition converts a zero-based line plus rune-index column (the
// agent-facing unit) into the target LSP encoding. Emoji and CJK make
// UTF-16 offsets differ from rune counts; this is the single conversion
// point.
func toServerPosition(text string, line, col int, encoding string) position {
	lineText := lineOf(text, line)
	if lineText == "" {
		return position{Line: line, Character: col}
	}
	switch encoding {
	case positionEncodingUTF8, positionEncodingUTF32:
		if col > utf8.RuneCountInString(lineText) {
			col = utf8.RuneCountInString(lineText)
		}
		return position{Line: line, Character: col}
	default: // utf-16 and anything unadvertised: the LSP default
		units, runes := 0, 0
		for _, r := range lineText {
			if runes >= col {
				break
			}
			if r >= 0x10000 { // astral rune: surrogate pair = 2 UTF-16 units
				units += 2
			} else {
				units++
			}
			runes++
		}
		return position{Line: line, Character: units}
	}
}

// fromServerPosition converts a server-encoded character offset back to a
// zero-based rune-index column for display.
func fromServerPosition(text string, line, character int, encoding string) int {
	lineText := lineOf(text, line)
	switch encoding {
	case positionEncodingUTF8, positionEncodingUTF32:
		if n := utf8.RuneCountInString(lineText); character > n {
			return n
		}
		return character
	default: // utf-16
		units, runes := 0, 0
		for _, r := range lineText {
			if units >= character {
				return runes
			}
			width := 1
			if r >= 0x10000 { // astral rune: surrogate pair = 2 UTF-16 units
				width = 2
			}
			if units+width > character {
				return runes
			}
			units += width
			runes++
		}
		return runes
	}
}

// lineOf returns the zero-indexed line's text without its terminator.
func lineOf(text string, line int) string {
	if line < 0 {
		return ""
	}
	lines := strings.Split(text, "\n")
	if line >= len(lines) {
		return ""
	}
	return strings.TrimSuffix(lines[line], "\r")
}

// Shutdown performs the clean shutdown sequence: shutdown request, exit
// notification, stdin close, then kill after a bounded wait so no zombie
// survives. Safe to call twice.
func (c *Client) Shutdown() {
	c.mu.Lock()
	if c.shutdown {
		c.mu.Unlock()
		return
	}
	c.shutdown = true
	c.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	_ = c.request(ctx, methodShutdown, nil, nil)
	cancel()
	_ = c.notify(methodExit, nil)
	c.kill()
}

// kill closes stdin and terminates the process, bounded-waiting on Wait.
func (c *Client) kill() {
	_ = c.proc.Stdin().Close()
	killErr := c.proc.Kill()
	waitCh := make(chan struct{})
	go func() {
		_ = c.proc.Wait()
		close(waitCh)
	}()
	select {
	case <-waitCh:
	case <-time.After(3 * time.Second):
		// Process refuses to die; nothing further can be done safely.
	}
	if killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
		// Non-fatal: the process was likely already gone.
		_ = killErr
	}
}
