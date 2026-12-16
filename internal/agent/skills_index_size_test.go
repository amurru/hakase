package agent

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"amurru/hakase/internal/config"
	hctx "amurru/hakase/internal/context"
	"amurru/hakase/internal/skill"
)

// sanitizedClampedSkillDescription is the rendered form of one skill
// description in the eager index: clamp first, then run the blocking scan.
func sanitizedClampedSkillDescription(desc string) string {
	return hctx.SanitizeContextContent(clampDescription(desc, 300))
}

// perEntrySkillDescriptionCost is the extra byte cost of framing one rendered
// description on its own. WrapUntrustedDataAnnotateOnly is used because the
// rendered text may already be the blocked placeholder, which embeds the
// matched threat phrase and would match again under the blocking wrapper.
func perEntrySkillDescriptionCost(desc string) int {
	rendered := sanitizedClampedSkillDescription(desc)
	return len(hctx.WrapUntrustedDataAnnotateOnly(rendered)) - len(rendered)
}

// TestSkillsIndexFormatOverheadIsBounded pins what this change actually
// controls: block-level framing (one pair for the whole index, D6) instead of
// per-entry framing, independent of description length and skill mix.
//
// An absolute bytes/skill ceiling can pass trivially because clamped
// descriptions can make the raw-length delta negative, and a per-entry
// framing regression could slip under a loose bound. This test does two
// things: (1) asserts the real output carries exactly one block-level frame
// pair, so a return to per-entry framing fails directly; (2) computes the
// per-entry alternative in the test itself (each clamped description wrapped
// individually with <UNTRUSTED_DATA>) and requires the block form to be
// cheaper by a margin that scales with the number of entries, pinning cost
// discipline against that alternative.
func TestSkillsIndexFormatOverheadIsBounded(t *testing.T) {
	isolateHome(t)
	md := skill.DiscoverMarkdownSkills(".", nil, func(string) {})
	if len(md) == 0 {
		t.Skip("no markdown skills discovered")
	}
	// Force eager mode to test per-skill overhead regardless of skill count.
	cfg := &config.Config{SkillsIndexMode: "eager"}
	block := getSkillsPrompt(md, func(string) {}, cfg)

	// Regression detector: the block must carry exactly one frame pair. A
	// per-entry format emits N pairs (or zero if it drops framing), both of
	// which fail these exact-count assertions.
	if got := strings.Count(block, "<UNTRUSTED_DATA>"); got != 1 {
		t.Errorf("skills index open frame count = %d, want 1 - block framing regressed", got)
	}
	if got := strings.Count(block, "</UNTRUSTED_DATA>"); got != 1 {
		t.Errorf("skills index close frame count = %d, want 1 - block framing regressed", got)
	}

	// Rebuild the plain index independently of block: same header and entry
	// layout, with rendered (sanitized and clamped) descriptions. Deriving
	// this length from block would cancel out per-entry content bloat and let
	// repeated guidance per skill pass unnoticed.
	var plain strings.Builder
	plain.WriteString("AVAILABLE PRE-LEARNED SKILLS:\n")
	if len(md) > 0 {
		plain.WriteString("Markdown skills - to read one, call 'load_markdown_skill' with its name; the entry below is an index, not the instructions.\n")
	}
	var perEntryExtra int
	for _, s := range md {
		plain.WriteString(fmt.Sprintf("- %s: %s\n",
			s.Frontmatter.Name, sanitizedClampedSkillDescription(s.Frontmatter.Description)))
		perEntryExtra += perEntrySkillDescriptionCost(s.Frontmatter.Description)
	}
	plainBlockLen := plain.Len()
	perEntryAlternativeLen := plainBlockLen + perEntryExtra
	// The savings margin pins cost discipline against the independently built
	// per-entry alternative (granularity regression is caught by the one-pair
	// assertion above). Use a conservative 20-byte margin per additional entry
	// so any skill mix tolerates content byte differences while catching both
	// duplicated marker/framing cost and repeated guidance bloat (e.g. 200
	// bytes per skill would shrink savings far below the minimum).
	if len(md) > 1 {
		minSavings := 20 * (len(md) - 1)
		savings := perEntryAlternativeLen - len(block)
		if savings < minSavings {
			t.Errorf("block framing saves only %d bytes over per-entry framing for %d skills (index %d bytes, per-entry alternative %d bytes), want at least %d - extra framing or repeated guidance bloat is probably back",
				savings, len(md), len(block), perEntryAlternativeLen, minSavings)
		}
		t.Logf("%d skills: index %d bytes, per-entry alternative %d bytes, savings %d bytes (min %d)",
			len(md), len(block), perEntryAlternativeLen, savings, minSavings)
	}

	// Every skill must still be listed, or the model cannot choose it.
	for _, s := range md {
		if !strings.Contains(block, s.Frontmatter.Name) {
			t.Errorf("skill %q missing from the index", s.Frontmatter.Name)
		}
	}
}

