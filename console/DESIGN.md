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
| `Section` | A titled part of a page: `title`, optional `description` (max-w-3xl) and `actions` (top right from `sm`), `level` 2, 3 or 4 |
| `Panel` | A bordered box for a form or summary; `padding` `md` (default), `lg` (sign-in) or `none` |
| `Button` | `variant` `primary`, `secondary` (default), `danger`, `ghost`, `link`, `ink` (on the dark navigation bar) or `bare` (inherits text colour, as a toast's Dismiss); `size` `md` or `sm`; `disabledReason` |
| `LinkButton` | A router link that looks like a `Button` |
| `Tabs` | In-page views: ARIA tabs with arrow-key movement; `count` is shown only once known |
| `TabNav` | Sibling routes shown as tabs (links with `aria-current`) |
| `Table`, `Th`, `Td` | Tables: muted header row on `bg-surface`, dividers, numeric cells right-aligned; `Th rowHeader` for a row's header cell |
| `EmptyState` | One sentence that says what is missing and what to do, with at most one action |
| `Loading` | `role="status"` text: "Loading registrations…" |
| `LoadError` | "Could not load registrations: reason", with Retry when it can help |
| `Field` | Label, control, hint and error, wired with `id` and `aria-describedby` |
| `inputClass`, `selectClass`, `textareaClass`, `checkboxClass`, `radioClass` | The control styles `Field` children use |
| `Stat` | A metric: label, value, one line of detail |
| `DescriptionList` | Term and value pairs |
| `Badge` | A neutral tag. Status words use `StatusBadge` |
| `Code`, `CodeBlock` | Inline and block monospace; `CodeBlock` takes `copyText` for a copy button and `maxHeight` (`sm`, `md`, `lg`) to scroll a long block. Never wrap it in a scroll div |
| `Notice` | A callout in a status tone, for a warning that needs a sentence |
| `ConfirmAction` | The one confirm step before a destructive action: `message` names the object and the consequence, `confirmLabel` ("Confirm delete"), `onConfirm`, `onCancel`, `pending`, `error`. Pass `colSpan` inside a table. It takes focus when it opens and gives it back to the opener when it closes. Never `window.confirm` |
| `Pager` | Previous and next under a table: `page`, `hasPrevious`, `hasNext`, `previousLabel`/`nextLabel` (Newer/Older), `summary`. Ends are disabled with a reason, never hidden |
| `Time`, `formatTime` (`lib/format.ts`) | Every timestamp: local date and time, ISO UTC in `title`, "unknown" when missing or unparseable. No local date helpers |
| `TextLink` | The one inline link: `to` for a Console route, `href` for an external address |
| `Steps` | A wizard's step list with `aria-current="step"`: `steps`, `current` |
| `SearchField` | The one search box: label, `type="search"`, above the list it filters; hide it when the list is empty |
| `ListboxOption` | A row of a listbox (command palette); the selected row has a brand bar, not only a tint |

Rules that follow:

- One primary button per page header or form. Everything else is `secondary`, `ghost` or `link`.
- A destructive action is `danger` and names what it destroys when it is not obvious ("Delete access point").
- A table with no rows is not drawn. Show `EmptyState` instead.
- No `!` class override outside `components/ui`. If a primitive needs another look, add a variant or option to it.
- A disabled control has a reason: `disabledReason` on `Button`, or a visible sentence next to the control.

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

## The frame

- The navigation is `bg-ink`. Items are 32 px rows. The selected item is `bg-ink-raised text-ink-fg`. Module items
  carry their dot and a short purpose ("MCP tools"); other items carry no hint. An admin's full navigation fits a
  1440 × 900 window without scrolling.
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
8. gives a `PageHeader`, `Section`, tab or `Button` a Title Case label.

Every screen now passes every check, so each check's PENDING list is empty. A new violation fails the test; fix the
file rather than adding it to a list. The rules a test cannot see (one way per pattern, honest copy, focus order,
390 px and dark mode) are checked in review, with `console/e2e/screens.mjs` for overflow and contrast.
