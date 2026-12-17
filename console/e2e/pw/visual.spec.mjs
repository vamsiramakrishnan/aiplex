// Visual baselines for key screens, light and dark, at a fixed 1440 x 900
// viewport. Baselines are generated on Linux Chromium inside the pinned
// Playwright container (see console/README.md, "Visual baselines"); the
// project is skipped elsewhere because font rendering differs by platform.
//
// Update them after an intended change with:
//   console/e2e/visual.sh --update-snapshots
import { test, expect, screen, consoleURL } from './fixtures.mjs'

test.skip(process.platform !== 'linux', 'Visual baselines are generated and compared on Linux only')

// Values that change from one seeded stack to the next: times, generated
// principal identifiers, and the callers table, whose rows are ordered by
// those identifiers (the set of rows, and so the column widths, is the same).
const volatile = (page) => [
  page.locator('time'),
  page.locator('[title^="principal-"]'),
  page.getByRole('table').filter({ has: page.getByRole('columnheader', { name: 'Last seen' }) }).locator('tbody'),
]
const stylePath = new URL('./visual.css', import.meta.url).pathname

const SCREENS = [
  ['overview', '/overview', 'Overview'],
  ['access-points', '/access-points', 'Access points'],
  ['access-point-detail', '/access-points/local', 'Local development'],
  ['usage', '/usage', 'Usage'],
  ['platform', '/platform', 'Platform'],
]

for (const dark of [false, true]) {
  const theme = dark ? 'dark' : 'light'
  for (const [name, route, heading] of SCREENS) {
    test(`${name} (${theme})`, async ({ signIn }) => {
      const { page } = await signIn('admin', { width: 1440, height: 900, dark, record: false })
      await page.goto(consoleURL + route)
      await screen(page, heading)
      // Lists load after the heading; wait until nothing is loading.
      await expect(page.locator('main [role=status]').filter({ hasText: /^Loading/ })).toHaveCount(0)
      await expect(page).toHaveScreenshot(`${name}-${theme}.png`, { mask: volatile(page), stylePath, fullPage: false })
    })
  }
}
