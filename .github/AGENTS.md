# .github

Workflows, issue/PR templates and CODEOWNERS. Workflow edits are
`risk:high`: a wrong permission or trigger is a security change, not a CI
tweak.

## Workflows

- `test.yml` - `push[main]` + `pull_request` + `merge_group`.
- `release.yml` - tagged release build.

## Invariants

- **Least privilege.** Declare the narrowest `permissions:` possible:
  `test.yml` needs only `contents: read`; `release.yml` declares nothing at
  the workflow level and grants per job. Never add `write` unless the job
  provably needs it.
- **SHA-pin every action** with a trailing version comment
  (`uses: actions/checkout@<sha> # v7.0.1`). Dependabot bumps them under the
  `github_actions` label; never float a tag.
- **Never use `pull_request_target` with secrets** (or at all - none is used
  today). Untrusted fork code must not run with a token or secret.
- Keep the `merge_group` trigger even when no merge queue is configured yet:
  the `ci-required` aggregator is what the branch ruleset requires, and it
  must also run for queue refs. `ci-required` aggregates the `linux` and
  `windows` jobs; adding a job means adding it there or it is not gated.
- Do not add scripts that write to the repo in a CI job - jobs here check out
  and test only.

## Human review

Any change to `permissions:`, `on:` triggers, secrets, or a new workflow is
`risk:high` and needs human review before merge.
