# Tasks: proportionate tool-result framing

Checklist for `docs/untrusted-framing/plan.md`. Each item is atomic and has its
acceptance criteria inline.

## Phase 0

- [x] UF-001 Corpus and baseline
  - Files: `internal/agent/testdata/framing_corpus/` (new), `internal/agent/framing_measure_test.go` (new, pure counting, hermetic).
  - Fixtures: multi-hit search result, file read, command output, skill index with 20 entries, short payloads (`ok`, `x`), forged-tag payload, metadata-only response.
  - Acceptance: the test reports frames and bytes per fixture under the current guard; baseline recorded in `report.md`.

## Phase 1

- [x] UF-002 Depth-1 framing in the guard
  - Files: `internal/agent/toolresult_guard.go`, `internal/context/instruction_context.go` (helper only).
  - Change: top-level string values wrapped (annotate-only wrapper); top-level maps/slices serialized deterministically, neutralized, wrapped once; scalars untouched; no recursion into framed payloads; `FunctionCall` untouched; nil response no-op.
  - Acceptance: a multi-field response yields exactly one open and one close tag; nested data parses back to the original value; second pass is byte-identical; forged outer tags neutralize with exactly one live pair.

- [x] UF-003 Adversarial matrix
  - Files: `internal/agent/r30_test.go` (extend), `internal/agent/toolresult_guard_test.go`, `internal/context/framing_r30_test.go`.
  - Cases: lone open, lone close, forged full pair, forged pair with dirty inner, pre-wrapped canonical, double pass, `ok`/`x` framed, empty string not framed, number/bool untouched.
  - Acceptance: each case asserts exact live-tag counts and neutralization; any changed existing assertion carries a justification and a stronger replacement.

## Phase 2

- [x] UF-004 Annotate-only helper
  - Files: `internal/context/instruction_context.go`.
  - Change: helper that neutralizes framing tags, keeps content, never emits `[BLOCKED]`; guard uses it.
  - Acceptance: an injection-looking payload stays visible, framed and neutralized at the guard; `SanitizeContextContent` still blocks the same payload on the system-prompt path.

- [x] UF-005 Replay path reconciliation
  - Files: `internal/context/context.go` (`MessageToContent`), `internal/context/promptcache_test.go`, `internal/context/context_test.go`.
  - Change: tool-result messages render annotate-only; other kinds unchanged; no double frame.
  - Acceptance: live bytes equal replay bytes for a framed tool result; exactly one frame after render; stable across two calls in one turn.

- [x] UF-006 Policy and repair wording
  - Files: `internal/agent/agent.go` (UNTRUSTED CONTENT POLICY), `internal/agent/delegate.go` (mirror), `internal/agent/toolcall.go`.
  - Change: singular contract wording ("tool results arrive in a single UNTRUSTED_DATA block; never copy it into your call"). No logic change.
  - Acceptance: `internal/agent/toolcall_test.go` and `internal/agent/agent_instruction_test.go` updated and green.

## Phase 3

- [x] UF-007 Skill index block framing
  - Files: `internal/agent/agent.go:1321,1331,1568`, `internal/agent/agent_skills_test.go`, `internal/agent/skills_index_size_test.go`.
  - Change: single block-level wrap, `clampDescription` kept, security-control intent preserved.
  - Acceptance: index tests assert one pair per block; budget lowered and pinned; neutralization test kept.

- [x] UF-008 Sleep convergence
  - Files: `internal/sleep/redact.go`, sleep replay tests.
  - Change: keep strip-then-wrap; assert convergence with the canonical frame.
  - Acceptance: wrap then canonical wrap is a stable single pair; forged-tag excerpt neutralized; no import of `internal/agent`.

## Phase 4

- [x] UF-009 Measurement report and QA note
  - Files: `docs/untrusted-framing/report.md` (new), a new superseding QA report under `docs/qa/`.
  - Acceptance: before/after frames and bytes per fixture; counters removed or default-off; echo A/B advisory numbers with N repetitions; no adversarial regression.

- [x] UF-010 Full verification
  - Acceptance: `gofmt -l` clean, `go vet ./...`, `GOOS=darwin go build ./...`, `go test ./...`, `pnpm --dir webui test` (run `make build-frontend` first if `internal/web/dist` is missing in this fresh worktree).
