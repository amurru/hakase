# webui

Vue 3 + TypeScript + Vite + Tailwind 4 SPA. Package manager is **pnpm** -
never npm or yarn (the lockfile is `pnpm-lock.yaml`).

## Commands

Run from `webui/`:

- `pnpm install` - install deps.
- `pnpm dev` - Vite HMR on 5173; proxies `/api` to the backend on 8080.
- `pnpm build` - `vue-tsc -b && vite build`. The typecheck runs first and is
  not optional; a type error fails the build.
- `pnpm test` - `vitest run`, the whole suite.
- `pnpm vitest run src/lib/canvas.test.ts` - one file while iterating.

From the repo root, `pnpm --dir webui test` is what CI runs.

## Invariants

- Tailwind 4 is configured through the Vite plugin and CSS imports; there is
  no `tailwind.config.js` to edit. Put design tokens in the CSS layer.
- `webui/dist/` is a build artifact and is gitignored - never commit it.
- The canvas reducer (`src/lib/canvas.ts`) is pure and separately tested; UI
  components should consume it, not duplicate its logic.
- Do not hand-edit generated code or lockfile entries.

## Human review

- Any visual or UX change: attach a screenshot and ask for a design review.
- Changes to `src/lib/` (reducer and composables) or to routing/state stores
  need a human read even when tests pass.
