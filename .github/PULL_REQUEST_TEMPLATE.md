<!--
Reference the governing issue in the PR body: `Closes #N` when this PR
closes it, `Refs #N` for partial or follow-up work. If there is no issue
yet, open one first so the work is tracked.
-->

## What & why

<!-- One paragraph: the problem and the change. -->

## How I verified it

- [ ] `go build ./...`
- [ ] `go test ./...` (hermetic; `make build-frontend` first on fresh clones)
- [ ] `cd webui && pnpm test`
- [ ] `gofmt -l .` clean
- [ ] Docs updated where behavior changed (README / docs/DEVELOPMENT.md /
      feature `tasks.md` ticked in the same PR)

## Notes for reviewers

<!-- Anything non-obvious: trade-offs, follow-ups, risks. -->
