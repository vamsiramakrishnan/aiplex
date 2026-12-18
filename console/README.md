# AIPlex Console

React + Vite + TypeScript + Tailwind + react-query. The Console is a thin client of the AIPlex API: it asks
`GET /api/v1/iam/whoami` who you are and what roles you hold, and shows only what you can use.

## Build and test

Use Node 24.15 or newer on the 24 LTS line, or Node 26 LTS.
TypeScript 7 checks the application, while the private lint workspace under
`scripts/` keeps the TypeScript 5.9 compiler API required by the ESLint parser.

```
npm ci
npx tsc --noEmit
npm test              # vitest, jsdom, mocked fetch
npm run build         # writes console/built (git-ignored)
npm run sync:brand    # copy brand tokens and logos from ../brand
```

`npm ci` also installs and builds the repository's `@aiplex/sdk` dependency.
Shared wire types, exact JSON, transport and SSE framing therefore work before
the direct `npx tsc --noEmit` check on a fresh checkout. Build/dev/test hooks
refresh the SDK after source changes. See
[Control-plane contracts](../docs/control-plane-contract.md) for generation
commands, revision safety and the supported edit boundaries.

`npm run build` writes to `console/built/`, which is ignored by git. `console/dist/index.html` is a tracked
placeholder that is never written; the Go embed (`console/embed.go`) serves `built/` when a build is present and
the placeholder otherwise. Run `make build-cli` after building the Console to embed it in `bin/aiplex`.

## Run it against a local API

The quickest way is `aiplex dev`: it serves the Console on the port it prints and signs you in automatically
(the Console proxy adds the developer token, and the Console accepts a server-provided session, so there is no
sign-in form). Against any other API, run `cd console && npm run dev` (proxies `/api` to `localhost:8080`) and paste
a bearer token on the sign-in page.

## What each caller sees

| Caller | Sees |
|---|---|
| admin | everything |
| deployer | configuration screens; admin-only navigation and actions (dashboard, permissions, access point edit, prices) are disabled with the reason |
| no role | a Home page: who they are, the access points that admit them with server-built endpoint URLs, and their own usage |

A 403 that still happens renders as "You need the admin role for this", never a raw error or a spinner.

## Browser checks (`console/e2e`)

Node scripts and two Playwright test projects that drive the built Console in Chromium against a real local API.
Both use the Playwright version pinned in `package.json` (`@playwright/test`, `playwright-core` and
`@axe-core/playwright`, exact versions, in the lockfile). After `npm ci`, install its browser once with
`npx playwright install --with-deps chromium`; set `PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH` to use another local
Chromium with the scripts. Each check is a regression test for a defect that was fixed.

```
make build                                   # bin/aiplex, bin/aiplex-api (repository root)
cd console && npm ci && npm run build        # console/built
QUOTA_TARIFF=1 e2e/run.sh start /tmp/console-e2e            # local API + seeded data + Console on :19090; prints the harness file
export AIPLEX_E2E_HARNESS=/tmp/console-e2e/harness.json AIPLEX_E2E_EDGES_DIR=$PWD/e2e/out/edges
e2e/visual.sh $AIPLEX_E2E_HARNESS                          # visual baselines (Linux container, see below)
node e2e/setup.mjs --harness $AIPLEX_E2E_HARNESS            # copied commands against the CLI
npx playwright test --project smoke                         # PR smoke: critical journeys + axe
node e2e/crawl.mjs --harness $AIPLEX_E2E_HARNESS --depth 3  # role-aware depth-3 crawler, graph and axe
node e2e/flows.mjs --harness $AIPLEX_E2E_HARNESS            # all flows
node e2e/flows.mjs --harness $AIPLEX_E2E_HARNESS --only usage,no-role
node e2e/coverage.mjs                                       # edge coverage and its ratchet
e2e/screens-all.sh $AIPLEX_E2E_HARNESS                      # screenshots + accessibility scan
e2e/run.sh stop /tmp/console-e2e
```

`npx playwright test --project smoke` starts and stops its own stack when `AIPLEX_E2E_HARNESS` is not set.

* `run.sh` starts `tools/consolee2e` (the same stack as `aiplex dev`, plus a no-role caller `bob` and a deployer
  `dana`, three model surfaces, five access points, an agent identity binding and a user identity provider),
  `serve.mjs` (static Console plus API proxy, no token injection) and generates traffic with `traffic.mjs`.
* `setup.mjs` checks all five writable client profiles at desktop and phone widths. It compares each copied
  preview command to known arguments and runs the CLI in a disposable home directory. It fails if the
  preview prints the bearer or changes a file.
* `flows.mjs` sections: `sessions`, `navigation`, `overview`, `permissions`, `marketplace`, `cross-plex`, `access-points`, `usage`, `llmplex`, `connect`, `identity`, `mcplex`, `no-role`, `deployer`,
  `dashboard`, `keyboard-and-login`. Values on screen are compared with `aiplex usage records|summary -o json`.
* `crawl.mjs` walks enabled, non-destructive controls up to depth 3 across `admin`, `deployer`, and `norole` callers
  and fails on console/page/network/HTTP >=400 errors or rendered `NaN`/`undefined`/`$0.00` text. It writes the
  event-flow graph to `e2e/out/graph.json` and runs axe on every screen state it reaches (`e2e/out/axe-report.json`).
* `pw/smoke.spec.mjs` (project `smoke`): sign-in, navigation to an access point and its connect wizard, a usage record,
  the command palette, a no-role caller's denied states, and the dark theme at phone width, with axe on each screen.
