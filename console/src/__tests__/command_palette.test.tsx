import { fireEvent, render, screen, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import Layout from '../components/Layout'
import CommandPalette from '../components/CommandPalette'
import { accessFrom } from '../hooks/useAccess'
import { consoleModules } from '../modules'

// Three entries added to the one navigation list, with no edit to the palette or to Layout.
vi.mock('../components/navItems', async (orig) => {
  const real = await orig<typeof import('../components/navItems')>()
  return { ...real, NAV_SPEC: [
    ...real.NAV_SPEC,
    { to: '/newly-added', label: 'Newly added', group: 'Workspace' },
    { to: '/ops-new', label: 'Ops new', group: 'Operations', need: 'operator' },
    { to: '/admin-new', label: 'Admin new', group: 'Operations', need: 'admin' },
  ] }
})
// The breadcrumb names an access point by its display name once the record has loaded.
let displayName: string | undefined
vi.mock('../api/accessPoints', async (orig) => ({
  ...(await orig<typeof import('../api/accessPoints')>()),
  getAccessPoint: async (id: string) => ({ id, spec: { id, display_name: displayName } }),
}))
let access = accessFrom(['admin'])
vi.mock('../hooks/useAccess', async (orig) => ({ ...(await orig<typeof import('../hooks/useAccess')>()), useAccess: () => access }))
const llm = consoleModules.find((module) => module.name === 'llmplex')!
let modules = [llm]
vi.mock('../hooks/useModules', () => ({ useModules: () => ({ enabled: modules, error: null, loading: false, descriptors: [] }) }))
vi.mock('../hooks/useAuth', () => ({ useAuth: () => ({ user: { email: 'a@b.c' }, logout: vi.fn(), ambient: true }) }))

function show() {
  render(<MemoryRouter initialEntries={['/overview']}>
    <CommandPalette />
    <Routes><Route element={<Layout />}><Route path="*" element={<p>page</p>} /></Route></Routes>
  </MemoryRouter>)
  fireEvent.keyDown(document, { key: 'k', ctrlKey: true })
}
const paletteLabels = () => within(screen.getByLabelText('Command').closest('div')!.parentElement!).queryAllByRole('option').map((b) => b.firstChild!.textContent)
const mainNav = () => within(screen.getByRole('navigation', { name: 'Main' }))
const navLinks = () => mainNav().queryAllByRole('link')
// Entries the navigation lets this role open: a link that is not marked disabled.
const openableInNav = () => navLinks().filter((l) => l.getAttribute('aria-disabled') !== 'true').map((l) => l.firstChild!.textContent)
const blockedInNav = () => navLinks().filter((l) => l.getAttribute('aria-disabled') === 'true').map((l) => l.firstChild!.textContent)

const PALETTE_ONLY = ['Setup', 'Billing reconciliation']

beforeEach(() => { modules = [llm] })

describe('Command palette', () => {
  it.each([['admin', ['admin']], ['deployer', ['deployer']], ['viewer', ['viewer']], ['no role', []]])('offers exactly the navigation entries a %s can open', (_name, roles) => {
    access = accessFrom(roles)
    show()
    const nav = openableInNav()
    expect(nav.length).toBeGreaterThan(0)
    // Palette-only screens (Setup, Billing reconciliation) are the one difference.
    const screens = paletteLabels().filter((l) => l?.startsWith('Go to ') && !PALETTE_ONLY.includes(l.slice('Go to '.length)))
    expect(screens).toEqual(nav.map((l) => `Go to ${l}`))
  })

  it('shows an entry added to the navigation list in the palette, with no palette edit', () => {
    access = accessFrom(['admin'])
    show()
    expect(paletteLabels()).toEqual(expect.arrayContaining(['Go to Newly added', 'Go to Ops new', 'Go to Admin new', 'Go to Hooks']))
  })

  it('leaves out what the navigation hides or blocks for the role', () => {
    access = accessFrom(['viewer'])
    show()
    const labels = paletteLabels()
    expect(labels).toContain('Go to Newly added')
    for (const hidden of ['Hooks', 'Ops new', 'Admin new', 'Dashboard', 'Permissions', 'Agents', 'LLMPlex', 'Runs']) {
      expect(labels).not.toContain(`Go to ${hidden}`)
      expect(mainNav().queryByRole('link', { name: hidden })).toBeNull()
    }
    expect(labels).not.toContain('Deploy new instance')
  })

  it('does not offer an admin-only screen to a deployer, where the navigation shows it as admin only', () => {
    access = accessFrom(['deployer'])
    show()
    expect(blockedInNav().sort()).toEqual(['Admin new', 'Dashboard', 'Permissions', 'Runs', 'Tenants'])
    const labels = paletteLabels()
    for (const blocked of [...blockedInNav(), ...PALETTE_ONLY]) expect(labels).not.toContain(`Go to ${blocked}`)
    expect(labels).toEqual(expect.arrayContaining(['Go to Hooks', 'Go to Ops new', 'Go to LLMPlex', 'Go to Agents', 'Go to Integrations', 'Go to Audit log', 'Deploy new instance']))
  })

  it('offers Setup and Billing reconciliation to an admin without listing them in the navigation', () => {
    access = accessFrom(['admin'])
    show()
    expect(paletteLabels()).toEqual(expect.arrayContaining(['Go to Setup', 'Go to Billing reconciliation']))
    for (const label of PALETTE_ONLY) expect(mainNav().queryByRole('link', { name: label })).toBeNull()
  })

  it('includes Runs only when the operator has a read scope', () => {
    access = accessFrom(['deployer'], ['aiplex:runs:read'])
    show()
    expect(paletteLabels()).toContain('Go to Runs')
    expect(openableInNav()).toContain('Runs')
  })

  it('blocks deployment-wide screens for an admin bound to a foreign tenant', () => {
    access = accessFrom(['admin'], ['aiplex:tenant:payments'], { tenantId: 'payments', homeTenant: 'default', deploymentScoped: false, tenancyMode: 'multi' })
    show()
    const labels = paletteLabels()
    expect(labels).not.toContain('Go to Tenants')
    expect(labels).not.toContain('Go to Dashboard')
    expect(labels).not.toContain('Go to Permissions')
    expect(labels).not.toContain('Go to Setup')
    expect(labels).toContain('Go to Billing reconciliation')
    expect(labels).toContain('Go to Audit log')
    expect(labels).toContain('Go to Integrations')
  })

  it('follows the enabled modules like the navigation does', () => {
    access = accessFrom(['admin'])
    modules = []
    show()
    expect(paletteLabels()).not.toContain('Go to LLMPlex')
    expect(mainNav().queryByRole('group', { name: 'Modules' })).toBeNull()
    expect(mainNav().queryByRole('link', { name: 'LLMPlex' })).toBeNull()
  })

  it('prioritizes workspace links and lets operators find a module by its purpose', () => {
    access = accessFrom(['admin'])
    show()
    const workspace = within(mainNav().getByRole('group', { name: 'Workspace' }))
    expect(workspace.getAllByRole('link').slice(0, 3).map((link) => link.textContent)).toEqual(['Overview', 'Access points', 'Usage'])
    const modelModule = within(mainNav().getByRole('group', { name: 'Modules' })).getByRole('link', { name: 'LLMPlex' })
    expect(modelModule).toHaveAccessibleDescription('Models')
    fireEvent.change(screen.getByLabelText('Command'), { target: { value: 'models' } })
    expect(paletteLabels()).toEqual(['Go to LLMPlex'])
    expect(screen.getByRole('option', { name: 'Go to LLMPlex' })).toHaveAccessibleDescription('Models')
  })

  it('finds coding harnesses under the canonical ClientPlex route', () => {
    access = accessFrom(['admin'])
    modules = [consoleModules.find((module) => module.name === 'clientplex')!]
    show()
    expect(mainNav().getByRole('link', { name: 'ClientPlex', description: 'Harnesses' })).toHaveAttribute('href', '/clientplex')
    fireEvent.change(screen.getByLabelText('Command'), { target: { value: 'harness' } })
    expect(paletteLabels()).toEqual(['Go to ClientPlex'])
  })

  it('keeps agents, models, tools, and harnesses in order when discovery order varies', () => {
    access = accessFrom(['admin'])
    modules = [...consoleModules].reverse()
    show()
    const group = within(mainNav().getByRole('group', { name: 'Modules' }))
    expect(group.getAllByRole('link').map((link) => link.firstChild!.textContent)).toEqual([
      'A2APlex', 'LLMPlex', 'MCPlex', 'ClientPlex', 'SkillsPlex', 'QuotaPlex', 'InspectionPlex',
    ])
  })

  it('closes the mobile drawer when selecting the page already open', () => {
    access = accessFrom(['admin'])
    show()
    const menu = screen.getByRole('button', { name: 'Menu' })
    fireEvent.click(menu)
    expect(menu).toHaveAttribute('aria-expanded', 'true')
    fireEvent.click(mainNav().getByRole('link', { name: 'Overview' }))
    expect(menu).toHaveAttribute('aria-expanded', 'false')
    fireEvent.click(menu)
    fireEvent.click(screen.getByRole('button', { name: 'Close menu' }))
    expect(menu).toHaveAttribute('aria-expanded', 'false')
  })

  it('exposes the palette as a combobox over options and returns focus on Escape', () => {
    access = accessFrom(['admin'])
    render(<MemoryRouter initialEntries={['/overview']}><CommandPalette /><Layout /></MemoryRouter>)
    const opener = screen.getByRole('button', { name: 'Search' })
    opener.focus()
    fireEvent.click(opener)
    const input = screen.getByRole('combobox', { name: 'Command' })
    fireEvent.keyDown(input, { key: 'ArrowDown' })
    const selected = screen.getAllByRole('option').filter((o) => o.getAttribute('aria-selected') === 'true')
    expect(selected).toHaveLength(1)
    expect(input).toHaveAttribute('aria-activedescendant', selected[0].id)
    fireEvent.keyDown(window, { key: 'Escape' })
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(opener).toHaveFocus()
  })

  it('never links a crumb to a screen that does not exist', () => {
    access = accessFrom(['admin'])
    // There is no /instances screen: an instance page has no breadcrumb, and its header links to its module's page.
    render(<MemoryRouter initialEntries={['/instances/abc']}><Routes><Route element={<Layout />}><Route path="*" element={<p>page</p>} /></Route></Routes></MemoryRouter>)
    expect(screen.queryByRole('navigation', { name: 'Breadcrumb' })).toBeNull()
    expect(document.querySelector('a[href="/instances"]')).toBeNull()
  })

  it('shows breadcrumbs only on object routes and links the parents, naming an access point by its display name', async () => {
    access = accessFrom(['admin'])
    displayName = undefined
    const at = (path: string) => render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><MemoryRouter initialEntries={[path]}><Routes><Route element={<Layout />}><Route path="*" element={<p>page</p>} /></Route></Routes></MemoryRouter></QueryClientProvider>)
    const edit = at('/access-points/ap%201/edit')
    const crumbs = screen.getByRole('navigation', { name: 'Breadcrumb' })
    expect(within(crumbs).getByRole('link', { name: 'Access points' })).toHaveAttribute('href', '/access-points')
    expect(within(crumbs).getByRole('link', { name: 'ap 1' })).toHaveAttribute('href', '/access-points/ap%201')
    expect(crumbs).toHaveTextContent('Access points/ap 1/Edit')
    edit.unmount()
    displayName = 'Local development'
    const named = at('/access-points/ap%201/edit')
    expect(await within(screen.getByRole('navigation', { name: 'Breadcrumb' })).findByRole('link', { name: 'Local development' })).toHaveAttribute('href', '/access-points/ap%201')
    named.unmount()
    for (const path of ['/quotaplex/budgets', '/identity/users', '/access-points', '/access-points/new']) {
      const view = at(path)
      expect(screen.queryByRole('navigation', { name: 'Breadcrumb' })).toBeNull()
      view.unmount()
    }
  })
})

