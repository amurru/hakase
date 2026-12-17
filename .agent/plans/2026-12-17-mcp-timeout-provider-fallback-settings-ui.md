# Idea: MCP per-call timeout, real provider fallback chain, and a Settings UI for both

Status: saved for discussion (not started)
Date: 2026-12-17
Trigger: a real session (`sess_28f8b26c`, "amorite origin" app naming) where a delegated
`web_researcher` run made slow MCP searches (14-44s each) and the final provider call
failed with `openai: response failed ... "Network connection lost."`.

## Findings from the investigation

- MCP `timeout_ms` only bounds HTTP connect/initialize/tools-list. Tool execution
  (`CallTool`) has no deadline, for stdio or HTTP. The model-supplied `timeout` argument
  is passed to the MCP tool, not enforced by hakase.
- Provider fallback (`FallbackModel`) exists and is wired through `ProviderFactory`, but
  it only falls back on the FIRST yielded error. It also reuses the primary's
  `api_key`, `base_url`, and `model_name` for every fallback provider, so the
  documented `["openai"]` chain is not usable across providers with different endpoints.
- Delegation retry covers only malformed tool-call JSON and pseudo-XML tool calls
  (`IsToolCallJSONErr`, `MaxToolCallRepairAttempts = 2`), not transient provider errors.

## Proposed plan (for discussion)

1. MCP per-call timeout:
   - add `call_timeout_ms` to `MCPServerConfig` (default ~30s, 0 = default);
   - wrap `CallTool` with a context deadline for both stdio and HTTP;
   - return an actionable tool error (`mcp tool "search" exceeded 30s`);
   - hermetic test with a hanging fake server;
   - also reduce `web_researcher` fan-out (2-3 targeted queries, not 8-10 names x 3 checks).
2. Provider fallback:
   - structured fallback entries (provider, model_name, base_url, api_key) while keeping
     legacy string entries working;
   - write-only api_key in the config API;
   - update the docs example.
3. Bounded retry for transient pre-output provider errors (network loss, server_error,
   429, 5xx), 1-2 attempts with backoff, never for policy/guard/validation errors.
   Delegate-level retry only for read-only sub-agents or when no side-effect tool ran.
4. Web UI Settings:
   - tabbed Settings (Provider & Model with a fallback-chain editor, MCP Servers,
     Delegation) reusing the MCP server component, `/mcp` as a deep link;
   - MCP server form gains `timeout_ms` and `call_timeout_ms`;
   - fallback list editor with add/remove/reorder and write-only key fields.
5. Tests: MCP timeout (stdio+HTTP), fallback config parsing/redaction, per-fallback
   provider resolution, frontend form serialization.

## Suggested order

1. MCP per-call timeout + tests.
2. Settings UI for MCP timeouts by reusing `MCPView.vue`.
3. Structured fallback provider config + provider chain tests.
4. Settings fallback-chain editor.
