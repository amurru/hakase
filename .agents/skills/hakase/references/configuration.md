# hakase Configuration Reference

## Config file resolution

1. `./config.json` (project) - wins when present.
2. `~/.hakase/config.json` (user) - used when no project config exists.
3. Environment-only - when no file exists but `HAKASE_*` vars are set.

`$HAKASE_HOME` overrides `~/.hakase` for both the config fallback and user-level skills.

## Full schema

```json
{
  "provider": "gemini",
  "model_name": "gemini-2.5-flash",
  "api_key": "your_api_key",
  "base_url": "",
  "instruction": "You are a web automation agent harness.",
  "instruction_files": [],
  "context_files": {
    "max_chars": 20000,
    "apply_to": []
  },
  "mcp_server_url": "http://localhost:9223/mcp",
  "fallback_providers": [
    {
      "provider": "openai",
      "model_name": "gpt-5.6-terra",
      "base_url": "",
      "api_key": "your_openai_api_key"
    }
  ],
  "skill_dirs": [],
  "knowledge_dir": "",
  "provider_options": {},
  "chat_buffer_size": 1000,
  "show_thinking": false,
  "task_checkpoint": false,
  "thinking_level": "",
  "summary_model": "",
  "env_overrides": {},
  "delegate_timeout_seconds": 300,
  "debug": false,
  "sandbox": {
    "mode": "paths",
    "workspace_roots": ["."],
    "read_roots": [],
    "deny_roots": [],
    "allow_network": false,
    "allow_pip_install": true,
    "allow_fallback": false,
    "allowed_commands": [],
    "deny_patterns": [],
    "risk_threshold": ""
  },
  "loop_guard": {
    "max_output_tokens": 8192,
    "repetition_limit": 8,
    "max_text_without_tool": 20000
  },
  "approval": {
    "mode": "interactive",
    "expiry_seconds": 60
  }
}
```

## Providers

| Provider | Default model | Notes |
|---|---|---|
| `gemini` | `gemini-2.5-flash` | default; requires api_key |
| `openai` | `gpt-4o-mini` | requires api_key |
| `openai-compatible` | `gpt-4o-mini` | use `base_url` (e.g. Ollama `/v1`); api_key optional |

Empty `provider` defaults to `gemini`. `fallback_providers` is an ordered list tried if
the primary fails. Entries may be legacy provider-name strings (`"openai"`) or
structured objects `{provider, model_name, base_url, api_key}`:

- Each fallback leg uses its own `model_name` or the provider default (never the
  primary model or `summary_model` / `CreateModel` overrides; `openai-compatible`
  requires an explicit `model_name`). `base_url` comes from the entry, or from
  the primary only when the provider matches.
- Per-entry `api_key` is used when set. A keyless entry inherits the primary key
  ONLY when its provider matches the primary provider (empty primary = `gemini`);
  a keyless different-provider entry is skipped with a warning naming
  provider/model and the next entry is tried.
- `api_key` is write-only in the config API: `GET /api/config` never returns
  key values (only `has_api_key` presence), and `PUT` preserves/clears keys by
  the `(provider, model_name, base_url)` tuple. The Settings view includes a
  fallback chain editor to add, remove, reorder, and edit entries, set a
  write-only per-entry key or clear a stored key (saved with the main Settings
  Save), and convert legacy entries; legacy provider-name strings are preserved
  as strings until explicitly converted.
- The vision model path never uses the fallback chain (explicit `vision_provider`
  / `vision_base_url` precedence is unchanged).
- Pre-output transient provider failures (429/5xx and allowlisted network/timeout/
  server/rate-limit classes) retry once per leg with context-aware 500ms backoff
  under a hard cap of 5 provider attempts per model call. Unknown, parse,
  policy/guard/validation/auth, 4xx, and context errors are never retried, and
  nothing is retried after the first response is yielded. Delegated sub-agents
  rerun once only after a zero-tool, zero-response transient failure, with
  total delegate reruns capped at 3 including repairs.

## Environment variables

| Variable | Overrides |
|---|---|
| `HAKASE_API_KEY` | `api_key` |
| `HAKASE_PROVIDER` | `provider` |
| `HAKASE_MODEL` | `model_name` |
| `HAKASE_BASE_URL` | `base_url` |
| `HAKASE_SUMMARY_MODEL` | `summary_model` |
| `HAKASE_DEBUG` | `debug` |
| `HAKASE_MAX_OUTPUT_TOKENS` | `loop_guard.max_output_tokens` |
| `HAKASE_HOME` | user home location (default `~/.hakase`) |

Env vars take precedence over file values. `HAKASE_*` vars are scrubbed from
subprocess environments (system_exec / sandboxed Python) so secrets never leak.

## Sandbox modes

- `paths` (default) - path confinement for file ops/downloads/python; system_exec
  absolute path args audited against read roots + trusted system dirs
  (`/usr /lib /bin /etc /proc /dev /sys /tmp /run`).
- `bubblewrap` - kernel-level bwrap isolation (PID/IPC/UTS/user namespaces, dropped
  caps, ro system dirs, optional network unshare). Requires bwrap on PATH: without
  it exec is refused unless `allow_fallback` is explicitly true, and every fallback
  is audit-logged plus surfaced in the UI.
- `landlock` - refused at config load (unimplemented, Phase 3 planned).
- `off` - disables confinement (opt-in only).

`allowed_commands` gates model-chosen `system_exec` commands only. Gated
pip installs (`allow_pip_install` + `pip_allowlist` + human approval) bypass
this list via a pre-approved choke build - do not add `pip` here to make
installs work; hard denies, deny patterns, permissions/flow verdicts, and
the path audit still apply to them.

## Knowledge dir

`knowledge_dir` defaults to `./knowledge`. A leading `~/` expands to the user's home,
so `"knowledge_dir": "~/.hakase/knowledge"` gives a user-global knowledge base that
persists across projects.
