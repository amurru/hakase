# Client configuration: hosting hakase over ACP

`hakase acp` speaks ACP v1 over stdio (newline-delimited JSON-RPC). Any ACP
client can spawn it as an agent subprocess; the client's working directory is
passed per session via `session/new`, and hakase's approval/clarify gates
appear as the client's permission dialogs.

## Zed

Zed ships an ACP client. Add hakase as a custom agent in `settings.json`
under the top-level `agent_servers` key (see Zed's *External Agents → Custom
Agents* documentation for the exact layout of your version):

```json
{
  "agent_servers": {
    "hakase": {
      "type": "custom",
      "command": "/usr/local/bin/hakase",
      "args": ["acp"]
    }
  }
}
```

Zed negotiates `initialize` → `session/new` itself and answers hakase's
`session/request_permission` prompts with its native permission UI. Clarify
questions ride `elicitation/create` when the client advertises form support;
without that advertisement the clarify gate fails closed (the run reports the
refusal instead of guessing an answer).

## Generic client contract

- **Spawn:** the client runs `hakase acp`; all logs go to stderr, the wire is
  stdin/stdout.
- **Bootstrap:** hakase loads `config.json` as usual (`HAKASE_HOME`,
  `HAKASE_*` env vars apply); run `hakase init` once before first use.
- **Flow:** `initialize` → `session/new` (or `session/load` to resume a
  previous session id) → `session/prompt` → `session/update`* → prompt
  response with a stop reason. `session/cancel` interrupts the in-flight run.
- **Sessions are hakase sessions:** the returned `sessionId` is the hakase
  session id, so a conversation started in the editor can be continued in the
  web UI, the TUI, or on the phone, and vice versa.
- **Working directory:** each `session/new`/`session/load` passes the
  project directory as `cwd`; agent runs anchor to it (git tools, sandbox
  workspace roots).
- **No authentication:** hakase advertises no auth methods, so no
  `authenticate` step is needed.
- **Not used:** `fs/*` and `terminal/*` — hakase runs tools in its own
  sandbox, never on the client's terminal.
