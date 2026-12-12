# AIPlex Console

React + Vite + TypeScript + Tailwind + react-query. The Console is a thin client of the AIPlex API: it asks
`GET /api/v1/iam/whoami` who you are and what roles you hold, and shows only what you can use.

## Build and test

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

Plain Node scripts that drive the built Console in Chromium against a real local API, using the pre-installed
Playwright library (`require('playwright')`; nothing is added to `package.json`). Each check is a regression test for
a defect that was fixed.

```
make build                                   # bin/aiplex, bin/aiplex-api (repository root)
cd console && npm ci && npm run build        # console/built
QUOTA_TARIFF=1 e2e/run.sh start /tmp/console-e2e            # local API + seeded data + Console on :19090; prints the harness file
node e2e/setup.mjs --harness /tmp/console-e2e/harness.json                # copied commands against the CLI
node e2e/flows.mjs --harness /tmp/console-e2e/harness.json                # all flows
node e2e/flows.mjs --harness /tmp/console-e2e/harness.json --only usage,no-role
node e2e/crawl.mjs --harness /tmp/console-e2e/harness.json --depth 3      # role-aware depth-3 crawler
e2e/screens-all.sh /tmp/console-e2e/harness.json                          # screenshots + accessibility scan
e2e/run.sh stop /tmp/console-e2e
```

* `run.sh` starts `tools/consolee2e` (the same stack as `aiplex dev`, plus a no-role caller `bob` and a deployer
  `dana`, three model surfaces, five access points, an agent identity binding and a user identity provider),
  `serve.mjs` (static Console plus API proxy, no token injection) and generates traffic with `traffic.mjs`.
* `setup.mjs` checks all five writable client profiles at desktop and phone widths. It compares each copied
  preview command to known arguments and runs the CLI in a disposable home directory. It fails if the
  preview prints the bearer or changes a file.
* `flows.mjs` sections: `sessions`, `navigation`, `overview`, `permissions`, `marketplace`, `cross-plex`, `access-points`, `usage`, `llmplex`, `connect`, `identity`, `mcplex`, `no-role`, `deployer`,
  `dashboard`, `keyboard-and-login`. Values on screen are compared with `aiplex usage records|summary -o json`.
* `crawl.mjs` walks enabled, non-destructive controls up to depth 3 across `admin`, `deployer`, and `norole` callers
  and fails on console/page/network/HTTP >=400 errors or rendered `NaN`/`undefined`/`$0.00` text.
* `screens.mjs` captures each route at 1440 and 390 px, light and dark, into `console/e2e/shots/<caller>/` and runs
  `a11yScan` (labels, names, landmarks, one `main`, contrast of every text node, horizontal overflow).
* `dump.mjs` and `api.mjs` are debugging aids (print a screen's controls; call the API as a caller).

Pull requests touching the Console, setup CLI or harness run setup and selected flows. Scheduled and manual
runs also check all routes, both themes, all roles, signed-out login, the crawler and all flows. CI uses
Playwright 1.62.1 and Chromium. Set `PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH` to select a local browser.

A check failure exits non-zero. Set `AIPLEX_BIN` to use a different `aiplex` binary (default `bin/aiplex`).

## Screenshots

The images in the README and on the documentation site are in `docs-site/static/img/console/`. Regenerate them with:

```bash
make console-screenshots
```

It builds `bin/aiplex` and `bin/aiplex-api` and the Console if needed, starts a fresh local stack (mock upstreams, QuotaPlex tariff on) in a temporary directory, seeds example data, captures every screen at 1440 by 900 pixels in the light theme, writes WebP and stops the stack. It needs Go and Node 22 and the Playwright browser that `console/e2e` already uses. Each run starts a new stack because seeding is not idempotent. The script is `e2e/docs-screens.mjs`; pass `SCREENSHOT_ARGS="--only llmplex"` to capture one section.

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
