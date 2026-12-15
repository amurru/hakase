# Tasks: ACP server (#216)

- [x] Wire layer: JSON-RPC envelopes, NDJSON framing, `Conn` read loop and
      outbound calls (`internal/acp/jsonrpc.go`, `conn.go`)
- [x] `initialize` capability negotiation, protocolVersion 1
- [x] `session/new` / `session/load` (history replay) / `session/prompt` /
      `session/cancel` / `session/set_title`
- [x] `session/update` sink: message chunks, thought chunks, tool calls
- [x] Approval gate → `session/request_permission`
- [x] Clarify gate → `elicitation/create` (form), fail-closed fallback
- [x] `hakase acp` bootstrap in package main + CLI registration
- [x] Conformance tests with a fake client over pipes
- [x] Docs: spec/plan/tasks + client configuration example
