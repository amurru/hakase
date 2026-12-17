package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	"amurru/hakase/internal/config"

	"github.com/openai/openai-go/v3"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

func recordingRetryPolicy() (retryPolicy, *[]int) {
	waits := []int{}
	return retryPolicy{
		sleep: func(ctx context.Context, attempt int) error {
			waits = append(waits, attempt)
			return nil
		},
	}, &waits
}

// TestTransientClassifierTable pins the explicit fail-closed allowlist: only
// typed 429/5xx statuses and audited transient classes classify true; unknown,
// parse, context, policy/guard/validation/auth and other 4xx classify false.
func TestTransientClassifierTable(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"unknown text", errors.New("mysterious upstream glitch"), false},
		{"unknown class", fmt.Errorf("wrapped: %w", errors.New("some internal condition")), false},

		// Typed status allowlist (Gemini genai.APIError).
		{"genai 429", genai.APIError{Code: http.StatusTooManyRequests}, true},
		{"genai 500", genai.APIError{Code: http.StatusInternalServerError}, true},
		{"genai 502", genai.APIError{Code: http.StatusBadGateway}, true},
		{"genai 503", genai.APIError{Code: http.StatusServiceUnavailable}, true},
		{"genai 504", genai.APIError{Code: http.StatusGatewayTimeout}, true},
		{"genai 529", genai.APIError{Code: 529}, true},
		{"genai pointer 503", &genai.APIError{Code: http.StatusServiceUnavailable}, true},
		{"genai wrapped 503", fmt.Errorf("provider call: %w", genai.APIError{Code: http.StatusServiceUnavailable}), true},

		// Typed status allowlist (OpenAI SDK openai.Error).
		{"openai 429", &openai.Error{StatusCode: http.StatusTooManyRequests}, true},
		{"openai 429 rate_limit_exceeded", &openai.Error{StatusCode: http.StatusTooManyRequests, Code: "rate_limit_exceeded"}, true},
		{"openai 429 insufficient_quota", &openai.Error{StatusCode: http.StatusTooManyRequests, Code: "insufficient_quota"}, false},
		{"openai 429 billing type", &openai.Error{StatusCode: http.StatusTooManyRequests, Type: "billing_not_active"}, false},
		{"openai 429 usage limit code", &openai.Error{StatusCode: http.StatusTooManyRequests, Code: "usage_limit_reached"}, false},
		{"openai 429 session limit type", &openai.Error{StatusCode: http.StatusTooManyRequests, Type: "session_limit_reached"}, false},
		{"text insufficient quota", errors.New("insufficient_quota: billing limit reached"), false},
		{"openai 500", &openai.Error{StatusCode: http.StatusInternalServerError}, true},
		{"openai 503", &openai.Error{StatusCode: http.StatusServiceUnavailable}, true},
		{"openai 529", &openai.Error{StatusCode: 529}, true},
		{"openai wrapped 502", fmt.Errorf("chat: %w", &openai.Error{StatusCode: http.StatusBadGateway}), true},

		// Explicit status negatives.
		{"genai 400", genai.APIError{Code: http.StatusBadRequest}, false},
		{"genai 401", genai.APIError{Code: http.StatusUnauthorized}, false},
		{"genai 403", genai.APIError{Code: http.StatusForbidden}, false},
		{"genai 404", genai.APIError{Code: http.StatusNotFound}, false},
		{"genai 422", genai.APIError{Code: http.StatusUnprocessableEntity}, false},
		{"openai 400", &openai.Error{StatusCode: http.StatusBadRequest}, false},
		{"openai 401", &openai.Error{StatusCode: http.StatusUnauthorized}, false},
		{"openai 403", &openai.Error{StatusCode: http.StatusForbidden}, false},
		{"openai 404", &openai.Error{StatusCode: http.StatusNotFound}, false},
		{"openai 422", &openai.Error{StatusCode: http.StatusUnprocessableEntity}, false},

		// Audited transient classes.
		{"connection lost", errors.New("connection lost while reading response"), true},
		{"connection reset", errors.New("read tcp: connection reset by peer"), true},
		{"broken pipe", errors.New("write tcp: broken pipe"), true},
		{"unexpected eof", errors.New("http: unexpected EOF"), true},
		{"io unexpected eof", io.ErrUnexpectedEOF, true},
		{"syscall econnreset", fmt.Errorf("dial: %w", syscall.ECONNRESET), true},
		{"syscall epipe", fmt.Errorf("write: %w", syscall.EPIPE), true},
		{"net timeout", &net.DNSError{Err: "i/o timeout", IsTimeout: true}, true},
		{"request timeout", errors.New("request timeout after 30s"), true},
		{"server_error", errors.New("upstream server_error"), true},
		{"overloaded", errors.New("model overloaded, try again"), true},
		{"rate limit", errors.New("rate limit exceeded"), true},
		{"too many requests", errors.New("429 too many requests"), true},
		{"temporarily unavailable", errors.New("service temporarily unavailable"), true},

		// Explicit false: parse, context, policy/safety/guard/validation/auth.
		{"tool call json parse", errors.New("openai: parse function call args: unexpected newline"), false},
		{"tool call streamed parse", errors.New("openai: parse streamed function args: invalid"), false},
		{"context canceled", context.Canceled, false},
		{"wrapped context canceled", fmt.Errorf("provider: %w", context.Canceled), false},
		{"context deadline", context.DeadlineExceeded, false},
		{"wrapped context deadline", fmt.Errorf("provider: %w", context.DeadlineExceeded), false},
		{"context canceled text", errors.New("request failed: context canceled"), false},
		{"context deadline text", errors.New("request failed: context deadline exceeded"), false},
		{"policy", errors.New("request blocked by policy"), false},
		{"safety", errors.New("safety filter blocked the prompt"), false},
		{"guard", errors.New("tool guard denied the call"), false},
		{"validation", errors.New("validation failed: bad schema"), false},
		{"auth", errors.New("authentication failed"), false},
		{"unauthorized", errors.New("401 Unauthorized"), false},
		{"forbidden", errors.New("403 Forbidden"), false},
		{"invalid argument", errors.New("invalid argument: temperature"), false},
		{"bad request", errors.New("bad request: missing model"), false},
		{"unprocessable", errors.New("422 Unprocessable Entity"), false},
		{"not found", errors.New("404 model not found"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsTransientProviderError(tc.err); got != tc.want {
				t.Errorf("IsTransientProviderError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestDefaultSleeperDelayAndCancel(t *testing.T) {
	if got := retryBackoffDelay(0); got != 0 {
		t.Errorf("retryBackoffDelay(0) = %v, want 0", got)
	}
	if got := retryBackoffDelay(1); got != 500*time.Millisecond {
		t.Errorf("retryBackoffDelay(1) = %v, want 500ms", got)
	}
	if got := retryBackoffDelay(2); got != time.Second {
		t.Errorf("retryBackoffDelay(2) = %v, want 1s", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := defaultRetrySleeper(ctx, 1); !errors.Is(err, context.Canceled) {
		t.Errorf("defaultRetrySleeper(canceled) = %v, want context.Canceled", err)
	}
}

// Transient first error retries the same leg and yields only the successful
// retry response (no error output before retry, fallback not touched).
func TestFallbackModelTransientRetrySuccess(t *testing.T) {
	transient := errors.New("rate limit exceeded")
	primary := &stubProvider{name: "primary", genErrSeq: []error{transient, nil}, responses: []*model.LLMResponse{resp()}}
	fallback := &stubProvider{name: "fallback", responses: []*model.LLMResponse{resp()}}
	fm := &FallbackModel{cfg: &config.Config{Provider: "gemini"}, legs: stubLegs(primary, fallback)}
	policy, waits := recordingRetryPolicy()
	fm.policy = policy

	var events []string
	var gotResp int
	var gotErr error
	for r, err := range fm.GenerateContent(context.Background(), &model.LLMRequest{}, true) {
		if err != nil {
			events = append(events, "err")
			gotErr = err
			continue
		}
		if r != nil {
			events = append(events, "resp")
			gotResp++
		}
	}
	if gotErr != nil {
		t.Fatalf("unexpected error: %v", gotErr)
	}
	if gotResp != 1 {
		t.Fatalf("responses = %d, want 1", gotResp)
	}
	if len(events) != 1 || events[0] != "resp" {
		t.Errorf("events = %v, want only a single successful response (nothing before retry)", events)
	}
	if primary.callCount != 2 {
		t.Errorf("primary GenerateContent calls = %d, want 2 (initial + retry)", primary.callCount)
	}
	if fallback.callCount != 0 {
		t.Errorf("fallback GenerateContent calls = %d, want 0", fallback.callCount)
	}
	if len(*waits) != 1 || (*waits)[0] != 1 {
		t.Errorf("sleeper waits = %v, want [1]", *waits)
	}
}

// Persistent transient failures stop at the per-leg retry limit and move to
// the next leg; each leg gets at most one retry.
func TestFallbackModelPersistentTransientPerLegLimit(t *testing.T) {
	primary := &stubProvider{name: "primary", genErr: errors.New("temporarily unavailable")}
	fallback := &stubProvider{name: "fallback", genErr: errors.New("rate limit exceeded")}
	fm := &FallbackModel{cfg: &config.Config{Provider: "gemini"}, legs: stubLegs(primary, fallback)}
	policy, waits := recordingRetryPolicy()
	fm.policy = policy

	_, err := collectFallback(fm, false)
	if err == nil {
		t.Fatal("expected error when all legs keep failing")
	}
	if !strings.Contains(err.Error(), "all providers failed") || !strings.Contains(err.Error(), "rate limit exceeded") {
		t.Errorf("error = %v, want all-providers-failed wrapping last transient error", err)
	}
	if primary.callCount != 2 {
		t.Errorf("primary calls = %d, want 2", primary.callCount)
	}
	if fallback.callCount != 2 {
		t.Errorf("fallback calls = %d, want 2", fallback.callCount)
	}
	if len(*waits) != 2 {
		t.Errorf("sleeper waits = %v, want one per leg (2)", *waits)
	}
}

// Total provider attempts across all legs/retries are hard-capped at 5 and
// consumed sequentially in chain order.
func TestFallbackModelTotalAttemptCap(t *testing.T) {
	cases := []struct {
		legs int
		want []int
	}{
		{1, []int{2}},
		{2, []int{2, 2}},
		{3, []int{2, 2, 1}},
		{4, []int{2, 2, 1, 0}},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%d legs", tc.legs), func(t *testing.T) {
			providers := make([]LLMProvider, tc.legs)
			stubs := make([]*stubProvider, tc.legs)
			for i := range providers {
				stubs[i] = &stubProvider{name: fmt.Sprintf("leg%d", i), genErr: errors.New("temporarily unavailable")}
				providers[i] = stubs[i]
			}
			fm := &FallbackModel{cfg: &config.Config{Provider: "gemini"}, legs: stubLegs(providers...)}
			policy, waits := recordingRetryPolicy()
			fm.policy = policy

			_, err := collectFallback(fm, false)
			if err == nil {
				t.Fatal("expected all-failed error")
			}
			total := 0
			for i, stub := range stubs {
				if stub.callCount != tc.want[i] {
					t.Errorf("leg %d calls = %d, want %d", i, stub.callCount, tc.want[i])
				}
				total += stub.callCount
			}
			if total > MaxProviderAttemptsPerModelCall {
				t.Errorf("total attempts = %d, exceeds cap %d", total, MaxProviderAttemptsPerModelCall)
			}
			wantWaits := 0
			for _, n := range tc.want {
				if n > 1 {
					wantWaits += n - 1
				}
			}
			if len(*waits) != wantWaits {
				t.Errorf("sleeper waits = %v, want %d waits", *waits, wantWaits)
			}
		})
	}
}

// Non-transient errors move to the next leg with no retry.
func TestFallbackModelNonTransientNoRetry(t *testing.T) {
	primary := &stubProvider{name: "primary", genErr: errors.New("validation failed: bad schema")}
	fallbackResp := resp()
	fallback := &stubProvider{name: "fallback", responses: []*model.LLMResponse{fallbackResp}}
	fm := &FallbackModel{cfg: &config.Config{Provider: "gemini"}, legs: stubLegs(primary, fallback)}
	policy, waits := recordingRetryPolicy()
	fm.policy = policy

	responses, err := collectFallback(fm, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if primary.callCount != 1 {
		t.Errorf("primary calls = %d, want 1 (no retry for validation error)", primary.callCount)
	}
	if fallback.callCount != 1 {
		t.Errorf("fallback calls = %d, want 1", fallback.callCount)
	}
	if len(*waits) != 0 {
		t.Errorf("sleeper waits = %v, want none", *waits)
	}
	if len(responses) != 1 || responses[0] != fallbackResp {
		t.Fatalf("expected fallback response, got %v", responses)
	}
}

// A transient error on the primary exhausting its retry then falling back to a
// successful secondary respects both per-leg and total call counts.
func TestFallbackModelPrimaryRetryThenFallbackSuccess(t *testing.T) {
	primary := &stubProvider{name: "primary", genErr: errors.New("rate limit exceeded")}
	fallbackResp := resp()
	fallback := &stubProvider{name: "fallback", responses: []*model.LLMResponse{fallbackResp}}
	fm := &FallbackModel{cfg: &config.Config{Provider: "gemini"}, legs: stubLegs(primary, fallback)}
	policy, waits := recordingRetryPolicy()
	fm.policy = policy

	responses, err := collectFallback(fm, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(responses) != 1 || responses[0] != fallbackResp {
		t.Fatalf("expected fallback response, got %v", responses)
	}
	if primary.callCount != 2 || fallback.callCount != 1 {
		t.Errorf("calls primary=%d fallback=%d, want 2 and 1", primary.callCount, fallback.callCount)
	}
	if len(*waits) != 1 {
		t.Errorf("waits = %v, want 1 retry wait", *waits)
	}
}

// Parse errors are never retried by the model layer (fallback semantics on
// first error remain, but there is no same-leg retry).
func TestFallbackModelParseErrorNotRetried(t *testing.T) {
	parseErr := errors.New("openai: parse function call args: unexpected newline")
	primary := &stubProvider{name: "primary", genErr: parseErr}
	fallbackResp := resp()
	fallback := &stubProvider{name: "fallback", responses: []*model.LLMResponse{fallbackResp}}
	fm := &FallbackModel{cfg: &config.Config{Provider: "gemini"}, legs: stubLegs(primary, fallback)}
	policy, waits := recordingRetryPolicy()
	fm.policy = policy

	responses, err := collectFallback(fm, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if primary.callCount != 1 {
		t.Errorf("primary calls = %d, want 1 (parse errors never retried)", primary.callCount)
	}
	if fallback.callCount != 1 {
		t.Errorf("fallback calls = %d, want 1", fallback.callCount)
	}
	if len(*waits) != 0 {
		t.Errorf("waits = %v, want none", *waits)
	}
	if len(responses) != 1 || responses[0] != fallbackResp {
		t.Fatalf("expected fallback response, got %v", responses)
	}
}

// Mid-stream errors after the first yielded response pass through with no
// retry and no fallback even when they are transient-looking.
func TestFallbackModelMidStreamErrorNoRetryOrFallback(t *testing.T) {
	midErr := errors.New("connection reset by peer")
	primaryResp := resp()
	primary := &stubProvider{name: "primary", responses: []*model.LLMResponse{primaryResp}, midStreamErr: midErr}
	fallback := &stubProvider{name: "fallback", responses: []*model.LLMResponse{resp()}}
	fm := &FallbackModel{cfg: &config.Config{Provider: "gemini"}, legs: stubLegs(primary, fallback)}
	policy, waits := recordingRetryPolicy()
	fm.policy = policy

	responses, err := collectFallback(fm, true)
	if err == nil || !strings.Contains(err.Error(), "connection reset by peer") {
		t.Fatalf("error = %v, want raw mid-stream error", err)
	}
	if strings.Contains(err.Error(), "all providers failed") {
		t.Errorf("mid-stream error must pass through untouched: %v", err)
	}
	if len(responses) != 1 || responses[0] != primaryResp {
		t.Fatalf("responses = %v, want primary first response", responses)
	}
	if primary.callCount != 1 || fallback.callCount != 0 {
		t.Errorf("calls primary=%d fallback=%d, want 1 and 0", primary.callCount, fallback.callCount)
	}
	if len(*waits) != 0 {
		t.Errorf("waits = %v, want none", *waits)
	}
}

// Cancellation before or during the injected wait prevents any additional
// provider call.
func TestFallbackModelCanceledContextNoFurtherAttempts(t *testing.T) {
	t.Run("canceled before call", func(t *testing.T) {
		primary := &stubProvider{name: "primary", genErr: errors.New("rate limit exceeded")}
		fm := &FallbackModel{cfg: &config.Config{Provider: "gemini"}, legs: stubLegs(primary)}
		policy, waits := recordingRetryPolicy()
		fm.policy = policy
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var gotErr error
		for _, err := range fm.GenerateContent(ctx, &model.LLMRequest{}, false) {
			if err != nil {
				gotErr = err
			}
		}
		if !errors.Is(gotErr, context.Canceled) {
			t.Errorf("error = %v, want context.Canceled", gotErr)
		}
		if primary.callCount != 0 {
			t.Errorf("primary calls = %d, want 0", primary.callCount)
		}
		if len(*waits) != 0 {
			t.Errorf("waits = %v, want none", *waits)
		}
	})

	t.Run("canceled during wait", func(t *testing.T) {
		primary := &stubProvider{name: "primary", genErr: errors.New("rate limit exceeded")}
		fm := &FallbackModel{cfg: &config.Config{Provider: "gemini"}, legs: stubLegs(primary)}
		ctx, cancel := context.WithCancel(context.Background())
		var waits []int
		fm.policy = retryPolicy{sleep: func(ctx context.Context, attempt int) error {
			waits = append(waits, attempt)
			cancel()
			return ctx.Err()
		}}
		var gotErr error
		for _, err := range fm.GenerateContent(ctx, &model.LLMRequest{}, false) {
			if err != nil {
				gotErr = err
			}
		}
		if !errors.Is(gotErr, context.Canceled) {
			t.Errorf("error = %v, want context.Canceled", gotErr)
		}
		if primary.callCount != 1 {
			t.Errorf("primary calls = %d, want 1 (no attempt after cancel)", primary.callCount)
		}
		if len(waits) != 1 || waits[0] != 1 {
			t.Errorf("waits = %v, want [1]", waits)
		}
	})

	t.Run("canceled during wait that returns nil", func(t *testing.T) {
		primary := &stubProvider{name: "primary", genErr: errors.New("rate limit exceeded")}
		fm := &FallbackModel{cfg: &config.Config{Provider: "gemini"}, legs: stubLegs(primary)}
		ctx, cancel := context.WithCancel(context.Background())
		fm.policy = retryPolicy{sleep: func(ctx context.Context, attempt int) error {
			cancel()
			return nil
		}}
		var gotErr error
		for _, err := range fm.GenerateContent(ctx, &model.LLMRequest{}, false) {
			if err != nil {
				gotErr = err
			}
		}
		if !errors.Is(gotErr, context.Canceled) {
			t.Errorf("error = %v, want context.Canceled", gotErr)
		}
		if primary.callCount != 1 {
			t.Errorf("primary calls = %d, want 1", primary.callCount)
		}
	})
}

// Transient model-creation errors also count toward the attempt cap and retry
// once before falling back.
func TestFallbackModelCreateErrorRetryAndFallback(t *testing.T) {
	primary := &stubProvider{name: "primary", err: errors.New("temporarily unavailable")}
	fallbackResp := resp()
	fallback := &stubProvider{name: "fallback", responses: []*model.LLMResponse{fallbackResp}}
	fm := &FallbackModel{cfg: &config.Config{Provider: "gemini"}, legs: stubLegs(primary, fallback)}
	policy, waits := recordingRetryPolicy()
	fm.policy = policy

	responses, err := collectFallback(fm, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(responses) != 1 || responses[0] != fallbackResp {
		t.Fatalf("expected fallback response, got %v", responses)
	}
	if len(primary.creates) != 2 {
		t.Errorf("primary CreateModel calls = %d, want 2 (initial + retry)", len(primary.creates))
	}
	if fallback.callCount != 1 {
		t.Errorf("fallback calls = %d, want 1", fallback.callCount)
	}
	if len(*waits) != 1 {
		t.Errorf("waits = %v, want one retry", *waits)
	}
}

// Single-provider path: ProviderFactory returns the RetryProvider wrapper and
// its RetryModel uses the same attempt loop (initial + at most one retry).
func TestRetryProviderSingleProviderRetry(t *testing.T) {
	t.Run("retry then success", func(t *testing.T) {
		stub := &stubProvider{name: "primary", genErrSeq: []error{errors.New("rate limit exceeded"), nil}, responses: []*model.LLMResponse{resp()}}
		policy, waits := recordingRetryPolicy()
		rp := &RetryProvider{inner: stub, policy: policy}
		m, err := rp.CreateModel(context.Background(), "model-x", "key-x")
		if err != nil {
			t.Fatalf("CreateModel: %v", err)
		}
		if _, isFallback := m.(*FallbackModel); isFallback {
			t.Fatal("single-provider model must not be *FallbackModel")
		}
		if m.Name() != "primary" {
			t.Errorf("Name = %q, want primary", m.Name())
		}
		var responses int
		var gotErr error
		req := &model.LLMRequest{Model: "wrapper-name"}
		for r, err := range m.GenerateContent(context.Background(), req, false) {
			if err != nil {
				gotErr = err
				continue
			}
			if r != nil {
				responses++
			}
		}
		if gotErr != nil {
			t.Fatalf("unexpected error: %v", gotErr)
		}
		if responses != 1 {
			t.Errorf("responses = %d, want 1", responses)
		}
		if stub.callCount != 2 {
			t.Errorf("GenerateContent calls = %d, want 2", stub.callCount)
		}
		if len(*waits) != 1 || (*waits)[0] != 1 {
			t.Errorf("waits = %v, want [1]", *waits)
		}
		if len(stub.creates) != 2 {
			// One create at RetryProvider.CreateModel, one fresh create for the retry.
			t.Errorf("CreateModel calls = %d, want 2", len(stub.creates))
		}
		if req.Model != "wrapper-name" {
			t.Errorf("caller request Model mutated to %q, want wrapper-name", req.Model)
		}
		if len(stub.requestModels) != 2 || stub.requestModels[0] != "model-x" || stub.requestModels[1] != "model-x" {
			t.Errorf("request models = %v, want [model-x model-x] (resolved leg model applied)", stub.requestModels)
		}
	})

	t.Run("persistent transient capped", func(t *testing.T) {
		stub := &stubProvider{name: "primary", genErr: errors.New("temporarily unavailable")}
		policy, waits := recordingRetryPolicy()
		rp := &RetryProvider{inner: stub, policy: policy}
		m, err := rp.CreateModel(context.Background(), "model-x", "key-x")
		if err != nil {
			t.Fatalf("CreateModel: %v", err)
		}
		var gotErr error
		for _, err := range m.GenerateContent(context.Background(), &model.LLMRequest{}, false) {
			if err != nil {
				gotErr = err
			}
		}
		if gotErr == nil || !strings.Contains(gotErr.Error(), "all providers failed") {
			t.Fatalf("error = %v, want all providers failed", gotErr)
		}
		if stub.callCount != 2 {
			t.Errorf("GenerateContent calls = %d, want 2 (initial + one retry)", stub.callCount)
		}
		if len(*waits) != 1 {
			t.Errorf("waits = %v, want [1]", *waits)
		}
	})

	t.Run("parse error not retried", func(t *testing.T) {
		stub := &stubProvider{name: "primary", genErr: errors.New("openai: parse function call args: bad")}
		policy, waits := recordingRetryPolicy()
		rp := &RetryProvider{inner: stub, policy: policy}
		m, err := rp.CreateModel(context.Background(), "model-x", "key-x")
		if err != nil {
			t.Fatalf("CreateModel: %v", err)
		}
		for _, err := range m.GenerateContent(context.Background(), &model.LLMRequest{}, false) {
			if err == nil {
				t.Fatal("expected parse error")
			}
		}
		if stub.callCount != 1 {
			t.Errorf("GenerateContent calls = %d, want 1 (parse error not retried)", stub.callCount)
		}
		if len(*waits) != 0 {
			t.Errorf("waits = %v, want none", *waits)
		}
	})

	t.Run("delegates provider methods", func(t *testing.T) {
		stub := &stubProvider{name: "primary"}
		rp := &RetryProvider{inner: stub}
		if got := rp.GetDefaultModel(); got != "stub-model" {
			t.Errorf("GetDefaultModel = %q, want stub-model", got)
		}
		if err := rp.ValidateConfig(&config.Config{Provider: "gemini"}); err != nil {
			t.Errorf("ValidateConfig: %v", err)
		}
		if _, err := rp.GetModelInfo(context.Background(), &config.Config{}, "m"); err != nil {
			t.Errorf("GetModelInfo: %v", err)
		}
	})
}
