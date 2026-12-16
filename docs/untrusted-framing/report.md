# Report: proportionate tool-result framing

Implements `docs/untrusted-framing/spec.md` (D1, D3, D6) through
`docs/untrusted-framing/tasks.md` UF-001..UF-010.

## Corpus method

Fixtures live under `internal/agent/testdata/framing_corpus/` (multi-hit
search, file read, command output, skill index with 20 entries, short
payloads, forged tags, metadata-only). `TestFramingCorpusMeasurement` in
`internal/agent/framing_measure_test.go` is pure counting and hermetic: it
loads each fixture as a `FunctionResponse.Response` map, runs
`ToolResultGuard`, counts live `<UNTRUSTED_DATA>` opening markers in the
resulting strings, and measures the canonical JSON encoding (sorted keys, no
HTML escaping) before and after. It asserts metadata-only stays zero/unchanged
and every content fixture emits at least one frame with balanced open/close
tags.

## Before and after

Baseline is the pre-change recursive per-string walk (Phase 0). After is the
depth-1 framing guard (Phase 4).

| Fixture | Baseline frames | Baseline bytes (before -> after) | After frames | After bytes (before -> after) |
| --- | ---: | ---: | ---: | ---: |
| multi_hit_search | 25 | 1731 -> 2756 | 2 | 1731 -> 1911 |
| skill_index_20 | 41 | 2241 -> 3922 | 2 | 2241 -> 2485 |
| command_output | 2 | 126 -> 208 | 2 | 126 -> 208 |
| file_read | 3 | 167 -> 290 | 3 | 167 -> 290 |
| short_payloads | 2 | 19 -> 101 | 2 | 19 -> 101 |
| forged_tags | 2 | 110 -> 204 | 2 | 110 -> 218 |
| metadata_only | 0 | 41 -> 41 | 0 | 41 -> 41 |
| **Total** | **75** | **4435 -> 7522** | **13** | **4435 -> 5254** |

Notes:

- Frames drop 75 -> 13 (82% fewer) on the corpus; framed output shrinks
  7522 -> 5254 bytes (30%). The savings concentrate on multi-hit search
  (25 -> 2 frames) and the 20-entry skill index (41 -> 2 frames).
- Single-string responses (`command_output`, `file_read`, `short_payloads`)
  keep the same frame count and bytes: there is no length exemption.
- `forged_tags` stays at 2 frames; bytes rise slightly (204 -> 218) because the
  nested container is serialized as JSON with its smuggled tags escaped
  before the single outer frame, so no live inner tag survives.

## Skill index availability and budget (D6, UF-007)

The eager index sanitizes each entry's clamped description with
`SanitizeContextContent` before appending it, then wraps the assembled block
once with `WrapUntrustedDataAnnotateOnly`. One description matching an
injection pattern is therefore replaced by the blocked placeholder alone;
the rest of the skill names and the single block-level frame remain
(`TestGetSkillsPromptBlocksOneDescriptionOnly`). The block wrapper is
annotate-only because the blocked placeholder embeds the matched threat
phrase, so re-running the blocking scan over the whole block would replace
the entire index. Annotate-only still neutralizes framing tags across the
block, preserving the per-entry marker's security control
(`TestGetSkillsPromptBlockNeutralizesTags`).

`TestSkillsIndexFormatOverheadIsBounded` isolates `$HOME` (so user-level
skills cannot change the discovered set) and does not rely on an absolute
bytes/skill ceiling (which can pass trivially when clamped descriptions make
the raw-length delta negative). It rebuilds the plain index independently
from the block, measures each rendered description as
`WrapUntrustedDataAnnotateOnly(SanitizeContextContent(clampDescription(desc)))`
(the rendered placeholder for an injection match is measured as its rendered
cost, not the raw description), and requires the block form to save at least
20 bytes per additional entry. On the repo skill set (23 discovered skills
with `$HOME` isolated) the index is 7240 bytes versus an 8054-byte per-entry
alternative: 814 bytes saved against a 440-byte minimum. The savings margin
pins cost discipline against the independently built per-entry alternative
and catches repeated per-skill guidance bloat; granularity regression itself
is caught by an explicit assertion that the block carries exactly one
`<UNTRUSTED_DATA>` and one `</UNTRUSTED_DATA>` (`strings.Count == 1` each).
The focused `TestSkillsIndexPerEntryBaselineUsesRenderedPlaceholder` proves an
injection-matched description is measured via its rendered placeholder, and
the every-skill-listed assertion is kept.

## Test-integrity changes

No assertion was deleted or weakened. Every changed assertion has a written
justification in place and a replacement at least as strong:

