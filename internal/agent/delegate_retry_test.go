package agent

import (
	"context"
	"errors"
	"iter"
	"strings"
	"sync"
	"testing"

	"amurru/hakase/internal/config"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

// stubDelegateRetrySleep replaces the delegate transient backoff with a
// recording no-op sleeper so tests never sleep for real.
func stubDelegateRetrySleep(t *testing.T) *[]int {
	t.Helper()
	waits := []int{}
	old := delegateRetrySleep
	delegateRetrySleep = func(ctx context.Context, attempt int) error {
		waits = append(waits, attempt)
		return nil
	}
	t.Cleanup(func() { delegateRetrySleep = old })
	return &waits
}

func modelRequestText(req *model.LLMRequest) string {
	if req == nil {
		return ""
	}
	var b strings.Builder
	for _, c := range req.Contents {
		if c == nil {
			continue
		}
		for _, p := range c.Parts {
			if p != nil && p.Text != "" {
				b.WriteString(p.Text)
				b.WriteString("\n")
			}
		}
	}
	return b.String()
}

// partialErrorModel yields an optional partial model response followed by an
// error on a call, or a final text response. Each GenerateContent consumes one
// queued entry.
type partialErrorModel struct {
	mu       sync.Mutex
	entries  []partialErrorEntry
	requests []*model.LLMRequest
}

type partialErrorEntry struct {
	partial string
	err     error
	text    string
}

func (m *partialErrorModel) Name() string                     { return "partial_error_mock" }
func (m *partialErrorModel) Capabilities() model.Capabilities { return model.Capabilities{} }

func (m *partialErrorModel) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	m.mu.Lock()
	m.requests = append(m.requests, req)
	var e partialErrorEntry
	if len(m.entries) > 0 {
		e = m.entries[0]
		m.entries = m.entries[1:]
	} else {
		e = partialErrorEntry{err: errors.New("partial_error_mock: no queued response")}
	}
	m.mu.Unlock()
	return func(yield func(*model.LLMResponse, error) bool) {
		if e.partial != "" {
			resp := &model.LLMResponse{
				Content: genai.NewContentFromText(e.partial, genai.RoleModel),
				Partial: true,
			}
			if !yield(resp, nil) {
				return
			}
		}
		if e.err != nil {
			yield(nil, e.err)
			return
		}
		yield(&model.LLMResponse{Content: genai.NewContentFromText(e.text, genai.RoleModel)}, nil)
	}
}

func TestDelegateRunStateActionCounters(t *testing.T) {
	reporter := newDelegationReporter("task-counters", "tester", "", "")
	st := &delegateRunState{reporter: reporter, agentLabel: "tester", guard: GuardDefaults(config.LoopGuardConfig{}), touch: func() {}}
	if st.toolCallCountGet() != 0 || st.responseCountGet() != 0 {
		t.Fatal("fresh state counts must be zero")
	}
	if !st.noToolCallsSince(0) || !st.noResponsesSince(0) {
		t.Fatal("fresh state should report no actions since 0")
	}
	bt := st.beforeTool()
	if _, err := bt(&cbCtx{id: "c1"}, fakeTool{name: "read_file"}, map[string]any{"path": "/tmp/x"}); err != nil {
		t.Fatalf("beforeTool: %v", err)
	}
	if st.toolCallCountGet() != 1 || st.noToolCallsSince(0) {
		t.Errorf("tool call count = %d, noToolCallsSince(0)=%v, want 1/false", st.toolCallCountGet(), st.noToolCallsSince(0))
	}
	am := st.afterModel()
	partial := &model.LLMResponse{Content: genai.NewContentFromText("partial", genai.RoleModel), Partial: true}
	if _, err := am(&cbCtx{}, partial, nil); err != nil {
		t.Fatalf("afterModel partial: %v", err)
	}
	if st.responseCountGet() != 1 || st.noResponsesSince(0) {
		t.Errorf("response count = %d, noResponsesSince(0)=%v, want 1/false", st.responseCountGet(), st.noResponsesSince(0))
	}
	// Counters are cumulative across attempts and never reset.
	if _, err := bt(&cbCtx{id: "c2"}, fakeTool{name: "web_search"}, map[string]any{"q": "x"}); err != nil {
		t.Fatalf("beforeTool second: %v", err)
	}
	whole := &model.LLMResponse{Content: genai.NewContentFromText("whole", genai.RoleModel)}
	if _, err := am(&cbCtx{}, whole, nil); err != nil {
		t.Fatalf("afterModel whole: %v", err)
	}
	if st.toolCallCountGet() != 2 || st.responseCountGet() != 2 {
		t.Errorf("cumulative counts = tools %d responses %d, want 2/2", st.toolCallCountGet(), st.responseCountGet())
	}
}

