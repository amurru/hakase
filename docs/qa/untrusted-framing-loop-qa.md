# Untrusted-framing QA report (superseding QA note)

Inputs: `docs/untrusted-framing/spec.md`,
`docs/untrusted-framing/plan.md`,
`docs/untrusted-framing/tasks.md` (UF-001..UF-010).

Scope: depth-1 tool-result framing (D1), annotate-only tool-result path (D3),
skill index block framing (D6), sleep convergence, and measurement.

Supersedes only the per-string granularity statement in
`docs/qa/r30-r33-loop3-qa.md` section "R30 - Tool-result framing". That report
stays as history and is not rewritten.

## Acceptance mapping

| Task | Acceptance | Tests / evidence | Verdict |
| --- | --- | --- | --- |
| UF-001 | Corpus reports frames and bytes per fixture; baseline in report | `TestFramingCorpusMeasurement`, `report.md` baseline table | PASS |
| UF-002 | Depth-1 strings/scalars/containers, deterministic JSON, parse-back, idempotent, no FunctionCall change; non-scalars fail closed | `TestToolResultGuard*`, `TestToolResultGuardFramesNonScalarDefault`, `TestR30GuardAdversarialContainers`, `TestR30GuardPreWrappedCanonical`, `TestR30GuardEmptyAndScalars` | PASS |
| UF-003 | Adversarial matrix: lone open/close, forged pair, dirty inner, pre-wrapped canonical, double pass, short, empty, scalar | `TestR30GuardAdversarialStrings`, existing `TestR30*` | PASS |
| UF-004 | Annotate-only keeps content, neutralizes, never blocks at guard; blocking path still blocks | `TestR30AnnotateOnlyKeepsContentAndNeutralizes`, `TestR30GuardAnnotateOnlyInjectionVisible`, `TestE2ESecurityRegression` | PASS |
| UF-005 | Tool-result replay annotate-only; other kinds unchanged; live == replay bytes; stable within turn | `TestMessageToContentToolResultAnnotateOnly`, `TestMessageToContentToolResultNoDoubleFrame`, `TestPromptCacheToolResultAnnotateOnlyStable` | PASS |
| UF-006 | Singular single-block policy and repair wording, no logic change | `TestSystemPromptHasUntrustedPolicy`, `TestPseudoToolCallRepairMessage` | PASS |
| UF-007 | Skill index one block pair, clamp kept, neutralization kept, per-entry blocking without dropping other skills, budget discriminates against per-entry framing | `TestGetSkillsPromptMixed`, `TestGetSkillsPromptBlockNeutralizesTags`, `TestGetSkillsPromptBlocksOneDescriptionOnly`, `TestSkillsIndexFormatOverheadIsBounded` | PASS |
| UF-008 | Sleep strip-then-wrap stable under canonical frame; forged tags neutralized; no `internal/agent` import added | `TestWrapSleepExcerpt_ConvergesWithCanonicalFrame`, `TestWrapSleepExcerpt_StripsPreexistingTags` | PASS |
| UF-009 | Before/after report, superseding QA note, counters removed/default-off, adversarial regression none | `report.md`, this note | PASS with note: echo A/B advisory not run (no live provider in hermetic worktree) |
| UF-010 | Full verification | see below | PASS except unrelated pre-existing env failure |

## R30 invariant checks

- Lone tag never counts as framed (`HasUntrustedFraming` and guard wrapper
  tests).
- Forged frames never suppress sanitization on the blocking path (M1); the
  annotate-only helper only neutralizes/wraps and never early-outs to allow
  breakouts.
- Wrapping idempotent for exact own frame and double pass.
- No length exemption for content; only empty string and scalar values stay
  unframed.
- No transport-specific branches; guard and replay are shared.
- Prompt-cache render-from-store bytes stable across two calls in one turn.
- Sleep excerpt output uses the canonical byte frame and is stable under
  `WrapUntrustedData`.
- Test-integrity rule honored; every changed assertion documented in
  `report.md` with a stronger replacement.
- `internal/agent` does not import `internal/sleep`.

## Test report executed

- `gofmt -l .`: clean.
- `go vet ./...`: clean.
- `GOOS=darwin go build ./...`: clean.
- `go test ./internal/agent/ ./internal/context/ ./internal/sleep/ -count=1`:
  PASS.
- `make build-frontend`: PASS (fresh worktree `internal/web/dist` populated).
- `go test ./... -count=1`: all packages PASS except
  `internal/web/handlers TestGetStatsEmpty`, which fails on this host because
  it reads the real user-level finops usage ledger with empty settings. It
  reproduces standalone and is unrelated to this change (out of scope for
  Codebase Doctor handoff).
- `pnpm --dir webui test`: 15 files, 139 tests PASS.
- Corpus totals: frames 75 -> 13, framed bytes 7522 -> 5254
  (`docs/untrusted-framing/report.md`).

## Open notes

- Echo A/B advisory numbers: not run in this hermetic worktree (no live
  provider sampling); advisory only, not a ship gate.
- `TestGetStatsEmpty` host-state failure is pre-existing and unrelated.

## Verdict

**QA-PASS for untrusted-framing scope**, with the two open notes above
recorded and no adversarial regression found.
