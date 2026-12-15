# Plan: ACP server (#216)

Build order, each step independently testable:

1. **Wire layer** (`internal/acp/jsonrpc.go`, `conn.go`): envelope types,
   error codes, newline-delimited framing, a `Conn` with a read loop that
   routes requests/notifications to a handler and resolves responses to
   outbound calls. Thread-safe writes; recover (never panic) on malformed
   input, answering `-32700`/`-32600`/`-32601`/`-32602` as appropriate.
2. **Agent surface** (`server.go`): `initialize` (protocolVersion 1,
   capabilities both directions), `authenticate` (no auth methods → `-32001`
   style refusal is never needed; we advertise none), `session/new`,
   `session/load` (history replay), `session/prompt` (persist user turn,
   drive the turn runner on a cancellable context, map end state to a stop
   reason), `session/cancel`, `session/set_mode` (refuse: no modes), and
   `session/set_title` (rename the hakase session).
3. **Sink** (`sink.go`): `agentrun.EventSink` → `session/update`
   notifications — stream deltas to `agent_message_chunk` /
   `agent_thought_chunk`, graph events to `tool_call` / `tool_call_update`.
4. **Gates** (`gates.go`): `ApprovalGate` → `session/request_permission`;
   `ClarifyGate` → `elicitation/create` form mode, fail-closed fallback.
5. **Bootstrap** (`cmd/hakase/acp.go` + registration): same wiring as
   `mcpserver.go`; `cli.RegisterCommand("acp", ...)` in package main,
   fallback in `internal/cli`.
6. **Tests**: `conn_test.go` (framing, errors, outbound round trip),
   `server_test.go` (conformance: fake client over `io.Pipe` drives
   initialize → session/new → prompt → update stream → stop reason; cancel;
   load replay; malformed input), `sink_test.go`, `gates_test.go`.
7. **Docs**: `docs/acp/` (spec, plan, tasks) + client configuration example
   (Zed `acp` agent snippet).

Verification: `gofmt -l`, `go vet ./...`, `GOOS=darwin go build ./...`,
`go test ./internal/acp/ ./cmd/hakase/`, full `go test ./...` before push.
