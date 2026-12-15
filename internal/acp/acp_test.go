package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"testing"
	"time"

	"amurru/hakase/internal/agentrun"
	"amurru/hakase/internal/interfaces"
	hakasesession "amurru/hakase/internal/session"

	"google.golang.org/genai"
)

// testClient is the fake ACP client half of a pipe pair. Tests write
// messages through it, read what the agent sends, and can auto-answer the
// agent's outbound requests (gates).
type testClient struct {
	t  *testing.T
	in *bufio.Reader
	w  io.Writer
}

func newTestClient(t *testing.T, in io.Reader, w io.Writer) *testClient {
	return &testClient{t: t, in: bufio.NewReaderSize(in, 1<<16), w: w}
}

func (c *testClient) send(v any) {
	c.t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		c.t.Fatalf("marshal client message: %v", err)
	}
	if _, err := fmt.Fprintf(c.w, "%s\n", b); err != nil {
		c.t.Fatalf("client write: %v", err)
	}
}

func (c *testClient) request(id int64, method string, params any) {
	c.t.Helper()
	c.send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
}

func (c *testClient) notify(method string, params any) {
	c.t.Helper()
	c.send(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

// recv reads one agent message with a bounded deadline.
func (c *testClient) recv(ctx context.Context) map[string]any {
	c.t.Helper()
	type result struct {
		msg map[string]any
		err error
	}
	ch := make(chan result, 1)
	go func() {
		line, err := c.in.ReadBytes('\n')
		if err != nil {
			ch <- result{err: err}
			return
		}
		var msg map[string]any
		if err := json.Unmarshal(line, &msg); err != nil {
			ch <- result{err: err}
			return
		}
		ch <- result{msg: msg}
	}()
	select {
	case <-ctx.Done():
		c.t.Fatalf("timed out reading agent message: %v", ctx.Err())
		return nil
	case r := <-ch:
		if r.err != nil {
			c.t.Fatalf("read agent message: %v", r.err)
		}
		return r.msg
	}
}

// recvUntil skips messages until pred matches and returns the first match.
func (c *testClient) recvUntil(ctx context.Context, pred func(map[string]any) bool) map[string]any {
	c.t.Helper()
	for {
		msg := c.recv(ctx)
		if pred(msg) {
			return msg
		}
	}
}

// drain reads and discards agent messages until ctx ends (a client that
// reads but never answers).
func (c *testClient) drain(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		if _, err := c.in.ReadBytes('\n'); err != nil {
			return
		}
	}
}

// respondTo answers each agent request the responder sees until ctx ends.
// The responder receives the request method and params and returns the
// result (or error) object to send back.
func (c *testClient) respondTo(ctx context.Context, respond func(method string, params map[string]any) (any, *RPCError)) {
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		line, err := c.in.ReadBytes('\n')
		if err != nil {
			return
		}
		var msg map[string]any
		if json.Unmarshal(line, &msg) != nil {
			continue
		}
		method, _ := msg["method"].(string)
		if method == "" {
			continue // a response to something we sent; not for the responder
		}
		id, ok := msg["id"]
		if !ok {
			continue // notification
		}
		params, _ := msg["params"].(map[string]any)
		result, rpcErr := respond(method, params)
		resp := map[string]any{"jsonrpc": "2.0", "id": id}
		if rpcErr != nil {
			resp["error"] = map[string]any{"code": rpcErr.Code, "message": rpcErr.Message}
		} else {
			resp["result"] = result
		}
		c.send(resp)
	}
}

// rpcErrorOf extracts the error object of an agent message, if any.
func rpcErrorOf(t *testing.T, msg map[string]any) *RPCError {
	t.Helper()
	raw, ok := msg["error"]
	if !ok {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("marshal error object: %v", err)
	}
	var e RPCError
	if err := json.Unmarshal(b, &e); err != nil {
		t.Fatalf("unmarshal error object: %v", err)
	}
	return &e
}

// updateVariant extracts the sessionUpdate discriminator of a session/update
// notification.
func updateVariant(t *testing.T, msg map[string]any) string {
	t.Helper()
	params, _ := msg["params"].(map[string]any)
	update, _ := params["update"].(map[string]any)
	if update == nil {
		return ""
	}
	v, _ := update["sessionUpdate"].(string)
	return v
}