func TestDelegateTransientRerunZeroActionSucceeds(t *testing.T) {
	waits := stubDelegateRetrySleep(t)
	mdl := &delegMockModel{entries: []delegMockEntry{
		{err: errors.New("rate limit exceeded")},
		{text: "recovered ok"},
	}}
	saved := deps
	deps = &Deps{Model: mdl}
	t.Cleanup(func() { deps = saved })

	goal := "transient retry probe"
	clearDelegCache(t, normalizeDelegationGoal(goal))

	res, err := delegateTaskHandler(newDelegRunCtx("task-transient-retry"), DelegateTaskArgs{Goal: goal, Context: "context-marker"})
	if err != nil {
		t.Fatalf("delegateTaskHandler transport error: %v", err)
	}
	if res.Status != "completed" {
		t.Errorf("Status = %q, want completed (error: %q)", res.Status, res.Error)
	}
	if res.Summary != "recovered ok" {
		t.Errorf("Summary = %q, want recovered ok", res.Summary)
	}
	if len(*waits) != 1 || (*waits)[0] != 1 {
		t.Errorf("delegate sleeps = %v, want [1]", *waits)
	}
	if len(mdl.requests) != 2 {
		t.Fatalf("model requests = %d, want 2 (initial + transient rerun)", len(mdl.requests))
	}
	rerunText := modelRequestText(mdl.requests[1])
	if !strings.Contains(rerunText, goal) || !strings.Contains(rerunText, "context-marker") {
		t.Errorf("rerun request missing original goal/context: %q", rerunText)
	}
	if strings.Contains(rerunText, "malformed") || strings.Contains(rerunText, "<tool_call>") {
		t.Errorf("rerun request carried stale repair note: %q", rerunText)
	}
}

func TestDelegateTransientPersistentCappedAtOneRetry(t *testing.T) {
	waits := stubDelegateRetrySleep(t)
	mdl := &delegMockModel{entries: []delegMockEntry{
		{err: errors.New("temporarily unavailable")},
		{err: errors.New("temporarily unavailable")},
		{text: "must not run"},
	}}
	saved := deps
	deps = &Deps{Model: mdl}
	t.Cleanup(func() { deps = saved })

	goal := "persistent transient probe"
	clearDelegCache(t, normalizeDelegationGoal(goal))

	res, err := delegateTaskHandler(newDelegRunCtx("task-transient-persist"), DelegateTaskArgs{Goal: goal})
	if err != nil {
		t.Fatalf("delegateTaskHandler transport error: %v", err)
	}
	if res.Status != "failed" {
		t.Errorf("Status = %q, want failed", res.Status)
	}
	if !strings.Contains(res.Error, "temporarily unavailable") {
		t.Errorf("Error = %q, want final transient error", res.Error)
	}
	if len(mdl.requests) != 2 {
		t.Errorf("model requests = %d, want 2 (initial + one bounded rerun)", len(mdl.requests))
	}
	if len(*waits) != 1 || (*waits)[0] != 1 {
		t.Errorf("delegate sleeps = %v, want [1]", *waits)
	}
}

