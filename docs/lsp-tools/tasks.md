# Tasks: LSP-backed code intelligence tools

Spec: [spec.md](spec.md) — plan: [plan.md](plan.md). House rule: tick boxes in the same PR that lands the work.

Legend: `[BE]` backend/Go, `[QA]` tests, `[DOCS]` docs.

## Phase 1 — transport + client

- [x] **T1.1 [BE]** JSON-RPC 2.0 Content-Length framing (`jsonrpc.go`). Spec: LT-001.
- [x] **T1.2 [BE]** LSP protocol structs (`protocol.go`). Spec: LT-002.
- [x] **T1.3 [BE]** client lifecycle, document sync, timeouts/cancellation, diagnostics capture (`client.go`). Spec: LT-002.

## Phase 2 — manager + config

- [x] **T2.1 [BE]** `LSPConfig` in `internal/config` + defaults + `config.json.example`. Spec: LT-003.
- [x] **T2.2 [BE]** manager: server table, language detection, lazy start, LookPath degradation, `Close` (`manager.go`). Spec: LT-003.

## Phase 3 — tools + wiring

- [x] **T3.1 [BE]** five tools with confinement and result caps (`tools.go`). Spec: LT-004.
- [x] **T3.2 [BE]** `SetupRunner` wiring behind `lsp.enabled`, attached to `code_interpreter`. Spec: LT-004.

## Phase 4 — tests + docs

- [x] **T4.1 [QA]** fake-server suite over pipes: handshake, diagnostics push, navigation, timeout, cancellation, missing binary, confinement, caps. Spec: LT-005.
- [x] **T4.2 [DOCS]** DEVELOPMENT.md map entry, CHANGELOG, latency/token notes.
- [x] **T4.3 [QA]** Full suite green: `gofmt -l`, `go vet ./...`, `GOOS=darwin go build ./...`, `go test ./...`.