// setupServer builds a server + gates + connection wired to a test client
// through in-memory pipes. The connection serves on a background goroutine
// that stops with the test cleanup.
func setupServer(t *testing.T, runner TurnRunner, clientCaps map[string]any) (*Server, *testClient) {
	t.Helper()

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("USERPROFILE", home)

	store, err := hakasesession.NewSessionStoreWithSnapshotLimit(filepath.Join(t.TempDir(), "sessions"), 2)
	if err != nil {
		t.Fatalf("session store: %v", err)
	}
	svc, err := hakasesession.NewSessionService(store)
	if err != nil {
		t.Fatalf("session service: %v", err)
	}

	logFn := func(string, ...any) {}
	srv := NewServer(Deps{Runner: runner, Sessions: svc, Log: logFn, Name: "hakase", Version: "test"})
	gates := NewGates(srv,
		interfaces.ApprovalConfig{Mode: "interactive", ExpirySeconds: 5},
		interfaces.ClarifyConfig{ExpirySeconds: 5},
		logFn,
	)

	agentIn, clientOut := io.Pipe() // client -> agent
	clientIn, agentOut := io.Pipe() // agent -> client

	conn := NewConn(agentIn, agentOut, srv, logFn)
	srv.SetConn(conn)
	gates.SetConn(conn)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go conn.Serve(ctx)

	client := newTestClient(t, clientIn, clientOut)
	if clientCaps == nil {
		clientCaps = map[string]any{}
	}
	client.request(0, "initialize", map[string]any{
		"protocolVersion":    1,
		"clientCapabilities": clientCaps,
	})
	resp := client.recvUntil(ctx, func(m map[string]any) bool {
		_, ok := m["result"]
		return ok
	})
	if v, _ := resp["result"].(map[string]any)["protocolVersion"].(float64); v != acpProtocolVersion {
		t.Fatalf("initialize protocolVersion = %v, want %d", v, acpProtocolVersion)
	}
	return srv, client
}

// TestServeReturnsWhenContextCancelled pins that an idle stdin does not
// keep Serve running past context cancellation (SIGINT/SIGTERM in `hakase acp`).
func TestServeReturnsWhenContextCancelled(t *testing.T) {
	r, w := io.Pipe()
	t.Cleanup(func() {
		_ = r.Close()
		_ = w.Close()
	})
	ctx, cancel := context.WithCancel(context.Background())
	conn := NewConn(r, io.Discard, &Server{}, func(string, ...any) {})
	done := make(chan struct{})
	go func() {
		conn.Serve(ctx)
		close(done)
	}()

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Serve did not return after context cancellation")
	}
}

// newSession drives session/new and returns the hakase session id.
func newSession(t *testing.T, client *testClient, id int64, cwd string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client.request(id, "session/new", map[string]any{"cwd": cwd, "mcpServers": []any{}})
	resp := client.recvUntil(ctx, func(m map[string]any) bool { _, ok := m["result"]; return ok })
	sid, _ := resp["result"].(map[string]any)["sessionId"].(string)
	if sid == "" {
		t.Fatalf("session/new returned no sessionId: %v", resp)
	}
	return sid
}

// fakeRunner is a TurnRunner double: it streams a canned answer, emits one
// tool call pair, and optionally blocks until its context is cancelled.
type fakeRunner struct {
	answer   string
	withTool bool
	block    bool

	// svc, when set, persists the agent reply like the real
	// agentrun.Driver does (the load-replay and persistence tests need it).
	svc *hakasesession.SessionService

	ran chan string // receives "sessionID:prompt" after each run (nil-safe)
}

func (f *fakeRunner) RunTurn(ctx context.Context, sessionID string, content *genai.Content, sink agentrun.EventSink) {
	prompt := ""
	if content != nil {
		for _, p := range content.Parts {
			prompt += p.Text
		}
	}
	if f.ran != nil {
		f.ran <- sessionID + ":" + prompt
	}
	sink.OnStream(sessionID, f.answer, "")
	if f.withTool {
		sink.OnGraphEvent(sessionID, interfaces.GraphEvent{
			Type: interfaces.GraphToolStart, CallID: "call_1", Tool: "system_exec",
		})
		sink.OnGraphEvent(sessionID, interfaces.GraphEvent{
			Type: interfaces.GraphToolEnd, CallID: "call_1", Tool: "system_exec",
			OK: true, Result: `{"ok":true}`,
		})
	}
	sink.OnLog(sessionID, "Call: system_exec(map[])")
	if f.svc != nil && f.answer != "" {
		_ = f.svc.RecordUsageInSession(sessionID, "agent", f.answer, "", 0, nil)
	}
	if f.block {
		<-ctx.Done()
		sink.OnDone(sessionID)
		return
	}
	sink.OnDone(sessionID)
}
