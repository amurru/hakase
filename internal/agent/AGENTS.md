# internal/agent

The ADK runner, sub-agents, providers and the permission gates. Sibling
`internal/agentrun` is the transport-neutral single-turn driver shared by web
chat and channels; it is not part of this package.

## Commands

- `go test ./internal/agent/` - the package suite.
- `go test ./internal/agent/ -run TestInterpreterAskDoesNotMaskLaterDeny -v` -
  one gate test.
- `go vet ./internal/agent/` and `GOOS=windows go vet ./internal/agent/`.

## Layout and patterns

- `gate.go` classifies a command into allow / ask / deny and owns the
  hard-deny switches; `gate_test.go` and the `gate_*_test.go` tables pin it.
- Providers register in the provider registry and are addressed as
  `providerID/modelID`. Never hardcode a model ID in gate logic.
- Escalation legs return Ask or Deny or nil - never Allow.

## Invariants

- **This package must never import `internal/sleep`.** The sleep replay
  harness imports agent, not the reverse.
- Hard-deny is authoritative: a later Ask must never mask an earlier Deny.
- `RiskUnknown` always Asks and must never be preapprovable or grant-satisfied.
- A new gate leg needs a test that fails before the change and passes after.
  Deleting or loosening an assertion to go green is not a fix.
- Over-approximation is the safe direction; under-approximation (a real
  command classified lower) is the exploitable one.
- Fail closed on anything you cannot parse or resolve.

## Human review

`gate.go`, permission/policy resolution and anything touching the allow/ask/
deny decision are `risk:high`: human review, no auto-merge, and a
before/after failing test in the PR body.
