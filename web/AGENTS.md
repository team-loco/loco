# Frontend Guidelines

Paths and commands below are relative to `web/`.

- **Components**: `src/components/ui/` is stock vendored shadcn and is never edited. All Loco
  styling goes in `src/components/design/<Name>.tsx` wrappers layered on with `cn()`, and pages
  import from `design/`.
- **Tables**: Standard column searching, visibility, resizing and drag ordering belong in the shared `DataTable` and column picker. Callers supply schemas, data and domain constraints; they do not opt into or duplicate these interactions. Put search at the top of the picker, suggest attribute keys from the current results, and offer an unknown key through the same list instead of appending a separate form.
- **File names**: a file whose main export is a component is PascalCase (`JobChart.tsx`), a
  hook file is `useName.ts`, and every other module is kebab-case (`job-timeline.ts`), `.tsx`
  included. A test file takes its subject's name. Hooks that `src/components/ui/` imports keep the
  names shadcn uses (`use-mobile.ts`, `use-theme.ts`). `oxlint` enforces the casing.
- **Colours**: use the theme tokens (`bg-bg2`, `text-fg3`, `border-line`, the `ok/warn/bad`
  pairs), never raw hex or stock Tailwind palette colours. Check every change in light and dark.
- **Cursors**: the base CSS sets the pointer and disabled cursors; do not add `cursor-pointer`
  per element.
- **Effects**: no `useEffect` unless it syncs with an external system. Derive values during
  render and do work in event handlers; for timers or observers use `useSyncExternalStore` or a
  ref callback that returns a cleanup. Follow
  https://github.com/vercel-labs/agent-skills/blob/main/skills/react-best-practices/AGENTS.md.
- **Simple conditions**: a condition reads at a glance. More than two clauses means the
  code is missing a name: give the question it answers one variable (`orgPending`) built from
  query state (`isPending`, `isFetching`, `data`), not from restated permission checks. When a
  condition needs a comment to explain it, change the data flow, not the comment.
- **No per-user special cases**: a fix that branches on the kind of user (system admin,
  workspace grant only) to hide a race or a flash is wrong. Make the page wait on the server's
  answer the same way for everyone.
- **Loading**: once the shell has rendered it stays up. Waits inside a page show `PageLoading`
  (`src/components/design/Page.tsx`); the full-screen `AppLoading` covers only the first
  sign-in check.
- **Review**: a web review reads the diff for complexity before correctness. A condition with
  more than two clauses, a new branch per kind of user, or a new full-screen loading state is a
  blocking finding. Check what merged the same day in the files the PR touches, so it does not
  undo it.
- **Design ports**: build a page from the rendered design, not its markup. Open the design page
  in a browser (`.agents/design-sync/<version>/project/<page>.dc.html` renders from a file URL),
  screenshot every state and tab the change touches, and compare each section of the console with
  its render side by side: layout, grouping, headings, field order, wording, spacing and controls.
  Every difference is fixed or listed in the PR with the API change it needs. A port reported done
  without that comparison is not done.
- **Switchers keep the view**: picking another resource, environment or workspace in a switcher
  keeps the current view. From a resource's settings tab, picking another resource opens that
  resource's settings tab with the same sub-path and query; only parts that do not exist for the
  new target fall back to its overview.
- **Production build**: the dev server does not catch bundling bugs. Any change to
  `build.ts` or dependencies needs `bun run build` and `bun run preview`, loaded in a browser,
  before the PR.
- **Errors**: user-facing error text goes through `src/lib/error-handler.tsx`:
  `getErrorMessage(error, fallback)` for a string, `toastConnectError(error, fallback)` for a
  toast. Both handle `ConnectError`, `Error` and unknown values.
- **UX/UI-only preview**: use `mise run ui:staging` from the repository root. It serves local UI
  changes against real staging data without starting the local platform. Use the saved staging
  CLI login; browser sign-in, sign-out and web-session refresh need an isolated fixture.
- **PR screenshots**: UI changes need before/after screenshots in light and dark mode, plus
  a narrow viewport for layout changes. Prefer local captures against `mise run ui:staging`
  for UX/UI-only changes; inspect every image, label real staging data and attach with
  `gh pr edit --attach`. Keep authentication state and staging browser traces private.
  If local capture or suitable data is unavailable, use `mise run ci:evidence` with an isolated
  fixture. Deterministic browser suites continue to use isolated fixtures in CI.
- **Changed text**: before opening a PR that changes text the UI shows, search `tests/` for the old
  text and run each matching suite with `mise run test:ui <suite>`.

## Tests

Three layers; use the first one that can expose the bug.

- **`bun test`** (`src/**/*.test.ts`): pure functions. Given inputs, what the frontend computes.
- **Vitest Browser Mode** (`browser/**/*.browser.tsx`): UI behaviour. The real component renders in headless
  Chromium with the real styles, a memory router and a typed fake API (`browser/fixture.tsx`). Run it with
  `mise run test:web:browser` from the repository root, or `bun run test:browser` in `web/`. It starts no server or
  database. `bunx playwright install chromium` installs the browser once.
- **`tests/ui`**: journeys through the real stack, such as sign-in, saving and reading back after a reload, and
  changes arriving in an open page.

Tests assert behaviour: values, requests sent, what is shown or enabled, focus. They never assert looks (colours,
shadows, opacity, animations, exact pixel sizes). Layout that changes what a user can reach or read is behaviour and
is asserted: the page scrolling sideways at phone widths, a table scrolling inside its own box with its last column
reachable, an overlay covering something clickable, chart data at the wrong position, a resize or width setting
taking effect. A failing test means the app or the test is wrong; fix that one
rather than retrying, sleeping, lengthening a timeout or forcing a click.

`browser/fixture.tsx` holds the shared fixture (`renderApp`, `FakeApi`); its doc comments are the reference.
