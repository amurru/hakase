package agent

import (
	"amurru/hakase/internal/config"
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"log"
	"net"
	"net/http"
	"strings"
	"syscall"
	"time"

	"github.com/openai/openai-go/v3"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

// MaxProviderAttemptsPerModelCall is the hard cap on provider attempts
// (fallback legs plus per-leg transient retries) for one GenerateContent call.
// It is enforced in one shared attempt loop used by both the single-provider
// retry model and FallbackModel.
const MaxProviderAttemptsPerModelCall = 5

// MaxTransientRetriesPerLeg bounds transient retries on any single provider
// leg to one: initial attempt + one retry.
const MaxTransientRetriesPerLeg = 1

// retryBaseDelay is the backoff for the first retry (attempt 1); later retries
// scale linearly (attempt * retryBaseDelay).
const retryBaseDelay = 500 * time.Millisecond

// retrySleeper waits before retrying a transient provider failure. attempt is
// the 1-based retry number for the current leg. It is injectable for tests and
// local to internal/agent (never imports internal/sleep).
type retrySleeper func(ctx context.Context, attempt int) error

// retryPolicy carries the classifier and sleeper for a model's attempt loop.
// Zero fields select the production defaults (IsTransientProviderError and
// defaultRetrySleeper).
type retryPolicy struct {
	classify func(error) bool
	sleep    retrySleeper
}

func retryBackoffDelay(attempt int) time.Duration {
	if attempt <= 0 {
		return 0
	}
	return time.Duration(attempt) * retryBaseDelay
}

// defaultRetrySleeper is the production context-aware timer-based sleeper.
// It never blocks past context cancellation/deadline.
func defaultRetrySleeper(ctx context.Context, attempt int) error {
	delay := retryBackoffDelay(attempt)
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// IsTransientProviderError implements the fail-closed transient classifier:
// only an explicit positive allowlist of typed HTTP statuses / error classes
// returns true. Unknown error classes, parse errors, context cancellation or
// deadline, and policy/safety/guard/validation/auth/4xx errors are false.
func IsTransientProviderError(err error) bool {
	if err == nil {
		return false
	}
	if IsToolCallJSONErr(err) {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	// Permanent quota/usage-limit failures must not be retried even when
	// surfaced as HTTP 429 (e.g. OpenAI insufficient_quota/billing codes).
	if isPermanentQuotaError(err) {
		return false
	}
	if status, ok := providerErrorStatus(err); ok {
		switch status {
		case http.StatusTooManyRequests:
			return true
		case http.StatusInternalServerError,
			http.StatusBadGateway,
			http.StatusServiceUnavailable,
			http.StatusGatewayTimeout,
			529: // Anthropic-style overloaded status, also observed via OpenAI-compatible proxies
			return true
		default:
			// Explicit negative: all other typed statuses (400/401/403/404/422,
			// redirects, etc.) are never retried.
			return false
		}
	}

	msg := strings.ToLower(err.Error())
	// Context errors may be formatted without wrapping; never retry them.
	for _, neg := range []string{"context canceled", "context cancelled", "context deadline exceeded"} {
		if strings.Contains(msg, neg) {
			return false
		}
	}
	// Explicit fail-closed classes: policy, guard, validation, parse, and
	// client/auth errors are never retried, even if their text also contains
	// a positive substring.
	negativeText := []string{
		"policy", "safety", "guard", "validation", "authenticat", "unauthorized",
		"forbidden", "permission denied", "invalid api key", "incorrect api key",
		"api key not valid", "bad request", "invalid request", "invalid argument",
		"invalid parameter", "unprocessable", "not found", "malformed",
		"parse function call args", "parse streamed function args",
	}
	for _, neg := range negativeText {
		if strings.Contains(msg, neg) {
			return false
		}
	}

	// Network sentinel error classes.
	if errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.ECONNABORTED) ||
		errors.Is(err, syscall.ECONNREFUSED) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}

	// Audited text classes for observed SDK/network messages.
	positiveText := []string{
		"connection lost", "connection reset", "reset by peer", "broken pipe",
		"unexpected eof", "connection aborted", "connection refused",
		"request timeout", "i/o timeout",
		"server_error", "server error", "internal server error",
		"overloaded", "rate limit", "too many requests",
		"temporarily unavailable", "service unavailable",
		"bad gateway", "gateway timeout",
	}
	for _, pos := range positiveText {
		if strings.Contains(msg, pos) {
			return true
		}
	}
	return false
}

// isPermanentQuotaError reports explicit quota/billing/usage-limit failures
// that should never be retried even when the typed status is HTTP 429. It
// checks OpenAI SDK error Code/Type fields and explicit audited text markers;
// generic transient 429 rate limits are unaffected.
func isPermanentQuotaError(err error) bool {
	if err == nil {
		return false
	}
	var openaiErr *openai.Error
	if errors.As(err, &openaiErr) && openaiErr != nil {
		for _, field := range []string{openaiErr.Code, openaiErr.Type} {
			if hasPermanentQuotaToken(strings.ToLower(strings.TrimSpace(field))) {
				return true
			}
		}
	}
	msg := strings.ToLower(err.Error())
	for _, token := range []string{
		"insufficient_quota", "billing", "usage_limit", "usage limit",
		"usage_not_included", "session_limit", "session limit",
		"exceeded your current quota", "quota_exceeded", "quota exceeded",
	} {
		if strings.Contains(msg, token) {
			return true
		}
	}
	return false
}

func hasPermanentQuotaToken(token string) bool {
	if token == "" {
		return false
	}
	for _, needle := range []string{
		"insufficient_quota", "billing", "usage_limit", "usage limit",
		"usage_not_included", "session_limit", "session limit", "quota_exceeded",
		"quota exceeded",
	} {
		if strings.Contains(token, needle) {
			return true
		}
	}
	return false
}

// providerErrorStatus extracts an HTTP status code from the typed provider SDK
// errors verified against current dependencies: genai.APIError (Gemini) and
// openai.Error (OpenAI/OpenAI-compatible). Unknown error types return false.
func providerErrorStatus(err error) (int, bool) {
	var genaiVal genai.APIError
	if errors.As(err, &genaiVal) {
		if genaiVal.Code > 0 {
			return genaiVal.Code, true
		}
	}
	var genaiPtr *genai.APIError
	if errors.As(err, &genaiPtr) && genaiPtr != nil && genaiPtr.Code > 0 {
		return genaiPtr.Code, true
	}
	var openaiErr *openai.Error
	if errors.As(err, &openaiErr) && openaiErr != nil && openaiErr.StatusCode > 0 {
		return openaiErr.StatusCode, true
	}
	return 0, false
}

// attemptLeg is one resolved candidate for the shared attempt loop. cached,
// when non-nil, is the already-created model from a single-provider wrapper's
// CreateModel and is reused for that leg's first attempt only.
type attemptLeg struct {
	provider  LLMProvider
	modelName string
	apiKey    string
	cached    model.LLM
}

func attemptLegsFromFallback(legs []fallbackLeg) []attemptLeg {
	out := make([]attemptLeg, len(legs))
	for i, leg := range legs {
		out[i] = attemptLeg{
			provider:  leg.provider,
			modelName: leg.modelName,
			apiKey:    leg.apiKey,
		}
	}
	return out
}

// requestWithModel returns a copy of req carrying the resolved leg model name
// so ADK's provider adapters (which prefer a non-empty req.Model over the
// constructor model) hit the leg's actual model instead of the wrapper name.
// The caller's request is never mutated.
func requestWithModel(req *model.LLMRequest, modelName string) *model.LLMRequest {
	if modelName == "" {
		return req
	}
	if req == nil {
		return &model.LLMRequest{Model: modelName}
	}
	copied := *req
	copied.Model = modelName
	return &copied
}

// runProviderAttemptLoop is the single shared attempt loop for both the
// single-provider retry model and FallbackModel. It enforces
// MaxProviderAttemptsPerModelCall across all legs and retries, gives each leg
// at most MaxTransientRetriesPerLeg transient retries, never retries
// non-transient or unknown errors, and never retries after a response has been
// yielded to the consumer. If every leg/attempt fails it yields one error
// wrapping the last failure.
func runProviderAttemptLoop(ctx context.Context, legs []attemptLeg, policy retryPolicy, req *model.LLMRequest, stream bool, yield func(*model.LLMResponse, error) bool) {
	classify := policy.classify
	if classify == nil {
		classify = IsTransientProviderError
	}
	sleep := policy.sleep
	if sleep == nil {
		sleep = defaultRetrySleeper
	}

	var lastErr error
	attempts := 0
	totalLegs := len(legs)

legsLoop:
	for legIdx := 0; legIdx < len(legs); legIdx++ {
		leg := legs[legIdx]
		retriesUsed := 0
		for {
			if attempts >= MaxProviderAttemptsPerModelCall {
				break legsLoop
			}
			if ctx.Err() != nil {
				if lastErr == nil {
					lastErr = ctx.Err()
				}
				break legsLoop
			}
			attempts++

			var (
				m   model.LLM
				err error
			)
			if leg.cached != nil {
				m = leg.cached
				leg.cached = nil
			} else {
				m, err = leg.provider.CreateModel(ctx, leg.modelName, leg.apiKey)
				if err != nil {
					err = fmt.Errorf("create model: %w", err)
				}
			}
			if err == nil {
				first, ok := pullFirst(m.GenerateContent(ctx, requestWithModel(req, leg.modelName), stream))
				switch {
				case !ok:
					err = fmt.Errorf("empty stream")
				case first.err != nil:
					first.stop()
					err = first.err
				default:
					// First response succeeded: yield it and stream the rest
					// untouched. Errors after this point pass through and are
					// never retried or failed over.
					if !yield(first.resp, nil) {
						first.stop()
						return
					}
					for resp, streamErr := range first.rest {
						if !yield(resp, streamErr) {
							first.stop()
							return
						}
					}
					first.stop()
					return
				}
			}

			lastErr = err
			if ctx.Err() == nil &&
				classify(err) &&
				retriesUsed < MaxTransientRetriesPerLeg &&
				attempts < MaxProviderAttemptsPerModelCall {
				retriesUsed++
				log.Printf("retry: provider %d/%d attempt failed (%v), retrying (retry %d/%d)",
					legIdx+1, totalLegs, err, retriesUsed, MaxTransientRetriesPerLeg)
				if waitErr := sleep(ctx, retriesUsed); waitErr != nil {
					if ctx.Err() != nil {
						lastErr = ctx.Err()
					} else {
						lastErr = waitErr
					}
					break legsLoop
				}
				if ctx.Err() != nil {
					lastErr = ctx.Err()
					break legsLoop
				}
				continue
			}
			if ctx.Err() != nil {
				lastErr = ctx.Err()
				break legsLoop
			}
			logFallback(legIdx, totalLegs, err)
			break
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no providers configured")
	}
	yield(nil, fmt.Errorf("all providers failed: %w", lastErr))
}

// RetryProvider wraps a single provider without a fallback chain with the
// shared bounded retry attempt loop (one leg, initial + at most one transient
// retry within the model-call attempt cap).
type RetryProvider struct {
	inner  LLMProvider
	policy retryPolicy
}

// CreateModel delegates to the wrapped provider and returns a retry-aware
// model. The created model is reused for the first GenerateContent attempt;
// retries create a fresh model through the provider.
func (p *RetryProvider) CreateModel(ctx context.Context, modelName, apiKey string) (model.LLM, error) {
	m, err := p.inner.CreateModel(ctx, modelName, apiKey)
	if err != nil {
		return nil, err
	}
	return &RetryModel{
		name:         m.Name(),
		capabilities: m.Capabilities(),
		provider:     p.inner,
		modelName:    modelName,
		apiKey:       apiKey,
		initial:      m,
		policy:       p.policy,
	}, nil
}

func (p *RetryProvider) ValidateConfig(cfg *config.Config) error { return p.inner.ValidateConfig(cfg) }

func (p *RetryProvider) GetDefaultModel() string { return p.inner.GetDefaultModel() }

func (p *RetryProvider) GetModelInfo(ctx context.Context, cfg *config.Config, modelName string) (*ModelInfo, error) {
	return p.inner.GetModelInfo(ctx, cfg, modelName)
}

// RetryModel is the model.LLM returned by RetryProvider.
type RetryModel struct {
	name         string
	capabilities model.Capabilities
	provider     LLMProvider
	modelName    string
	apiKey       string
	initial      model.LLM
	policy       retryPolicy
}

func (m *RetryModel) Name() string { return m.name }

func (m *RetryModel) Capabilities() model.Capabilities { return m.capabilities }

func (m *RetryModel) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		legs := []attemptLeg{{
			provider:  m.provider,
			modelName: m.modelName,
			apiKey:    m.apiKey,
			cached:    m.initial,
		}}
		runProviderAttemptLoop(ctx, legs, m.policy, req, stream, yield)
	}
}
