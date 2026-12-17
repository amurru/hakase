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

type stubCreateCall struct {
	modelName string
	apiKey    string
}

// stubProvider is a test double implementing both LLMProvider and model.LLM.
// err makes CreateModel fail; genErr makes GenerateContent yield (nil, err) as
// its first value; responses are yielded in order on success.
type stubProvider struct {
	name          string
	baseURL       string
	err           error
	genErr        error
	genErrSeq     []error // per-call GenerateContent errors; nil entry means success
	midStreamErr  error   // yielded after responses on success calls
	validateErr   error
	responses     []*model.LLMResponse
	callCount     int
	creates       []stubCreateCall
	validatedCfg  []config.Config
	requestModels []string
}

func (s *stubProvider) CreateModel(ctx context.Context, modelName, apiKey string) (model.LLM, error) {
	s.creates = append(s.creates, stubCreateCall{modelName: modelName, apiKey: apiKey})
	if s.err != nil {
		return nil, s.err
	}
	return s, nil
}

func (s *stubProvider) ValidateConfig(cfg *config.Config) error {
	if cfg != nil {
		s.validatedCfg = append(s.validatedCfg, *cfg)
	}
	return s.validateErr
}

func (s *stubProvider) GetDefaultModel() string { return "stub-model" }

func (s *stubProvider) GetModelInfo(ctx context.Context, cfg *config.Config, modelName string) (*ModelInfo, error) {
	return &ModelInfo{Name: modelName, ContextWindow: 128000}, nil
}

func (s *stubProvider) Name() string { return s.name }

func (s *stubProvider) Capabilities() model.Capabilities { return model.Capabilities{} }

func (s *stubProvider) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	s.callCount++
	if req != nil {
		s.requestModels = append(s.requestModels, req.Model)
	} else {
		s.requestModels = append(s.requestModels, "")
	}
	err := s.genErr
	if len(s.genErrSeq) > 0 {
		err = s.genErrSeq[0]
		s.genErrSeq = s.genErrSeq[1:]
	}
	if err != nil {
		return func(yield func(*model.LLMResponse, error) bool) {
			yield(nil, err)
		}
	}
	return func(yield func(*model.LLMResponse, error) bool) {
		for _, r := range s.responses {
			if !yield(r, nil) {
				return
			}
		}
		if s.midStreamErr != nil {
			yield(nil, s.midStreamErr)
		}
	}
}

func resp() *model.LLMResponse { return &model.LLMResponse{} }

func stubLegs(providers ...LLMProvider) []fallbackLeg {
	legs := make([]fallbackLeg, len(providers))
	for i, p := range providers {
		legs[i] = fallbackLeg{providerName: "stub", provider: p, modelName: "stub-model"}
	}
	return legs
}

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
	fm := &FallbackModel{cfg: &config.Config{Provider: "gemini"}, legs: stubLegs(primary, fallback)}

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
	fm := &FallbackModel{cfg: &config.Config{Provider: "gemini"}, legs: stubLegs(primary, fallback)}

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
	fm := &FallbackModel{cfg: &config.Config{Provider: "gemini"}, legs: stubLegs(primary, fallback)}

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
	fm := &FallbackModel{cfg: &config.Config{Provider: "gemini"}, legs: stubLegs(primary, fallback)}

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
	fm := &FallbackModel{cfg: &config.Config{Provider: "gemini"}, legs: stubLegs(primary, fallback)}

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

// A canceled context stops the chain without trying further legs.
func TestFallbackCanceledContextStopsChain(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	fallback := &stubProvider{name: "fallback", responses: []*model.LLMResponse{resp()}}
	fm := &FallbackModel{
		cfg:  &config.Config{Provider: "gemini"},
		legs: stubLegs(&stubProvider{name: "primary"}, fallback),
	}
	var gotErr error
	for _, err := range fm.GenerateContent(ctx, &model.LLMRequest{}, false) {
		if err != nil {
			gotErr = err
		}
	}
	if gotErr == nil {
		t.Fatal("expected error for canceled context")
	}
	if fallback.callCount != 0 {
		t.Errorf("fallback called after cancel: callCount = %d, want 0", fallback.callCount)
	}
}

