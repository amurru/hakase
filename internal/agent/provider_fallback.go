package agent

import (
	"amurru/hakase/internal/config"
	"amurru/hakase/internal/util"
	"context"
	"fmt"
	"iter"
	"log"
	"strings"

	"google.golang.org/adk/v2/model"
)

// providerResolver constructs a single LLMProvider for the given provider name
// and base URL. Production uses providerForName; tests inject stub providers.
type providerResolver func(providerName, baseURL string) (LLMProvider, error)

// normalizeProviderName maps the empty provider default to gemini, mirroring
// providerForName. Fallback key inheritance and same-provider checks compare
// normalized names so an empty primary counts as gemini.
func normalizeProviderName(name string) string {
	if name == "" {
		return "gemini"
	}
	return name
}

// fallbackLink is one unresolved chain link (primary + fallbacks) produced by
// buildFallbackChain before model/key resolution. sameProvider is true only
// when the link's normalized provider equals the normalized primary provider;
// it gates inheritance of the primary key and base_url.
type fallbackLink struct {
	providerName string
	provider     LLMProvider
	modelName    string // explicit entry model_name (empty for legacy strings/primary)
	baseURL      string // resolved base_url (entry override or inherited primary)
	apiKey       string // explicit entry api_key (empty for legacy strings/primary)
	sameProvider bool
	primary      bool
}

// fallbackLeg is one fully resolved chain leg: the primary's CreateModel
// overrides are already applied to the primary leg only, and every fallback
// leg owns its provider/model/base_url/api_key.
type fallbackLeg struct {
	providerName string
	provider     LLMProvider
	modelName    string
	apiKey       string
	baseURL      string
}

// buildFallbackChain builds the ordered base links for cfg. The primary
// provider is strict (an error fails construction); broken or empty fallback
// names are skipped with a warning and never fail. Entries are resolved
// independently under B4/B5: same-provider links inherit the primary base_url
// when their own is empty, while different-provider links get their default
// endpoint and never inherit the primary model/base_url/key.
func buildFallbackChain(cfg *config.Config, resolve providerResolver) ([]fallbackLink, error) {
	if cfg == nil {
		return nil, fmt.Errorf("fallback: nil config")
	}
	primaryProvider, err := resolve(cfg.Provider, cfg.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("fallback: primary provider: %w", err)
	}
	primaryName := normalizeProviderName(cfg.Provider)
	links := []fallbackLink{{
		providerName: primaryName,
		provider:     primaryProvider,
		baseURL:      cfg.BaseURL,
		sameProvider: true,
		primary:      true,
	}}
	for _, entry := range cfg.FallbackProviders {
		name := entry.Provider
		if name == "" {
			log.Printf("fallback: skipping fallback provider with empty name")
			continue
		}
		sameProvider := normalizeProviderName(name) == primaryName
		baseURL := entry.BaseURL
		if baseURL == "" && sameProvider {
			baseURL = cfg.BaseURL
		}
		p, err := resolve(name, baseURL)
		if err != nil {
			log.Printf("fallback: skipping broken fallback provider %q: %v", name, err)
			continue
		}
		links = append(links, fallbackLink{
			providerName: name,
			provider:     p,
			modelName:    entry.ModelName,
			baseURL:      baseURL,
			apiKey:       entry.APIKey,
			sameProvider: sameProvider,
		})
	}
	return links, nil
}

// resolveFallbackLegs resolves base links into legs. primaryModelOverride and
// primaryKeyOverride (the CreateModel arguments) apply ONLY to the primary
// leg. Fallback legs use their own model_name or provider default, their own
// base_url, and either their explicit api_key or - only when sameProvider -
// the primary effective key. Different-provider links without a key and
// openai-compatible links without a model_name are skipped with a loud
// warning naming provider/model (never secrets), and the next entry is tried.
func resolveFallbackLegs(cfg *config.Config, links []fallbackLink, primaryModelOverride, primaryKeyOverride string) []fallbackLeg {
	if len(links) == 0 {
		return nil
	}
	primary := links[0]
	primaryKey := primaryKeyOverride
	if primaryKey == "" && cfg != nil {
		primaryKey = cfg.APIKey
	}
	primaryModel := primaryModelOverride
	if primaryModel == "" && cfg != nil {
		primaryModel = cfg.ModelName
	}
	if primaryModel == "" {
		primaryModel = primary.provider.GetDefaultModel()
	}
	legs := make([]fallbackLeg, 0, len(links))
	legs = append(legs, fallbackLeg{
		providerName: primary.providerName,
		provider:     primary.provider,
		modelName:    primaryModel,
		apiKey:       primaryKey,
		baseURL:      primary.baseURL,
	})
	for _, link := range links[1:] {
		modelName := link.modelName
		if modelName == "" {
			modelName = config.DefaultModelForProvider(link.providerName)
		}
		if modelName == "" {
			log.Printf("fallback: skipping fallback provider %s: missing model_name", link.providerName)
			continue
		}
		apiKey := link.apiKey
		if apiKey == "" {
			if link.sameProvider {
				apiKey = primaryKey
			} else {
				log.Printf("fallback: skipping fallback provider %s (%s): missing api_key", link.providerName, modelName)
				continue
			}
		}
		legs = append(legs, fallbackLeg{
			providerName: link.providerName,
			provider:     link.provider,
			modelName:    modelName,
			apiKey:       apiKey,
			baseURL:      link.baseURL,
		})
	}
	return legs
}