// Combined repair (2) + transient (1) rerun cap: at most 3 reruns / 4
// sub-agent runs, repair branches take precedence, and the transient rerun
// uses the fresh original request rather than a stale repair note.
func TestDelegateCombinedRerunCapAndOriginalRequestRestore(t *testing.T) {
	waits := stubDelegateRetrySleep(t)
	mdl := &delegMockModel{entries: []delegMockEntry{
		{err: errors.New("openai: parse function call args: unexpected newline")},
		{text: "pseudo </tool_call> reply"},
		{err: errors.New("rate limit exceeded")},
		{text: "final recovered"},
	}}
	saved := deps
	deps = &Deps{Model: mdl}
	t.Cleanup(func() { deps = saved })

	goal := "combined repair transient probe"
	ctxMarker := "fresh-context-marker"
	clearDelegCache(t, normalizeDelegationGoal(goal))

	res, err := delegateTaskHandler(newDelegRunCtx("task-combined-reruns"), DelegateTaskArgs{Goal: goal, Context: ctxMarker})
	if err != nil {
		t.Fatalf("delegateTaskHandler transport error: %v", err)
	}
	if res.Status != "completed" || !strings.Contains(res.Summary, "final recovered") {
		t.Fatalf("result = %+v, want completed containing final recovered", res)
	}
	if len(mdl.requests) != 4 {
		t.Fatalf("model requests = %d, want 4 (1 initial + 2 repairs + 1 transient rerun)", len(mdl.requests))
	}
	if len(*waits) != 1 || (*waits)[0] != 1 {
		t.Errorf("delegate sleeps = %v, want only transient rerun [1]", *waits)
	}
	finalText := modelRequestText(mdl.requests[3])
	if !strings.Contains(finalText, goal) || !strings.Contains(finalText, ctxMarker) {
		t.Errorf("transient rerun request missing original goal/context: %q", finalText)
	}
	if strings.Contains(finalText, "malformed") || strings.Contains(finalText, "<tool_call>") || strings.Contains(finalText, "Your previous") {
		t.Errorf("transient rerun request carried a stale repair note: %q", finalText)
	}
}

func TestDelegateTransientRerunBlockedByToolCall(t *testing.T) {
	waits := stubDelegateRetrySleep(t)
	mdl := &delegMockModel{entries: []delegMockEntry{
		{call: &genai.FunctionCall{Name: "read_file", Args: map[string]any{"path": "missing-file-for-retry-test"}}},
		{err: errors.New("rate limit exceeded")},
		{text: "must not run after tool action"},
	}}
	saved := deps
	deps = &Deps{Model: mdl}
	t.Cleanup(func() { deps = saved })

	goal := "tool action blocks transient rerun probe"
	clearDelegCache(t, normalizeDelegationGoal(goal))

	res, err := delegateTaskHandler(newDelegRunCtx("task-tool-block"), DelegateTaskArgs{Goal: goal})
	if err != nil {
		t.Fatalf("delegateTaskHandler transport error: %v", err)
	}
	if res.Status != "failed" {
		t.Errorf("Status = %q, want failed", res.Status)
	}
	if !strings.Contains(res.Error, "rate limit exceeded") {
		t.Errorf("Error = %q, want transient error", res.Error)
	}
	if len(mdl.requests) != 2 {
		t.Errorf("model requests = %d, want 2 (tool call + failed turn, no rerun)", len(mdl.requests))
	}
	if len(*waits) != 0 {
		t.Errorf("delegate sleeps = %v, want none when a tool call happened", *waits)
	}
}

// A partial model response in the failed attempt blocks the transient rerun
// even though no tool call happened.
func TestDelegateTransientRerunBlockedByResponse(t *testing.T) {
	waits := stubDelegateRetrySleep(t)
	mdl := &partialErrorModel{entries: []partialErrorEntry{
		{partial: "partial answer", err: errors.New("connection reset by peer")},
		{text: "must not run after response"},
	}}
	saved := deps
	deps = &Deps{Model: mdl}
	t.Cleanup(func() { deps = saved })

	goal := "response blocks transient rerun probe"
	clearDelegCache(t, normalizeDelegationGoal(goal))

	res, err := delegateTaskHandler(newDelegRunCtx("task-response-block"), DelegateTaskArgs{Goal: goal})
	if err != nil {
		t.Fatalf("delegateTaskHandler transport error: %v", err)
	}
	if res.Status != "failed" {
		t.Errorf("Status = %q, want failed", res.Status)
	}
	if len(mdl.requests) != 1 {
		t.Errorf("model requests = %d, want 1 (no rerun after model response)", len(mdl.requests))
	}
	if len(*waits) != 0 {
		t.Errorf("delegate sleeps = %v, want none when a response was yielded", *waits)
	}
}

