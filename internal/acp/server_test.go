package acp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	hakasesession "amurru/hakase/internal/session"
)

// sessionService returns the store the server was built with (for assertions
// on persistence).
func sessionService(t *testing.T, s *Server) *hakasesession.SessionService {
	t.Helper()
	if s.deps.Sessions == nil {
		t.Fatal("server has no session service")
	}
	return s.deps.Sessions
}

func TestInitializeNegotiatesV1(t *testing.T) {
	setupServer(t, &fakeRunner{answer: "ok"}, map[string]any{
		"fs":          map[string]any{"readTextFile": true, "writeTextFile": true},
		"elicitation": map[string]any{"form": map[string]any{}},
	})
	// setupServer already asserted protocolVersion == 1 on the response.
}

func TestSessionMethodsRequireInitialize(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("USERPROFILE", home)
	store, err := hakasesession.NewSessionStore(filepath.Join(t.TempDir(), "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	svc, err := hakasesession.NewSessionService(store)
	if err != nil {
		t.Fatal(err)
	}
	logFn := func(string, ...any) {}
	srv := NewServer(Deps{Sessions: svc, Log: logFn})

	_, rpcErr := srv.HandleRequest(context.Background(), nil, "session/new", NumberID(1),
		[]byte(`{"cwd":"/tmp"}`))
	if rpcErr == nil || rpcErr.Code != CodeInvalidRequest {
		t.Fatalf("session/new before initialize: got %v, want code %d", rpcErr, CodeInvalidRequest)
	}
}

func TestInitializeUnknownMethodAndMalformedInput(t *testing.T) {
	_, client := setupServer(t, &fakeRunner{answer: "ok"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client.request(2, "session/frobnicate", map[string]any{})
	resp := client.recvUntil(ctx, func(m map[string]any) bool { _, ok := m["error"]; return ok })
	if e := rpcErrorOf(t, resp); e.Code != CodeMethodNotFound {
		t.Fatalf("unknown method: got code %d, want %d", e.Code, CodeMethodNotFound)
	}

	// Malformed JSON never panics the loop; it yields a parse error with a
	// null id, and the connection keeps working afterwards.
	if _, err := client.w.Write([]byte("this is not json\n")); err != nil {
		t.Fatal(err)
	}
	resp = client.recvUntil(ctx, func(m map[string]any) bool { _, ok := m["error"]; return ok })
	if e := rpcErrorOf(t, resp); e.Code != CodeParseError {
		t.Fatalf("malformed input: got code %d, want %d", e.Code, CodeParseError)
	}

	// A message with neither method nor id is an invalid request.
	client.send(map[string]any{"jsonrpc": "2.0"})
	resp = client.recvUntil(ctx, func(m map[string]any) bool { _, ok := m["error"]; return ok })
	if e := rpcErrorOf(t, resp); e.Code != CodeInvalidRequest {
		t.Fatalf("frame without method/id: got code %d, want %d", e.Code, CodeInvalidRequest)
	}
}

func TestSessionNewValidatesCWD(t *testing.T) {
	_, client := setupServer(t, &fakeRunner{answer: "ok"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client.request(3, "session/new", map[string]any{"cwd": "relative/path"})
	resp := client.recvUntil(ctx, func(m map[string]any) bool { _, ok := m["error"]; return ok })
	if e := rpcErrorOf(t, resp); e.Code != CodeInvalidParams {
		t.Fatalf("relative cwd: got code %d, want %d", e.Code, CodeInvalidParams)
	}

	client.request(4, "session/new", map[string]any{"cwd": filepath.Join(t.TempDir(), "missing")})
	resp = client.recvUntil(ctx, func(m map[string]any) bool { _, ok := m["error"]; return ok })
	if e := rpcErrorOf(t, resp); e.Code != CodeInvalidParams {
		t.Fatalf("missing cwd: got code %d, want %d", e.Code, CodeInvalidParams)
	}
}

func TestPromptStreamsUpdatesAndPersists(t *testing.T) {
	cwd := t.TempDir()
	runner := &fakeRunner{answer: "Hello, editor!", withTool: true}
	srv, client := setupServer(t, runner, nil)
	runner.svc = srv.deps.Sessions
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	sid := newSession(t, client, 5, cwd)
	client.request(6, "session/prompt", map[string]any{
		"sessionId": sid,
		"prompt":    []map[string]any{{"type": "text", "text": "hi there"}},
	})

	var sawAnswer, sawToolCall, sawToolUpdate bool
	for {
		msg := client.recv(ctx)
		if result, ok := msg["result"]; ok {
			stop, _ := result.(map[string]any)["stopReason"].(string)
			if stop != "end_turn" {
				t.Fatalf("prompt stopReason = %q, want end_turn", stop)
			}
			break
		}
		switch updateVariant(t, msg) {
		case "agent_message_chunk":
			sawAnswer = true
		case "tool_call":
			sawToolCall = true
		case "tool_call_update":
			sawToolUpdate = true
		}
	}
	if !sawAnswer || !sawToolCall || !sawToolUpdate {
		t.Fatalf("missing updates: answer=%v tool_call=%v tool_call_update=%v", sawAnswer, sawToolCall, sawToolUpdate)
	}

	// The turn persisted both sides like the web chat handler does.
	svc := sessionService(t, srv)
	sess, err := svc.Store().Load(sid)
	if err != nil {
		t.Fatalf("load persisted session: %v", err)
	}
	if len(sess.Messages) != 2 || sess.Messages[0].Role != "user" || sess.Messages[1].Role != "agent" {
		t.Fatalf("persisted messages = %+v, want user then agent", sess.Messages)
	}
	if sess.Messages[0].Content != "hi there" || sess.Messages[1].Content != "Hello, editor!" {
		t.Fatalf("persisted contents = %q / %q", sess.Messages[0].Content, sess.Messages[1].Content)
	}
	if _, err := os.Stat(cwd); err != nil {
		t.Fatalf("cwd vanished: %v", err)
	}
}

func TestPromptUnknownSessionIsSessionNotFound(t *testing.T) {
	_, client := setupServer(t, &fakeRunner{answer: "ok"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client.request(7, "session/prompt", map[string]any{
		"sessionId": "nope",
		"prompt":    []map[string]any{{"type": "text", "text": "hi"}},
	})
	resp := client.recvUntil(ctx, func(m map[string]any) bool { _, ok := m["error"]; return ok })
	if e := rpcErrorOf(t, resp); e.Code != CodeSessionNotFound {
		t.Fatalf("unknown session: got code %d, want %d", e.Code, CodeSessionNotFound)
	}
}

func TestSessionCancelInterruptsRun(t *testing.T) {
	cwd := t.TempDir()
	_, client := setupServer(t, &fakeRunner{answer: "ok", block: true}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	sid := newSession(t, client, 8, cwd)
	client.request(9, "session/prompt", map[string]any{
		"sessionId": sid,
		"prompt":    []map[string]any{{"type": "text", "text": "slow work"}},
	})
	// Let the run start, then cancel.
	time.Sleep(100 * time.Millisecond)
	client.notify("session/cancel", map[string]any{"sessionId": sid})

	resp := client.recvUntil(ctx, func(m map[string]any) bool { _, ok := m["result"]; return ok })
	stop, _ := resp["result"].(map[string]any)["stopReason"].(string)
	if stop != "cancelled" {
		t.Fatalf("cancelled prompt stopReason = %q, want cancelled", stop)
	}
}

func TestSessionLoadReplaysHistory(t *testing.T) {
	cwd := t.TempDir()
	runner := &fakeRunner{answer: "the answer"}
	srv, client := setupServer(t, runner, nil)
	runner.svc = srv.deps.Sessions
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	sid := newSession(t, client, 10, cwd)
	client.request(11, "session/prompt", map[string]any{
		"sessionId": sid,
		"prompt":    []map[string]any{{"type": "text", "text": "the question"}},
	})
	client.recvUntil(ctx, func(m map[string]any) bool { _, ok := m["result"]; return ok })

	// A second load replays the persisted turn before its response.
	client.request(12, "session/load", map[string]any{"sessionId": sid, "cwd": cwd})
	var variants []string
	for {
		msg := client.recv(ctx)
		if _, ok := msg["result"]; ok {
			break
		}
		if v := updateVariant(t, msg); v != "" {
			variants = append(variants, v)
		}
	}
	want := []string{"user_message_chunk", "agent_message_chunk"}
	if len(variants) != len(want) {
		t.Fatalf("replay variants = %v, want %v", variants, want)
	}
	for i, v := range want {
		if variants[i] != v {
			t.Fatalf("replay variants = %v, want %v", variants, want)
		}
	}
}

func TestSessionLoadUnknownSession(t *testing.T) {
	_, client := setupServer(t, &fakeRunner{answer: "ok"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client.request(13, "session/load", map[string]any{"sessionId": "ghost", "cwd": t.TempDir()})
	resp := client.recvUntil(ctx, func(m map[string]any) bool { _, ok := m["error"]; return ok })
	if e := rpcErrorOf(t, resp); e.Code != CodeSessionNotFound {
		t.Fatalf("load unknown session: got code %d, want %d", e.Code, CodeSessionNotFound)
	}
}

func TestSetTitleAndSetMode(t *testing.T) {
	cwd := t.TempDir()
	_, client := setupServer(t, &fakeRunner{answer: "ok"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sid := newSession(t, client, 14, cwd)
	client.request(15, "session/set_title", map[string]any{"sessionId": sid, "title": "  Fix login  "})
	resp := client.recvUntil(ctx, func(m map[string]any) bool { _, ok := m["result"]; return ok })
	title, _ := resp["result"].(map[string]any)["title"].(string)
	if title != "Fix login" {
		t.Fatalf("set_title stored %q", title)
	}

	client.request(16, "session/set_title", map[string]any{"sessionId": sid, "title": "   "})
	resp = client.recvUntil(ctx, func(m map[string]any) bool { _, ok := m["error"]; return ok })
	if e := rpcErrorOf(t, resp); e.Code != CodeInvalidParams {
		t.Fatalf("empty title: got code %d, want %d", e.Code, CodeInvalidParams)
	}

	client.request(17, "session/set_mode", map[string]any{"sessionId": sid, "modeId": "code"})
	resp = client.recvUntil(ctx, func(m map[string]any) bool { _, ok := m["error"]; return ok })
	if e := rpcErrorOf(t, resp); e.Code != CodeInvalidParams {
		t.Fatalf("set_mode: got code %d, want %d", e.Code, CodeInvalidParams)
	}
}

func TestPromptFlattensContentBlocks(t *testing.T) {
	cwd := t.TempDir()
	runner := &fakeRunner{answer: "ok", ran: make(chan string, 1)}
	_, client := setupServer(t, runner, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	sid := newSession(t, client, 18, cwd)
	client.request(19, "session/prompt", map[string]any{
		"sessionId": sid,
		"prompt": []map[string]any{
			{"type": "text", "text": "explain "},
			{"type": "resource", "resource": map[string]any{
				"uri": "file:///x/a.py", "text": "print(1)",
			}},
			{"type": "resource_link", "uri": "file:///x/b.py", "name": "b.py"},
		},
	})
	client.recvUntil(ctx, func(m map[string]any) bool { _, ok := m["result"]; return ok })

	select {
	case ran := <-runner.ran:
		for _, want := range []string{"explain", "print(1)", "file:///x/b.py"} {
			if !strings.Contains(ran, want) {
				t.Fatalf("prompt text %q missing %q", ran, want)
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runner never observed the prompt")
	}
}

func TestPromptEmptyTextIsInvalidParams(t *testing.T) {
	cwd := t.TempDir()
	_, client := setupServer(t, &fakeRunner{answer: "ok"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sid := newSession(t, client, 20, cwd)
	client.request(21, "session/prompt", map[string]any{
		"sessionId": sid,
		"prompt":    []map[string]any{{"type": "resource", "resource": map[string]any{"uri": "file:///x"}}},
	})
	resp := client.recvUntil(ctx, func(m map[string]any) bool { _, ok := m["error"]; return ok })
	if e := rpcErrorOf(t, resp); e.Code != CodeInvalidParams {
		t.Fatalf("empty prompt: got code %d, want %d", e.Code, CodeInvalidParams)
	}
}
