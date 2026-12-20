# Web UI dependencies

UI spec section 13 fixes the stack and the runtime budget (**4** for steps 3-5).
Each addition needs a line here. `npm ci --ignore-scripts` is the only install
(no dependency may run an install or postinstall script), and
`package-lock.json` is committed and reviewed.

## Runtime (4 of 4)

| Package | Why |
|---|---|
| `react`, `react-dom` | The UI library the spec fixes (React 19). |
| `wouter` | Routing in about 2 KB; the URL is the state source. |
| `@tanstack/react-query` | Server state: a wake event is `invalidateQueries`, and `isFetching`/`error`/`dataUpdatedAt` are the honest states. |

Not used, by rule: UI kits, CSS-in-JS, other state libraries, date libraries
(`Intl` is used), Markdown/sanitiser stacks, icon fonts and analytics SDKs.

## Development only (only their small build helpers reach the bundle; see bundled-packages.json)

| Package | Why |
|---|---|
| `vite`, `@vitejs/plugin-react` | Build and dev server; output goes to `internal/web/dist`. |
| `typescript` (pinned `~6.0`) | Strict type check. Held below 6.1 because `typescript-eslint` does not yet support it. |
| `eslint` (9.x), `@eslint/js`, `typescript-eslint`, `globals` | Lint. ESLint is held at 9 because `eslint-plugin-jsx-a11y` does not support 10 (and npm marks 9.39 as unsupported: revisit when the a11y plugin does). |
| `eslint-plugin-jsx-a11y`, `eslint-plugin-react-hooks` | Accessibility lint (spec 13) and hook rules. |
| `vitest`, `jsdom` | Unit and component tests. |
| `@testing-library/react`, `@testing-library/user-event`, `@testing-library/jest-dom` | Component tests through the accessibility tree and real key/pointer events. |
| `@playwright/test` | Browser tests against the real Go binary (CSP, layout, keyboard, themes). |
| `@axe-core/playwright` | Automated accessibility checks (X-1) in the real browser. |
| `@types/node`, `@types/react`, `@types/react-dom` | Type declarations. |
