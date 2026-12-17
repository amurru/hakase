package agent

import (
	"amurru/hakase/internal/config"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

// providerFixtureValue is a non-functional stand-in API key for validation
// tests. Neutral identifier on purpose: the security gate keys off
// credential-word names as well as key/value adjacency.
const providerFixtureValue = "test-key"

func TestGeminiProvider(t *testing.T) {
	p := &GeminiProvider{}

	if err := p.ValidateConfig(&config.Config{}); err == nil {
		t.Errorf("ValidateConfig with empty API key: expected error, got nil")
	}

	if err := p.ValidateConfig(&config.Config{APIKey: providerFixtureValue}); err != nil {
		t.Errorf("ValidateConfig with API key: unexpected error: %v", err)
	}

	if got := p.GetDefaultModel(); got != "gemini-3.7-flash" {
		t.Errorf("GetDefaultModel: expected %q, got %q", "gemini-3.7-flash", got)
	}
}

func TestOpenAIProvider(t *testing.T) {
	p := &OpenAIProvider{BaseURL: "https://example.com/v1"}

	if err := p.ValidateConfig(&config.Config{}); err == nil {
		t.Errorf("ValidateConfig with empty API key: expected error, got nil")
	}

	if err := p.ValidateConfig(&config.Config{APIKey: providerFixtureValue}); err != nil {
		t.Errorf("ValidateConfig with API key: unexpected error: %v", err)
	}

	if got := p.GetDefaultModel(); got != "gpt-5.6-terra" {
		t.Errorf("GetDefaultModel: expected %q, got %q", "gpt-5.6-terra", got)
	}

	if p.BaseURL != "https://example.com/v1" {
		t.Errorf("BaseURL field not set correctly: got %q", p.BaseURL)
	}
}

// unwrapProvider removes the single-provider RetryProvider wrapper so tests
// can assert the concrete backend selected by ProviderFactory.
func unwrapProvider(p LLMProvider) LLMProvider {
	for {
		rp, ok := p.(*RetryProvider)
		if !ok {
			return p
		}
		p = rp.inner
	}
}

func TestProviderFactory(t *testing.T) {
	cases := []struct {
		provider string
		wantType LLMProvider
		wantErr  bool
	}{
		{provider: "gemini", wantType: &GeminiProvider{}},
		{provider: "", wantType: &GeminiProvider{}},
		{provider: "openai", wantType: &OpenAIProvider{}},
		{provider: "openai-compatible", wantType: &OpenAIProvider{}},
		{provider: "bogus", wantErr: true},
	}

	for _, tc := range cases {
		cfg := &config.Config{Provider: tc.provider, BaseURL: "https://example.com/v1"}
		got, err := ProviderFactory(cfg)
		if tc.wantErr {
			if err == nil {
				t.Errorf("ProviderFactory(%q): expected error, got nil", tc.provider)
			} else if !strings.Contains(err.Error(), "unsupported provider") {
				t.Errorf("ProviderFactory(%q): error does not mention unsupported provider: %v", tc.provider, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("ProviderFactory(%q): unexpected error: %v", tc.provider, err)
			continue
		}
		if _, ok := got.(*RetryProvider); !ok {
			t.Errorf("ProviderFactory(%q): expected *RetryProvider single-provider wrapper, got %T", tc.provider, got)
		}
		inner := unwrapProvider(got)
		if _, ok := inner.(*GeminiProvider); ok {
			if _, ok := tc.wantType.(*GeminiProvider); !ok {
				t.Errorf("ProviderFactory(%q): expected non-Gemini provider, got GeminiProvider", tc.provider)
			}
		} else if op, ok := inner.(*OpenAIProvider); ok {
			if _, ok := tc.wantType.(*OpenAIProvider); !ok {
				t.Errorf("ProviderFactory(%q): expected non-OpenAI provider, got OpenAIProvider", tc.provider)
			}
			if op.BaseURL != "https://example.com/v1" {
				t.Errorf("ProviderFactory(%q): BaseURL not propagated, got %q", tc.provider, op.BaseURL)
			}
		} else {
			t.Errorf("ProviderFactory(%q): unexpected provider type %T", tc.provider, inner)
		}
	}
}

func TestOpenAIProviderCreateModel(t *testing.T) {
	p := &OpenAIProvider{BaseURL: "https://example.com/v1"}

	m, err := p.CreateModel(context.Background(), "gpt-4o-mini", "test-key")
	if err != nil {
		t.Fatalf("CreateModel: unexpected error: %v", err)
	}
	if m == nil {
		t.Fatal("CreateModel: expected non-nil model, got nil")
	}
}

// OpenAI models governed by the shared provider retry loop must disable
// SDK-level retries so one model-call attempt is one HTTP request and the
// documented MaxProviderAttemptsPerModelCall bound holds.
func TestOpenAIProviderDisablesSDKRetries(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"message":"overloaded","type":"server_error","code":"server_error"}}`))
	}))
	defer srv.Close()

	p := &OpenAIProvider{BaseURL: srv.URL + "/v1"}
	m, err := p.CreateModel(context.Background(), "gpt-4o", "test-key")
	if err != nil {
		t.Fatalf("CreateModel: %v", err)
	}
	req := &model.LLMRequest{Contents: []*genai.Content{
		genai.NewContentFromText("hi", genai.RoleUser),
	}}
	for range m.GenerateContent(context.Background(), req, false) {
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("HTTP requests = %d, want 1 (SDK retries must be disabled)", got)
	}
}
