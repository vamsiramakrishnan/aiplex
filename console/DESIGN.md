# Console design rules

The Console is a tool for operators. It should look like one: quiet, exact and the same on every screen. These
rules apply Dieter Rams' ten principles of good design to this codebase. Each principle becomes rules a reviewer can
check, and most are checked by `src/__tests__/design_system.test.ts`.

| Principle | What it means here |
| --- | --- |
| Useful | Every screen answers one question, and its header says which in one sentence. |
| Understandable | Sentence case, the vocabulary of `docs/naming.md`, labels that say what happens. |
| Unobtrusive | Neutral surfaces. Colour marks only an action, a status or a module. |
| Honest | Unknown is shown as unknown, a disabled control says why, no marketing words. |
| Long-lasting | Semantic tokens only, so a theme or brand change is one file. |
| Thorough | Every list has loading, error and empty states, and works in dark mode and at 390 px. |
| As little design as possible | One button set, one tab style, one table style. No shadows, gradients or ornaments. |

## Colour

Use the semantic roles from `tailwind.config.js`. They follow the theme, so a class never needs a `dark:` twin.

| Role | Use |
| --- | --- |
| `bg-canvas` | The page and anything that sits flat on it |
| `bg-surface` | A quiet fill: table headers, code blocks, hovered rows and ghost buttons |
| `bg-raised` | Overlays above the page: the command palette, toasts, drawers |
| `border-line` (or plain `border`) | Every border and divider |
| `text-fg` | Primary text |
| `text-muted` | Secondary text: descriptions, hints, table headers, metadata |
| `brand-*` | The accent: primary buttons, links, the selected tab, focus. `text-brand-contrast` goes on `bg-brand-600` |
| `status-*-fg` / `status-*-bg` | Status only, through `StatusBadge` and `Notice` |
| `module-*` | Only the small dot that identifies a module |
| `ink-*` | Only the navigation chrome, which is dark in both themes |

Raw Tailwind palette classes (`text-gray-600`, `bg-white`, `bg-blue-50`) and `dark:` variants are not used in `.tsx`
files.

## Type

The Console body is 14 px (`text-sm`).

| Element | Classes | Where it comes from |
| --- | --- | --- |
| Page title (`h1`) | `text-xl font-semibold tracking-tight text-fg` | `PageHeader` |
| Section title (`h2`) | `text-base font-semibold text-fg` | `Section` |
| Subsection title (`h3`) | `text-sm font-semibold text-fg` | `Section level={3}` |
| Body | `text-sm text-fg` | inherited |
| Description, hint, metadata | `text-sm text-muted` or `text-xs text-muted` | |
| Identifiers, paths, JSON | `font-mono text-xs` | `Code`, `CodeBlock` |
| Numbers in tables | `tabular-nums`, right-aligned | `Td numeric` |

Headings come only from `PageHeader` and `Section`. Do not skip levels or use a heading for emphasis. No `uppercase`.

## Shape and space

- One radius: `rounded-md`. `rounded-full` is only for dots and avatars.
- One border: 1 px `border-line`. No shadows on the page; overlays (palette, toasts, drawers) may use `shadow-lg`.
- No gradients, no decorative icons, no animation except the loading shimmer (off under reduced motion).
- A page is a `Page`: its children are stacked with `space-y-8`. Inside a section, use `space-y-3`.
- A box (`Panel`) groups things that belong together, such as a form or a summary. A section does not need a box.

## Components (`src/components/ui`)

Import from `../components/ui`. If a screen needs something these do not cover, add it here with a test. Do not
style it inline in the page.

