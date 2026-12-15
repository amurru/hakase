# Spec: ACP server — `hakase acp` (#216)

Expose hakase sessions to any ACP-compatible host (Zed, future editors) as an
Agent Client Protocol v1 **agent** over stdio. One adapter, many hosts: no
per-editor work, and hakase's approval/clarify gates surface as the host's
native permission and elicitation dialogs.

Governing issue: amurru/hakase#216.

## Decisions

- **Facade, not a new loop.** `session/prompt` persists the user turn with
  `RecordUsageInSession` and drives `agentrun.Driver.RunTurn` exactly like the
  web chat handler and `hakase mcp serve --agent`. ACP sessions are hakase
  session IDs: every surface (web UI, phone, TUI) sees the same conversation.
- **JSON-RPC 2.0 over stdio, newline-delimited JSON** per the ACP stdio
  transport. `internal/acp` implements envelopes, framing, a method router and
  bidirectional capability tracking itself — the repo already vendors the MCP
  go-sdk, but ACP is a distinct wire protocol and the subset we need is small
  (initialize, 4 session methods, 2 outbound client requests).
- **ACP session id = hakase session id.** `session/new` calls
  `SessionService.CreateSession` and returns the hakase id; `session/load`
  accepts an existing id. Gate asks, `session/update` notifications and
  `session/cancel` all route by that id with no mapping table.
- **cwd binding rides the run context.** `session/new`/`session/load` store the
  client's `cwd`; each `session/prompt` passes `project.WithRoot` +
  `agentrun.WithBoundSandbox` (the same anchoring `RunTurn` applies for
  registry-bound projects) so git tools and a host sandbox pin to the editor
  checkout. No registry entries are created for ad-hoc editor directories.
- **Approval gate → `session/request_permission`.** Options `allow` /
  `reject` (`allow_once` / `reject_once` kinds); mode `allow`/`deny`
  short-circuit exactly like the MCP gates. A `cancelled` outcome is a
  rejection, not an error.
- **Clarify gate → `elicitation/create` (form mode)** when the client
  advertised `elicitation.form` in `initialize`; otherwise the gate fails
  closed with an actionable error (non-interactive fallback, same posture as
  `hakase run --approval ask-fail`). Choices become a string enum (array under
  multi-select); free text otherwise.
- **Outbound client methods are capability-gated.** `session/request_permission`
  is baseline (always allowed). `elicitation/create` only when advertised.
  We never call `fs/*` or `terminal/*`: commands run in hakase's own sandbox,
  which keeps the terminal capability question (issue open question) answered
  with "no, always our sandbox" for v1.
- **History replay on `session/load`.** Stored messages stream back as
  `user_message_chunk` / `agent_message_chunk` notifications before the
  `session/load` response, per the ACP load contract.
- **Bootstrap in package main** (`cmd/hakase/acp.go`) on the `cli.RegisterCommand`
  path, mirroring `mcpserver.go`: same config/sandbox/session/registry/runner
  wiring, gates installed on `agent.Runtime` before `SetupRunner`.

## Known v1 limitations

- **Client-supplied MCP servers are not connected.** `session/new`/`session/load` accept the
  `mcpServers` parameter but v1 ignores it: the agent's tool set comes from hakase's own
  `config.json` MCP manager, built at boot. Wiring session-scoped stdio servers (the ACP
  baseline transport) needs session-scoped toolsets in the runner and is tracked as follow-up
  work; servers configured in hakase's config work as on every other surface.

## Non-goals

- No editor extension, no ACP client mode, no `fs/*`/`terminal/*` calls, no
  session modes (approval policy mapping onto ACP modes is deferred; the gate
  config stays `cfg.Approval` for v1), no HTTP transport.