* `pw/visual.spec.mjs` (project `visual`): visual baselines, see below.
* `screens.mjs` captures each route at 1440 and 390 px, light and dark, into `console/e2e/shots/<caller>/` and runs
  `a11yScan` (labels, names, landmarks, one `main`, contrast of every text node, horizontal overflow).
* `dump.mjs` and `api.mjs` are debugging aids (print a screen's controls; call the API as a caller).

### Event-flow graph and edge coverage

`graph.mjs` defines the graph. A node is a screen state: the route with identifiers replaced by `:id` and query values
dropped, plus the selected in-page tab and the open modal dialog (`/access-points/:id [dialog:Connect a client to …]`).
An action is the control used, by kind and accessible name, with row-specific names folded into one family and digits
replaced by `#` (`button:Open details for record …`, `tab:Models (#)`, `link→/access-points/:id`). An edge is a source
node and an action; its destinations are recorded beside it.

The crawler discovers edges. Every other browser check (the scripts through `lib.mjs` `newSession`, the Playwright
projects through `pw/fixtures.mjs`) records the edges it exercises when `AIPLEX_E2E_EDGES_DIR` is set: a page script
reads the node and action on each click, with the same functions the crawler uses. `coverage.mjs` reports edges
discovered, edges exercised, the uncovered list and the edges exercised outside the crawl, writes
`e2e/out/coverage.json` and enforces a ratchet: the number of discovered edges that no check exercises must not exceed
`e2e/baselines/edge-coverage.json`. A new screen whose edges are not exercised fails it; add a journey to
`flows.mjs` or `pw/smoke.spec.mjs`. When coverage improves, run `node e2e/coverage.mjs --update-baseline` and commit
the baseline. Edges outside the crawler's depth and action budget, and actions it never takes (writes, sign-out), are
not in the graph, so the percentage is coverage of what the crawler can reach, not of the whole Console.

### Accessibility (axe)

`axe.mjs` runs axe-core with the WCAG 2.0, 2.1 and 2.2 A and AA rules. A `serious` or `critical` violation fails the
crawl and the smoke project unless `e2e/baselines/axe.json` lists its rule for that screen with a reason. The list is
a ratchet and is empty: fix the component (in `src/components/ui` when the pattern is shared) instead of adding to it.

### Visual baselines

`pw/visual.spec.mjs` compares overview, access points, an access point, usage and platform in the light and dark
themes at 1440 × 900, with animations and the caret off and fonts loaded. Timestamps, generated principal
identifiers and the callers table (ordered by those identifiers) are masked; `pw/visual.css` gives a timestamp one
width so its text length cannot move the layout. The baselines in `e2e/pw/__screenshots__/*-linux.png` are rendered
by `e2e/visual.sh` inside the pinned Playwright container (`mcr.microsoft.com/playwright`, the tag matching
`@playwright/test`, pinned by digest), so fonts and rendering are the same on every Linux machine; the project is
skipped on other platforms. It needs Docker. After an intended visual change, regenerate and review the images:

```
e2e/visual.sh /tmp/console-e2e/harness.json --update-snapshots
```

Run it on a freshly started stack, before other checks change the seeded data. When `@playwright/test` is upgraded,
update the image tag and digest in `visual.sh` (it refuses to run when they differ) and regenerate the baselines.

### In CI

`.github/workflows/nightly-e2e.yml`, job "Console E2E & depth-3 crawler". Every pull request that touches the
Console, the setup CLI or the harness runs the visual baselines, setup and simulated traffic, the smoke project and
selected flows. Scheduled and manual runs also check all routes, both themes, all roles, signed-out login, the crawler
(graph and axe), all flows and edge coverage. Graph, coverage, axe report and Playwright reports are uploaded as the
`console-e2e-reports` artifact, and the coverage summary is printed in the job summary.

A check failure exits non-zero. Set `AIPLEX_BIN` to use a different `aiplex` binary (default `bin/aiplex`).

## Screenshots

The images in the README and on the documentation site are in `docs-site/static/img/console/`. Regenerate them with:

```bash
make console-screenshots
```

It builds `bin/aiplex` and `bin/aiplex-api` and the Console if needed, starts a fresh local stack (mock upstreams, QuotaPlex tariff on) in a temporary directory, seeds example data, captures every screen at 1440 by 900 pixels in the light theme, writes WebP and stops the stack. It needs Go, the Node version listed above and the Playwright browser that `console/e2e` already uses. Each run starts a new stack because seeding is not idempotent. The script is `e2e/docs-screens.mjs`; pass `SCREENSHOT_ARGS="--only llmplex"` to capture one section.

## Design rules

[`DESIGN.md`](DESIGN.md) is the Console's design system: Dieter Rams' ten principles turned into rules for colour,
type, shape, components, words and the frame. Build screens from `src/components/ui` (Page, PageHeader, Section,
Button, Tabs, Table, Field, EmptyState, Loading, LoadError, StatusBadge and the rest) rather than styling elements
by hand; when the same thing is needed two ways, add or extend a primitive there.

`src/__tests__/design_system.test.ts` enforces the checkable rules on every `.tsx` file: semantic colour roles only
(no raw palette colours and no `dark:` variants), headings only through PageHeader and Section, buttons only through
Button, no arbitrary class values outside `components/ui`, `rounded-md` as the only radius, no shadows or uppercase,
and sentence case in titles, buttons, column headers and tabs. Its PENDING lists are empty and must stay empty.

Colours come from `src/brand/tokens.css` (copied from `brand/tokens` by `npm run sync:brand`) through the roles in
`tailwind.config.js`; `DESIGN.md` lists them.
