# cmd/hakase

The only Go entry point in the repository. **No Go files live at the repo
root** - `main.go` here is where every binary starts.

## Commands

- `go build -o /tmp/opencode/hakase ./cmd/hakase/` - build.
- `go run ./cmd/hakase/ web` - run the web server locally.
- `go test ./cmd/hakase/...` - the entry-point tests.

## Wiring pattern

- `web` / `serve` / `tui` dispatch through `cli.Dispatch`. The real handlers
  live in package main (`cmd/hakase/web.go`, `main.go`) and are injected via
  `cli.RegisterCommand`; `internal/cli/command.go` holds only fallbacks for
  tests. Keep new commands on that path instead of growing the fallbacks.
- `main.go` wires `agent.Deps` with bridge factories for MCP, skills,
  knowledge, cron and media. A new cross-package agent capability needs a
  factory there so `internal/agent` stays decoupled.
- The web/serve bootstrap must stay in package main: `internal/web/handlers`
  imports `internal/cli`, so moving the bootstrap into a shared package
  creates an import cycle.

## Invariants

- Sandbox mode names come from `internal/sandbox`; do not re-parse them here.
- Runtime artifacts (`config.json`, `tasks.json`, `sessions/`, `outputs/`,
  `logs/`) are gitignored - never commit them from a local run.

## Human review

Changes to command registration, dispatch or dependency wiring are
`risk:med` at least: they change what the running binary can do even when no
package-level logic changes.