// FallbackProvider is an LLMProvider that fans CreateModel out over an
// ordered provider chain (primary first, then fallbacks). It is returned by
// ProviderFactory when cfg.FallbackProviders is non-empty; every model it
// creates is a *FallbackModel, so per-request provider outages fall over to
// the next provider in the chain instead of failing the run.
type FallbackProvider struct {
	cfg   *config.Config
	links []fallbackLink
}

// CreateModel returns a fallback-aware model for the requested model name and
// API key. The requested values override the stored config for the primary
// leg only; fallback legs always use their own resolved model/key.
func (p *FallbackProvider) CreateModel(ctx context.Context, modelName, apiKey string) (model.LLM, error) {
	fc := *p.cfg
	legs := resolveFallbackLegs(&fc, p.links, modelName, apiKey)
	return &FallbackModel{cfg: &fc, legs: legs}, nil
}

// ValidateConfig validates the primary provider strictly; a broken optional
// fallback (or one skipped by resolution) logs a warning and is skipped,
// never failing startup. Each resolved fallback leg is validated with a copied
// config carrying its resolved Provider, ModelName, BaseURL, and APIKey.
func (p *FallbackProvider) ValidateConfig(cfg *config.Config) error {
	if len(p.links) == 0 {
		return fmt.Errorf("fallback: no providers configured")
	}
	if err := p.links[0].provider.ValidateConfig(cfg); err != nil {
		return err
	}
	legs := resolveFallbackLegs(cfg, p.links, "", "")
	for _, leg := range legs[1:] {
		fc := *cfg
		fc.Provider = leg.providerName
		fc.ModelName = leg.modelName
		fc.BaseURL = leg.baseURL
		fc.APIKey = leg.apiKey
		if err := leg.provider.ValidateConfig(&fc); err != nil {
			log.Printf("fallback: skipping invalid fallback provider %s (%s): %v", leg.providerName, leg.modelName, err)
		}
	}
	return nil
}

// GetDefaultModel returns the primary provider's default model.
func (p *FallbackProvider) GetDefaultModel() string {
	if len(p.links) == 0 {
		return ""
	}
	return p.links[0].provider.GetDefaultModel()
}

// GetModelInfo reports the primary provider's model info; capability labels
// (context window, vision) describe the model the run starts on.
func (p *FallbackProvider) GetModelInfo(ctx context.Context, cfg *config.Config, modelName string) (*ModelInfo, error) {
	if len(p.links) == 0 {
		return nil, fmt.Errorf("fallback: no providers configured")
	}
	return p.links[0].provider.GetModelInfo(ctx, cfg, modelName)
}

// FallbackModel wraps a primary model with an ordered chain of resolved
// provider legs. GenerateContent yields from the primary; if the FIRST yielded
// value is a non-nil error (or the stream is empty), the next leg in the chain
// is tried. Once a leg yields a successful response, the rest of its stream is
// passed through untouched: an iterator cannot be rewound, so a mid-stream
// error is terminal and cannot be retried.
//
// Wiring: ProviderFactory returns a *FallbackProvider (whose CreateModel
// yields a *FallbackModel) whenever cfg.FallbackProviders is non-empty, so
// SetupRunner and every other ProviderFactory consumer get fallback behavior
// with no per-callsite wrapping.
type FallbackModel struct {
	cfg  *config.Config
	legs []fallbackLeg
}

// NewFallbackModel builds a FallbackModel from cfg. The primary provider is
// strict; each fallback entry is resolved per-entry (B4/B5) and skipped with
// a warning when broken or missing a key for a different provider. An error is
// returned only when no primary provider can be built.
func NewFallbackModel(cfg *config.Config) (*FallbackModel, error) {
	if cfg == nil {
		return nil, fmt.Errorf("fallback: nil config")
	}
	links, err := buildFallbackChain(cfg, providerForName)
	if err != nil {
		return nil, err
	}
	legs := resolveFallbackLegs(cfg, links, "", "")
	if len(legs) == 0 {
		return nil, fmt.Errorf("fallback: no providers available")
	}
	return &FallbackModel{cfg: cfg, legs: legs}, nil
}

// Name returns a descriptive name identifying the primary provider.
func (fm *FallbackModel) Name() string {
	return fmt.Sprintf("fallback(%s)", fm.cfg.Provider)
}

