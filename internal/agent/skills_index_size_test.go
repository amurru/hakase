package agent

import (
	"strings"
	"testing"
	"unicode/utf8"

	"amurru/hakase/internal/config"
	hctx "amurru/hakase/internal/context"
	"amurru/hakase/internal/skill"
)

// TestSkillsIndexFormatOverheadIsBounded pins what this change actually
// controls: block-level framing (one pair for the whole index, D6) instead of
// per-entry framing, independent of description length and skill mix.
//
// An absolute bytes/skill ceiling can pass trivially because clamped
// descriptions can make the raw-length delta negative, and a per-entry
// framing regression could slip under a loose bound. Instead compute the
// per-entry alternative in the test itself (each clamped description wrapped
// individually with <UNTRUSTED_DATA>) and require the block form to be
// cheaper by a margin that scales with the number of entries. Every entry a
// per-entry format adds costs one full frame pair (~37 bytes); the block form
// pays that frame once, saving (N-1) frames.
func TestSkillsIndexFormatOverheadIsBounded(t *testing.T) {
	md := skill.DiscoverMarkdownSkills(".", nil, func(string) {})
	if len(md) == 0 {
		t.Skip("no markdown skills discovered")
	}
	// Force eager mode to test per-skill overhead regardless of skill count.
	cfg := &config.Config{SkillsIndexMode: "eager"}
	block := getSkillsPrompt(md, func(string) {}, cfg)

	// Compute the old per-entry framing cost over the discovered skills:
	// every entry description wrapped individually instead of one block frame.
	var perEntryExtra int
	for _, s := range md {
		desc := clampDescription(s.Frontmatter.Description, 300)
		perEntryExtra += len(hctx.WrapUntrustedData(desc)) - len(desc)
	}
	// The current block form strips the one outer frame to compare the same
	// plain body against the per-entry alternative.
	plainBlockLen := len(block) - len("\n<UNTRUSTED_DATA>\n") - len("\n</UNTRUSTED_DATA>\n")
	perEntryAlternativeLen := plainBlockLen + perEntryExtra
	// Each extra entry should save roughly one frame pair; use a conservative
	// 20-byte margin per additional entry so any skill mix tolerates content
	// byte differences while still failing if per-entry framing returns.
	if len(md) > 1 {
		minSavings := 20 * (len(md) - 1)
		savings := perEntryAlternativeLen - len(block)
		if savings < minSavings {
			t.Errorf("block framing saves only %d bytes over per-entry framing for %d skills (index %d bytes, per-entry alternative %d bytes), want at least %d - per-entry UNTRUSTED_DATA markers are probably back",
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
// The remaining bulk is the skill descriptions themselves plus the per-entry
// <UNTRUSTED_DATA> marker, which is a security control and stays. Going lower
// means truncating descriptions, which trades skill-selection quality for
// tokens and should be validated against real sessions rather than guessed at.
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
