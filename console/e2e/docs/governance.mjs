// Governance screens: no seed of their own; the audit log records what the other
// sections' seeds did (registrations, budgets, policies).
export const name = 'governance'
export const seed = null

export async function capture({ page, go, shot }) {
  await go('/audit')
  await page.getByRole('heading', { level: 1 }).first().waitFor()
  await shot('audit')

  await go('/integrations')
  await page.getByRole('heading', { level: 1 }).first().waitFor()
  await shot('integrations')
}
