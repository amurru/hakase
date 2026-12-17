# Documentation index

This is the map of hakase's documentation. The house convention is one folder per
feature under `docs/<feature>/`, each holding a `spec.md` (what and why), a
`plan.md` (how), and a `tasks.md` (execution log). Supporting files (research,
fixtures, blueprints, guides) stay in the same feature folder.

Root-level documents live outside this directory: [README.md](../README.md),
[AGENTS.md](../AGENTS.md), [CHANGELOG.md](../CHANGELOG.md),
[CONTRIBUTING.md](../CONTRIBUTING.md), [SECURITY.md](../SECURITY.md), and
[CODE_OF_CONDUCT.md](../CODE_OF_CONDUCT.md).

## Feature documentation

| Feature | Documents |
|---------|-----------|
| acp | [client-configuration.md](acp/client-configuration.md) · [plan.md](acp/plan.md) · [spec.md](acp/spec.md) · [tasks.md](acp/tasks.md) |
| adk-adoption | [plan.md](adk-adoption/plan.md) · [spec.md](adk-adoption/spec.md) · [tasks.md](adk-adoption/tasks.md) |
| adk-graph-migration | [research.md](adk-graph-migration/research.md) |
| agent-workflow | [plan.md](agent-workflow/plan.md) · [spec.md](agent-workflow/spec.md) · [tasks.md](agent-workflow/tasks.md) |
| auto-memory | [plan.md](auto-memory/plan.md) · [spec.md](auto-memory/spec.md) · [tasks.md](auto-memory/tasks.md) |
| context-hygiene | [plan.md](context-hygiene/plan.md) · [spec.md](context-hygiene/spec.md) · [tasks.md](context-hygiene/tasks.md) |
| discord | [plan.md](discord/plan.md) · [spec.md](discord/spec.md) · [tasks.md](discord/tasks.md) |
| doctor | [plan.md](doctor/plan.md) · [spec.md](doctor/spec.md) · [tasks.md](doctor/tasks.md) |
| durable-resume | [plan.md](durable-resume/plan.md) · [research.md](durable-resume/research.md) |
| finops | [plan.md](finops/plan.md) · [spec.md](finops/spec.md) · [tasks.md](finops/tasks.md) |
| flow-guard | [plan.md](flow-guard/plan.md) · [s16-s23-blueprint.md](flow-guard/s16-s23-blueprint.md) · [s24-s29-blueprint.md](flow-guard/s24-s29-blueprint.md) · [s24-s29-inventory.md](flow-guard/s24-s29-inventory.md) · [spec.md](flow-guard/spec.md) · [tasks.md](flow-guard/tasks.md) |
| git-tools | [plan.md](git-tools/plan.md) · [project-registry.md](git-tools/project-registry.md) · [project-ui.md](git-tools/project-ui.md) · [project.md](git-tools/project.md) · [research.md](git-tools/research.md) · [spec.md](git-tools/spec.md) · [tasks.md](git-tools/tasks.md) |
| hooks | [plan.md](hooks/plan.md) · [spec.md](hooks/spec.md) · [tasks.md](hooks/tasks.md) · [usage.md](hooks/usage.md) |
| hybrid-retrieval | [plan.md](hybrid-retrieval/plan.md) · [spec.md](hybrid-retrieval/spec.md) · [tasks.md](hybrid-retrieval/tasks.md) |
| knowledge-seams | [plan.md](knowledge-seams/plan.md) · [spec.md](knowledge-seams/spec.md) · [tasks.md](knowledge-seams/tasks.md) |
| lsp-tools | [plan.md](lsp-tools/plan.md) · [spec.md](lsp-tools/spec.md) · [tasks.md](lsp-tools/tasks.md) |
| markdown-rendering | [fixtures.md](markdown-rendering/fixtures.md) · [plan.md](markdown-rendering/plan.md) · [research.md](markdown-rendering/research.md) · [spec.md](markdown-rendering/spec.md) · [tasks.md](markdown-rendering/tasks.md) |
| mcp-2026-07-28 | [plan.md](mcp-2026-07-28/plan.md) · [spec.md](mcp-2026-07-28/spec.md) · [tasks.md](mcp-2026-07-28/tasks.md) |
| mcp-gateway | [plan.md](mcp-gateway/plan.md) · [spec.md](mcp-gateway/spec.md) · [tasks.md](mcp-gateway/tasks.md) |
| mcp-server | [plan.md](mcp-server/plan.md) · [spec.md](mcp-server/spec.md) · [tasks.md](mcp-server/tasks.md) |
| media-generation | [fixtures.md](media-generation/fixtures.md) · [plan.md](media-generation/plan.md) · [research.md](media-generation/research.md) · [spec.md](media-generation/spec.md) · [support.md](media-generation/support.md) · [tasks.md](media-generation/tasks.md) |
| otel-tracing | [plan.md](otel-tracing/plan.md) · [spec.md](otel-tracing/spec.md) · [tasks.md](otel-tracing/tasks.md) |
| permissions | [guide.md](permissions/guide.md) · [plan.md](permissions/plan.md) · [spec.md](permissions/spec.md) · [tasks.md](permissions/tasks.md) |
| prompt-cache | [plan.md](prompt-cache/plan.md) · [spec.md](prompt-cache/spec.md) · [tasks.md](prompt-cache/tasks.md) |
| release-distribution | [plan.md](release-distribution/plan.md) · [spec.md](release-distribution/spec.md) · [tasks.md](release-distribution/tasks.md) |
| session-rewind | [plan.md](session-rewind/plan.md) · [spec.md](session-rewind/spec.md) · [tasks.md](session-rewind/tasks.md) |
| sidekick-agent | [plan.md](sidekick-agent/plan.md) · [research.md](sidekick-agent/research.md) · [spec.md](sidekick-agent/spec.md) · [tasks.md](sidekick-agent/tasks.md) |
| skillopt-sleep | [plan.md](skillopt-sleep/plan.md) |
| telegram-voice | [plan.md](telegram-voice/plan.md) · [spec.md](telegram-voice/spec.md) · [tasks.md](telegram-voice/tasks.md) |
| untrusted-framing | [plan.md](untrusted-framing/plan.md) · [report.md](untrusted-framing/report.md) · [spec.md](untrusted-framing/spec.md) · [tasks.md](untrusted-framing/tasks.md) |