// Cancellation during the transient backoff aborts the rerun: no additional
// sub-agent run occurs.
func TestDelegateTransientRerunCanceledDuringBackoff(t *testing.T) {
	waits := []int{}
	old := delegateRetrySleep
	delegateRetrySleep = func(ctx context.Context, attempt int) error {
		waits = append(waits, attempt)
		return context.Canceled
	}
	t.Cleanup(func() { delegateRetrySleep = old })

	mdl := &delegMockModel{entries: []delegMockEntry{
		{err: errors.New("rate limit exceeded")},
		{text: "must not run after canceled backoff"},
	}}
	saved := deps
	deps = &Deps{Model: mdl}
	t.Cleanup(func() { deps = saved })

	goal := "canceled backoff probe"
	clearDelegCache(t, normalizeDelegationGoal(goal))

	res, err := delegateTaskHandler(newDelegRunCtx("task-backoff-cancel"), DelegateTaskArgs{Goal: goal})
	if err != nil {
		t.Fatalf("delegateTaskHandler transport error: %v", err)
	}
	if res.Status != "failed" {
		t.Errorf("Status = %q, want failed", res.Status)
	}
	if !strings.Contains(res.Error, "context canceled") {
		t.Errorf("Error = %q, want backoff cancellation error preserved", res.Error)
	}
	if len(mdl.requests) != 1 {
		t.Errorf("model requests = %d, want 1 (no rerun after canceled backoff)", len(mdl.requests))
	}
	if len(waits) != 1 {
		t.Errorf("delegate sleeps = %v, want [1]", waits)
	}
}

// Parent context cancellation before the call blocks the rerun.
func TestDelegateTransientRerunBlockedByCanceledContext(t *testing.T) {
	waits := stubDelegateRetrySleep(t)
	mdl := &delegMockModel{entries: []delegMockEntry{
		{err: errors.New("rate limit exceeded")},
		{text: "must not run on canceled context"},
	}}
	saved := deps
	deps = &Deps{Model: mdl}
	t.Cleanup(func() { deps = saved })

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	runCtx := &delegRunCtx{
		StrictContextMock: agent.NewStrictContextMock(ctx),
		taskID:            "task-ctx-cancel",
	}
	goal := "canceled context probe"
	clearDelegCache(t, normalizeDelegationGoal(goal))

	res, err := delegateTaskHandler(runCtx, DelegateTaskArgs{Goal: goal})
	if err != nil {
		t.Fatalf("delegateTaskHandler transport error: %v", err)
	}
	if res.Status != "failed" {
		t.Errorf("Status = %q, want failed", res.Status)
	}
	if len(mdl.requests) != 0 {
		t.Errorf("model requests = %d, want 0 (canceled before start)", len(mdl.requests))
	}
	if len(*waits) != 0 {
		t.Errorf("delegate sleeps = %v, want none for canceled context", *waits)
	}
}

// A model turn that cancels its context while returning a transient error
// blocks the rerun because runCtx.Err() != nil.
type cancelThenTransientModel struct {
	cancel  context.CancelFunc
	entries []delegMockEntry
	calls   int
}

func (m *cancelThenTransientModel) Name() string                     { return "cancel_then_transient" }
func (m *cancelThenTransientModel) Capabilities() model.Capabilities { return model.Capabilities{} }

func (m *cancelThenTransientModel) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	m.calls++
	var e delegMockEntry
	if len(m.entries) > 0 {
		e = m.entries[0]
		m.entries = m.entries[1:]
	} else {
		e = delegMockEntry{err: errors.New("no queued entries")}
	}
	if e.err != nil && m.cancel != nil {
		m.cancel()
		return func(yield func(*model.LLMResponse, error) bool) {
			yield(nil, e.err)
		}
	}
	if e.err != nil {
		return func(yield func(*model.LLMResponse, error) bool) {
			yield(nil, e.err)
		}
	}
	return func(yield func(*model.LLMResponse, error) bool) {
		yield(&model.LLMResponse{Content: genai.NewContentFromText(e.text, genai.RoleModel)}, nil)
	}
}

