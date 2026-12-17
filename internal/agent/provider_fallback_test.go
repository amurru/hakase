package agent

import (
	"amurru/hakase/internal/config"
	"context"
	"fmt"
	"iter"
	"strings"
	"testing"

	"google.golang.org/adk/v2/model"
)

// stubProvider is a test double implementing both LLMProvider and model.LLM.
// err makes CreateModel fail; genErr makes GenerateContent yield (nil, err) as
// its first value; responses are yielded in order on success.
type stubProvider struct {
	name      string
	err       error
	genErr    error
	responses []*model.LLMResponse
	callCount int
}

func (s *stubProvider) CreateModel(ctx context.Context, modelName, apiKey string) (model.LLM, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s, nil
}

func (s *stubProvider) ValidateConfig(cfg *config.Config) error { return nil }

func (s *stubProvider) GetDefaultModel() string { return "stub-model" }

func (s *stubProvider) GetModelInfo(ctx context.Context, cfg *config.Config, modelName string) (*ModelInfo, error) {
	return &ModelInfo{Name: modelName, ContextWindow: 128000}, nil
}

func (s *stubProvider) Name() string { return s.name }

func (s *stubProvider) Capabilities() model.Capabilities { return model.Capabilities{} }

func (s *stubProvider) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	s.callCount++
	if s.genErr != nil {
		return func(yield func(*model.LLMResponse, error) bool) {
			yield(nil, s.genErr)
		}
	}
	return func(yield func(*model.LLMResponse, error) bool) {
		for _, r := range s.responses {
			if !yield(r, nil) {
				return
			}
		}
	}
}

func resp() *model.LLMResponse { return &model.LLMResponse{} }

// collectFallback drains fm.GenerateContent, returning the responses and the
// last error seen.
func collectFallback(fm *FallbackModel, stream bool) ([]*model.LLMResponse, error) {
	var responses []*model.LLMResponse
	var lastErr error
	for resp, err := range fm.GenerateContent(context.Background(), &model.LLMRequest{}, stream) {
		if err != nil {
			lastErr = err
			continue
		}
		responses = append(responses, resp)
	}
	return responses, lastErr
}

