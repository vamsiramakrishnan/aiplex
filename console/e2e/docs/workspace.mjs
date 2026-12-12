// Workspace screens: no seed of their own; they show what the other sections seed
// (the harness traffic plus the model, tool and agent traffic of those seeds).
export const name = 'workspace'
export const seed = null

export async function capture({ page, go, shot }) {
  await go('/overview')
  await page.getByRole('heading', { level: 1 }).first().waitFor()
  await shot('overview')
  await page.getByRole('button', { name: 'Set up a client' }).click()
  await page.getByRole('combobox', { name: 'Access point', exact: true }).selectOption('local')
  await page.getByRole('button', { name: 'Check latest request' }).click()
  await page.getByText('Request ID', { exact: false }).first().waitFor()
  await shot('client-setup')

  await go('/access-points')
  await page.getByText('team-research').first().waitFor()
  await shot('access-points')

  await go('/access-points/local')
  await page.getByText('local').first().waitFor()
  await shot('access-point')

  await go('/usage')
  await page.getByRole('form', { name: 'Usage filters' }).waitFor()
  await shot('usage')
}
