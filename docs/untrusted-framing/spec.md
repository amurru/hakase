# Untrusted tool-result framing: proportionate framing

Status: approved for implementation. Supersedes the per-string granularity statement
in `docs/qa/r30-r33-loop3-qa.md` (that report stays as history).

## Problem

`ToolResultGuard` (`internal/agent/toolresult_guard.go`) frames every non-empty
string of every tool result in `<UNTRUSTED_DATA>` tags via `walkAndWrap`. The
control is right; the granularity is disproportionate:

- Cost scales with field count, not risk: a multi-hit search result pays 3N frame
  pairs (~37 bytes each) for N hits.
- Models echo the tag into their own tool calls (`internal/agent/toolcall.go:50-60`
  documents the repair path), a self-inflicted error source.
- `SanitizeContextContent` inside `WrapUntrustedData` omits an entire result when a
  blocklist regex (`internal/context/instruction_context.go:81-88`) matches, which is
  lossy on benign content and bypassable by paraphrase.

## Threat model

Defends:

- Instruction/data confusion: tool output is marked as data, reinforced by the
  UNTRUSTED CONTENT POLICY (`internal/agent/agent.go:285-300`, mirrored in
  `internal/agent/delegate.go:1109-1124`).
- Frame breakout: smuggled framing tags are neutralized
  (`internal/context/instruction_context.go:336-340`).

Does not defend (never claim otherwise):

- A model that disobeys the hierarchy. Framing is a signal, not a sandbox.
- Execution of legitimately requested commands: the permission gates
  (`internal/agent/gate.go`) enforce that.
- System-prompt injection via context files: a different, privileged channel that
  keeps its hard block.

## Decisions

### D1: depth-1 framing (approved)

In `ToolResultGuard`, for every `FunctionResponse` with a non-nil `Response`, for
each top-level entry:

- string: if non-empty, wrap with the annotate-only wrapper (see D3). No length
  exemption for content; the empty string stays unwrapped because there is no
  content (vacuous, not an exemption).
- map or slice: serialize deterministically (`encoding/json`, map keys sorted),
  neutralize framing tags in the serialized form, wrap once. Do not descend into
  the serialized payload.
- number, bool, nil: leave untouched (they cannot carry instructions).

Never recurse into an already framed payload. Idempotency: a top-level string that
already carries our exact frame is byte-stable (`WrapUntrustedData` owns the
own-frame rule); a container becomes a framed string on the first pass, so the second
pass handles it as a string leaf. `FunctionCall` parts are untouched. No per-field
allowlist and no trust marker exist, so there is nothing to forget (no-bypass by
construction). All data must stay recoverable: a parse-back test proves every nested
field can be extracted from the framed JSON.

### D2/D4: moot

No marker mechanism is needed under depth-1 framing. Empty string handling as above.

### D3: annotate-only for tool results (approved)

- Add an annotate-only helper in `internal/context`: neutralize framing tags, always
  keep content, never emit `[BLOCKED]`.
- The tool-result path uses it: the guard (D1) and the replay renderer for
  tool-result messages.
- `MessageToContent` (`internal/context/context.go:802-841`) wraps every persisted
  message with the blocking `WrapUntrustedData`. Tool-result messages must render
  with annotate-only too, otherwise a result visible live comes back `[BLOCKED]`
  on the next turn. Other message kinds keep their current behavior (no scope
  widening).
- `SanitizeContextContent` (block) stays for system-prompt-destined content:
  `DiscoveredInstructionFiles`, `SubdirContextHint`, skill bodies rendered into
  instructions.
- Source-level pre-wrapping call sites (knowledge tool outputs, delegation context)
  are unchanged in this change, except the `load_markdown_skill` description site
  (`internal/agent/agent.go:1568`), which moves to guard framing per D6; their
  sanitization policy is a separate follow-up decision. This spec changes the guard
  layer, the tool-result replay path, and that skill-description site.

### D5: measurement (approved, advisory)

- Corpus test: fixtures under `internal/agent/testdata/framing_corpus/` plus a
  counting test (frames and bytes per fixture) for multi-hit search, file read,
  command output, skill index with 20 entries, short payloads, forged tags,
  metadata-only responses. Baseline numbers recorded in the report.
- Temporary counters, env-gated and default-off (e.g. `HAKASE_FRAMING_STATS=1`),
  logging only `tool_name`, `frames_applied`, `bytes_before`, `bytes_after`,
  `repair_triggered`, `echoed_tag`. No content. Removed before merge unless kept
  default-off by explicit decision.
- Echo A/B on a fixed scripted workload with N repetitions. Advisory only, never a
  ship gate (provider sampling is not seedable).

### D6: skill index block framing (approved)

Build the plain index text (keep `clampDescription`), then wrap the block once
instead of per entry (`internal/agent/agent.go:1321,1331,1568`). The per-entry marker
was a security control (`CHANGELOG.md:117`); block-level framing preserves the
control at block granularity and must keep a neutralization test. Lower the size
budget in `internal/agent/skills_index_size_test.go` and pin the new number.

## Invariants

- A lone tag never counts as framed; a forged frame never suppresses sanitization
  (fail-closed, M1).
- Wrapping is idempotent; re-wrapping our own exact frame is byte-stable.
- No length exemption for content.
- All transports share the same callback path (ACP, web, TUI): no transport branches.
- Prompt-cache render-from-store must stay byte-stable (`docs/prompt-cache/spec.md:27`,
  PC-001 tests).
- Sleep replay converges: `wrapSleepExcerpt` strips then wraps and must be stable
  under the canonical frame.
- No existing assertion is weakened or deleted to go green. A changed assertion
  needs a replacement at least as strong plus a written justification.
- `internal/agent` must never import `internal/sleep`.

## Out of scope

- Persisting raw tool arguments or full tool payloads.
- Changing source-level sanitization in knowledge or delegation.
- Chat-template token escaping (`<|im_start|>` and friends): content is serialized as
  JSON by ADK, so it cannot break message structure; it stays visible as data.
- Any change to the permission gates.
