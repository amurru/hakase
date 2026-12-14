# Hakase

A high-autonomy, general-purpose AI research and navigation agent built in Go, featuring a rich terminal TUI **and a browser-based web UI**, Google ADK orchestration across multiple model providers (Gemini, OpenAI, and OpenAI-compatible endpoints), MCP server integration, a Python code interpreter, and a self-evolving skill library.

[![CI](https://github.com/amurru/hakase/actions/workflows/test.yml/badge.svg)](https://github.com/amurru/hakase/actions/workflows/test.yml)
[![Ask DeepWiki](https://deepwiki.com/badge.svg)](https://deepwiki.com/amurru/hakase)
![Go](https://img.shields.io/badge/Go-1.26-blue?logo=go)
![License](https://img.shields.io/badge/License-MIT-green)

> **New to hakase?** This README is the user quick-start. For the full technical deep dive -- project structure, build tags, release engineering, architecture, sandboxing, MCP, sidekick, and every config field -- see **[docs/DEVELOPMENT.md](docs/DEVELOPMENT.md)**.

---

## Quickstart (60 seconds)

1. **Install binary** (Linux x86_64 / arm64):
   ```bash
   curl -fsSL https://raw.githubusercontent.com/amurru/hakase/main/packaging/install.sh | sh
   ```
   *(For Debian/Ubuntu, Fedora/RHEL, Arch, Windows, or macOS, see [Install](#install) below.)*

2. **Configure interactive wizard**:
   ```bash
   hakase init
   ```
   *(Writes `~/.hakase/config.json`. Pass `--local` to write `./config.json`, or copy [`config.minimal.json`](config.minimal.json).)*

3. **Run the agent**:
   ```bash
   hakase
   ```
   Type your question and press `Enter`. The terminal TUI launches immediately.

4. **(Optional) Run the web UI**:
   ```bash
   hakase auth set-password   # Create the admin login
   hakase web                 # Open SPA + API on http://127.0.0.1:8080
   ```

### Docker (zero toolchain)

No installer, no Go/Node/Python on the host - one container with the web UI:

```bash
export HAKASE_API_KEY=sk-or-v1-...          # your provider key
export HAKASE_ADMIN_PASSWORD=...            # web UI admin login (username: admin)
docker compose up -d                        # builds, provisions, serves :8080
```

All runtime state (config, credentials, knowledge, generated outputs) lives in
the `hakase-data` volume. Configuration comes entirely from `HAKASE_*`
environment variables on first boot - no `config.json` needed. See
[`compose.yaml`](compose.yaml) and [`Dockerfile`](Dockerfile).

### No config file? Use env vars

You can run `hakase` without creating `config.json` by passing environment variables. Environment variables override `config.json` when present and require no configuration file on disk.

**Gemini:**
```bash
HAKASE_PROVIDER=gemini HAKASE_API_KEY=your_api_key hakase
```

**OpenAI-compatible (Ollama):**
```bash
HAKASE_PROVIDER=openai-compatible HAKASE_MODEL=llama3.3 HAKASE_BASE_URL=http://localhost:11434/v1 hakase
```

Supported environment variables include `HAKASE_PROVIDER`, `HAKASE_MODEL`, `HAKASE_API_KEY`, and `HAKASE_BASE_URL` (plus `HAKASE_SUMMARY_MODEL`, `HAKASE_VISION_*`, `HAKASE_TELEGRAM_*`, `HAKASE_HOME`, etc.).

---

## Overview

**hakase** is an AI agent harness inspired by the Hermes Agent framework. It orchestrates multiple specialized sub-agents -- a **Web Researcher** and a **Code Interpreter** -- through a Google ADK root orchestrator, powered by configurable LLM providers (Gemini, OpenAI, or any OpenAI-compatible endpoint). Interaction happens either in a split-pane terminal TUI built with [Bubble Tea](https://github.com/charmbracelet/bubbletea), or in a browser through the bundled web UI (`hakase web`).

The agent can:

- 🔍 **Browse & research** the web -- works out of the box with built-in keyless `web_search`/`web_fetch` (no MCP setup required); connect a browser MCP (Lightpanda, Playwright, ...) for full JavaScript navigation
- 🎨 **Generate media** -- images and video via OpenAI/fal.ai with an offline Go-native fallback
- 📥 **Download** files, PDFs, and images
- 🐍 **Execute Python** in an isolated venv with auto-dependency resolution
- 📊 **Analyze data**, generate charts, and produce visual artifacts
- 🧠 **Learn & persist skills** -- novel Python workflows are saved for reuse
- 📚 **Manage a knowledge base** -- wiki-style markdown notes with `[[wikilinks]]`
- 🛡️ **Sandboxed execution** -- path confinement by default, optional bubblewrap isolation
- 💻 **Run system commands** via `system_exec`
- 📂 **Manage outputs** in `./outputs/`
- ⏰ **Schedule recurring tasks** via `cronjob` (cron/interval/ISO, persisted to `~/.hakase/cronjobs.json`)

---

## Install

Prebuilt binaries and packages ship with every [release](https://github.com/amurru/hakase/releases) (checksums in `SHA256SUMS.txt`, SLSA L3 provenance in `multiple.intoto.jsonl`):

| Platform | How |
| -------- | --- |
| Linux (any distro) | `curl -fsSL https://raw.githubusercontent.com/amurru/hakase/main/packaging/install.sh \| sh` |
| Debian / Ubuntu | Download `hakase_<version>_amd64.deb` from the release, then `sudo apt install ./hakase_*.deb` |
| Fedora / RHEL | Download `hakase-<version>.x86_64.rpm`, then `sudo rpm -i hakase-*.rpm` |
| Arch | `yay -S hakase-bin` (AUR, [`packaging/aur/hakase-bin`](packaging/aur/hakase-bin)) |
| Linux (manual) | Download `hakase-<version>-linux-amd64` or `hakase-<version>-linux-arm64`, `chmod +x`, run |
| Windows | Download `hakase-<version>-windows-amd64.zip` and extract |
| macOS / from source | See [Building from Source](#building-from-source) below (no prebuilt darwin binary yet) |

Then run `hakase init` to create a config interactively (it writes `~/.hakase/config.json`; pass `--local` to write `./config.json`). To configure by hand instead, copy [`config.minimal.json`](config.minimal.json) and add your API key.

---

## Building from Source

### Prerequisites

- **Go** 1.26+
- **Node.js + pnpm** -- builds the web UI (`webui/`). The SPA is embedded into the Go binary via `//go:embed`, so a frontend build is part of compiling the project
- **Python 3** -- code interpreter (`.venv` execution) and the skill library (`./skills/`)
- An **API key** for your chosen provider -- Gemini, OpenAI, or an OpenAI-compatible endpoint (Ollama, vLLM). The required key depends on the `provider` field in `config.json`.
- **Lightpanda** (optional) -- the MCP browser automation server at [lightpanda.ai](https://lightpanda.ai) (`http://localhost:9223/mcp` by default). **Not required**: without any browser MCP, hakase automatically exposes built-in keyless `web_search`/`web_fetch` tools so research works from the first run. Any spec-compliant browser MCP also works -- see [Browser MCP presets](docs/browser-mcp-presets.md).

### Source Setup

```bash
# 1. Configure - interactive wizard (writes ~/.hakase/config.json)
go run ./cmd/hakase/ init
# ...or copy the template and edit it by hand:
# cp config.minimal.json config.json

# 2. Build the frontend (required once on a fresh clone)
make build-frontend

# 3. Run the TUI
go mod download
go run ./cmd/hakase/
```

Type your question and press `Enter`. The agent will research, analyze, and respond -- all from your terminal.

```bash
# 4. (Optional) Run the web UI instead
go run ./cmd/hakase/ auth set-password   # one-time: create the admin login (skippable if set in init)
go run ./cmd/hakase/ web                 # SPA + API on http://127.0.0.1:8080
```

> **Fresh clone gotcha:** `internal/web/dist/` is gitignored but required at compile time by `//go:embed all:dist` ([internal/web/embed_prod.go](internal/web/embed_prod.go)). Until you run `make build-frontend`, `go build ./...` and `go test ./...` fail for `internal/web`. `make clean` removes the mirror again. See [Build System & Tags](docs/DEVELOPMENT.md#build-system--tags).

<details>
<summary><b>Building a production binary</b></summary>

```bash
make build          # frontend + go build -tags prod -o hakase ./cmd/hakase/
./hakase            # run the binary
make build-windows  # cross-compile windows/amd64 zip (unsigned)
make clean          # remove webui/dist, internal/web/dist, and binary
```

| Target | Description |
| ------ | ----------- |
| `make build` | Full production binary (prod tag, embedded SPA) |
| `make release` | Same as `make build`, then echo the stamped version |
| `make build-frontend` | `pnpm install && pnpm build` + mirror into `internal/web/dist/` |
| `make dev-frontend` | Vite dev server with HMR on port 5173 |
| `make dev-backend` | `go run -tags dev ./cmd/hakase/ web` (live disk serving, API on :8080) |
| `make test` | `go test ./...` |
| `make clean` | Remove build artifacts |

Every `make build` stamps version/commit/date so `hakase version` is reproducible. See [Release Engineering](docs/DEVELOPMENT.md#release-engineering) for tagging and SLSA provenance.

</details>

<details>
<summary><b>Two-terminal web UI development (HMR)</b></summary>

```
make dev-frontend   # terminal 1 - Vite dev server, HMR, port 5173
make dev-backend    # terminal 2 - Go server with the dev tag, port 8080
```

Open <http://localhost:5173> -- Vite proxies `/api` to the Go server on :8080. No Go rebuild needed for frontend changes. Frontend tests: `cd webui && pnpm test`.

</details>

---

## Web UI

`hakase web` serves the full SPA + API at `http://127.0.0.1:8080` (default). `hakase serve` is API-only at `:8081`. Both share the same flags:

| Flag | Default | Description |
| ---- | ------- | ----------- |
| `--port <n>` | `8080` (web) / `8081` (serve) | Port to listen on |
| `--host <addr>` | `127.0.0.1` | Host address to bind to |
| `--insecure-cookie` | off | Allow session cookie without `Secure` on plain HTTP (local dev only) |

The SPA is Vue 3 + TypeScript + Vite + Tailwind 4 (Pinia, Vue Router, reka-ui, markdown-it + KaTeX + Mermaid + highlight.js). Key views: **Chat** (SSE-streamed, markdown + LaTeX + Mermaid, `@` attachments, image lightbox), **Sessions**, **Tasks**, **Knowledge**, **Skills**, **MCP**, **Cron**, **Channels**, **Files**, **Settings**. Approval and clarify gates work in the browser too.

**Voice dictation (local whisper.cpp):** the composer's mic button records locally, transcribes on the server, and drops the text into the input for you to review and edit before sending - same fully local pipeline as Telegram voice notes - your own host does the transcription, no third-party STT service sees the audio, and the clip is never stored (only the text). On a remote deployment the recording does travel from your browser to that host. Install ffmpeg + whisper.cpp to enable it; until then the button reports what is missing. Configure it under the top-level `speech_to_text` block. Each transcription is bounded by `speech_to_text.timeout_seconds` (default 180) and serialized host-wide (3 at a time, the rest queued, a busy one told to retry) so concurrent dictations can't pile up CPU; the one-time model download has its own, larger `model_timeout_seconds` (default 1800) so a slow connection can still finish it. Env override: `HAKASE_STT_ENABLED`.

> Before `web`/`serve` will start, create the admin login: `hakase auth set-password` (argon2id, stored at `~/.hakase/credentials.json` mode `0600`). The JWT secret lives at `~/.hakase/jwt-secret`. See [Authentication](#authentication) and [Reverse Proxy](#reverse-proxy-caddy).

For the full API surface and SPA details, see [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md#web-ui-development-flow) and [internal/web](internal/web).

---

## Channels (Telegram)

Talk to hakase from your phone: a Telegram bot that prompts the agent, streams live progress, answers approval/clarify prompts, and manages tasks and cron jobs remotely. Channels run **inside** the `web`/`serve` process (sharing its runner, gates, and sandbox - no privilege bypass) and are extensible to other chat transports.

Setup:

1. Create a bot with [@BotFather](https://t.me/BotFather) and enable the channel:

```json
{
  "channels": {
    "enable_cron_scheduler": true,
    "telegram": {
      "enabled": true,
      "bot_token": "123456789:ABCdef..."
    }
  }
}
```

2. Restart `hakase web`. A 6-digit pairing code prints to the server console (or run `hakase channels pair-code` / click **Generate pairing code** on the web UI's Channels page).
3. In Telegram, send `/start <code>` to your bot - that's it.

Access is **deny-by-default**: statically allowlist IDs via `allowed_user_ids`, or pair at runtime with the one-time code (valid 15 minutes). Unpaired users get a terse, rate-limited reply. Supported inbound: text and photo captions (albums buffer into one prompt; voice/files are not supported yet).

In-chat commands: `/new`, `/sessions`, `/use <id>`, `/topic`, `/status`, `/stop`, `/tasks`, `/cron [run|pause|resume <name>]`, `/notify on|off`, `/id`, `/help`. Agent runs stream the answer into one progressively edited message (created the moment the answer starts — that's the one notification per turn) with a quiet status line alongside, a 👀/👍/👎 reaction receipt on your prompt, and approvals arriving as ✅/❌ buttons and clarifications as choice buttons — answerable from the phone or the web UI, first responder wins. Channel runs stream into the web UI too, so any session can be watched live from either surface. `/notify on` pushes cron/task completions to the chat; `enable_cron_scheduler` starts the background scheduler so those jobs actually fire while headless.

**Topics (one topic = one session):** every thread in the DM is its own conversation with its own session — create topics with the ✚ / "All Messages" composer button and prompt there; the topic auto-renames to the session title, parallel topics run concurrently, and replies always land in the thread you typed in. `/topic <session-id-prefix>` binds the current topic to an existing session, `/new` inside a topic resets it, and `/topic` (optionally `/topic off` to undo) turns the root area into a lobby where commands work and plain prompts get a hint. Approvals and questions are delivered straight into the topic that started the run. Set `"pins": true` under `channels.telegram` to pin your prompt for the duration of each run.

**Voice notes (local whisper.cpp):** send a voice note and it is transcribed locally (ffmpeg + whisper.cpp — no cloud STT; the model auto-downloads once to `~/.hakase/models/whisper/`), echoed back as `🎙 Heard: …` so you can `/stop` a mis-transcription, then answered like any typed prompt. Off by default — enable `speech_to_text.enabled` (plus `model`, `language`, `binary_path`, `max_seconds`) and install ffmpeg + whisper.cpp; until then voice notes get an actionable setup hint. Each transcription is bounded by `timeout_seconds` (default 180). Env override: `HAKASE_STT_ENABLED`.

**Voice replies (local Piper TTS):** enable `text_to_speech` and configure its `voices` map — the reserved `"default"` entry (used for typed prompts and as fallback) plus one entry per language you want spoken, each pointing at a `.onnx` voice downloaded from HuggingFace `rhasspy/piper-voices` (needs `binary_path` — `pip install piper-tts` — and `ffmpeg_path`). Then pick a mode with `/voice auto` (speak, get spoken answers), `/voice on` (always voice), or `/voice off` (default). In voice mode the answer arrives as one voice note instead of streamed text; synthesis hiccups fall back to the text answer. Replies **mirror the language whisper detected** on your voice note when a matching voice is configured. Env override: `HAKASE_TTS_ENABLED`. See [docs/telegram-voice/](docs/telegram-voice/).

Manage everything from the web UI's **Channels** page (status, pairing code, revoke) or `hakase channels status|pair-code|revoke`. Env overrides: `HAKASE_TELEGRAM_ENABLED`, `HAKASE_TELEGRAM_BOT_TOKEN`. Pairing state lives in `~/.hakase/channels.json` (0600, sandbox-denied).

> **Bot completely silent?** Check the server log for `409 Conflict: can't use getUpdates method while webhook is active`. That means this bot token has a webhook registered — usually because another bot platform or an old project is (or was) using the same token; Telegram delivers updates to the webhook and refuses polling. hakase deletes stale webhooks automatically at startup, but if the webhook keeps coming back the other platform is still holding the token: either stop it, or give hakase its own bot via [@BotFather](https://t.me/BotFather) (`/newbot`, or `/revoke` to kill the old integration). Manual one-shot fix: open `https://api.telegram.org/bot<token>/deleteWebhook`.

---

## Tracing (OpenTelemetry)

Set `tracing.enabled` (or `HAKASE_TRACING_ENABLED`) to export one waterfall trace per agent run over OTLP/HTTP — LLM calls with token usage, tool calls with durations, delegated sub-agents nested — ingestible by Jaeger, Grafana Tempo, Langfuse, or Datadog:

```json
{
  "tracing": {
    "enabled": true,
    "endpoint": "http://localhost:4318",
    "headers": { "authorization": "Basic ..." },
    "sample_ratio": 1.0
  }
}
```

Spans follow the GenAI semantic conventions: `hakase.run` (session, project, transport, status) → `invoke_agent` → `generate_content` (model, finish reason, input/output/reasoning/cache tokens) and `execute_tool`, plus `retrieval` spans for knowledge recall. MCP tool calls propagate W3C `traceparent` via `_meta`, so tracing servers can join the same trace. A pathless `endpoint` targets the collector at `/v1/traces`; a URL with a path (e.g. Langfuse's `.../api/public/otel`) is used verbatim. Env overrides: `HAKASE_TRACING_ENABLED`, `HAKASE_TRACING_ENDPOINT`, `HAKASE_TRACING_SAMPLE_RATIO`, `HAKASE_TRACING_HEADERS` (`K=V,K2=V2`). Off by default — disabled tracing installs nothing: no exporter, no network traffic. See [docs/otel-tracing/](docs/otel-tracing/).

---

## FinOps (usage, cost, budgets)

Opt-in metering that answers "what did that cost": every turn records its full usage (prompt, candidates, cached, thoughts, tool-use) plus per-tool deltas to a metadata-only local ledger (`~/.hakase/usage.jsonl`, never prompt text), priced against a versioned static table with config overrides and a tiered >200K boundary. Unknown models record tokens-only and warn.

```json
{
  "finops": {
    "enabled": true,
    "prices": {"overrides": {"my-model": {"input_per_1m": 0.3, "output_per_1m": 2.5, "cached_per_1m": 0.075}}},
    "budgets": {"daily_usd": 5.0, "per_session_usd": 2.0, "enforce": "warn", "cache_warn_ratio": 0.5},
    "ledger": {"per_tool": true}
  }
}
```

Budgets enforce at the turn boundary over rolling windows (24h/7d/30d/session-lifetime): `warn` toasts and continues, `block` stops the run pre-turn with a legible denial chained into the audit trail (`decision: budget_blocked`). The prompt-cache guard warns once per session when a large prompt reports zero cached tokens (`cache_warn_ratio` enables it), naming the endpoint and the explicit-caching escape hatch. Live surfaces: turn cost + budget fill in the TUI status bar and web header (SSE `usage` v2: `cost_usd`, `budget_pct`, `cached`), `GET /api/stats` (`?since=24h&by=model`), and `hakase stats`. Run spans carry `gen_ai.usage.*` + `cost.usd`. Env overrides: `HAKASE_FINOPS_ENABLED`, `HAKASE_FINOPS_ENFORCE`, `HAKASE_BUDGET_DAILY_USD`. See [docs/finops/](docs/finops/).

---

## CLI Reference

Running with no subcommand launches the TUI; `web`/`serve` start the HTTP server; `run` executes a single prompt non-interactively. Other subcommands are file-only (no model needed unless noted):

| Command | Action |
| ------- | ------ |
| `init` | Create a config and set up hakase for first use (interactive wizard) |
| `run` | Run one prompt non-interactively (`hakase run [flags] <prompt>` or `-` for stdin; `--output text\|json\|stream-json`, `--session`, `--project`, `--model`, `--provider`, `--approval deny\|allow\|ask-fail`, `--cwd`, `--timeout`, `--max-turns`) |
| `doctor` | Preflight diagnostics (`--format table\|json`, `--skip-net`) for toolchain, config, provider, MCP, credentials |
| `skill` | Manage markdown skills (`create`, `list`, `validate`, `evolve`) |
| `task` | Manage the task board (`create`, `list`, `get`, `update`, `complete`, ...) |
| `knowledge` | Manage the knowledge base (`list`, `read`, `search`, `lint`, `create`, `link`, `bench`) |
| `session` | Manage sessions (`list`, `delete`, `archive`) |
| `stats` | Show model usage and cost from the FinOps ledger (`session <id>`, `budgets`; `--format table\|json`, `--since 24h`, `--by model\|session\|day`) |
| `rules` | List/show active project context files (`AGENTS.md`) |
| `env` | Print the detected runtime-environment block |
| `cron` | Manage scheduled tasks (`list`, `status`, `pause`, `resume`, `run`, `tick`) |
| `sleep` | SkillOpt-Sleep self-improvement loop for markdown skills (`harvest`, `review`, `dry-run`, `run`, `adopt`, `status`, `schedule`, `evalkit`; real runs need a configured model) |
| `channels` | Manage communication channels (`status`, `pair-code`, `revoke`) |
| `hooks` | Manage tool-lifecycle hooks (`list`, `trust`, `untrust`, `test`, `add`, `rm`, `enable`/`disable`, `on`/`off`) |
| `audit` | Export and verify the hash-chained audit trail (`export [--since 24h] [--format jsonl\|csv] [--verify]`, `verify`) |
| `auth` | Manage web authentication (`set-password`) |
| `version` | Print build version (version, commit, build date, Go runtime) |

```bash
hakase version
hakase knowledge search "quantum"
hakase skill list
hakase cron list
```

---

## Configuration

Copy the template and edit the few fields you need:

```bash
cp config.json.example config.json
```

```json
{
  "provider": "gemini",
  "model_name": "gemini-3.7-flash",
  "api_key": "your_api_key",
  "mcp": {
    "servers": {
      "lightpanda": { "type": "http", "url": "http://localhost:9223/mcp" }
    }
  }
}
```

| Provider | When to use | Default model |
| -------- | ----------- | ------------- |
| `gemini` | Google Gemini (default) | `gemini-3.7-flash` |
| `openai` | OpenAI API | `gpt-5.6-terra` |
| `openai-compatible` | Ollama, vLLM, any OpenAI-compatible endpoint | none -- `model_name` required |

Environment variables override `config.json` and can build the config entirely from the environment when the file is missing: `HAKASE_API_KEY`, `HAKASE_PROVIDER`, `HAKASE_MODEL`, `HAKASE_BASE_URL` (plus `HAKASE_SUMMARY_MODEL`, `HAKASE_VISION_*`, `HAKASE_TELEGRAM_*`, `HAKASE_HOME`, etc.).

<details>
<summary><b>Full configuration reference</b></summary>

All fields are optional unless noted. See [docs/DEVELOPMENT.md#configuration-reference](docs/DEVELOPMENT.md#configuration-reference) and [config.json.example](config.json.example).

- `provider` / `model_name` / `api_key` / `base_url` -- provider selection (above)
- `instruction` / `instruction_files` / `context_files` -- project context (`AGENTS.md`) loading. See [Project Context Files](docs/DEVELOPMENT.md#project-context-files-agentsmd).
- `system_env` -- runtime environment block (`enabled`, `max_chars`, `apply_to`). See [Runtime Environment Awareness](docs/DEVELOPMENT.md#runtime-environment-awareness).
- `knowledge_dir` -- knowledge base directory (default `./knowledge`; `~` expands to home).
- `mcp` / `mcp_server_url` -- MCP servers (legacy `mcp_server_url` auto-migrates to `lightpanda`). See [MCP Integration](docs/DEVELOPMENT.md#mcp-integration).
- `sandbox` -- confinement (`paths` default, `bubblewrap`, `off`; `landlock` refused until implemented). See [Sandboxing](docs/DEVELOPMENT.md#sandboxing--workspace-confinement).
- `loop_guard`, `approval`, `clarify`, `auth`, `thinking_level`, `chat_buffer_size` -- gates and TUI tuning
- `vision_*` / `model_vision` -- vision routing for non-vision main models
- `summary_model` -- cheaper model for context compaction
- `search_expansion` -- HyDE-lite query expansion for `search_knowledge` (off by default)
- `sidekick` -- second model (on-demand/watch). See [Sidekick](docs/DEVELOPMENT.md#sidekick-second-model) and [docs/sidekick-agent/](docs/sidekick-agent/).
- `channels` -- communication channels (Telegram bot today): remote prompting, live progress, in-chat approvals, task/cron control. See [Channels (Telegram)](#channels-telegram).
- `media` -- image/video generation (`openai`, `fal`, `pil` fallback). See [Media Generation](docs/DEVELOPMENT.md#media-generation) and [docs/media-generation/support.md](docs/media-generation/support.md).
- `tracing` -- OpenTelemetry GenAI tracing over OTLP/HTTP (`enabled`, `endpoint`, `headers`, `sample_ratio`). See [Tracing (OpenTelemetry)](#tracing-opentelemetry).
- `session.snapshots` -- restore-to-message checkpoints (`enabled`, `max` per session, default 50): "Restore to before this message" on any user prompt in the chat UI rewinds the conversation; the pre-restore state is kept as an undo snapshot. See [docs/session-rewind/](docs/session-rewind/).
- `hooks` -- tool-lifecycle hooks (`PreToolUse` blockable, `PostToolUse` observability, `SessionStart` once-per-session context, `UserPromptSubmit` per-prompt context; argv commands, tool-name regex matchers, 30s default timeout, `on_failure: allow|block`, per-hook `enabled`). Project hooks (`<root>/.hakase/hooks.json`) execute only after per-hook content-hash trust (`hakase hooks trust`). User hooks support live CRUD on CLI, web Hooks page, and TUI `/hooks` (no restart; SIGHUP for external edits). See [docs/hooks/](docs/hooks/).
- `permissions` -- allow/ask/deny policy per tool+path (`~/.hakase/permissions.json`, trust-gated `<root>/.hakase/permissions.json`, `/etc/hakase/enterprise.json` + URL poll; enterprise deny/ask always win, `allow_managed_only`, `disable_bypass`). Mobile approval queue (`GET /api/approvals/pending`, batch respond, `auth.web_roles` viewer/approver/admin) and hash-chained audit trail (`hakase audit export|verify`, SIEM forward). See [docs/permissions/](docs/permissions/).
- `units.system` -- `metric` (default, SI/ISO) or `imperial`
- `HAKASE_HOME` -- user home dir (default `~/.hakase`): holds `config.json` fallback, `credentials.json`, `jwt-secret`, `mcp.json`, `cronjobs.json`, `channels.json`, `skills/`, `knowledge/`

**Example -- OpenAI-compatible (Ollama):**

```json
{
  "provider": "openai-compatible",
  "model_name": "llama-3.3-70b",
  "base_url": "http://localhost:11434/v1",
  "api_key": "optional_key"
}
```

</details>

<details>
<summary><b>Troubleshooting</b></summary>

Run preflight diagnostics to audit your setup:
```bash
hakase doctor
```
It verifies toolchain binaries on PATH (`go`, `node`, `pnpm`, `python3`, `ffmpeg`, `whisper-cli`, `piper`), `config.json` validity, active sandbox mode, provider reachability, MCP server status, and admin credentials/JWT presence, offering actionable fix hints for any issues found.

Common issues:
- `unsupported provider: <name>` -- `provider` must be `gemini`, `openai`, or `openai-compatible` (empty defaults to `gemini`).
- `gemini/openai provider requires an api_key` -- set `api_key` in `config.json` or `HAKASE_API_KEY`.
- `openai-compatible` endpoint unreachable -- confirm `base_url` is running and serves an OpenAI-compatible API (e.g. Ollama at `http://localhost:11434/v1`).

</details>

---

## Features at a Glance

| Feature | What it does |
| ------- | ------------ |
| **Terminal TUI** | Split-pane Bubble Tea UI: chat, logs, multi-line input, mid-run queuing, help overlay (`Ctrl+/`) |
| **Web UI** | Vue 3 SPA with the same agent, sessions, tasks, knowledge, skills, MCP, cron, channels, files, settings |
| **Telegram Channel** | Chat with hakase from your phone: prompts, live progress, in-chat approvals, task/cron control - deny-by-default pairing |
| **Multi-Agent Orchestration** | ADK root orchestrator delegates to `web_researcher`, `code_interpreter`, `general_purpose` |
| **Python Interpreter** | Isolated `.venv`, auto pip install on `ModuleNotFoundError`, sandbox-aware |
| **Skill Library** | Persisted Python skills + markdown skills, with a darwinian evolver loop |
| **Self-Evolving Skills (SkillOpt-Sleep)** | Markdown skills improve overnight: harvest sessions → mine tasks → offline replay behind a held-out gate → staged proposals with hash-pinned adopt (`hakase sleep`; Go-native port of Microsoft SkillOpt, default-off optimizer knobs) |
| **Knowledge Base** | Wiki-style notes with `[[wikilinks]]`, 8 knowledge tools, `hakase knowledge` CLI |
| **Git Operations** | Structured `git_status`/`git_diff`/`git_log`/`git_branch` (read-only) and `git_stage`/`git_commit` (mutating, approval-gated) through the same policy as `system_exec` |
| **Sandboxing** | `paths` by default (bubblewrap optional), secret-file deny list, symlink-safe |
| **MCP Client** | Any number of stdio/HTTP MCP servers as `mcp_<server>_<tool>` tools, `/mcp` panel |
| **Media Generation** | `generate_image`/`generate_video` (OpenAI/fal/pil fallback), sandboxed to `outputs/media/` |
| **Sidekick** | Optional second model for on-demand Q&A and watch-mode advisory notes |
| **Vision** | Image loading with SSRF guard, vision-model routing, `@file` and paste support |

Each feature's full reference lives in [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md). Links to focused docs:

- Browser MCP presets: [docs/browser-mcp-presets.md](docs/browser-mcp-presets.md)
- Media generation matrix: [docs/media-generation/support.md](docs/media-generation/support.md)
- Sidekick design: [docs/sidekick-agent/](docs/sidekick-agent/)
- Markdown rendering: [docs/markdown-rendering/](docs/markdown-rendering/)

<details>
<summary><b>Terminal TUI -- keyboard shortcuts, slash commands, attachments</b></summary>

**Keyboard Shortcuts**

| Shortcut | Action |
| -------- | ------ |
| `Ctrl+C` | Quit (also cancels a running agent) |
| `Esc` `Esc` | Interrupt the running agent (double-press within 2s) |
| `Esc` | Close help overlay (never quits) |
| `Ctrl+/` or `?` | Toggle help overlay |
| `Tab` / `Shift+Tab` | Cycle focus: input -> chat -> log -> task |
| `Ctrl+T` | Toggle thinking display |
| `Enter` | Send (queued while busy) |
| `Shift+Enter` / `Ctrl+J` | Insert newline |
| `↑`/`k`, `↓`/`j` | Scroll focused pane |
| `PgUp`/`b`, `PgDn`/`f` | Page up / down |
| `u` / `d` | Half page up / down |
| `Home`/`g`, `End`/`G` | Jump to top / bottom |
| `Ctrl+A` / `Ctrl+E` | Jump to line start / end in input |
| `Ctrl+U` | Clear input |

Mouse wheel scrolling works on the focused pane. The log pane stays pinned to the bottom unless you scroll up.

**Slash Commands** -- type `/` for the filtered menu (arrows navigate, `Tab` completes, `Enter` runs):

| Command | Action |
| ------- | ------ |
| `/board` | Task board: `summary`, `list`, `new <title>`, `get <id>`, `update <id>`, `done <id>`, `fail <id>`, `cancel <id>`, `delete <id>`, `archive <id>`, `claim <id>` |
| `/mcp` | Manage MCP servers: panel or `list` / `enable <name>` / `disable <name>` / `reconnect <name>` |
| `/compact [focus]` | Summarize conversation to free context (same cascade as auto-compaction) |
| `/new` | Start a fresh session |
| `/sessions` | Open session chooser |
| `/help` | Shortcut and slash command reference |
| `/exit` / `/quit` | Exit (terminal only) |

Slash commands also work in the web UI (autocomplete palette, `Tab`/`Enter` complete) except `/exit`. `/compact` calls `POST /api/sessions/{id}/compact`; `/sidekick <question>` asks the sidekick model.

**File Attachments**

- `@file` -- type `@` for the workspace file picker; `Enter` attaches as a chip (`@name.go`). Text embeds as content; images embed as multimodal input.
- **Image paste** -- copy an image and press `Ctrl+V`; attached as a `[image 1]` chip.
- Chips render above the input; `Backspace` on an empty input removes the last chip. Attachments persist with the session.

**Mid-run messaging & math**

- Messages typed while the agent is busy are queued (`N queued` in the hint bar) and steered as a `USER INTERJECTION` at the next model-call boundary.
- The agent can pause with a `clarify` question (up to 4 options + free text, `Esc` to dismiss).
- LaTeX math renders inline: display math (`$$...$$`) via tectonic+poppler+kitty graphics on supported terminals, Unicode fallback elsewhere; inline math (`$...$`) always uses Unicode.

See [docs/DEVELOPMENT.md#tui-deep-dive](docs/DEVELOPMENT.md#tui-deep-dive).

</details>

<details>
<summary><b>Advanced features -- sandboxing, MCP, media, sidekick, context files</b></summary>

- **Sandboxing** -- `paths` (default) confines all file ops/downloads/Python to approved roots; `bubblewrap` adds kernel namespaces; `off` disables. Secret files (`config.json`, `.env`, `~/.hakase/credentials.json`, `jwt-secret`, `cronjobs.json`, etc.) are implicitly denied. See [Sandboxing](docs/DEVELOPMENT.md#sandboxing--workspace-confinement).

- **MCP** -- configure in the `mcp` block of `config.json` (merged with `~/.hakase/mcp.json`). Search and install registry servers with `hakase mcp search/install`, run security/budget audits via `hakase mcp audit`, manage tokens via `hakase mcp logout <server>`, and manage live with `/mcp`. When `mcp.gateway.enabled` is true and tool counts exceed budget (default 40), the gateway auto-degrades to meta-tools (`mcp_search_tools`, `mcp_describe_tool`, `mcp_call_tool`). See [presets](docs/browser-mcp-presets.md) and full reference in [docs/DEVELOPMENT.md#mcp-integration](docs/DEVELOPMENT.md#mcp-integration).

- **Media generation** -- `generate_image` (cloud via OpenAI/OpenAI-compatible incl. OpenRouter, `fal-ai/flux/schnell`, or offline `pil` fallback -- zero config) and `generate_video` (OpenRouter `/api/v1/videos` incl. image-to-video, `fal-ai/wan/v2.7`). All output goes to `outputs/media/` via `securejoin` + atomic write. Configure via the `media` block or `HAKASE_MEDIA_*` / `HAKASE_FAL_KEY`. See [docs/media-generation/support.md](docs/media-generation/support.md).

- **Sidekick** -- optional second model (`sidekick.mode`: `off`/`on_demand`/`watch`/`full`). On-demand Q&A is grounded in the conversation transcript; watch mode emits quiet inline chips. Privacy: on-demand sends chat turns only; watch sends the full transcript. Point at a local endpoint to keep data on-device. See [docs/DEVELOPMENT.md#sidekick-second-model](docs/DEVELOPMENT.md#sidekick-second-model).

- **Project context files** -- `AGENTS.md` collected from cwd up to git root + `~/.hakase/AGENTS.md` + `instruction_files` (paths or `https://` URLs), injection-scanned, truncated, and injected into every agent. Subdirectory `AGENTS.md` attaches on `read_file`/`search_files`. `hakase rules list|show` previews the active context. See [docs/DEVELOPMENT.md#project-context-files-agentsmd](docs/DEVELOPMENT.md#project-context-files-agentsmd).

- **Knowledge base** -- wiki notes in `knowledge/` with YAML frontmatter (`title`, `tags`, `status`, `confidence`, `sources`, `related`, `metadata`) and `[[wikilinks]]`. Eight tools: `save_knowledge`, `recall_knowledge`, `search_knowledge` (BM25-style ranking, optional HyDE-lite expansion), `update_knowledge`, `link_knowledge`, `cite_knowledge`, `list_knowledge`, `lint_knowledge`. CLI: `hakase knowledge create|read|search|lint|bench`. See [docs/DEVELOPMENT.md#knowledge-base](docs/DEVELOPMENT.md#knowledge-base).

</details>

---

## Authentication

```bash
hakase auth set-password   # prompts for username + password (argon2id, 0600 at ~/.hakase/credentials.json)
```

- **Web UI** -- log in through the browser; the server issues a JWT in an HttpOnly cookie.
- **API** -- authenticate with a bearer token (the same JWT) on each request.
- The JWT signing secret lives at `~/.hakase/jwt-secret` (generated on first run, `0600`).

---

## Reverse Proxy (Caddy)

hakase serves plain HTTP only -- terminate TLS at a reverse proxy. Caddy obtains and renews Let's Encrypt certificates automatically:

```
hakase.example.com {
    reverse_proxy localhost:8080
}
```

Point DNS at the machine, run Caddy, and the site is HTTPS automatically. Add `basic_auth` (via `caddy hash-password`) or an IP allowlist as needed. See [Caddy docs](https://caddyserver.com/docs). For production hardening (bind to localhost, protect `credentials.json`, rotate `jwt-secret`), see [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md) and the Production Deployment notes below.

---

## Example Workflows

**Research a Topic**
> *"Summarize the latest developments in quantum computing and provide key citations."*
> The orchestrator delegates to `web_researcher`, which navigates sources and returns a synthesized Markdown answer.

**Generate an HTML Game**
> *"Create a fully playable browser game as a single HTML file."*
> The `code_interpreter` writes a self-contained HTML+JS game to `./outputs/` and persists the script as a reusable skill in `./skills/`.

**Data Analysis**
> *"Download this CSV, compute summary statistics, and generate a chart."*
> The agent downloads the file, runs Python with pandas/matplotlib in `.venv`, and saves the output artifact.

---

## Skills

hakase supports **Python skills** (`./skills/` + `skills/skills.json`) and **markdown skills** (`.agents/skills/<name>/SKILL.md`). Markdown skills are discovered from project (`.agents/skills/`, `.claude/skills/`, `.opencode/skills/`, `.gemini/skills/`), custom `skill_dirs`, and user (`~/.hakase/skills/`, etc.), deduped by name. Ported research skills include `domain-intel`, `osint-investigation`, `drug-discovery`, `bioinformatics`, `scrapling`, plus the original `latex-math` and `darwinian-evolver`.

```bash
hakase skill create my-skill --description "Does something useful"
hakase skill list
hakase skill validate .agents/skills/my-skill
hakase skill evolve --mutate          # darwinian-evolver pass over Python skills
```

See [docs/DEVELOPMENT.md#skills-system](docs/DEVELOPMENT.md#skills-system) and [.agents/skills/](.agents/skills/).

---

## Documentation

| Document | What it covers |
| -------- | -------------- |
| [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md) | **Start here for developers** -- project structure, build/release, architecture, every feature deep dive, full config reference |
| [CONTRIBUTING.md](CONTRIBUTING.md) | How to build, test, and submit changes |
| [docs/ROADMAP.md](docs/ROADMAP.md) | What's planned, tiered issue index, deferred-work ledger |
| [SECURITY.md](SECURITY.md) | How to report vulnerabilities (privately) |
| [docs/browser-mcp-presets.md](docs/browser-mcp-presets.md) | Browser MCP presets (Lightpanda, chrome-devtools-mcp, @playwright/mcp, @browsermcp/mcp) |
| [docs/media-generation/support.md](docs/media-generation/support.md) | Media generation provider matrix and troubleshooting |
| [docs/sidekick-agent/](docs/sidekick-agent/) | Sidekick second-model design |
| [docs/markdown-rendering/](docs/markdown-rendering/) | Markdown rendering plan/design |
| [.agents/skills/hakase/SKILL.md](.agents/skills/hakase/SKILL.md) | Self-knowledge skill -- authoritative agent reference |
| [CHANGELOG.md](CHANGELOG.md) | User-facing changes (Keep a Changelog, semver-ish) |
| [config.json.example](config.json.example) | Full config template with defaults |
| [config.minimal.json](config.minimal.json) | Minimal config (provider / model / api_key) for a first run - what `hakase init` writes |

---

## Production Deployment

- Use a strong password (`hakase auth set-password`), keep `~/.hakase/credentials.json` at `0600` and out of backups/repos.
- Keep the default `--host 127.0.0.1` and let the reverse proxy forward to it; never expose the Go server directly.
- Rotate `~/.hakase/jwt-secret` periodically to invalidate outstanding tokens.
- TLS is the proxy's job -- never run `--host 0.0.0.0` without a reverse proxy.

### Remote web deployments (registered projects)

When hakase web runs on a host that does *not* already have the client's code,
there is nothing for `git_status`/`git_commit`/the workspace snapshot to anchor
to. Registered projects fix that: an explicit `{name, clone source}` entry that
the host materializes into a managed checkout. See
[docs/git-tools/project-registry.md](docs/git-tools/project-registry.md).

- **Register a project** on the host with
  `hakase projects register <name> <url> [--ref <branch>]` (list/sync/delete
  too), or from the web API via `POST /api/projects`. Checkouts live under
  `~/.hakase/projects/<id>`; entries and statuses persist in
  `~/.hakase/projects.json`.
- **Sessions bind to a project** by picking it in the web UI's New Session
  dialog (or `POST /api/sessions` with `project_id`). Bound sessions anchor
  every git tool to the project checkout and start each run with a fresh
  `GIT WORKSPACE` snapshot of that checkout.
- **Credentials are never stored** (DP-8): clone/push/pull authenticate
  through the host's own mechanisms -- git credential helpers, `gh auth`, or
  an SSH agent -- exactly what running git yourself would use. Nothing secret
  is written into `projects.json` (clone URLs only).
- **Sandbox confinement is per-session**: when the host sandbox is active, a
  project-bound session's git, file, and exec operations are confined to the
  project checkout (the run derives a per-session sandbox pinned to the
  checkout). Sessions not bound to a project keep the process-wide
  configuration.
- **Deleting a project** removes the registry entry and the local checkout; it
  never touches the remote. Re-registering re-clones.

---

<details>
<summary><b>Windows notes</b></summary>

- Shell: string commands run via `cmd /D /C`; POSIX constructs (`$()`, backticks, `VAR=x cmd`) are NOT interpreted -- use cmd syntax (`%VAR%`, `&&`, `|`, `>`).
- Bare executable names resolve from PATH only (`NoDefaultCurrentDirectoryInExePath=1`), rewritten to absolute PATH paths before exec.
- Python: install from [python.org](https://www.python.org/downloads/) so `py` or `python` is on PATH; venv under `.venv\Scripts\`.
- Sandbox: `bubblewrap` coerces to `paths` with a warning on Windows; `landlock` is refused on every platform.
- Unsigned binary: v1 Windows builds are not code-signed; verify sha256 in `SHA256SUMS.txt`.
- Browser MCP: use [presets](docs/browser-mcp-presets.md) with Lightpanda or `chrome-devtools-mcp` on Edge.
- Known v1 differences: TUI image paste unsupported (text paste works), web server shuts down via `Ctrl+C` only.

See [docs/DEVELOPMENT.md#windows-notes](docs/DEVELOPMENT.md#windows-notes).

</details>

---

## Contributing

Contributions are welcome! [CONTRIBUTING.md](CONTRIBUTING.md) covers the build, the hermetic-test conventions, and the PR flow; [docs/ROADMAP.md](docs/ROADMAP.md) indexes the current priorities by tier. Please report security issues privately via [SECURITY.md](SECURITY.md).

---

## License

MIT