// (a) fallback happens on first-error from primary.
func TestFallbackOnFirstError(t *testing.T) {
	primaryResp := resp()
	fallbackResp := resp()
	primary := &stubProvider{name: "primary", genErr: fmt.Errorf("primary down")}
	fallback := &stubProvider{name: "fallback", responses: []*model.LLMResponse{fallbackResp}}
	fm := &FallbackModel{cfg: &config.Config{Provider: "gemini"}, providers: []LLMProvider{primary, fallback}}

	responses, err := collectFallback(fm, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if primary.callCount != 1 {
		t.Errorf("primary GenerateContent calls: expected 1, got %d", primary.callCount)
	}
	if fallback.callCount != 1 {
		t.Errorf("fallback GenerateContent calls: expected 1, got %d", fallback.callCount)
	}
	if len(responses) != 1 || responses[0] != fallbackResp {
		t.Fatalf("expected the fallback response, got %v", responses)
	}
	if primaryResp == fallbackResp {
		t.Fatal("test setup broken: distinct responses required")
	}
}

// (b) no fallback when primary succeeds; full primary stream passes through.
func TestNoFallbackWhenPrimarySucceeds(t *testing.T) {
	p1, p2 := resp(), resp()
	fallbackResp := resp()
	primary := &stubProvider{name: "primary", responses: []*model.LLMResponse{p1, p2}}
	fallback := &stubProvider{name: "fallback", responses: []*model.LLMResponse{fallbackResp}}
	fm := &FallbackModel{cfg: &config.Config{Provider: "gemini"}, providers: []LLMProvider{primary, fallback}}

	responses, err := collectFallback(fm, true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if fallback.callCount != 0 {
		t.Errorf("fallback GenerateContent calls: expected 0, got %d", fallback.callCount)
	}
	if len(responses) != 2 || responses[0] != p1 || responses[1] != p2 {
		t.Fatalf("expected the full primary stream, got %d responses", len(responses))
	}
}

// (c) all providers failing yields the all-providers-failed error wrapping the
// last error.
func TestAllProvidersFailed(t *testing.T) {
	primary := &stubProvider{name: "primary", genErr: fmt.Errorf("primary down")}
	fallback := &stubProvider{name: "fallback", genErr: fmt.Errorf("fallback down")}
	fm := &FallbackModel{cfg: &config.Config{Provider: "gemini"}, providers: []LLMProvider{primary, fallback}}

	responses, err := collectFallback(fm, false)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "all providers failed") {
		t.Errorf("error does not mention all providers failed: %v", err)
	}
	if !strings.Contains(err.Error(), "fallback down") {
		t.Errorf("error does not wrap the last provider error: %v", err)
	}
	if len(responses) != 0 {
		t.Errorf("expected no responses, got %d", len(responses))
	}
}

// A CreateModel failure falls through to the next provider.
func TestFallbackOnCreateModelError(t *testing.T) {
	fallbackResp := resp()
	primary := &stubProvider{name: "primary", err: fmt.Errorf("create failed")}
	fallback := &stubProvider{name: "fallback", responses: []*model.LLMResponse{fallbackResp}}
	fm := &FallbackModel{cfg: &config.Config{Provider: "gemini"}, providers: []LLMProvider{primary, fallback}}

	responses, err := collectFallback(fm, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if fallback.callCount != 1 {
		t.Errorf("fallback GenerateContent calls: expected 1, got %d", fallback.callCount)
	}
	if len(responses) != 1 || responses[0] != fallbackResp {
		t.Fatalf("expected the fallback response, got %v", responses)
	}
}

// An empty primary stream counts as a failure and triggers fallback.
func TestFallbackOnEmptyStream(t *testing.T) {
	fallbackResp := resp()
	primary := &stubProvider{name: "primary", responses: nil}
	fallback := &stubProvider{name: "fallback", responses: []*model.LLMResponse{fallbackResp}}
	fm := &FallbackModel{cfg: &config.Config{Provider: "gemini"}, providers: []LLMProvider{primary, fallback}}

	responses, err := collectFallback(fm, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if fallback.callCount != 1 {
		t.Errorf("fallback GenerateContent calls: expected 1, got %d", fallback.callCount)
	}
	if len(responses) != 1 || responses[0] != fallbackResp {
		t.Fatalf("expected the fallback response, got %v", responses)
	}
}

// NewFallbackModel resolves fallback names through ProviderFactory, skipping
// broken ones, and errors when nothing can be built.
func TestNewFallbackModel(t *testing.T) {
	fm, err := NewFallbackModel(&config.Config{
		Provider:          "gemini",
		FallbackProviders: []config.FallbackProviderConfig{{Provider: "bogus-provider"}, {Provider: "openai"}},
	})
	if err != nil {
		t.Fatalf("NewFallbackModel: unexpected error: %v", err)
	}
	if len(fm.providers) != 2 {
		t.Errorf("providers: expected 2 (gemini primary + openai fallback, bogus skipped), got %d", len(fm.providers))
	}
	if got := fm.Name(); got != "fallback(gemini)" {
		t.Errorf("Name: expected %q, got %q", "fallback(gemini)", got)
	}

	if _, err := NewFallbackModel(&config.Config{Provider: "bogus-primary"}); err == nil {
		t.Error("NewFallbackModel with unsupported primary: expected error, got nil")
	}
}

// ProviderFactory without fallback_providers returns the single provider
// unwrapped (backward compatible).
func TestProviderFactoryWithoutFallbackReturnsSingle(t *testing.T) {
	p, err := ProviderFactory(&config.Config{Provider: "gemini"})
	if err != nil {
		t.Fatalf("ProviderFactory: unexpected error: %v", err)
	}
	if _, ok := p.(*FallbackProvider); ok {
		t.Error("ProviderFactory without fallback_providers: expected single provider, got *FallbackProvider")
	}
	if _, ok := p.(*GeminiProvider); !ok {
		t.Errorf("ProviderFactory(gemini): expected *GeminiProvider, got %T", p)
	}
}

// ProviderFactory with fallback_providers returns a *FallbackProvider that
// skips broken fallback names and whose models are fallback-aware.
func TestProviderFactoryReturnsFallbackProvider(t *testing.T) {
	cfg := &config.Config{
		Provider:          "gemini",
		APIKey:            "test-key",
		FallbackProviders: []config.FallbackProviderConfig{{Provider: "bogus-provider"}, {Provider: "openai"}},
	}
	p, err := ProviderFactory(cfg)
	if err != nil {
		t.Fatalf("ProviderFactory: unexpected error: %v", err)
	}
	fp, ok := p.(*FallbackProvider)
	if !ok {
		t.Fatalf("ProviderFactory with fallback_providers: expected *FallbackProvider, got %T", p)
	}
	if len(fp.providers) != 2 {
		t.Fatalf("providers: expected 2 (gemini primary + openai fallback, bogus skipped), got %d", len(fp.providers))
	}
	if err := fp.ValidateConfig(cfg); err != nil {
		t.Fatalf("ValidateConfig: unexpected error: %v", err)
	}
	if got := fp.GetDefaultModel(); got != "gemini-3.7-flash" {
		t.Errorf("GetDefaultModel: expected primary default, got %q", got)
	}

	m, err := fp.CreateModel(context.Background(), "test-model", "test-key")
	if err != nil {
		t.Fatalf("CreateModel: unexpected error: %v", err)
	}
	fm, ok := m.(*FallbackModel)
	if !ok {
		t.Fatalf("CreateModel: expected *FallbackModel, got %T", m)
	}
	if got := fm.Name(); got != "fallback(gemini)" {
		t.Errorf("Name: expected %q, got %q", "fallback(gemini)", got)
	}
}

// A deliberately failing primary provider falls over to the fallback through
// the ProviderFactory-wired chain: CreateModel on the *FallbackProvider, then
// GenerateContent on the resulting model. No network is touched (stubs).
func TestFallbackProviderFallsOverOnPrimaryOutage(t *testing.T) {
	fallbackResp := resp()
	primary := &stubProvider{name: "primary", genErr: fmt.Errorf("primary outage")}
	fallback := &stubProvider{name: "fallback", responses: []*model.LLMResponse{fallbackResp}}
	fp := &FallbackProvider{
		cfg:       &config.Config{Provider: "gemini"},
		providers: []LLMProvider{primary, fallback},
	}

	m, err := fp.CreateModel(context.Background(), "stub-model", "test-key")
	if err != nil {
		t.Fatalf("CreateModel: unexpected error: %v", err)
	}
	fm, ok := m.(*FallbackModel)
	if !ok {
		t.Fatalf("CreateModel: expected *FallbackModel, got %T", m)
	}

	responses, err := collectFallback(fm, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if primary.callCount != 1 {
		t.Errorf("primary GenerateContent calls: expected 1, got %d", primary.callCount)
	}
	if fallback.callCount != 1 {
		t.Errorf("fallback GenerateContent calls: expected 1, got %d", fallback.callCount)
	}
	if len(responses) != 1 || responses[0] != fallbackResp {
		t.Fatal("expected the fallback response after primary outage")
	}
}
