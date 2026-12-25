// The PR smoke project: a handful of critical, read-only journeys with axe on
// every screen they reach. It runs on every pull request that touches the
// Console; the full crawl, all flows, visual baselines and edge coverage run
// nightly (see console/README.md, "Browser checks").
import { test, expect, screen, expectAccessible, expectNoProblems, consoleURL } from './fixtures.mjs'
import { installGraphKit, readExercised, recordEdges } from '../graph.mjs'

test('a person signs in with a bearer token and lands on the overview', async ({ signIn, harness }) => {
  const s = await signIn('anonymous')
  const { page } = s
  await page.goto(consoleURL + '/login')
  await expect(page.getByLabel('Bearer token')).toBeVisible()
  await expectAccessible(page, '/login')
  // The signed-out probe of an ambient identity (401) is expected only here.
  await expectNoProblems(s)
  await page.getByLabel('Bearer token').fill(harness.admin_token)
  await page.getByRole('button', { name: 'Sign in' }).click()
  await page.waitForURL('**/overview')
  await screen(page, 'Overview')
  await expectAccessible(page, '/overview')
  await expectNoProblems(s)
})

test('an admin goes from the navigation to an access point and opens the connect wizard', async ({ signIn }) => {
  const s = await signIn('admin')
  const { page } = s
  await page.goto(consoleURL + '/overview')
  await screen(page, 'Overview')
  await page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: 'Access points', exact: true }).click()
  await page.waitForURL('**/access-points')
  await screen(page, 'Access points')
  await expectAccessible(page, '/access-points')
  await page.locator('main a[href="/access-points/local"]').first().click()
  await page.waitForURL('**/access-points/local')
  await expect(page.getByRole('region', { name: 'Endpoints' })).toBeVisible()
  await expectAccessible(page, '/access-points/:id')
  await page.getByRole('button', { name: 'Connect a client' }).click()
  const dialog = page.getByRole('dialog', { name: /^Connect a client to local$/ })
  await expect(dialog).toBeVisible()
  await expectAccessible(page, '/access-points/:id [dialog:Connect a client to …]')
  await page.keyboard.press('Escape')
  await expect(dialog).toBeHidden()
  await expect(page.getByRole('button', { name: 'Connect a client' })).toBeFocused()
  await expectNoProblems(s)
})

test('an admin opens a usage record and closes it again', async ({ signIn }) => {
  const s = await signIn('admin')
  const { page } = s
  await page.goto(consoleURL + '/usage')
  await screen(page, 'Usage')
  await expectAccessible(page, '/usage')
  const open = page.getByRole('region', { name: 'Requests', exact: true }).getByRole('button', { name: /^Open details for record / }).first()
  await open.click()
  const detail = page.getByRole('dialog', { name: 'Usage record detail' })
  await expect(detail).toBeVisible()
  await expectAccessible(page, '/usage [dialog:Usage record detail]')
  await detail.getByRole('button', { name: 'Close' }).click()
  await expect(detail).toBeHidden()
  await expect(open).toBeFocused()
  await expectNoProblems(s)
})

test('the command palette finds a screen by a task word', async ({ signIn }) => {
  const s = await signIn('admin')
  const { page } = s
  await page.goto(consoleURL + '/overview')
  await screen(page, 'Overview')
  await page.getByRole('button', { name: 'Search', exact: true }).click()
  const palette = page.getByRole('dialog', { name: 'Command palette' })
  await expect(palette).toBeVisible()
  await expectAccessible(page, '/overview [dialog:Command palette]')
  await page.getByRole('combobox', { name: 'Command' }).fill('manage budgets')
  await page.getByRole('combobox', { name: 'Command' }).press('Enter')
  await page.waitForURL('**/quotaplex/budgets')
  await screen(page, 'QuotaPlex')
  await expectAccessible(page, '/quotaplex/budgets')
  await expectNoProblems(s)
})

test('a caller without a role sees what is denied and why', async ({ signIn }) => {
  const s = await signIn('norole')
  const { page } = s
  await page.goto(consoleURL + '/permissions')
  await expect(page.getByRole('alert', { name: 'Access denied' })).toBeVisible()
  await expectAccessible(page, '/permissions')
  const blocked = page.getByRole('navigation', { name: 'Main' }).locator('[aria-disabled=true]')
  expect(await blocked.count()).toBeGreaterThan(0)
  await expect(blocked.first()).toHaveAttribute('title', /.+/)
  await page.goto(consoleURL + '/me')
  await screen(page, 'My quotas')
  await expectAccessible(page, '/me')
  await expectNoProblems(s)
})