func TestDelegateTransientRerunBlockedByCanceledRunCtx(t *testing.T) {
	waits := stubDelegateRetrySleep(t)
	parent, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	mdl := &cancelThenTransientModel{
		cancel:  cancel,
		entries: []delegMockEntry{{err: errors.New("rate limit exceeded")}, {text: "must not run"}},
	}
	saved := deps
	deps = &Deps{Model: mdl}
	t.Cleanup(func() { deps = saved })

	runCtx := &delegRunCtx{
		StrictContextMock: agent.NewStrictContextMock(parent),
		taskID:            "task-runctx-cancel",
	}
	goal := "runCtx canceled probe"
	clearDelegCache(t, normalizeDelegationGoal(goal))

	res, err := delegateTaskHandler(runCtx, DelegateTaskArgs{Goal: goal})
	if err != nil {
		t.Fatalf("delegateTaskHandler transport error: %v", err)
	}
	if res.Status != "failed" {
		t.Errorf("Status = %q, want failed", res.Status)
	}
	if mdl.calls != 1 {
		t.Errorf("model calls = %d, want 1 (canceled runCtx blocks rerun)", mdl.calls)
	}
	if len(*waits) != 0 {
		t.Errorf("delegate sleeps = %v, want none", *waits)
	}
}

// A guard abort sets abortReason even when the surfaced error text is
// transient-classified (here via the agent label token "server_error"): the
// abortReason gate must block the transient rerun and backoff.
func TestDelegateTransientRerunBlockedByGuardAbort(t *testing.T) {
	waits := stubDelegateRetrySleep(t)
	mdl := &delegMockModel{entries: []delegMockEntry{
		{chunks: []string{"same line", "same line", "same line"}},
		{text: "must not run after guard abort"},
	}}
	saved := deps
	deps = &Deps{Model: mdl, LoopGuard: config.LoopGuardConfig{RepetitionLimit: 2}}
	t.Cleanup(func() { deps = saved })

	goal := "guard abort blocks transient rerun probe"
	clearDelegCache(t, normalizeDelegationGoal(goal))

	res, err := delegateTaskHandler(newDelegRunCtx("task-guard-abort-transient"), DelegateTaskArgs{
		Goal:      goal,
		AgentName: "server_error",
	})
	if err != nil {
		t.Fatalf("delegateTaskHandler transport error: %v", err)
	}
	if res.Status != "failed" {
		t.Errorf("Status = %q, want failed", res.Status)
	}
	if !strings.Contains(res.Error, "aborted") || !strings.Contains(res.Error, "repetition_loop") {
		t.Errorf("Error = %q, want guard abort with repetition_loop", res.Error)
	}
	if !IsTransientProviderError(errors.New(res.Error)) {
		t.Fatalf("test setup broken: abort error %q is not transient-classified", res.Error)
	}
	if len(mdl.requests) != 1 {
		t.Errorf("model requests = %d, want 1 (guard abort blocks transient rerun)", len(mdl.requests))
	}
	if len(*waits) != 0 {
		t.Errorf("delegate sleeps = %v, want none after guard abort", *waits)
	}
}

// The repair branch stays precedence over the transient branch: a parse error
// that would otherwise look eligible never consumes the transient rerun or
// sleeps.
func TestDelegateParseErrorRepairNotTransient(t *testing.T) {
	waits := stubDelegateRetrySleep(t)
	mdl := &delegMockModel{entries: []delegMockEntry{
		{err: errors.New("openai: parse function call args: unexpected newline")},
		{err: errors.New("openai: parse function call args: still malformed")},
		{err: errors.New("openai: parse function call args: still malformed after cap")},
	}}
	saved := deps
	deps = &Deps{Model: mdl}
	t.Cleanup(func() { deps = saved })

	goal := "parse repair cap probe"
	clearDelegCache(t, normalizeDelegationGoal(goal))

	res, err := delegateTaskHandler(newDelegRunCtx("task-parse-cap"), DelegateTaskArgs{Goal: goal})
	if err != nil {
		t.Fatalf("delegateTaskHandler transport error: %v", err)
	}
	if res.Status != "failed" {
		t.Errorf("Status = %q, want failed", res.Status)
	}
	if len(mdl.requests) != 3 {
		t.Errorf("model requests = %d, want 3 (initial + 2 repair attempts)", len(mdl.requests))
	}
	if len(*waits) != 0 {
		t.Errorf("delegate sleeps = %v, want none for parse errors", *waits)
	}
}