describe('Task search', () => {
  it('matches words across fields in any order and opens the result with Enter', () => {
    access = accessFrom(['admin'])
    show()
    const input = screen.getByLabelText('Command')
    fireEvent.change(input, { target: { value: 'client  access-points' } })
    expect(paletteLabels()).toEqual(['Go to Access points'])
    fireEvent.keyDown(input, { key: 'Enter' })
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(mainNav().getByRole('link', { name: 'Access points' })).toHaveAttribute('aria-current', 'page')
  })

  it('keeps actions within role and module scope', () => {
    access = accessFrom(['deployer'])
    modules = [...consoleModules]
    show()
    expect(paletteLabels()).toContain('Manage budgets')
    expect(paletteLabels()).not.toContain('Review organization quotas')
    expect(paletteLabels()).not.toContain('Create access point')
    expect(paletteLabels()).toContain('Inspect enrolled devices')
  })

  it('handles empty results and cyclic movement without an invalid selection', () => {
    access = accessFrom(['admin'])
    show()
    expect(paletteLabels()).not.toContain('Manage budgets')
    const input = screen.getByLabelText('Command')
    fireEvent.change(input, { target: { value: 'absent-result-123' } })
    fireEvent.keyDown(input, { key: 'ArrowDown' })
    fireEvent.keyDown(input, { key: 'Enter' })
    expect(input).not.toHaveAttribute('aria-activedescendant')
    expect(screen.getByRole('status')).toHaveTextContent('0 results')
    fireEvent.change(input, { target: { value: 'fleet' } })
    fireEvent.keyDown(input, { key: 'ArrowUp' })
    const options = screen.getAllByRole('option')
    expect(input).toHaveAttribute('aria-activedescendant', options[options.length - 1].id)
    fireEvent.keyDown(input, { key: 'ArrowDown' })
    expect(input).toHaveAttribute('aria-activedescendant', options[0].id)
  })

  it('does not put a second focus trap over an existing dialog', () => {
    access = accessFrom(['admin'])
    render(<MemoryRouter><CommandPalette /><div role="dialog" aria-modal="true">Editing</div></MemoryRouter>)
    fireEvent.keyDown(document, { key: 'k', metaKey: true })
    expect(screen.getAllByRole('dialog')).toHaveLength(1)
  })
})
