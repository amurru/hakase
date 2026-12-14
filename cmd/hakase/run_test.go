// run_test.go - hermetic tests for `hakase run`: flag parsing, prompt
// resolution, the output formats, exit codes, non-interactive gate
// resolution, session persistence/resume, and one end-to-end turn through a
// real ADK runner over a scripted (fake-provider) model.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"iter"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amurru/hakase/internal/agentrun"
	"amurru/hakase/internal/config"
	"amurru/hakase/internal/interfaces"
	hakasesession "amurru/hakase/internal/session"

	adkagent "google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/runner"
	adksession "google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/functiontool"
	"google.golang.org/genai"
)

func TestParseRunArgs(t *testing.T) {
	defaults := runOptions{output: runOutputText, approval: runApprovalDeny}
	withPrompt := func(o runOptions, prompt string) runOptions {
		o.prompt = prompt
		return o
	}
	cases := []struct {
		name string
		args []string
		want runOptions
		code int
	}{
		{"defaults", []string{"hello"}, withPrompt(defaults, "hello"), -1},
		{"stdin prompt", []string{"-"}, func() runOptions {
			o := defaults
			o.stdin = true
			return o
		}(), -1},
		{"all flags", []string{
			"--output", "json", "--session", "s1", "--project", "proj",
			"--model", "m1", "--provider", "openai", "--approval", "allow",
			"--cwd", "/tmp", "--timeout", "5s", "--max-turns", "3", "hi",
		}, func() runOptions {
			return runOptions{
				output: runOutputJSON, sessionID: "s1", project: "proj",
				model: "m1", provider: "openai", approval: runApprovalAllow,
				cwd: "/tmp", timeout: 5 * time.Second, maxTurns: 3, prompt: "hi",
			}
		}(), -1},
		{"invalid output", []string{"--output", "xml", "hi"}, runOptions{}, 2},
		{"invalid approval", []string{"--approval", "yolo", "hi"}, runOptions{}, 2},
		{"missing prompt", nil, runOptions{}, 2},
		{"extra args", []string{"a", "b"}, runOptions{}, 2},
		{"negative timeout", []string{"--timeout", "-1s", "hi"}, runOptions{}, 2},
		{"bad max turns", []string{"--max-turns", "-2", "hi"}, runOptions{}, 2},
		{"help", []string{"--help"}, runOptions{}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, code := parseRunArgs(tc.args)
			if code != tc.code {
				t.Fatalf("code = %d, want %d", code, tc.code)
			}
			if tc.code == -1 && got != tc.want {
				t.Fatalf("options = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestResolvePrompt(t *testing.T) {
	cases := []struct {
		name    string
		opts    runOptions
		stdin   string
		want    string
		wantErr bool
	}{
		{"argument trimmed", runOptions{prompt: "  hi there \n"}, "", "hi there", false},
		{"stdin", runOptions{stdin: true}, " from stdin\n", "from stdin", false},
		{"empty stdin", runOptions{stdin: true}, " \n\t", "", true},
		{"empty argument", runOptions{prompt: "   "}, "", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolvePrompt(tc.opts, strings.NewReader(tc.stdin))
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("prompt = %q, want %q", got, tc.want)
			}
		})
	}
}

// fakeTurner is a turnDriver that plays a scripted sequence of sink callbacks.
type fakeTurner struct {
	fn func(ctx context.Context, sessionID string, sink agentrun.EventSink)
}

func (f fakeTurner) RunTurn(ctx context.Context, sessionID string, _ *genai.Content, sink agentrun.EventSink) {
	f.fn(ctx, sessionID, sink)
}

// scriptedTurn emits one of every event kind the run command consumes.
func scriptedTurn(_ context.Context, sessionID string, sink agentrun.EventSink) {
	sink.OnStream(sessionID, "Hello, ", "")
	sink.OnStream(sessionID, "", "pondering")
	sink.OnStream(sessionID, "world!", "")
	sink.OnLog(sessionID, "Call: read_file(map[path:a.txt])")
	sink.OnGraphEvent(sessionID, interfaces.GraphEvent{
		Type: interfaces.GraphToolStart, CallID: "c1", Tool: "read_file",
		Args: json.RawMessage(`{"path":"a.txt"}`),
	})
	sink.OnGraphEvent(sessionID, interfaces.GraphEvent{
		Type: interfaces.GraphToolEnd, CallID: "c1", Tool: "read_file", OK: true, DurationMs: 5,
	})
	sink.OnUsage(sessionID, 42, 7, 0, 0.02, 3)
	sink.OnDone(sessionID)
}

// runScripted executes one scripted turn in the given output format and
// returns the result plus everything written to stdout/stderr.
func runScripted(t *testing.T, format string, ctx context.Context, fn func(context.Context, string, agentrun.EventSink)) (runResult, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	sink := newRunSink(format, &out, &errOut)
	res := runOneTurn(ctx, fakeTurner{fn: fn}, "sess-1", "prompt", sink)
	return res, out.String(), errOut.String()
}

func TestRunOutputText(t *testing.T) {
	res, out, errOut := runScripted(t, runOutputText, context.Background(), scriptedTurn)
	if out != "Hello, world!" {
		t.Fatalf("stdout = %q, want the streamed answer", out)
	}
	if !strings.Contains(errOut, "[thinking] pondering") {
		t.Fatalf("stderr = %q, want the thinking block", errOut)
	}
	if !strings.Contains(errOut, "Call: read_file") {
		t.Fatalf("stderr = %q, want the activity log", errOut)
	}
	if res.Reply != "Hello, world!" || res.StopReason != runStopCompleted {
		t.Fatalf("result = %+v", res)
	}
	if res.Usage != (runUsage{Tokens: 42, Cached: 7, BudgetPct: 3}) || res.CostUSD != 0.02 {
		t.Fatalf("usage = %+v cost = %v", res.Usage, res.CostUSD)
	}
	if len(res.ToolCalls) != 1 || res.ToolCalls[0].Name != "read_file" ||
		!res.ToolCalls[0].OK || res.ToolCalls[0].DurationMs != 5 {
		t.Fatalf("tool calls = %+v", res.ToolCalls)
	}
}

// TestRunOutputJSON pins the documented stable shape of --output json: one
// object at exit with exactly these keys.
func TestRunOutputJSON(t *testing.T) {
	res, out, errOut := runScripted(t, runOutputJSON, context.Background(), scriptedTurn)
	if out != "" {
		t.Fatalf("stdout before exit = %q, want empty in json mode", out)
	}
	if !strings.Contains(errOut, "Call: read_file") {
		t.Fatalf("stderr = %q, want activity logs", errOut)
	}
	var buf bytes.Buffer
	if err := emitRunOutput(runOutputJSON, &buf, &bytes.Buffer{}, res); err != nil {
		t.Fatalf("emitRunOutput: %v", err)
	}
	line := strings.TrimSpace(buf.String())
	if strings.Contains(line, "\n") {
		t.Fatalf("json output has more than one line: %q", line)
	}

	var shape map[string]json.RawMessage
	if err := json.Unmarshal([]byte(line), &shape); err != nil {
		t.Fatalf("output is not a JSON object: %v (%q)", err, line)
	}
	want := []string{"session_id", "reply", "usage", "cost_usd", "tool_calls", "stop_reason", "error"}
	for _, key := range want {
		if _, ok := shape[key]; !ok {
			t.Fatalf("json output missing key %q: %s", key, line)
		}
	}
	if len(shape) != len(want) {
		t.Fatalf("json output has %d keys, want exactly %d: %s", len(shape), len(want), line)
	}
	var decoded runResult
	if err := json.Unmarshal([]byte(line), &decoded); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if decoded.SessionID != "sess-1" || decoded.StopReason != runStopCompleted || decoded.Error != "" {
		t.Fatalf("result = %+v", decoded)
	}
	if decoded.Usage.Tokens != 42 || len(decoded.ToolCalls) != 1 {
		t.Fatalf("result payload = %+v", decoded)
	}
}

func TestRunOutputStreamJSON(t *testing.T) {
	res, out, _ := runScripted(t, runOutputStreamJSON, context.Background(), scriptedTurn)
	var buf bytes.Buffer
	emitRunOutput(runOutputStreamJSON, &buf, &bytes.Buffer{}, res)
	lines := strings.Split(strings.TrimSpace(out+buf.String()), "\n")

	var types []string
	for i, line := range lines {
		var ev struct {
			Type   string     `json:"type"`
			Result *runResult `json:"result"`
		}
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("line %d is not JSON: %v (%q)", i, err, line)
		}
		types = append(types, ev.Type)
		if ev.Type == "result" && (ev.Result == nil || ev.Result.SessionID != "sess-1") {
			t.Fatalf("result line payload = %+v", ev.Result)
		}
	}
	want := []string{"stream", "thinking", "stream", "log", "tool_call", "tool_result", "usage", "done", "result"}
	if strings.Join(types, ",") != strings.Join(want, ",") {
		t.Fatalf("event types = %v, want %v", types, want)
	}
}

func TestRunExitCodes(t *testing.T) {
	expired, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelExpired()
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()

	cases := []struct {
		name string
		ctx  context.Context
		fn   func(context.Context, string, agentrun.EventSink)
		want int
		stop string
	}{
		{
			name: "success", ctx: context.Background(), want: 0, stop: runStopCompleted,
			fn: func(_ context.Context, sessionID string, sink agentrun.EventSink) {
				sink.OnStream(sessionID, "ok", "")
				sink.OnDone(sessionID)
			},
		},
		{
			name: "agent error", ctx: context.Background(), want: 1, stop: runStopError,
			fn: func(_ context.Context, sessionID string, sink agentrun.EventSink) {
				sink.OnLog(sessionID, "Error: provider exploded")
				sink.OnDone(sessionID)
			},
		},
		{name: "timeout", ctx: expired, want: 1, stop: runStopTimeout,
			fn: func(ctx context.Context, sessionID string, sink agentrun.EventSink) { sink.OnDone(sessionID) }},
		{name: "cancelled", ctx: cancelled, want: 1, stop: runStopCancelled,
			fn: func(ctx context.Context, sessionID string, sink agentrun.EventSink) { sink.OnDone(sessionID) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, _, _ := runScripted(t, runOutputText, tc.ctx, tc.fn)
			if res.StopReason != tc.stop {
				t.Fatalf("stop reason = %q, want %q", res.StopReason, tc.stop)
			}
			if got := res.exitCode(); got != tc.want {
				t.Fatalf("exit code = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestRunUsageErrorsExitTwo(t *testing.T) {
	if got := runErrorCode(usagef("bad flag")); got != 2 {
		t.Fatalf("usage error code = %d, want 2", got)
	}
	if got := runErrorCode(errUnknownSession); got != 2 {
		t.Fatalf("unknown session code = %d, want 2", got)
	}
	if got := runErrorCode(context.DeadlineExceeded); got != 1 {
		t.Fatalf("runtime error code = %d, want 1", got)
	}
}

// TestRunGatesNeverBlock pins the non-interactive gate contract: for every
// approval policy an ask resolves immediately (by policy or fail-closed), so
// a headless run can never wait on a prompt nobody can answer.
func TestRunGatesNeverBlock(t *testing.T) {
	cfg := &config.Config{}
	for _, mode := range []string{runApprovalDeny, runApprovalAllow, runApprovalAskFail} {
		t.Run(mode, func(t *testing.T) {
			g := newRunGates(runApprovalConfig(mode, cfg), cfg)
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _ = g.AskApproval(context.Background(), interfaces.ApprovalRequest{
					Tool: "system_exec", Risk: "high", Command: "rm -rf /",
				})
				_, _ = g.AskClarify(context.Background(), interfaces.ClarifyRequest{Question: "which one?"})
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("gate ask blocked; non-interactive runs must never wait")
			}
		})
	}
}

func TestRunGatesPolicyAnswers(t *testing.T) {
	g := newRunGates(runApprovalConfig(runApprovalDeny, &config.Config{}), &config.Config{})
	if ok, err := g.AskApproval(context.Background(), interfaces.ApprovalRequest{Tool: "system_exec"}); ok || err != nil {
		t.Fatalf("deny mode = (%v, %v), want (false, nil)", ok, err)
	}

	for _, mode := range []string{runApprovalAllow, runApprovalAskFail} {
		cfg := &config.Config{}
		g := newRunGates(runApprovalConfig(mode, cfg), cfg)
		ok, err := g.AskApproval(context.Background(), interfaces.ApprovalRequest{Tool: "system_exec", Risk: "unknown"})
		if ok {
			t.Fatalf("%s mode approved a call the gate was asked about", mode)
		}
		if err == nil || !strings.Contains(err.Error(), "--approval") {
			t.Fatalf("%s mode err = %v, want an actionable policy error", mode, err)
		}
		if _, err := g.AskClarify(context.Background(), interfaces.ClarifyRequest{Question: "q"}); err == nil {
			t.Fatalf("%s mode clarify = nil error, want fail-closed", mode)
		}
	}
}

func TestRunApprovalConfig(t *testing.T) {
	cfg := &config.Config{}
	cfg.Approval.ExpirySeconds = 30
	cases := map[string]string{
		runApprovalDeny:    "deny",
		runApprovalAllow:   "allow",
		runApprovalAskFail: "interactive",
	}
	for flag, want := range cases {
		got := runApprovalConfig(flag, cfg)
		if got.Mode != want || got.ExpirySeconds != 30 {
			t.Fatalf("runApprovalConfig(%q) = %+v, want mode %q", flag, got, want)
		}
	}
}

// TestApplyRunApproval pins the security-relevant precedence: the CLI flag
// wins over the config file in both directions, because ApproveExec reads
// cfg.Approval.Mode before it consults the gate.
func TestApplyRunApproval(t *testing.T) {
	cases := []struct {
		configMode string
		flag       string
		want       string
	}{
		{"allow", runApprovalDeny, "deny"},
		{"deny", runApprovalAllow, "allow"},
		{"allow", runApprovalAskFail, "interactive"},
		{"deny", runApprovalDeny, "deny"},
		{"", runApprovalAllow, "allow"},
	}
	for _, tc := range cases {
		cfg := &config.Config{}
		cfg.Approval.Mode = tc.configMode
		got := applyRunApproval(runOptions{approval: tc.flag}, cfg)
		if got.Mode != tc.want {
			t.Fatalf("config %q flag %q: gate mode %q, want %q", tc.configMode, tc.flag, got.Mode, tc.want)
		}
		if cfg.Approval.Mode != tc.want {
			t.Fatalf("config %q flag %q: cfg.Approval.Mode = %q, want %q (the flag must win)", tc.configMode, tc.flag, cfg.Approval.Mode, tc.want)
		}
	}
}

// failingWriter fails every write, like stdout redirected to /dev/full.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

// TestRunStreamWriteFailure pins finding 5: a failed stream-json write is
// retained by the sink and the final emission reports its write error, so the
// command cannot exit 0 without delivering its output.
func TestRunStreamWriteFailure(t *testing.T) {
	sink := newRunSink(runOutputStreamJSON, failingWriter{}, &bytes.Buffer{})
	res := runOneTurn(context.Background(), fakeTurner{fn: scriptedTurn}, "sess-1", "prompt", sink)
	if err := sink.outputError(); err == nil {
		t.Fatal("stream write failure not recorded by the sink")
	}
	if err := emitRunOutput(runOutputStreamJSON, failingWriter{}, &bytes.Buffer{}, res); err == nil {
		t.Fatal("emitRunOutput with a failing writer = nil error")
	}
}

// TestRunUsageAggregatesCalls pins finding 6: the driver reports usage per
// model call, so the result sums tokens, cached tokens and cost instead of
// keeping the last call's numbers.
func TestRunUsageAggregatesCalls(t *testing.T) {
	res, _, _ := runScripted(t, runOutputJSON, context.Background(), func(_ context.Context, sessionID string, sink agentrun.EventSink) {
		sink.OnUsage(sessionID, 100, 10, 0, 0.01, 5)
		sink.OnUsage(sessionID, 200, 20, 0, 0.02, 7)
		sink.OnDone(sessionID)
	})
	if res.Usage.Tokens != 300 || res.Usage.Cached != 30 || res.Usage.BudgetPct != 7 {
		t.Fatalf("usage = %+v, want the calls summed (tokens 300, cached 30, latest budget 7)", res.Usage)
	}
	if math.Abs(res.CostUSD-0.03) > 1e-9 {
		t.Fatalf("cost = %v, want 0.03", res.CostUSD)
	}
}

// TestRunRootAgentFailureSetsError pins finding 7: the root run's failed
// agent_end (a FinOps budget block logs "budget block: ..." and never an
// "Error: " line) must drive stop_reason error and exit 1, while a failed
// tool call or child agent must not.
func TestRunRootAgentFailureSetsError(t *testing.T) {
	res, _, _ := runScripted(t, runOutputJSON, context.Background(), func(_ context.Context, sessionID string, sink agentrun.EventSink) {
		// A failed tool call is part of a successful turn.
		sink.OnGraphEvent(sessionID, interfaces.GraphEvent{
			Type: interfaces.GraphToolEnd, CallID: "c1", Tool: "system_exec", OK: false, Error: "denied",
		})
		// A failed delegated child is not the root run.
		sink.OnGraphEvent(sessionID, interfaces.GraphEvent{
			Type: interfaces.GraphAgentEnd, NodeID: "transfer:general_purpose:1", ParentID: "root",
			Status: interfaces.GraphStatusFailed, Error: "child failed",
		})
		// The root run failed (budget block path).
		sink.OnGraphEvent(sessionID, interfaces.GraphEvent{
			Type: interfaces.GraphAgentEnd, NodeID: "root", Status: interfaces.GraphStatusFailed,
			Error: "budget block: daily cap reached",
		})
		sink.OnDone(sessionID)
	})
	if res.StopReason != runStopError || res.exitCode() != 1 {
		t.Fatalf("result = %+v, want stop_reason error and exit 1", res)
	}
	if !strings.Contains(res.Error, "budget block") {
		t.Fatalf("error = %q, want the root failure", res.Error)
	}

	// Control: the same non-root failures without a root failure stay a success.
	res, _, _ = runScripted(t, runOutputJSON, context.Background(), func(_ context.Context, sessionID string, sink agentrun.EventSink) {
		sink.OnGraphEvent(sessionID, interfaces.GraphEvent{
			Type: interfaces.GraphToolEnd, CallID: "c1", Tool: "system_exec", OK: false, Error: "denied",
		})
		sink.OnGraphEvent(sessionID, interfaces.GraphEvent{
			Type: interfaces.GraphAgentEnd, NodeID: "transfer:general_purpose:1", ParentID: "root",
			Status: interfaces.GraphStatusFailed, Error: "child failed",
		})
		sink.OnStream(sessionID, "done anyway", "")
		sink.OnDone(sessionID)
	})
	if res.StopReason != runStopCompleted || res.exitCode() != 0 {
		t.Fatalf("control result = %+v, want completed with exit 0", res)
	}
}

// TestPrepareRunSession pins session persistence and --session resume
// against a real session store in a temp dir.
func TestPrepareRunSession(t *testing.T) {
	store, err := hakasesession.NewSessionStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewSessionStore: %v", err)
	}
	svc, err := hakasesession.NewSessionService(store)
	if err != nil {
		t.Fatalf("NewSessionService: %v", err)
	}

	id, err := prepareRunSession(svc, "", "first prompt")
	if err != nil {
		t.Fatalf("prepareRunSession (new): %v", err)
	}
	if id == "" {
		t.Fatal("new session id is empty")
	}
	sess, err := store.Load(id)
	if err != nil {
		t.Fatalf("load new session: %v", err)
	}
	if sess.Title != "first prompt" {
		t.Fatalf("title = %q, want the prompt", sess.Title)
	}
	if len(sess.Messages) != 1 || sess.Messages[0].Role != "user" || sess.Messages[0].Content != "first prompt" {
		t.Fatalf("messages = %+v, want one user turn", sess.Messages)
	}

	resumed, err := prepareRunSession(svc, id, "second prompt")
	if err != nil {
		t.Fatalf("prepareRunSession (resume): %v", err)
	}
	if resumed != id {
		t.Fatalf("resume returned session %q, want %q", resumed, id)
	}
	sess, err = store.Load(id)
	if err != nil {
		t.Fatalf("load resumed session: %v", err)
	}
	if len(sess.Messages) != 2 || sess.Messages[1].Content != "second prompt" {
		t.Fatalf("messages after resume = %+v, want two user turns", sess.Messages)
	}

	_, err = prepareRunSession(svc, "does-not-exist", "third")
	if err == nil || runErrorCode(err) != 2 {
		t.Fatalf("unknown session err = %v (code %d), want a usage error", err, runErrorCode(err))
	}
}

func TestTitleFromPrompt(t *testing.T) {
	if got := titleFromPrompt("short"); got != "short" {
		t.Fatalf("title = %q", got)
	}
	long := strings.Repeat("x", runTitleRunes+10)
	if got := titleFromPrompt(long); got != strings.Repeat("x", runTitleRunes)+"..." {
		t.Fatalf("title = %q, want the 60-rune cap", got)
	}
	// Rune-safe: multi-byte prompts are cut on a rune boundary.
	if got := titleFromPrompt(strings.Repeat("é", runTitleRunes+1)); len([]rune(got)) != runTitleRunes+3 {
		t.Fatalf("title rune length = %d", len([]rune(got)))
	}
}

// scriptedModel replays canned LLM responses per GenerateContent call (the
// last script repeats) - the package's fake-provider pattern, standing in
// for a real provider over the network.
type scriptedModel struct {
	mu      sync.Mutex
	calls   int
	scripts [][]*model.LLMResponse
}

func (m *scriptedModel) Name() string { return "scripted" }

func (m *scriptedModel) Capabilities() model.Capabilities { return model.Capabilities{} }

func (m *scriptedModel) GenerateContent(_ context.Context, _ *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	m.mu.Lock()
	m.calls++
	idx := m.calls - 1
	if idx >= len(m.scripts) {
		idx = len(m.scripts) - 1
	}
	batch := m.scripts[idx]
	m.mu.Unlock()
	return func(yield func(*model.LLMResponse, error) bool) {
		for _, r := range batch {
			if !yield(r, nil) {
				return
			}
		}
	}
}

func modelText(text string) *model.LLMResponse {
	return &model.LLMResponse{Content: genai.NewContentFromText(text, genai.RoleModel)}
}

func modelCall(name, callID string, args map[string]any) *model.LLMResponse {
	return &model.LLMResponse{Content: &genai.Content{
		Role: genai.RoleModel,
		Parts: []*genai.Part{{
			FunctionCall: &genai.FunctionCall{ID: callID, Name: name, Args: args},
		}},
	}}
}

type echoIn struct {
	Text string `json:"text"`
}

type echoOut struct {
	Echo string `json:"echo"`
}

// newScriptedRunner builds a real ADK runner over the given model with one
// function tool; execs counts tool executions.
func newScriptedRunner(t *testing.T, m model.LLM, execs *atomic.Int64) *runner.Runner {
	t.Helper()
	echo, err := functiontool.New(functiontool.Config{
		Name:        "echo",
		Description: "echo the input text",
	}, func(_ adkagent.Context, in echoIn) (echoOut, error) {
		execs.Add(1)
		return echoOut{Echo: in.Text}, nil
	})
	if err != nil {
		t.Fatalf("functiontool.New: %v", err)
	}
	agt, err := llmagent.New(llmagent.Config{
		Name:  "orchestrator",
		Model: m,
		Tools: []tool.Tool{echo},
	})
	if err != nil {
		t.Fatalf("llmagent.New: %v", err)
	}
	r, err := runner.New(runner.Config{
		AppName:           "run-test",
		Agent:             agt,
		SessionService:    adksession.InMemoryService(),
		AutoCreateSession: true,
	})
	if err != nil {
		t.Fatalf("runner.New: %v", err)
	}
	return r
}

// TestRunTurnEndToEnd drives one turn through the real agentrun.Driver and
// the scripted provider, pinning streaming, tool execution, and persistence.
func TestRunTurnEndToEnd(t *testing.T) {
	isolateHome(t)
	var execs atomic.Int64
	m := &scriptedModel{scripts: [][]*model.LLMResponse{
		{modelCall("echo", "call-1", map[string]any{"text": "hi"})},
		{modelText("echoed: hi")},
	}}
	r := newScriptedRunner(t, m, &execs)

	store, err := hakasesession.NewSessionStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewSessionStore: %v", err)
	}
	svc, err := hakasesession.NewSessionService(store)
	if err != nil {
		t.Fatalf("NewSessionService: %v", err)
	}
	sessionID, err := prepareRunSession(svc, "", "please echo hi")
	if err != nil {
		t.Fatalf("prepareRunSession: %v", err)
	}

	var out, errOut bytes.Buffer
	sink := newRunSink(runOutputText, &out, &errOut)
	res := runOneTurn(context.Background(), agentrun.NewForTransport(r, svc, "cli"), sessionID, "please echo hi", sink)

	if res.StopReason != runStopCompleted || res.exitCode() != 0 {
		t.Fatalf("result = %+v", res)
	}
	if !strings.Contains(res.Reply, "echoed: hi") {
		t.Fatalf("reply = %q, want the model answer", res.Reply)
	}
	if !strings.Contains(out.String(), "echoed: hi") {
		t.Fatalf("stdout = %q, want the streamed answer", out.String())
	}
	if got := execs.Load(); got != 1 {
		t.Fatalf("tool executions = %d, want 1", got)
	}
	if len(res.ToolCalls) != 1 || res.ToolCalls[0].Name != "echo" || !res.ToolCalls[0].OK {
		t.Fatalf("tool calls = %+v", res.ToolCalls)
	}

	// The answer is persisted to the session, so a later --session resume
	// sees the whole conversation.
	sess, err := store.Load(sessionID)
	if err != nil {
		t.Fatalf("load session: %v", err)
	}
	var roles []string
	for _, msg := range sess.Messages {
		roles = append(roles, msg.Role)
	}
	if strings.Join(roles, ",") != "user,agent" {
		t.Fatalf("persisted roles = %v, want [user agent]", roles)
	}
	if !strings.Contains(sess.Messages[1].Content, "echoed: hi") {
		t.Fatalf("persisted answer = %q", sess.Messages[1].Content)
	}
}

// repairModel fails its first failCalls GenerateContent calls with a
// malformed tool-call error (the shape the OpenAI adapter produces), then
// answers with text. It pins the MaxLLMCalls accounting across repair
// re-entries of the driver loop.
type repairModel struct {
	mu        sync.Mutex
	calls     int
	failCalls int
}

func (m *repairModel) Name() string { return "repair" }

func (m *repairModel) Capabilities() model.Capabilities { return model.Capabilities{} }

func (m *repairModel) GenerateContent(_ context.Context, _ *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	m.mu.Lock()
	m.calls++
	call := m.calls
	m.mu.Unlock()
	return func(yield func(*model.LLMResponse, error) bool) {
		if call <= m.failCalls {
			yield(nil, errors.New("openai: parse function call args: unexpected end of JSON"))
			return
		}
		yield(modelText("recovered"), nil)
	}
}

// TestRunRepairSharesTurnBudget pins finding 8: the MaxLLMCalls budget spans
// the logical turn, so repair re-entries cannot reset it.
func TestRunRepairSharesTurnBudget(t *testing.T) {
	run := func(t *testing.T, maxCalls, failCalls int) runResult {
		t.Helper()
		isolateHome(t)
		var execs atomic.Int64
		r := newScriptedRunner(t, &repairModel{failCalls: failCalls}, &execs)
		store, err := hakasesession.NewSessionStore(t.TempDir())
		if err != nil {
			t.Fatalf("NewSessionStore: %v", err)
		}
		svc, err := hakasesession.NewSessionService(store)
		if err != nil {
			t.Fatalf("NewSessionService: %v", err)
		}
		sessionID, err := prepareRunSession(svc, "", "repair")
		if err != nil {
			t.Fatalf("prepareRunSession: %v", err)
		}
		driver := agentrun.NewForTransport(r, svc, "cli")
		driver.MaxLLMCalls = maxCalls
		sink := newRunSink(runOutputJSON, &bytes.Buffer{}, &bytes.Buffer{})
		return runOneTurn(context.Background(), driver, sessionID, "repair", sink)
	}

	// Two calls of budget: the first failed call leaves one, the second
	// exhausts it, so the second repair is refused and the turn errors.
	res := run(t, 2, 5)
	if res.StopReason != runStopError {
		t.Fatalf("stop reason = %q, want error when the turn budget is exhausted (result %+v)", res.StopReason, res)
	}
	if !strings.Contains(res.Error, "parse function call args") {
		t.Fatalf("error = %q, want the provider parse error", res.Error)
	}

	// Ample budget: the repair still happens and the run recovers.
	res = run(t, 10, 2)
	if res.StopReason != runStopCompleted || res.Reply != "recovered" {
		t.Fatalf("ample budget result = %+v, want the repaired answer", res)
	}
}

// TestRunTurnMaxLLMCalls pins the --max-turns cap: a model that keeps asking
// for tool calls ends the turn with an error instead of looping forever.
func TestRunTurnMaxLLMCalls(t *testing.T) {
	isolateHome(t)
	var execs atomic.Int64
	m := &scriptedModel{scripts: [][]*model.LLMResponse{
		{modelCall("echo", "call-1", map[string]any{"text": "again"})},
	}}
	r := newScriptedRunner(t, m, &execs)

	store, err := hakasesession.NewSessionStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewSessionStore: %v", err)
	}
	svc, err := hakasesession.NewSessionService(store)
	if err != nil {
		t.Fatalf("NewSessionService: %v", err)
	}
	sessionID, err := prepareRunSession(svc, "", "loop")
	if err != nil {
		t.Fatalf("prepareRunSession: %v", err)
	}

	driver := agentrun.NewForTransport(r, svc, "cli")
	driver.MaxLLMCalls = 2
	sink := newRunSink(runOutputText, &bytes.Buffer{}, &bytes.Buffer{})
	res := runOneTurn(context.Background(), driver, sessionID, "loop", sink)

	if res.StopReason != runStopError {
		t.Fatalf("stop reason = %q, want %q (result %+v)", res.StopReason, runStopError, res)
	}
	if !strings.Contains(res.Error, "llm calls") {
		t.Fatalf("error = %q, want the LLM-call limit message", res.Error)
	}
	if res.exitCode() != 1 {
		t.Fatalf("exit code = %d, want 1", res.exitCode())
	}
}
