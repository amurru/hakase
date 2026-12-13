package context

import (
	"amurru/hakase/internal/session"
	gocontext "context"
	"iter"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

func TestBuildSummarizePromptHasNineSections(t *testing.T) {
	msgs := []session.Message{
		{Role: "user", Content: "q1", InContext: true, Kind: session.MessageKindText},
		{Role: "agent", Content: "a1", InContext: true, Kind: session.MessageKindText},
	}
	prompt, err := buildSummarizePrompt(msgs, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, section := range []string{
		"1. PRIMARY INTENT",
		"2. KEY DECISIONS",
		"3. FILES/ARTIFACTS",
		"4. ERRORS/FIXES",
		"5. APPROACHES",
		"6. USER MESSAGES",
		"7. PENDING TASKS",
		"8. CURRENT WORK",
		"9. NEXT STEP",
	} {
		if !strings.Contains(prompt, section) {
			t.Fatalf("prompt missing section %q", section)
		}
	}
	if !strings.Contains(prompt, "USER: q1") {
		t.Fatalf("prompt missing transcript user message")
	}
	if !strings.Contains(prompt, "AGENT: a1") {
		t.Fatalf("prompt missing transcript agent message")
	}
}

func TestBuildSummarizePromptSkipsToolTranscripts(t *testing.T) {
	msgs := []session.Message{
		{Role: "agent", Content: "tool call data", InContext: true, Kind: session.MessageKindToolCall},
		{Role: "agent", Content: "huge tool output", InContext: true, Kind: session.MessageKindToolResult},
		{Role: "user", Content: "keep me", InContext: true, Kind: session.MessageKindText},
	}
	prompt, err := buildSummarizePrompt(msgs, "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(prompt, "huge tool output") {
		t.Fatalf("tool output leaked into summary prompt")
	}
	if !strings.Contains(prompt, "keep me") {
		t.Fatalf("text message missing from summary prompt")
	}
}

func TestBuildSummarizePromptIncludesRunningSummary(t *testing.T) {
	msgs := []session.Message{
		{Role: "agent", Content: "OLD RUNNING SUMMARY", InContext: true, Kind: session.MessageKindSummary},
		{Role: "user", Content: "new question", InContext: true, Kind: session.MessageKindText},
	}
	prompt, err := buildSummarizePrompt(msgs, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, "OLD RUNNING SUMMARY") {
		t.Fatalf("running summary must be merged into the prompt")
	}
	if !strings.Contains(prompt, "[previous summary]") {
		t.Fatalf("running summary marker missing")
	}
}

func TestBuildSummarizePromptCapsAtTail(t *testing.T) {
	// Many messages each over the cap: only the tail must survive.
	var msgs []session.Message
	for i := 0; i < 30; i++ {
		msgs = append(msgs, session.Message{
			Role: "user", Content: strings.Repeat("x", 10000), InContext: true, Kind: session.MessageKindText,
		})
	}
	// Make the last message distinct so we can check the tail is kept.
	msgs[len(msgs)-1].Content = "TAIL MARKER"

	prompt, err := buildSummarizePrompt(msgs, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, "TAIL MARKER") {
		t.Fatalf("tail message must be kept in the prompt")
	}
	if len(prompt) > 90000 {
		t.Fatalf("prompt too large: %d chars", len(prompt))
	}
}

func TestBuildSummarizePromptIncludesFocusInstruction(t *testing.T) {
	msgs := []session.Message{
		{Role: "user", Content: "q1", InContext: true, Kind: session.MessageKindText},
		{Role: "agent", Content: "a1", InContext: true, Kind: session.MessageKindText},
	}
	prompt, err := buildSummarizePrompt(msgs, "prioritize the auth flow")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, "ADDITIONAL FOCUS: prioritize the auth flow") {
		t.Fatalf("focus instruction missing from summary prompt")
	}
	// Empty focus must not add the marker.
	if p, err := buildSummarizePrompt(msgs, "   "); err != nil || strings.Contains(p, "ADDITIONAL FOCUS") {
		t.Fatalf("blank focus must not add the marker")
	}
}

func TestBuildSummarizePromptPinBudget(t *testing.T) {
	for _, tc := range []struct {
		name       string
		transcript string
		pins       []string
		overflow   bool
	}{
		{"exact fit", strings.Repeat("x", 59988), []string{"p"}, false},
		{"one byte over", strings.Repeat("x", 59989), []string{"p"}, true},
		{"cumulative pins", strings.Repeat("x", 59988), []string{"p", "q"}, true},
		{"duplicate pins", strings.Repeat("x", 59988), []string{"p", " p "}, false},
		{"oversized pin", "", []string{strings.Repeat("p", 60000)}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msgs := []session.Message{
				{Role: "user", Content: strings.Repeat("old", 30000), InContext: true},
				{Role: "user", Content: tc.transcript, InContext: true},
			}
			for _, pin := range tc.pins {
				// Pins outside the active transcript must still be considered.
				msgs = append(msgs, session.Message{Content: pin, Kind: session.MessageKindDurablePin})
			}
			prompt, err := buildSummarizePrompt(msgs, "")
			if tc.overflow {
				if err == nil || !strings.Contains(err.Error(), "durable pins exceed") || prompt != "" {
					t.Fatalf("expected explicit pin overflow without a partial prompt; err = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if strings.Count(prompt, "- p\n") != 1 {
				t.Fatal("pin must appear exactly once")
			}
			if strings.Contains(prompt, "oldold") || !strings.Contains(prompt, "USER: "+tc.transcript) {
				t.Fatal("expected capped transcript tail")
			}
		})
	}
}

func TestRunSummarizePinOverflowPreservesPins(t *testing.T) {
	b, svc := newTestBuilder(t)
	content := "[PIN] " + strings.Repeat("p", 60000)
	if err := svc.RecordUsage("user", content, "", 15000); err != nil {
		t.Fatal(err)
	}
	id := svc.ActiveSessionID()
	if err := b.runSummarize(id, ""); err == nil || !strings.Contains(err.Error(), "durable pins exceed") {
		t.Fatalf("expected pin overflow before model call, got %v", err)
	}
	b.fallbackCompaction(id)
	msgs, err := svc.GetMessages(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Content != content || !msgs[0].InContext {
		t.Fatal("fallback must preserve the durable pin in context")
	}
}

// gateLLM is a model.LLM double whose GenerateContent blocks until
// releaseAll is called. It gives the async summarizer a synchronization
// point: while the call is blocked the in-flight marker cannot be cleared,
// so assertions on it never race the worker goroutine. calls counts
// invocations so a dedup regression (a second worker) stays observable.
type gateLLM struct {
	started     chan struct{}
	release     chan struct{}
	startOnce   sync.Once
	releaseOnce sync.Once
	calls       atomic.Int32
}

func newGateLLM() *gateLLM {
	return &gateLLM{started: make(chan struct{}), release: make(chan struct{})}
}

func (m *gateLLM) Name() string { return "gate-test-llm" }

func (m *gateLLM) Capabilities() model.Capabilities { return model.Capabilities{} }

func (m *gateLLM) releaseAll() { m.releaseOnce.Do(func() { close(m.release) }) }

func (m *gateLLM) GenerateContent(ctx gocontext.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	m.calls.Add(1)
	return func(yield func(*model.LLMResponse, error) bool) {
		m.startOnce.Do(func() { close(m.started) })
		select {
		case <-m.release:
		case <-ctx.Done():
			yield(nil, ctx.Err())
			return
		}
		yield(&model.LLMResponse{Content: genai.NewContentFromText("summary text", genai.RoleModel)}, nil)
	}
}

// waitSummarizeCleared waits until no summarization is in flight for id,
// reporting whether it cleared before the deadline.
func waitSummarizeCleared(id string) bool {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		summarizeMu.Lock()
		active := summarizing[id]
		summarizeMu.Unlock()
		if !active {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

func TestScheduleSummarizeDedup(t *testing.T) {
	b, svc := newTestBuilder(t)
	if err := svc.RecordUsage("user", "q", "", 5); err != nil {
		t.Fatal(err)
	}
	id := svc.ActiveSessionID()

	// Gate the worker inside the model call instead of racing its goroutine.
	llm := newGateLLM()
	prevModel := SummarizeModel
	SummarizeModel = llm
	// Cleanups run LIFO: release the worker and wait for its marker cleanup
	// before restoring the package-level model.
	t.Cleanup(func() { SummarizeModel = prevModel })
	t.Cleanup(func() {
		llm.releaseAll()
		if !waitSummarizeCleared(id) {
			t.Errorf("summarization marker for %s never cleared", id)
		}
	})

	// First schedule marks in-flight and starts the worker. Wait until the
	// worker is blocked in the model call; the marker cannot clear until it
	// is released.
	b.ScheduleSummarize(id, "")
	select {
	case <-llm.started:
	case <-time.After(5 * time.Second):
		t.Fatal("summarizer never reached the model call")
	}

	summarizeMu.Lock()
	inFlight := summarizing[id]
	summarizeMu.Unlock()
	if !inFlight {
		t.Fatal("summarization should be marked in-flight while the worker runs")
	}

	// Second schedule for the same session must be a no-op (dedup). The
	// claim is decided synchronously at the scheduling boundary: while the
	// worker holds the session, a new claim is refused, so no second worker
	// can be launched even if it would only run after the first finishes.
	if claimSummarize(id) {
		t.Fatal("session claim must be refused while a summary is in flight")
	}
	b.ScheduleSummarize(id, "")
	summarizeMu.Lock()
	inFlight = summarizing[id]
	summarizeMu.Unlock()
	if !inFlight {
		t.Fatal("dedup must not clear the in-flight marker")
	}

	// Release the worker and wait for it to persist the summary and clear
	// the in-flight marker.
	llm.releaseAll()
	if !waitSummarizeCleared(id) {
		t.Fatal("summarization marker never cleared")
	}

	if got := llm.calls.Load(); got != 1 {
		t.Fatalf("model calls = %d, want 1: the second schedule must not start another worker", got)
	}
	msgs, err := svc.GetMessages(id)
	if err != nil {
		t.Fatal(err)
	}
	summaryCount := 0
	for _, msg := range msgs {
		if msg.Kind == session.MessageKindSummary {
			summaryCount++
		}
	}
	if summaryCount != 1 {
		t.Fatalf("summary messages = %d, want 1", summaryCount)
	}
}

func TestFallbackCompactionRunsWithoutModel(t *testing.T) {
	b, svc := newTestBuilder(t)
	if err := svc.RecordUsage("user", strings.Repeat("y", 4000), "", 1000); err != nil {
		t.Fatal(err)
	}
	if err := svc.RecordUsage("agent", strings.Repeat("z", 4000), "", 1000); err != nil {
		t.Fatal(err)
	}
	id := svc.ActiveSessionID()

	// No model available -> runSummarize errors and falls back to the
	// deterministic snip; session must remain loadable and consistent.
	if err := b.runSummarize(id, ""); err == nil {
		t.Fatal("runSummarize should error when no model is available")
	}
	msgs, err := svc.GetMessages(id)
	if err != nil {
		t.Fatalf("GetMessages after failed summarize: %v", err)
	}
	if len(msgs) != 2 {
		t.Fatalf("messages after failed summarize = %d, want 2 (unchanged)", len(msgs))
	}
}