// Capabilities reports no optional capabilities. A request may be served by
// any provider in the chain, and a capability may only be claimed if every
// one of them supports it - but a provider's capabilities are only known
// from a created model, and Capabilities must be side-effect free. Claiming
// nothing is the fail-closed answer: ADK then uses its portable path
// (instructing the model to answer through a synthetic function tool)
// instead of sending a native output schema plus tools to a fallback that
// might reject them.
func (fm *FallbackModel) Capabilities() model.Capabilities {
	return model.Capabilities{}
}

// GenerateContent yields from the primary leg and falls back on the first
// yielded error (or an empty stream). Errors after the first successful
// response are passed through - mid-stream failures cannot be retried.
// Every fall-through is logged (stderr + structured debug log) so a
// primary-provider outage is visible in the logs, not silent.
func (fm *FallbackModel) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		var lastErr error
		total := len(fm.legs)
		for i, leg := range fm.legs {
			if ctx.Err() != nil {
				if lastErr == nil {
					lastErr = ctx.Err()
				}
				break
			}
			m, err := leg.provider.CreateModel(ctx, leg.modelName, leg.apiKey)
			if err != nil {
				lastErr = fmt.Errorf("create model: %w", err)
				logFallback(i, total, lastErr)
				continue
			}
			first, ok := pullFirst(m.GenerateContent(ctx, req, stream))
			if !ok {
				lastErr = fmt.Errorf("empty stream")
				logFallback(i, total, lastErr)
				continue
			}
			if first.err != nil {
				first.stop()
				lastErr = first.err
				logFallback(i, total, lastErr)
				continue
			}
			// First response succeeded: stream the rest, no fallback. stop is
			// idempotent, so releasing the pull iterator on every exit path is
			// safe even when the consumer aborts early.
			if !yield(first.resp, nil) {
				first.stop()
				return
			}
			for resp, err := range first.rest {
				if !yield(resp, err) {
					first.stop()
					return
				}
			}
			first.stop()
			return
		}
		if lastErr == nil {
			lastErr = fmt.Errorf("no providers configured")
		}
		yield(nil, fmt.Errorf("all providers failed: %w", lastErr))
	}
}

// formatFallbackChainForLog renders the primary and fallback chain for startup
// logging using provider names and models only: never api keys or base URLs.
func formatFallbackChainForLog(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	primaryName := normalizeProviderName(cfg.Provider)
	primaryModel := cfg.ModelName
	if primaryModel == "" {
		primaryModel = config.DefaultModelForProvider(cfg.Provider)
	}
	parts := make([]string, 0, 1+len(cfg.FallbackProviders))
	parts = append(parts, formatProviderModelForLog(primaryName, primaryModel))
	for _, entry := range cfg.FallbackProviders {
		name := entry.Provider
		model := entry.ModelName
		if model == "" {
			model = config.DefaultModelForProvider(name)
		}
		parts = append(parts, formatProviderModelForLog(name, model))
	}
	return strings.Join(parts, " -> ")
}

func formatProviderModelForLog(name, model string) string {
	if name == "" {
		name = "(empty)"
	}
	if model == "" {
		return name
	}
	return name + "(" + model + ")"
}

// logFallback records one fall-through to the next provider in the chain.
// attempt is the zero-based index of the provider that just failed. When more
// providers remain, the message names the retry; on the last provider it
// names the terminal failure. Logged to stderr (always on) and the structured
// debug log (dev mode) so a primary-provider outage is visible, not silent.
func logFallback(attempt, total int, err error) {
	if attempt+1 < total {
		log.Printf("fallback: provider %d/%d failed (%v), trying next provider", attempt+1, total, err)
		util.DebugEvent("provider_fallback", "attempt", attempt+1, "providers", total, "error", err.Error(), "retry", true)
		return
	}
	log.Printf("fallback: provider %d/%d failed (%v), no more providers", attempt+1, total, err)
	util.DebugEvent("provider_fallback", "attempt", attempt+1, "providers", total, "error", err.Error(), "retry", false)
}

// firstValue holds the eagerly-pulled first pair of a provider stream plus a
// seq for the remaining pairs and a stop function releasing the underlying
// pull iterator.
type firstValue struct {
	resp *model.LLMResponse
	err  error
	rest iter.Seq2[*model.LLMResponse, error]
	stop func()
}

// pullFirst eagerly pulls the first pair from seq via iter.Pull2 so the
// caller can decide whether to fall back before any stream is consumed. rest
// chains the remaining pairs of the SAME underlying stream (no restart), and
// stop must be called when rest is not consumed so the pull iterator is
// released. stop is idempotent.
func pullFirst(seq iter.Seq2[*model.LLMResponse, error]) (firstValue, bool) {
	next, stop := iter.Pull2(seq)
	resp, err, ok := next()
	if !ok {
		stop()
		return firstValue{}, false
	}
	rest := func(yield func(*model.LLMResponse, error) bool) {
		defer stop()
		for {
			r, e, ok := next()
			if !ok {
				return
			}
			if !yield(r, e) {
				return
			}
		}
	}
	return firstValue{resp: resp, err: err, rest: rest, stop: stop}, true
}
