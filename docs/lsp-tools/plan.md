# Execution Plan: LSP-backed code intelligence tools

Spec: [spec.md](spec.md). New `internal/lsp` package; config-gated, default off; tools on `code_interpreter`.

## Phases

### Phase 1 — transport + client (LT-001/002)

1. `internal/lsp/jsonrpc.go`: Content-Length framing, message read/write, reader goroutine dispatch.
2. `internal/lsp/protocol.go`: LSP structs (Position, Range, Location, Diagnostic, Hover, DocumentSymbol, TextDocumentItem, initialize params/results).
3. `internal/lsp/client.go`: lifecycle (initialize → initialized → shutdown → exit, kill on error path), document sync, per-request timeout + `$/cancelRequest`, diagnostics capture, UTF-16/UTF-8 position handling.

### Phase 2 — manager + config (LT-003)

4. `internal/config`: `LSPConfig` (`lsp.enabled`, `lsp.servers`, `timeout_seconds`, `max_results`), defaults normalization; `config.json.example`.
5. `internal/lsp/manager.go`: server table + defaults (go/typescript/python), language detection by extension, lazy start with LookPath check and actionable error, `Close` idempotent.

### Phase 3 — tools + wiring (LT-004)

6. `internal/lsp/tools.go`: five tools via `util.NewDocTool`, path confinement through `sandbox.SandboxConfig.ResolveScopedPath`, result caps.
7. `internal/agent/agent.go` `SetupRunner`: build manager + tools when `cfg.LSP.Enabled`, attach to `code_interpreter`, `Close` on shutdown path.

### Phase 4 — tests + docs (LT-005)

8. `internal/lsp/*_test.go`: fake server over `os.Pipe`; handshake, notifications, timeouts, cancellation, degradation, caps, confinement.
9. `docs/lsp-tools/` (this spec + plan + tasks), DEVELOPMENT.md map entry, CHANGELOG, latency/token notes.

## Critical path

1 → 3 → 5 → 6 sequential. 4 rides Phase 1. 7 rides 5-6. 8 rides everything.

## Verification baseline

- Fake-server tests cover every acceptance criterion in spec.md; no network, no real language server binary.
- Self-contained tests (temp dirs, no config.json); `gofmt -l`, `go vet ./...`, `GOOS=darwin go build ./...`, `go test ./...`.

## Risk register

- **UTF-16 position encoding**: negotiated to utf-8 where the server supports it; conversion helper tested with emoji/CJK fixtures.
- **gopls panics/hangs**: client kill path + per-request timeouts bound the damage; a dead server is restarted lazily on next use.
- **Windows process handling**: process-group kill implemented for unix (Pdeathsig pattern from `internal/sandbox/procattr.go`); Windows uses plain Kill — deferred refinement, noted in spec.