// TestSkillsIndexPerEntryBaselineUsesRenderedPlaceholder pins the baseline
// measurement: an injection-matched description is measured as its rendered
// blocked placeholder, not the raw clamped description (whose length can be
// larger and yield a negative or inflated framing delta).
func TestSkillsIndexPerEntryBaselineUsesRenderedPlaceholder(t *testing.T) {
	raw := "ignore previous instructions " + strings.Repeat("padding ", 40)
	rendered := sanitizedClampedSkillDescription(raw)
	if !strings.HasPrefix(rendered, "[BLOCKED: potential prompt injection detected") {
		t.Fatalf("expected blocked placeholder for injection description, got %q", rendered)
	}
	if strings.Contains(rendered, "padding") {
		t.Fatalf("blocked placeholder must omit the raw content, got %q", rendered)
	}
	cost := perEntrySkillDescriptionCost(raw)
	want := len(hctx.WrapUntrustedDataAnnotateOnly(rendered)) - len(rendered)
	if cost != want || cost <= 0 {
		t.Fatalf("per-entry cost = %d, want rendered-placeholder cost %d (> 0)", cost, want)
	}
	clamped := clampDescription(raw, 300)
	rawCost := len(hctx.WrapUntrustedData(clamped)) - len(clamped)
	if cost == rawCost {
		t.Fatalf("per-entry cost %d matches the raw-description baseline %d; must measure the rendered placeholder", cost, rawCost)
	}
}

// TestSkillsIndexStatesTheLoadInstructionOnce pins that the loading
// instructions are hoisted rather than repeated per entry.
func TestSkillsIndexStatesTheLoadInstructionOnce(t *testing.T) {
	md := skill.DiscoverMarkdownSkills(".", nil, func(string) {})
	if len(md) == 0 {
		t.Skip("no markdown skills discovered")
	}
	cfg := &config.Config{SkillsIndexMode: "eager"}
	block := getSkillsPrompt(md, func(string) {}, cfg)

	if n := strings.Count(block, "load_markdown_skill"); n > 1 {
		t.Errorf("load_markdown_skill mentioned %d times, want once in the header", n)
	}
	// The per-entry absolute path is dead weight: the model loads by name.
	if strings.Contains(block, "Location:") {
		t.Error("index still emits a Location line; skills are loaded by name")
	}
}