- `internal/agent/toolresult_guard_test.go`
  - `TestToolResultGuardHandlesNested`: changed from per-nested-field framing
    assertions to D1 depth-1 (container serialized once). Replacement pins
    exactly one live frame pair and parses the framed JSON back to verify
    every nested field is preserved verbatim (including the short title).
  - `TestToolResultGuardHandleStringSlice`: changed from per-item framing
    assertions to D1 slice framing. Replacement pins one frame pair and parses
    both items back verbatim.
- `internal/agent/e2e_security_test.go`
  - `MaliciousToolResultIsWrappedAndSanitized` renamed to
    `MaliciousToolResultIsWrappedAndNeutralized`: D3 moves the tool-result path
    to annotate-only keeping content, so the old assertion that the guard
    removed the payload contradicts the approved spec. Replacement pins
    exactly one frame pair, zero live inner tags (breakout neutralized),
    content visible as framed data, no `[BLOCKED]` on the tool-result path,
    and the sibling URL string framed once (no length exemption). The
    unchanged `ModelResponseDoesNotLeakSecrets` subtest keeps asserting that
    the system-prompt blocking path still removes the payload and key.
- `internal/context/context_test.go`
  - `TestStageATrimsToolResultsOnly`: expected render for the evicted
    `tool_result` message changed to the annotate-only wrapper under D3; the
    replacement rejects both annotate-only and blocking renders of the
    evicted result and still requires the text message to survive.
- `internal/agent/agent_skills_test.go`
  - `TestGetSkillsPromptMixed`: expectations updated from per-entry frames to
    block-level framing (D6). Replacement adds prefix/suffix and exact
    one-pair assertions for the whole block on top of the entry checks.
  - `TestLoadMarkdownSkillRoundTrip`: description is now returned plain by
    the tool and framed by the depth-1 guard (D6 lists `agent.go:1568`), so
    the expectation changes from a source-wrapped description to plain text.
  - Added `TestGetSkillsPromptBlockNeutralizesTags` for the D6 neutralization
    control.
- `internal/agent/skills_index_size_test.go`: reworked to compare block
  framing against a computed per-entry alternative with a scaling savings
  margin instead of a loose absolute ceiling (see above).

## Counters and echo A/B (D5, UF-009)

- Temporary env-gated counters (`HAKASE_FRAMING_STATS`) are not retained in
  this diff: the "removed or default-off" acceptance is satisfied by removal.
  Measurement is the deterministic, hermetic corpus test above; no production
  code path depends on counters.
- Echo A/B with N repetitions was not run: this worktree is hermetic/offline
  with no live provider credentials, and the spec marks echo A/B advisory
  only and never a ship gate. No advisory echo numbers are claimed here; run
  the scripted workload against a live provider separately if desired.

## Verification (UF-010)

- `gofmt -l .`: clean.
- `go vet ./...`: clean.
- `GOOS=darwin go build ./...`: clean.
- `go test ./internal/agent/ ./internal/context/ ./internal/sleep/ -count=1`:
  PASS.
- `make build-frontend`: completed so `internal/web/dist` exists in this fresh
  worktree.
- `go test ./... -count=1`: all packages PASS except one unrelated pre-existing
  environment failure, `internal/web/handlers TestGetStatsEmpty` (it reads
  the host's user-level finops usage ledger despite empty settings; it fails
  identically standalone and is untouched by this change).
- `pnpm --dir webui test`: 15 test files, 139 tests PASS.

## Invariants checked

- Guard fail-closed default: any top-level value that is not a string, number,
  bool, or nil-like scalar (structs, time.Time, non-nil pointers, unknown
  kinds) serializes and frames instead of passing through; typed-nil
  containers/pointers stay untouched (`TestToolResultGuardFramesNonScalarDefault`).
- Corpus counts and bytes are pinned per fixture, with total framed bytes
  checked against this report (5254), so a granularity regression fails the
  measurement test.
- Lone tag never counts as framed; forged frames never suppress sanitization
  (M1): `internal/context/framing_r30_test.go` and `internal/agent/r30_test.go`
  adversarial matrices pass.
- Idempotent wrapping: canonical own-frame is byte-stable; container second
  pass is byte-identical; replay does not double-frame.
- No length exemption for content: `x`, `ok`, short payloads still frame;
  only empty strings and scalars stay untouched.
- No transport branches: only the shared `ToolResultGuard` and context
  replay path changed.
- Prompt-cache render-from-store byte-stable:
  `TestPromptCacheToolResultAnnotateOnlyStable`.
- Sleep convergence: `TestWrapSleepExcerpt_ConvergesWithCanonicalFrame`.
- `internal/agent` never imports `internal/sleep`.