| Component | Use |
| --- | --- |
| `Page` | The root of every screen |
| `PageHeader` | `title`, one-sentence `description`, `actions` (at most one primary), optional `back` link, `module` dot, `meta` |
| `Section` | A titled part of a page: `title`, optional `description` (max-w-3xl) and `actions` (top right from `sm`), `level` 2, 3 or 4. `as="div"` is a heading with no landmark, for a form that needs a title but whose body sits outside it |
| `Panel` | A bordered box for a form or summary; `padding` `md` (default), `lg` (sign-in) or `none` |
| `Button` | `variant` `primary`, `secondary` (default), `danger`, `ghost`, `link`, `ink` (on the dark navigation bar) or `bare` (inherits text colour, as a toast's Dismiss); `size` `md` or `sm`; `disabledReason` |
| `LinkButton` | A router link that looks like a `Button` |
| `Tabs` | In-page views: ARIA tabs with arrow-key movement; `count` is shown only once known, and the name reads "Models (3)" |
| `TabNav` | Sibling routes shown as tabs (links with `aria-current`) |
| `Table`, `Th`, `Td` | Tables: muted header row on `bg-surface`, dividers, numeric cells right-aligned, cells of a row on one text baseline; `Th rowHeader` for a row's header cell. `Td mono` is an identifier and does not wrap; `Td mono wrap` breaks at any character |
| `EmptyState` | One sentence that says what is missing and what to do, with at most one action |
| `Loading` | `role="status"` text: "Loading registrations…" |
| `LoadError` | "Could not load registrations: reason", with Retry when it can help |
| `Field`, `FieldError` | Label, control, hint and error, wired with `id` and `aria-describedby`. The error is `role="alert"`, so it is announced when it appears; pass `announceError={false}` when the caller validates while the user types |
| `inputClass`, `selectClass`, `textareaClass`, `checkboxClass`, `radioClass` | The control styles `Field` children use |
| `Stat` | A metric: label, `value` (or `lines`, a list of figures such as one cost per currency), one line of detail |
| `Meter` | A share of a limit as a bar (`role="progressbar"`): `label` names it ("Team budget consumed"), `value` 0–100, `over` past the limit. Not drawn when the value is unknown |
| `ModuleName`, `ModuleDot` | A module's dot and label from `moduleMeta`; the one way to name a module in a list or row |
| `DescriptionList` | Term and value pairs |
| `Badge` | A neutral tag that never wraps. Status words use `StatusBadge` |
| `Code`, `CodeBlock` | Inline and block monospace. `Code` wraps at any character; `nowrap` keeps a short identifier whole (in a table cell); `copyText` puts a Copy button beside it. `CodeBlock` takes `copyText` for a Copy button above the block, outside its scrolling area, and `maxHeight` (`sm`, `md`, `lg`) to scroll a long block. A block under its own `Section` heading puts its `CopyButton` in that Section's `actions` instead, so the heading and Copy share one row. Never wrap it in a scroll div |
| `Notice` | A callout in a status tone, for a warning that needs a sentence |
| `ConfirmAction` | The one confirm step before a destructive action: `message` names the object and the consequence, `confirmLabel` ("Confirm delete"), `onConfirm`, `onCancel`, `pending`, `error`. Pass `colSpan` inside a table. It takes focus when it opens and gives it back to the opener when it closes. Never `window.confirm` |
| `Pager` | Previous and next under a list (a table or its `EmptyState`): `page`, `hasPrevious`, `hasNext`, `previousLabel`/`nextLabel` (Newer/Older), `summary`, `disabled` (pass it while a page loads). It renders nothing when both `hasPrevious` and `hasNext` are false, so draw it whenever there is a previous page or a next cursor, under an `EmptyState` too. Within several pages an end is disabled with a reason, never hidden |
| `ReloadButton` | Reloads what a section lists: secondary, "Reloading…" and disabled while `fetching`. Put it in the section's `actions` |
| `FilterBar`, `TimeRangeField` | Filters above a list: a `Panel` form holding a grid of `Field`s, with optional Apply and Reset. `applyLabel` renames Apply for a form that runs something ("Reconcile"); `applyDisabledReason` disables it, and Enter, with the reason. `TimeRangeField` is the time-range select built from `TIME_PRESETS`; `presets` picks a subset |
| `Time`, `formatTime` (`lib/format.ts`) | Every timestamp: local date and time, ISO UTC in `title`, "unknown" when missing or unparseable. No local date helpers |
| `TextLink` | The one inline link, underlined: `to` for a Console route, `href` for an external address; `tone="inherit"` inside a `Notice` |
| `Steps` | A wizard's step list with `aria-current="step"`: `steps`, `current` |
| `SearchField` | The one search box: label, `type="search"`, above the list it filters; hide it when the list is empty |
| `ListboxOption` | A row of a listbox (command palette); the selected row has a brand bar, not only a tint. Its children are the name; `detail` is visible text that describes it (`aria-hidden`, `aria-describedby`) |

Rules that follow:

- One primary button per page header or form. Everything else is `secondary`, `ghost` or `link`.
- A destructive action is `danger` and names what it destroys when it is not obvious ("Delete access point").
- A table with no rows is not drawn. Show `EmptyState` instead.
- No `!` class override outside `components/ui`. If a primitive needs another look, add a variant or option to it.
- A disabled control has a reason: `disabledReason` on `Button`, or a visible sentence next to the control.
- A result goes in a `Notice` next to the control. A toast is only for an action that navigates away or whose control disappears (a saved form that closes, a deleted row). A failure never goes only in a toast: a failed destructive action stays in its `ConfirmAction` `error`, and the confirm stays open.
- An action the caller's role cannot use is shown disabled with `disabledReason` (`access.reason('admin')`), never hidden. An opener of a confirm stays enabled and carries `aria-expanded`.
- Reload is `ReloadButton` wherever a list reloads, in the actions of the section that lists the data. Recovery from a conflict is "Reload latest version", everywhere.
- A pager is disabled while the page loads (`disabled`). Draw it whenever there is a previous page or a next cursor, including below an `EmptyState`: an empty page with a cursor is a scan that stopped early, and the pager continues it. Do not draw it when there is neither.
- A row opens through its name cell: a `Button variant="link"` with `aria-expanded`, not a clickable row or a timestamp. A card that opens a page has the card title as the link. Row actions sit left in the last column, under an sr-only "Actions" header.
- Status colour (`status-*-fg`, `status-*-bg`, `toneText`) appears only in `StatusBadge`, `Notice`, `FieldError` and the toast; the guard test checks it.

## Words

- Sentence case for titles, tabs, buttons, labels and table headers. Proper nouns keep their case: AIPlex, the
  module names, A2A, MCP, LLM, API, CLI, ID, OIDC, IAP, WIF, OpenAI, Anthropic, Google, Gemini, Claude, Codex,
  Kubernetes, Envoy, EnvoyLite and so on.
- A page description is one sentence about what the screen is for. Avoid "single pane of glass", "studio",
  "powerful" and "seamless".
- Buttons start with a verb: "Add provider", "Save registration", "Deploy agent".
- Say a thing once. The page title is not repeated in the first section title, and the tenant appears only in the
  top bar.
- Unknown is "unknown", never `0` or blank. A count that has not loaded is not shown.
- Errors say what failed and why: "Could not load budgets: 503 Service Unavailable".
- Navigation labels never truncate. Identifiers may, through `ShortId` with the full value in `title`.
- Identifiers in a table: a short identifier (ID, model, protocol, task type) does not wrap, so `research-agent` is never
  split at its hyphen (`Td mono`, `Code nowrap`, `Badge`). A value that can be long (principal ID, trace ID, hash) is
  shortened with `ShortId`, which keeps the full value in `title` and in the accessible text. A value that must be read
  whole (URL, subject, issuer) wraps at any character (`Td mono wrap`).

## The frame

- The navigation is `bg-ink`. Rows adapt from 24 to 32 px on desktop and use 40 px touch targets on phones. The selected item is `bg-ink-raised text-ink-fg`. Module items
  carry their dot and a short purpose ("MCP tools"); other items carry no hint. An admin's full navigation fits a
  1440 × 900 window without scrolling. Search matches task words as well as screen names. Disabled destinations
  explain which role or scope the caller needs and stay out of search results.
- The top bar is 48 px on `bg-canvas`, with a bottom border. The right side shows the tenant, the store and Search
  (Ctrl K, or ⌘K on a Mac).
- Breadcrumbs appear from the lg width, and only on an object's pages whose parent is a screen: an access point and
  its edit page. A crumb links only to a screen that exists. A page with breadcrumbs passes `back.breadcrumbs` to
  PageHeader, so its back link shows only below lg and the way back is stated once. Any other nested page, such as an
  instance, has only the back link, to the screen that lists it.
- The content area is `bg-canvas` with `px-8 py-6` (`px-4 py-4` on a phone).

## Checks

`src/__tests__/design_system.test.ts` fails when a `.tsx` file:

1. uses a raw Tailwind palette colour, `text-white` or `bg-black`;
2. uses a `dark:` variant;
3. renders `h1`–`h4` outside `components/ui` (the sign-in page has its own `h1`);
4. renders `<button>` outside `components/ui`;
5. uses an arbitrary value such as `text-[11px]` outside `components/ui`;
6. uses a radius other than `rounded-md` or `rounded-full`, `shadow` outside overlays, or `uppercase`;
7. overrides a primitive with an `!important` class (`!p-8`, `hover:!bg-surface`) outside `components/ui`;
8. gives a `PageHeader`, `Section`, tab or `Button` a Title Case label;
9. uses a status colour class or `toneText` outside `StatusBadge`, `Notice`, `Toast` and `components/ui`;
10. builds a Reload button by hand instead of `ReloadButton`.

Every screen now passes every check, so each check's PENDING list is empty. A new violation fails the test; fix the
file rather than adding it to a list. The rules a test cannot see (one way per pattern, honest copy, focus order,
390 px and dark mode) are checked in review, with `console/e2e/screens.mjs` for overflow and contrast.

In the browser (`console/README.md`, "Browser checks"):

- axe-core runs on every screen state the crawler reaches and on every screen of the PR smoke project. A `serious` or
  `critical` violation fails. Fix it in the primitive when the pattern is shared; `e2e/baselines/axe.json` (empty) is
  only for a violation that cannot be fixed, with its reason.
- An accessible name holds the visible label (WCAG 2.5.3). Do not give a control an `aria-label` that differs from
  its text: add the missing words as `sr-only` text (`<span className="sr-only">Details for</span>{' '}`) and keep
  extra visible text that is not part of the name (a purpose, a count) `aria-hidden`, referenced by
  `aria-describedby` when it describes the control. `Tabs` and `ListboxOption` (`detail`) do this for you.
- A link inside text is underlined at rest (`TextLink`): colour alone does not mark it.
- A progress bar has a name: use `Meter`.
- Visual baselines (overview, access points, an access point, usage, platform; light and dark) catch unintended
  changes to the frame and the primitives. Regenerate them with `e2e/visual.sh <harness> --update-snapshots` after an
  intended change, and review the images in the diff.
- New screens need journeys: the edge-coverage ratchet fails when the crawler finds controls that no check uses.
