# Spec: LSP-backed code intelligence tools (diagnostics, definition, references)

Governing issue: #217. Reference: LSP 3.17 spec, JSON-RPC 2.0.

**Scope:** `internal/lsp` package — JSON-RPC 2.0 stdio client (Content-Length framing), per-language server table, document sync, five agent tools, config gating. Non-goals: completions, formatting, rename (stretch, deferred), becoming an editor; this serves the agent's own reasoning loop.

## Decisions

- **Config-gated, default off.** New `lsp` section in `config.json` (`internal/config/config.go`); when `enabled` is false (default) no server process is ever started and no tool is exposed.
- **Lazy start per language, one client per language per runner.** A language server starts on first tool call that needs it (answers open question: lazy start; a session-global eagerly-started server wastes memory for agents that never navigate). Clients are cached on the manager and shut down on `Close`.
- **Tools attach to `code_interpreter` only** (the agent that owns edit-fix loops), built in `internal/agent/agent.go` `SetupRunner` next to `fileOpsTools`, mirroring the websearch fallback pattern (`internal/agent/websearch_fallback.go`) — config-gated inside `SetupRunner`, no new `Deps` factory needed.
- **Confinement via existing sandbox resolution.** File paths resolve through `sandbox.SandboxConfig.ResolveScopedPath` (read scope) before any file URI leaves the process; the server is spawned with `cwd` at the workspace root. No new confinement mechanism (`internal/sandbox/fileops.go` taskResolve pattern).
- **Position encoding negotiated, never assumed.** `initialize` requests `positionEncoding: "utf-8"` when the server advertises support (LSP 3.17); otherwise the client converts UTF-8 columns to UTF-16 itself (the classic emoji/CJK off-by-one, issue #217 warning).
- **Diagnostics are push, captured.** `textDocument/publishDiagnostics` notifications accumulate in the client; `lsp_diagnostics` drains them (with a bounded settle wait) instead of polling pull diagnostics — widest server compatibility (gopls does not push-pull).

## Specs

### Spec LT-001: JSON-RPC transport (`internal/lsp/jsonrpc.go`)

- `readMessage`/`writeMessage` over `Content-Length:` framed stdio (LSP base profile). Reader goroutine dispatches responses by ID to pending requests, notifications to a handler. Writer serialized by mutex.
- Malformed frames, oversized headers, and EOF surface as typed errors; the client transitions to dead and every pending request fails fast.

### Spec LT-002: client (`internal/lsp/client.go`, `protocol.go`)

- Lifecycle: spawn → `initialize` (capability exchange, `positionEncoding`, `initializationOptions`) → `initialized` → requests/notifications → `shutdown` → `exit` → wait; kill (process group) on error path, so no zombie.
- Document sync: full sync (`didOpen`/`didChange` with full text) driven by tool calls; `didSave`/`didClose` on demand.
- Per-request timeout (default 30s, config) and `context` cancellation → `$/cancelRequest` notification.

### Spec LT-003: manager (`internal/lsp/manager.go`)

- Server table from config (`servers` map keyed by language id: `go`, `typescript`, `python`, …) with command, args, env, root markers, initialization options. Built-in defaults per the issue when the user configures none.
- Language detection from file extension → language id. Missing binary → `exec.LookPath` checked before spawn, actionable error ("install gopls; set lsp.servers.go.command to override").
- `Close` shuts every live client down in order; safe to call twice.

### Spec LT-004: tools (`internal/lsp/tools.go`)

| Tool | Input | Method |
| --- | --- | --- |
| `lsp_diagnostics` | `path` (optional), `settle_ms` (default 750) | push diagnostics + `textDocument/didOpen` |
| `lsp_definition` | `path`, `line`, `character` (1-based) | `textDocument/definition` |
| `lsp_references` | `path`, `line`, `character` (1-based), `include_declaration` | `textDocument/references` |
| `lsp_hover` | `path`, `line`, `character` (1-based) | `textDocument/hover` |
| `lsp_symbols` | `path` (optional), `query` (optional) | `textDocument/documentSymbol` / `workspace/symbol` |

- Results capped at `max_results` (default 100) per page with a truncation note; every list tool takes `offset` and returns `total`, `has_more`, and `next_offset`, so consecutive pages tile the full result list. Locations render as `path:line:col` for token economy.
- Language inferred from the path; a language with no configured server yields an actionable error (graceful degradation).
- Graceful degradation and result caps verified by hermetic tests (Spec LT-005).

### Spec LT-005: tests

- Fake LSP server speaking Content-Length framing over `os.Pipe` pairs, driven in-process: initialize handshake, diagnostics push, definition/references/hover/symbols responses, slow responses (timeout), shutdown/exit, missing binary, confinement denial, max_results truncation.

## Latency and token notes

- **First call per language pays server startup**: spawn + `initialize` + workspace indexing (gopls ~1-5s, pyright ~2-10s, tsserver ~2-5s on medium repos). Later calls are single round-trips (tens of ms).
- **`lsp_diagnostics` settle wait** defaults to 750ms after opening a file (configurable per call via `settle_ms`, max 5000) so push diagnostics land; budget roughly 1.5s worst case before concluding a file is clean.
- **Result caps + offset pagination**: every list (`lsp_diagnostics`, `lsp_definition`, `lsp_references`, `lsp_symbols`, workspace symbol search) returns at most `lsp.max_results` (default 100) items per call, plus `total`, `has_more`, and `next_offset`; the next call passes that offset to get the following page, so pages tile the full result list deterministically (path order for workspace-wide diagnostics, server order elsewhere). Locations render as `path:line:column` plus a one-line snippet - roughly 25-40 tokens per hit, so a 100-location page stays under ~4k tokens; a paged agent still pays one round-trip per page, which doubles as a natural backpressure against 10k-reference sweeps. Document symbols page over top-level entries; children always come whole so a subtree is never split across pages.
- **Timeouts** default to 30s per request (`lsp.timeout_seconds`); a timed-out request is cancelled server-side (`$/cancelRequest`) and the tool returns immediately.

## Non-goals

- Rename tool (stretch in issue; needs workspace/applyEdit round-trip, separate issue), completions, formatting, code actions, in-editor features.

## Definition of done

- [x] Config-gated and default off; no server process started when disabled.
- [x] Go, TypeScript, Python server configs documented (`docs/lsp-tools/` + `config.json.example`).
- [x] Graceful degradation with actionable message when the binary is missing.
- [x] Timeouts, cancellation, clean shutdown; no zombie processes.
- [x] Sandbox confinement respected for server cwd and file access.
- [x] Hermetic tests against a fake LSP server over pipes.
- [x] Result caps with latency/token notes in docs.
- [x] Suite green: `gofmt -l .`, `go vet ./...`, `GOOS=darwin go build ./...`, `go test ./...`.