// resolveStub returns a resolver that records calls and hands out fresh
// stubProviders. Unsupported names error.
type resolveCall struct {
	name    string
	baseURL string
}

func resolveStub() (providerResolver, *[]resolveCall, *[]*stubProvider) {
	var calls []resolveCall
	var created []*stubProvider
	resolve := func(name, baseURL string) (LLMProvider, error) {
		switch name {
		case "gemini", "openai", "openai-compatible":
			p := &stubProvider{name: name, baseURL: baseURL}
			calls = append(calls, resolveCall{name: name, baseURL: baseURL})
			created = append(created, p)
			return p, nil
		default:
			return nil, fmt.Errorf("unsupported provider: %s", name)
		}
	}
	return resolve, &calls, &created
}

// Per-entry resolution: CreateModel overrides apply only to the primary leg;
// fallback legs keep their own model/base_url; same-provider keyless entries
// inherit the primary effective key and base_url; different-provider keyless
// entries are skipped loudly; broken/unknown fallbacks are skipped.
func TestFallbackChainPerEntryResolution(t *testing.T) {
	resolve, calls, created := resolveStub()
	cfg := &config.Config{
		Provider:  "openai",
		ModelName: "primary-config-model",
		APIKey:    "primary-config-key",
		BaseURL:   "https://primary.example/v1",
		FallbackProviders: []config.FallbackProviderConfig{
			{Provider: "openai", ModelName: "same-provider-fallback-model"},
			{Provider: "gemini", ModelName: "gemini-fallback-model"},
			{Provider: "openai-compatible", ModelName: "local-model", BaseURL: "http://localhost:11434/v1", APIKey: "compat-key"},
			{Provider: "gemini"},
			{Provider: "bogus"},
			{Provider: "openai", ModelName: "openai-explicit", BaseURL: "https://other.example/v1", APIKey: "own-key"},
		},
	}
	links, err := buildFallbackChain(cfg, resolve)
	if err != nil {
		t.Fatalf("buildFallbackChain: %v", err)
	}
	// gemini keyless entries are skipped in resolution, bogus at build.
	fp := &FallbackProvider{cfg: cfg, links: links}
	m, err := fp.CreateModel(context.Background(), "summary-override-model", "override-key")
	if err != nil {
		t.Fatalf("CreateModel: %v", err)
	}
	fm, ok := m.(*FallbackModel)
	if !ok {
		t.Fatalf("CreateModel: expected *FallbackModel, got %T", m)
	}
	if len(fm.legs) != 4 {
		t.Fatalf("resolved legs = %d, want 4 (primary + 3 valid fallbacks): %+v", len(fm.legs), fm.legs)
	}

	// Primary leg receives the CreateModel overrides.
	leg := fm.legs[0]
	if leg.providerName != "openai" || leg.modelName != "summary-override-model" || leg.apiKey != "override-key" || leg.baseURL != "https://primary.example/v1" {
		t.Errorf("primary leg = %+v, want overrides applied", leg)
	}

	// Same-provider fallback: own model, inherited primary base_url + effective key.
	leg = fm.legs[1]
	if leg.providerName != "openai" || leg.modelName != "same-provider-fallback-model" {
		t.Errorf("same-provider fallback = %+v, want own model (never primary/override)", leg)
	}
	if leg.apiKey != "override-key" {
		t.Errorf("same-provider fallback apiKey = %q, want inherited override-key", leg.apiKey)
	}
	if leg.baseURL != "https://primary.example/v1" {
		t.Errorf("same-provider fallback baseURL = %q, want inherited primary base_url", leg.baseURL)
	}
	if p := leg.provider.(*stubProvider); p.baseURL != "https://primary.example/v1" {
		t.Errorf("same-provider fallback provider baseURL = %q, want primary base_url", p.baseURL)
	}

	// Different-provider structured fallback with own model/base_url/key.
	leg = fm.legs[2]
	if leg.providerName != "openai-compatible" || leg.modelName != "local-model" ||
		leg.apiKey != "compat-key" || leg.baseURL != "http://localhost:11434/v1" {
		t.Errorf("openai-compatible fallback = %+v", leg)
	}

	// Final explicit openai fallback keeps its own base_url/key and is distinct
	// from the primary despite sharing the provider name.
	leg = fm.legs[3]
	if leg.providerName != "openai" || leg.modelName != "openai-explicit" ||
		leg.apiKey != "own-key" || leg.baseURL != "https://other.example/v1" {
		t.Errorf("explicit openai fallback = %+v", leg)
	}

	// A different-provider entry with empty base_url is resolved with the
	// provider default endpoint (empty baseURL), never the primary base_url.
	for _, c := range *calls {
		if c.name == "gemini" && c.baseURL != "" {
			t.Errorf("gemini fallback resolved with baseURL %q, want provider default (empty)", c.baseURL)
		}
	}
	if len(*created) != len(*calls) {
		t.Fatalf("created providers = %d, calls = %d", len(*created), len(*calls))
	}

	// Without CreateModel overrides, primary uses cfg.ModelName/key and same-
	// provider fallback inherits the configured key.
	m2, err := fp.CreateModel(context.Background(), "", "")
	if err != nil {
		t.Fatalf("CreateModel defaults: %v", err)
	}
	fm2 := m2.(*FallbackModel)
	if fm2.legs[0].modelName != "primary-config-model" || fm2.legs[0].apiKey != "primary-config-key" {
		t.Errorf("primary default leg = %+v", fm2.legs[0])
	}
	if fm2.legs[1].modelName != "same-provider-fallback-model" || fm2.legs[1].apiKey != "primary-config-key" {
		t.Errorf("same-provider default fallback leg = %+v, want configured primary key inherited", fm2.legs[1])
	}
}

