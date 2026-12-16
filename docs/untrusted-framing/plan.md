# Plan: proportionate tool-result framing

Implements `docs/untrusted-framing/spec.md`. Tasks are tracked in
`docs/untrusted-framing/tasks.md` with IDs UF-001..UF-010.

## Dependency map

- `internal/agent/toolresult_guard.go`: the guard. High risk, shared by all transports.
- `internal/context/instruction_context.go`: `WrapUntrustedData`,
  `SanitizeContextContent`, neutralization, frame constants. High risk.
- `internal/context/context.go` (`MessageToContent`): replay path. High risk for
  prompt-cache stability.
- `internal/agent/agent.go`: callback ordering, skill index framing, policy text.
- `internal/agent/toolcall.go`: echo repair wording.
- `internal/sleep/redact.go`: sleep convergence.
- Tests pinning behavior: `internal/agent/r30_test.go`,
  `internal/agent/toolresult_guard_test.go`, `internal/context/framing_r30_test.go`,
  `internal/context/promptcache_test.go`, `internal/context/context_test.go`,
  `internal/agent/e2e_security_test.go`, `internal/agent/agent_skills_test.go`,
  `internal/agent/skills_index_size_test.go`.

## Phase 0: corpus and baseline (no behavior change)

- UF-001: fixtures and a pure counting test. Record baseline frames/bytes per
  fixture in `docs/untrusted-framing/report.md`.

## Phase 1: guard change

- UF-002: depth-1 framing in `ToolResultGuard` (D1).
- UF-003: adversarial matrix: lone open, lone close, forged full pair, forged pair
  with dirty inner, pre-wrapped canonical, double pass, short payloads, empty string,
  numeric/bool passthrough, nested parse-back fidelity.

Gate: existing R30 assertions are extended or replaced only per the test-integrity
rule, each with a justification and a stronger replacement.

## Phase 2: annotate-only split

- UF-004: annotate-only helper in `internal/context`; guard uses it.
- UF-005: replay path: tool-result messages render annotate-only in
  `MessageToContent`; other kinds unchanged. Prompt-cache stability test over a
  framed tool result.
- UF-006: policy and echo-repair wording updated to the single-block contract.

## Phase 3: integration

- UF-007: skill index block-level wrap; budget test lowered and pinned (D6).
- UF-008: sleep convergence test for `wrapSleepExcerpt` under the canonical frame.

## Phase 4: measurement and QA

- UF-009: rerun corpus; publish before/after in `report.md`; add a superseding QA
  note (do not rewrite `docs/qa/r30-r33-loop3-qa.md`). Echo A/B advisory with N
  repetitions.
- UF-010: full verification: `gofmt -l`, `go vet ./...`, `GOOS=darwin go build ./...`,
  `go test ./...` (account for the fresh-worktree `internal/web/dist` gap by running
  `make build-frontend` if needed), `pnpm --dir webui test`.

## Rollback

Revert the Phase 1 commit restores per-string framing. Phases 2 and 3 are additive
and compatible with either granularity. No session schema migration is involved.