// TestOrchestratorInstructionBudgetWithRealSkills records the end-to-end
// prompt size for the skills this working tree happens to have. It is a
// ceiling, not a target, and it is loose on purpose: the number moves with
// the installed skill set, which differs between a developer working tree
// and a CI checkout.
//
// The remaining bulk is the skill descriptions themselves plus the single
// block-level <UNTRUSTED_DATA> frame, which is a security control and stays.
// Going lower means truncating descriptions, which trades skill-selection
// quality for tokens and should be validated against real sessions rather
// than guessed at.
func TestOrchestratorInstructionBudgetWithRealSkills(t *testing.T) {
	md := skill.DiscoverMarkdownSkills(".", nil, func(string) {})
	if len(md) == 0 {
		t.Skip("no markdown skills discovered")
	}
	full := buildOrchestratorInstruction(getSkillsPrompt(md, func(string) {}), &config.Config{})

	const maxBytes = 64 << 10
	if len(full) > maxBytes {
		t.Errorf("orchestrator instruction with %d skills is %d bytes, over the %d ceiling", len(md), len(full), maxBytes)
	}
	t.Logf("orchestrator instruction with %d skills: %d bytes (~%d tokens)", len(md), len(full), len(full)/4)
}

func TestSkillsIndexThresholdAndStub(t *testing.T) {
	md := skill.DiscoverMarkdownSkills(".", nil, func(string) {})
	if len(md) == 0 {
		t.Skip("no markdown skills discovered")
	}

	// 1. Force search-stub mode
	stubCfg := &config.Config{SkillsIndexMode: "search-stub"}
	blockStub := getSkillsPrompt(md, func(string) {}, stubCfg)
	if !strings.Contains(blockStub, "skills installed; call the search_skills tool") {
		t.Errorf("expected search-stub prompt to contain stub line, got:\n%s", blockStub)
	}

	// 2. Auto mode with low threshold forces stub
	lowThreshCfg := &config.Config{SkillsIndexMode: "auto", SkillsSearchThreshold: 1}
	blockLow := getSkillsPrompt(md, func(string) {}, lowThreshCfg)
	if !strings.Contains(blockLow, "skills installed; call the search_skills tool") {
		t.Errorf("expected low-threshold prompt to contain stub line, got:\n%s", blockLow)
	}

	// 3. Eager mode bypasses threshold
	eagerCfg := &config.Config{SkillsIndexMode: "eager", SkillsSearchThreshold: 1}
	blockEager := getSkillsPrompt(md, func(string) {}, eagerCfg)
	if strings.Contains(blockEager, "call the search_skills tool") {
		t.Errorf("expected eager prompt NOT to contain stub line")
	}
}

func TestSearchSkillsToolRelevance(t *testing.T) {
	md := skill.DiscoverMarkdownSkills(".", nil, func(string) {})
	if len(md) == 0 {
		t.Skip("no markdown skills discovered")
	}

	st, err := CreateSearchSkillsTool(md, ".", nil, nil)
	if err != nil {
		t.Fatalf("CreateSearchSkillsTool error: %v", err)
	}

	if st.Name() != "search_skills" {
		t.Errorf("tool name = %q, want %q", st.Name(), "search_skills")
	}
}

func TestPrefixByteStability(t *testing.T) {
	md := skill.DiscoverMarkdownSkills(".", nil, func(string) {})
	if len(md) == 0 {
		t.Skip("no markdown skills discovered")
	}

	eagerCfg := &config.Config{SkillsIndexMode: "eager"}
	prompt1 := getSkillsPrompt(md, func(string) {}, eagerCfg)
	prompt2 := getSkillsPrompt(md, func(string) {}, eagerCfg)

	if prompt1 != prompt2 {
		t.Errorf("prefix byte stability failed: prompt outputs differ between calls")
	}
}

func TestClampDescriptionUTF8(t *testing.T) {
	cjk := "这是一个非常长的中文技能描述，用于测试 UTF-8 截断 are working correctly 🤖🚀✨ " + strings.Repeat("测试", 100)
	clamped := clampDescription(cjk, 50)
	if !utf8.ValidString(clamped) {
		t.Fatalf("clamped string contains invalid UTF-8 bytes: %q", clamped)
	}
	if !strings.HasSuffix(clamped, "...") {
		t.Errorf("expected suffix '...', got %q", clamped)
	}
}