// Legacy string entries follow the same rules: same-provider inherits key and
// default model; different-provider keyless is skipped.
func TestLegacyStringFallbackSameProviderRules(t *testing.T) {
	cfg := &config.Config{
		Provider: "gemini",
		APIKey:   "gem-key",
		FallbackProviders: []config.FallbackProviderConfig{
			{Provider: "gemini"},
			{Provider: "openai"},
			{Provider: "bogus"},
		},
	}
	links, err := buildFallbackChain(cfg, providerForName)
	if err != nil {
		t.Fatalf("buildFallbackChain: %v", err)
	}
	legs := resolveFallbackLegs(cfg, links, "", "")
	if len(legs) != 2 {
		t.Fatalf("legs = %d, want 2 (primary gemini + same-provider gemini; openai keyless skipped)", len(legs))
	}
	if legs[1].providerName != "gemini" || legs[1].modelName != config.DefaultModelForProvider("gemini") || legs[1].apiKey != "gem-key" {
		t.Errorf("same-provider legacy fallback = %+v, want gemini default model and inherited key", legs[1])
	}
	if _, ok := legs[1].provider.(*GeminiProvider); !ok {
		t.Errorf("same-provider legacy fallback provider = %T, want *GeminiProvider", legs[1].provider)
	}
}