test('the overview and usage read in the dark theme and at phone width', async ({ signIn }) => {
  const s = await signIn('admin', { width: 390, height: 844, dark: true })
  const { page } = s
  await page.goto(consoleURL + '/overview')
  await screen(page, 'Overview')
  await expectAccessible(page, '/overview')
  await page.getByRole('button', { name: 'Menu', exact: true }).click()
  const drawer = page.getByRole('dialog', { name: 'Primary' })
  await expect(drawer).toBeVisible()
  await expectAccessible(page, '/overview [dialog:Primary]')
  await drawer.getByRole('link', { name: 'Usage', exact: true }).click()
  await page.waitForURL('**/usage')
  await screen(page, 'Usage')
  await expect(drawer).toBeHidden()
  await expectAccessible(page, '/usage')
  await expectNoProblems(s)
})

// Each in-page view a caller opens from a screen's default view: the tab is
// selected, its panel renders without errors, and axe passes on it.
const VIEWS = [
  ['/identity/users', 'Agent federation'], ['/identity/users', 'OAuth profiles'],
  ['/integrations', 'EnvoyLite'], ['/integrations', 'WIF and OIDC'],
  ['/memory', 'Search'], ['/memory', 'Sharing'],
  ['/permissions', 'Role bindings'], ['/me', 'Personal usage'], ['/approvals', 'Top-up requests'],
  ['/llmplex', /^Routes( \(\d+\))?$/], ['/mcplex', /^Deployment templates( \(\d+\))?$/],
]

test('an admin opens the in-page views of the configuration screens', async ({ signIn }) => {
  const s = await signIn('admin')
  const { page } = s
  for (const [route, tab] of VIEWS) {
    await page.goto(consoleURL + route)
    const control = page.locator('main').getByRole('tab', { name: tab, exact: typeof tab === 'string' })
    await control.click()
    await expect(control).toHaveAttribute('aria-selected', 'true')
    await expect(page.locator('main [role=tabpanel]').first()).toBeVisible()
    await expect(page.locator('main [role=status]').filter({ hasText: /^Loading/ })).toHaveCount(0)
    await expectAccessible(page, `${route} [tab:${tab}]`)
    await expectNoProblems(s)
  }
})

test('an admin opens a quota record and its raw form, and moves between fleet screens', async ({ signIn }) => {
  const s = await signIn('admin')
  const { page } = s
  await page.goto(consoleURL + '/quotaplex')
  await screen(page, 'QuotaPlex')
  const open = page.locator('main').getByRole('button', { name: /^Show details of / }).first()
  await open.click()
  const raw = page.locator('main summary').filter({ hasText: 'Raw record' }).first()
  await raw.click()
  await expect(raw.locator('xpath=..')).toHaveAttribute('open', '')
  await expectAccessible(page, '/quotaplex')
  await page.goto(consoleURL + '/fleet')
  await page.locator('main').getByRole('link', { name: 'Devices', exact: true }).click()
  await page.waitForURL('**/fleet/devices')
  await expectAccessible(page, '/fleet/devices')
  await page.goto(consoleURL + '/fleet')
  await page.locator('main').getByRole('link', { name: 'Rings', exact: true }).click()
  await page.waitForURL('**/fleet/rings')
  await expectAccessible(page, '/fleet/rings')
  await expectNoProblems(s)
})

// The nightly edge coverage counts on this file and flows.mjs to report what they click.
test('a click is recorded even if its page is left at once', async ({ browser }, testInfo) => {
  const dir = testInfo.outputPath('edges')
  const context = await browser.newContext()
  await installGraphKit(context)
  await recordEdges(context, 'test', dir)
  await context.route('**/*', (route) => route.fulfill({ contentType: 'text/html', body: '<button>First</button><button>Second</button>' }))
  const page = await context.newPage()
  for (const name of ['First', 'Second']) {
    await page.goto(consoleURL)
    await page.getByRole('button', { name }).click()
  }
  await context.close()
  expect(readExercised(dir).map((edge) => edge.action)).toEqual(['button:First', 'button:Second'])
})