## QA reports

Review and test reports live in `docs/qa/`:

- [flow-guard-final-qa.md](qa/flow-guard-final-qa.md)
- [flow-guard-highs-qa.md](qa/flow-guard-highs-qa.md)
- [flow-guard-loop5-qa.md](qa/flow-guard-loop5-qa.md)
- [gate-param-expansion-qa.md](qa/gate-param-expansion-qa.md)
- [pr136-qa-report.md](qa/pr136-qa-report.md)
- [r30-r33-loop3-qa.md](qa/r30-r33-loop3-qa.md)
- [s24-s29-loop3-qa.md](qa/s24-s29-loop3-qa.md)
- [untrusted-framing-loop-qa.md](qa/untrusted-framing-loop-qa.md)
- [T1-6R-PROOF.md](T1-6R-PROOF.md) - throwaway gate proof re-run on trunk

## Architecture records

ADRs live in `docs/architecture/`:

- [adr-007-flow-guard-highs-fixup.md](architecture/adr-007-flow-guard-highs-fixup.md)
- [adr-008-4highs-fixup.md](architecture/adr-008-4highs-fixup.md)
- [adr-009-s24-s29.md](architecture/adr-009-s24-s29.md)

## General documentation

- [DEVELOPMENT.md](DEVELOPMENT.md) - repository map, dev flow, and subsystem notes
- [ROADMAP.md](ROADMAP.md) - tiered roadmap and shipped state
- [browser-mcp-presets.md](browser-mcp-presets.md) - ready-to-paste browser MCP server presets

## Archive

Superseded documents keep their old paths under `docs/archive/`:

- [archive/superpowers/plans/2026-09-07-web-search-fallback.md](archive/superpowers/plans/2026-09-07-web-search-fallback.md)
- [archive/superpowers/specs/2026-09-06-telegram-threads-design.md](archive/superpowers/specs/2026-09-06-telegram-threads-design.md)

## Not documentation

`.omc/` and `.omo/` are gitignored local agent state (plans and tool output from
earlier agent sessions). They are never documentation and are never edited or moved
by a documentation pass. `.agent/plans/` holds session-level working blueprints, and
`.agents/` holds committed agent skills and prompts.