// ValidateConfig validates primary strictly, validates resolved fallback legs
// with their resolved config copies, and only warns for broken fallbacks.
func TestFallbackProviderValidateConfig(t *testing.T) {
	cfg := &config.Config{
		Provider: "gemini",
		APIKey:   "primary-key",
		BaseURL:  "https://primary.example/v1",
		FallbackProviders: []config.FallbackProviderConfig{
			{Provider: "openai", ModelName: "gpt-4o", BaseURL: "https://fb.example/v1"},
		},
	}
	primary := &stubProvider{name: "primary"}
	fallback := &stubProvider{name: "fallback", validateErr: fmt.Errorf("fallback invalid")}
	links := []fallbackLink{
		{providerName: "gemini", provider: primary, sameProvider: true, primary: true},
		{providerName: "openai", provider: fallback, modelName: "gpt-4o", baseURL: "https://fb.example/v1", apiKey: "fb-key", sameProvider: false},
	}
	fp := &FallbackProvider{cfg: cfg, links: links}
	if err := fp.ValidateConfig(cfg); err != nil {
		t.Fatalf("ValidateConfig with warning-only fallback failure: %v", err)
	}
	if len(fallback.validatedCfg) != 1 {
		t.Fatalf("fallback ValidateConfig calls = %d, want 1", len(fallback.validatedCfg))
	}
	if len(fp.links) != 1 || !fp.links[0].primary {
		t.Errorf("validation-rejected fallback must be removed from execution links, got links=%+v", fp.links)
	}
	got := fallback.validatedCfg[0]
	if got.Provider != "openai" || got.ModelName != "gpt-4o" || got.BaseURL != "https://fb.example/v1" || got.APIKey != "fb-key" {
		t.Errorf("fallback validated config = %+v, want resolved fields", got)
	}

	primary.validateErr = fmt.Errorf("primary invalid")
	if err := fp.ValidateConfig(cfg); err == nil {
		t.Fatal("ValidateConfig must return primary validation error")
	}
}

// NewFallbackModel resolves per-entry rules and skips broken/keyless
// different-provider fallbacks; primary errors remain fatal.
func TestNewFallbackModel(t *testing.T) {
	fm, err := NewFallbackModel(&config.Config{
		Provider: "gemini",
		APIKey:   "gem-key",
		FallbackProviders: []config.FallbackProviderConfig{
			{Provider: "bogus-provider"},
			{Provider: ""},
			{Provider: "openai"}, // different provider, no key -> skipped
			{Provider: "gemini"}, // same provider, inherits key
		},
	})
	if err != nil {
		t.Fatalf("NewFallbackModel: unexpected error: %v", err)
	}
	if len(fm.legs) != 2 {
		t.Errorf("legs: expected 2 (gemini primary + same-provider gemini, bogus/empty/openai skipped), got %d", len(fm.legs))
	}
	if got := fm.Name(); got != "fallback(gemini)" {
		t.Errorf("Name: expected %q, got %q", "fallback(gemini)", got)
	}

	if _, err := NewFallbackModel(&config.Config{Provider: "bogus-primary"}); err == nil {
		t.Error("NewFallbackModel with unsupported primary: expected error, got nil")
	}
	if _, err := NewFallbackModel(nil); err == nil {
		t.Error("NewFallbackModel(nil): expected error, got nil")
	}
}

// ProviderFactory without fallback_providers returns a retry-capable single-
// provider wrapper whose inner provider is the selected backend (unwrapped).
func TestProviderFactoryWithoutFallbackReturnsSingle(t *testing.T) {
	p, err := ProviderFactory(&config.Config{Provider: "gemini"})
	if err != nil {
		t.Fatalf("ProviderFactory: unexpected error: %v", err)
	}
	if _, ok := p.(*FallbackProvider); ok {
		t.Error("ProviderFactory without fallback_providers: expected single provider wrapper, got *FallbackProvider")
	}
	rp, ok := p.(*RetryProvider)
	if !ok {
		t.Fatalf("ProviderFactory without fallback_providers: expected *RetryProvider wrapper, got %T", p)
	}
	if _, ok := unwrapProvider(p).(*GeminiProvider); !ok {
		t.Errorf("ProviderFactory(gemini) inner: expected *GeminiProvider, got %T", rp.inner)
	}
}

// ProviderFactory with fallback_providers returns a *FallbackProvider that
// resolves per-entry fallbacks, skips broken/bogus names, and preserves chain
// order.
func TestProviderFactoryReturnsFallbackProvider(t *testing.T) {
	cfg := &config.Config{
		Provider:  "gemini",
		APIKey:    "test-key",
		BaseURL:   "https://primary.example/v1",
		ModelName: "gemini-3.7-flash",
		FallbackProviders: []config.FallbackProviderConfig{
			{Provider: "bogus-provider"},
			{Provider: "openai", ModelName: "gpt-4o", BaseURL: "https://openai.example/v1", APIKey: "openai-key"},
			{Provider: "openai-compatible", ModelName: "local-model", BaseURL: "http://localhost:11434/v1", APIKey: "local-key"},
			{Provider: "gemini"},
		},
	}
	p, err := ProviderFactory(cfg)
	if err != nil {
		t.Fatalf("ProviderFactory: unexpected error: %v", err)
	}
	fp, ok := p.(*FallbackProvider)
	if !ok {
		t.Fatalf("ProviderFactory with fallback_providers: expected *FallbackProvider, got %T", p)
	}
	if len(fp.links) != 4 {
		t.Fatalf("links: expected 4 (gemini + openai + openai-compatible + gemini legacy, bogus skipped), got %d", len(fp.links))
	}
	wantNames := []string{"gemini", "openai", "openai-compatible", "gemini"}
	for i, want := range wantNames {
		if fp.links[i].providerName != want {
			t.Errorf("link[%d].providerName = %q, want %q", i, fp.links[i].providerName, want)
		}
	}
	if op, ok := fp.links[1].provider.(*OpenAIProvider); !ok || op.BaseURL != "https://openai.example/v1" {
		t.Errorf("link[1] provider = %+v, want OpenAIProvider with entry base_url", fp.links[1].provider)
	}
	if op, ok := fp.links[2].provider.(*OpenAIProvider); !ok || op.BaseURL != "http://localhost:11434/v1" {
		t.Errorf("link[2] provider = %+v, want OpenAIProvider with entry base_url", fp.links[2].provider)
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
	if len(fm.legs) != 4 {
		t.Fatalf("resolved legs = %d, want 4 (all have keys or inherit)", len(fm.legs))
	}
	if fm.legs[0].modelName != "test-model" {
		t.Errorf("primary modelName = %q, want override test-model", fm.legs[0].modelName)
	}
	if fm.legs[1].modelName != "gpt-4o" || fm.legs[1].apiKey != "openai-key" {
		t.Errorf("openai leg = %+v", fm.legs[1])
	}
	if fm.legs[3].modelName != "gemini-3.7-flash" || fm.legs[3].apiKey != "test-key" {
		t.Errorf("legacy same-provider gemini leg = %+v, want default model + inherited key", fm.legs[3])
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
		cfg: &config.Config{Provider: "gemini"},
		links: []fallbackLink{
			{providerName: "gemini", provider: primary, sameProvider: true, primary: true},
			{providerName: "openai", provider: fallback, modelName: "gpt-4o", apiKey: "fb-key", sameProvider: false},
		},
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
	// Fallback leg receives its own model/key, never the primary/override.
	if got := fallback.creates[0]; got.modelName != "gpt-4o" || got.apiKey != "fb-key" {
		t.Errorf("fallback CreateModel args = %+v, want gpt-4o/fb-key", got)
	}
	if got := primary.creates[0]; got.modelName != "stub-model" || got.apiKey != "test-key" {
		t.Errorf("primary CreateModel args = %+v, want override stub-model/test-key", got)
	}
}

// Each leg's resolved model is written into a per-attempt copy of the request
// (ADK adapters prefer req.Model over the constructor model), while the
// caller's request object remains untouched.
func TestFallbackModelAppliesLegModelToRequestCopy(t *testing.T) {
	primary := &stubProvider{name: "primary", genErr: fmt.Errorf("primary down")}
	fallbackResp := resp()
	fallback := &stubProvider{name: "fallback", responses: []*model.LLMResponse{fallbackResp}}
	fm := &FallbackModel{
		cfg: &config.Config{Provider: "gemini"},
		legs: []fallbackLeg{
			{providerName: "gemini", provider: primary, modelName: "primary-model"},
			{providerName: "openai", provider: fallback, modelName: "fallback-model"},
		},
	}
	req := &model.LLMRequest{Model: "fallback(gemini)"}
	var responses []*model.LLMResponse
	var gotErr error
	for r, err := range fm.GenerateContent(context.Background(), req, true) {
		if err != nil {
			gotErr = err
			continue
		}
		responses = append(responses, r)
	}
	if gotErr != nil {
		t.Fatalf("unexpected error: %v", gotErr)
	}
	if len(responses) != 1 || responses[0] != fallbackResp {
		t.Fatalf("responses = %v, want fallback response", responses)
	}
	if req.Model != "fallback(gemini)" {
		t.Errorf("caller request Model mutated to %q, want fallback(gemini)", req.Model)
	}
	if len(primary.requestModels) != 1 || primary.requestModels[0] != "primary-model" {
		t.Errorf("primary request models = %v, want [primary-model]", primary.requestModels)
	}
	if len(fallback.requestModels) != 1 || fallback.requestModels[0] != "fallback-model" {
		t.Errorf("fallback request models = %v, want [fallback-model]", fallback.requestModels)
	}
}

// Validation-rejected fallback links (e.g. openai-compatible with whitespace
// model_name) are removed from the execution chain by both ValidateConfig and
// NewFallbackModel, so they cannot consume the shared attempt budget; primary
// validation errors stay fatal.
func TestFallbackValidationRejectedLinksExcludedFromExecution(t *testing.T) {
	cfg := &config.Config{
		Provider: "gemini",
		APIKey:   "primary-key",
		FallbackProviders: []config.FallbackProviderConfig{
			{Provider: "openai-compatible", ModelName: "   ", BaseURL: "http://localhost:11434/v1", APIKey: "local-key"},
			{Provider: "openai", ModelName: "gpt-4o", APIKey: "openai-key"},
		},
	}
	links, err := buildFallbackChain(cfg, providerForName)
	if err != nil {
		t.Fatalf("buildFallbackChain: %v", err)
	}
	fp := &FallbackProvider{cfg: cfg, links: links}
	if err := fp.ValidateConfig(cfg); err != nil {
		t.Fatalf("ValidateConfig: %v", err)
	}
	if len(fp.links) != 2 {
		t.Fatalf("links after ValidateConfig = %d, want 2 (primary + valid openai; invalid openai-compatible removed)", len(fp.links))
	}
	if fp.links[1].providerName != "openai" {
		t.Errorf("kept fallback = %q, want openai", fp.links[1].providerName)
	}
	m, err := fp.CreateModel(context.Background(), "gemini-3.7-flash", "primary-key")
	if err != nil {
		t.Fatalf("CreateModel: %v", err)
	}
	fm, ok := m.(*FallbackModel)
	if !ok {
		t.Fatalf("CreateModel model = %T, want *FallbackModel", m)
	}
	if len(fm.legs) != 2 || fm.legs[1].providerName != "openai" {
		t.Fatalf("execution legs = %+v, want primary + openai only", fm.legs)
	}

	fm2, err := NewFallbackModel(cfg)
	if err != nil {
		t.Fatalf("NewFallbackModel: %v", err)
	}
	if len(fm2.legs) != 2 || fm2.legs[1].providerName != "openai" {
		t.Fatalf("NewFallbackModel legs = %+v, want primary + openai only", fm2.legs)
	}
	if _, err := NewFallbackModel(&config.Config{Provider: "gemini"}); err == nil {
		t.Error("NewFallbackModel with invalid primary config: expected fatal error, got nil")
	}
}

// Startup log formatting uses provider names and models only, never keys or
// base URLs.
func TestFormatFallbackChainForLogRedactsSecrets(t *testing.T) {
	cfg := &config.Config{
		Provider:  "gemini",
		ModelName: "gemini-3.7-flash",
		APIKey:    providerFixtureValue,
		FallbackProviders: []config.FallbackProviderConfig{
			{Provider: "openai", ModelName: "gpt-4o", BaseURL: "https://private.example/v1", APIKey: providerFixtureValue},
			{Provider: "openai-compatible"},
		},
	}
	out := formatFallbackChainForLog(cfg)
	if !strings.Contains(out, "gemini(gemini-3.7-flash)") {
		t.Errorf("log output missing primary name/model: %q", out)
	}
	if !strings.Contains(out, "openai(gpt-4o)") {
		t.Errorf("log output missing fallback name/model: %q", out)
	}
	if strings.Contains(out, providerFixtureValue) {
		t.Errorf("log output leaked a key: %q", out)
	}
	if strings.Contains(out, "private.example") {
		t.Errorf("log output leaked a base URL: %q", out)
	}
}

// Vision models are built from a single-provider config copy: fallback entries
// are cleared so a vision model can never be a *FallbackModel.
func TestBuildVisionModelSingleProviderNoFallback(t *testing.T) {
	cfg := &config.Config{
		Provider:    "gemini",
		ModelName:   "gemini-3.7-flash",
		APIKey:      providerFixtureValue,
		VisionModel: "gemini-2.5-flash",
		FallbackProviders: []config.FallbackProviderConfig{
			{Provider: "openai", APIKey: providerFixtureValue},
		},
	}
	var capturedMain LLMProvider
	var capturedCfg *config.Config
	stub := &stubProvider{name: "vision-stub", responses: []*model.LLMResponse{resp()}}
	vm, err := buildVisionModel(context.Background(), cfg, func(main LLMProvider, vc *config.Config) LLMProvider {
		capturedMain = main
		capturedCfg = vc
		return stub
	})
	if err != nil {
		t.Fatalf("buildVisionModel: %v", err)
	}
	if _, isFallback := vm.(*FallbackModel); isFallback {
		t.Error("vision model must never be *FallbackModel")
	}
	if _, isFallback := capturedMain.(*FallbackProvider); isFallback {
		t.Error("vision main provider must be single-provider, got *FallbackProvider")
	}
	if _, ok := unwrapProvider(capturedMain).(*GeminiProvider); !ok {
		t.Errorf("vision main provider inner = %T, want *GeminiProvider", unwrapProvider(capturedMain))
	}
	if capturedCfg == nil || len(capturedCfg.FallbackProviders) != 0 {
		t.Errorf("vision resolve config must have FallbackProviders cleared: %+v", capturedCfg)
	}
	if len(cfg.FallbackProviders) != 1 {
		t.Error("buildVisionModel mutated original config fallback entries")
	}

	// Real single-provider model creation for an OpenAI primary stays a
	// non-fallback model.
	cfgOpenAI := &config.Config{
		Provider:          "openai",
		ModelName:         "gpt-4o",
		APIKey:            providerFixtureValue,
		VisionModel:       "gpt-4o-mini",
		FallbackProviders: []config.FallbackProviderConfig{{Provider: "gemini", APIKey: providerFixtureValue}},
	}
	vm, err = buildVisionModel(context.Background(), cfgOpenAI, func(main LLMProvider, vc *config.Config) LLMProvider {
		return main
	})
	if err != nil {
		t.Skipf("offline OpenAI model construction unavailable: %v", err)
	}
	if _, isFallback := vm.(*FallbackModel); isFallback {
		t.Error("vision model from primary provider must not be *FallbackModel")
	}
}
