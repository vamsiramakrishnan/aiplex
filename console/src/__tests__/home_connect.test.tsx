import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { YourAccessPoints } from '../components/YourAccess'
import ConnectWizard from '../components/ConnectWizard'
import * as overview from '../api/overview'
import * as accessPoints from '../api/accessPoints'

vi.mock('../api/overview', async (original) => ({
  ...(await original<typeof import('../api/overview')>()),
  getConnect: vi.fn(),
  listClientProfiles: vi.fn(),
}))
vi.mock('../api/accessPoints', async (original) => ({ ...(await original<typeof import('../api/accessPoints')>()), listAccessPointViews: vi.fn() }))

const connect: overview.ConnectInfo = {
  access_point_id: 'local', client: 'generic',
  base_urls: { openai: 'http://127.0.0.1:8080/ap/local/v1' }, models: [{ name: 'mock-gpt', protocols: ['openai-chat-completions'] }],
  auth: { scheme: 'bearer', header: 'Authorization: Bearer $AIPLEX_TOKEN', token_env: 'AIPLEX_TOKEN', caller_kinds: ['user'], steps: ['Send it on every request'] },
  snippets: [{ title: 'curl: OpenAI chat completions', language: 'bash', content: 'curl -sS http://127.0.0.1:8080/ap/local/v1/chat/completions' }], notes: [],
}

const wrap = (ui: React.ReactElement) => render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><MemoryRouter>{ui}</MemoryRouter></QueryClientProvider>)

beforeEach(() => {
  vi.mocked(overview.getConnect).mockReset().mockResolvedValue(connect)
  vi.mocked(overview.listClientProfiles).mockReset().mockResolvedValue([
    { id: 'claude-code', name: 'Claude Code', surface: 'cli', modes: ['gateway'], protocols: ['anthropic-messages', 'claude-apps'] },
    { id: 'claude-desktop', name: 'Claude Desktop', surface: 'desktop', modes: ['claude-apps-gateway'], protocols: ['claude-apps'] },
  ])
  vi.mocked(accessPoints.listAccessPointViews).mockReset().mockResolvedValue([{ id: 'local', display_name: 'Local development', endpoints: [{ kind: 'models', url: 'http://127.0.0.1:8080/ap/local/v1/models' }] }] as never)
})

describe('Home for a caller without a role', () => {
  it('opens the real Connect wizard, which asks the server for the connect response', async () => {
    wrap(<YourAccessPoints />)
    fireEvent.click(await screen.findByRole('button', { name: 'Connect a client to local' }))
    const dialog = await screen.findByRole('dialog', { name: 'Connect a client to local' })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Show connection details' }))
    await waitFor(() => expect(overview.getConnect).toHaveBeenCalledWith('local', 'generic'))
    expect(await within(dialog).findByText('http://127.0.0.1:8080/ap/local/v1')).toBeInTheDocument()
  })
})

describe('connect wizard profile list', () => {
  it('does not offer a profile that only speaks the Claude apps gateway protocol', async () => {
    wrap(<ConnectWizard accessPointId="local" onClose={() => {}} />)
    const select = await screen.findByRole('combobox', { name: 'Harness or client' })
    await waitFor(() => expect(within(select).getAllByRole('option').map(o => o.textContent)).toEqual([
      'Generic API or MCP client', 'Branchyard (model gateway)', 'Claude Code',
    ]))
  })
})

describe('client setup', () => {
  beforeEach(() => {
    Object.defineProperty(navigator, 'clipboard', { value: { writeText: vi.fn().mockResolvedValue(undefined) }, configurable: true })
  })

  it('builds separate preview and confirmed write commands and resets them when the client changes', async () => {
    vi.mocked(overview.getConnect).mockResolvedValue({ ...connect, client: 'branchyard' })
    wrap(<ConnectWizard accessPointId="local" onClose={() => {}} />)
    const choice = screen.getByRole('combobox', { name: 'Harness or client' })
    fireEvent.change(choice, { target: { value: 'branchyard' } })
    fireEvent.click(screen.getByRole('button', { name: 'Show connection details' }))
    const project = await screen.findByRole('checkbox', { name: 'Use project settings' })
    expect(project).toBeChecked()
    expect(screen.getByText('aiplex connect local --client branchyard --write --dry-run')).toBeInTheDocument()
    fireEvent.click(project)
    fireEvent.click(screen.getByRole('checkbox', { name: 'Use a token helper' }))
    const command = 'aiplex connect local --client branchyard --write --scope user --token-helper'
    fireEvent.click(screen.getByRole('button', { name: 'Copy preview command' }))
    await waitFor(() => expect(navigator.clipboard.writeText).toHaveBeenCalledWith(command + ' --dry-run'))
    fireEvent.click(screen.getByRole('button', { name: 'Copy apply command' }))
    await waitFor(() => expect(navigator.clipboard.writeText).toHaveBeenCalledWith(command))
    fireEvent.click(screen.getByRole('button', { name: 'Copy verify command' }))
    await waitFor(() => expect(navigator.clipboard.writeText).toHaveBeenCalledWith(command.replace('--write', '--check')))
    expect(overview.getConnect).toHaveBeenCalledTimes(1)
    fireEvent.change(choice, { target: { value: 'generic' } })
    expect(screen.queryByLabelText('Connection details')).toBeNull()
  })

  it('refuses a mismatched response and lets the user retry without reopening the dialog', async () => {
    vi.mocked(overview.getConnect).mockResolvedValueOnce({ ...connect, access_point_id: 'other-team' })
    wrap(<ConnectWizard accessPointId="local" onClose={() => {}} />)
    fireEvent.click(screen.getByRole('button', { name: 'Show connection details' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('did not match')
    expect(screen.queryByRole('button', { name: /Copy/ })).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    const details = await screen.findByLabelText('Connection details')
    expect(within(details).getByText(connect.base_urls!.openai)).toBeInTheDocument()
    expect(within(details).queryByRole('button', { name: 'Copy preview command' })).toBeNull()
  })

  it('filters snippets by model name without changing the server content', async () => {
    const snippets = ['gpt', 'sonnet', 'flash', 'ha'].map(name => ({ title: 'Test ' + name, language: 'bash', content: 'curl ' + name + '\n' }))
    vi.mocked(overview.getConnect).mockResolvedValue({ ...connect, snippets })
    wrap(<ConnectWizard accessPointId="local" onClose={() => {}} />)
    fireEvent.click(screen.getByRole('button', { name: 'Show connection details' }))
    fireEvent.change(await screen.findByRole('searchbox', { name: 'Find a snippet' }), { target: { value: 'curl FLASH' } })
    expect(screen.getAllByRole('button', { name: /Copy code for/ })).toHaveLength(1)
    fireEvent.click(screen.getByRole('button', { name: 'Copy code for Test flash' }))
    await waitFor(() => expect(navigator.clipboard.writeText).toHaveBeenCalledWith('curl flash\n'))
  })
})

describe('client setup guardrails', () => {
  it.each([
    ['antigravity', true, false],
    ['gemini-cli', true, false],
    ['claude-code', true, true],
    ['codex', false, true],
  ] as const)('offers only CLI options supported by %s', async (client, project, helper) => {
    vi.mocked(overview.listClientProfiles).mockResolvedValue([{ id: client, name: client, surface: 'cli', modes: ['gateway'], protocols: ['openai-responses'] }])
    vi.mocked(overview.getConnect).mockResolvedValue({ ...connect, client, base_urls: { ...connect.base_urls, anthropic: 'https://example.com/ap/local', genai: 'https://example.com/ap/local' } })
    wrap(<ConnectWizard accessPointId="local" onClose={() => {}} />)
    await screen.findByRole('option', { name: client })
    fireEvent.change(screen.getByRole('combobox'), { target: { value: client } })
    fireEvent.click(screen.getByRole('button', { name: 'Show connection details' }))
    const setup = await screen.findByRole('region', { name: 'Set up with the CLI' })
    const scope = within(setup).queryByLabelText('Use project settings')
    const refresh = within(setup).queryByLabelText('Use a token helper')
    expect(!!scope).toBe(project)
    expect(!!refresh).toBe(helper)
    if (scope) fireEvent.click(scope)
    if (refresh) fireEvent.click(refresh)
    expect(setup).toHaveTextContent(`aiplex connect local --client ${client} --write${project ? ' --scope project' : ''}${helper ? ' --token-helper' : ''} --dry-run`)
    if (client === 'antigravity') expect(setup).toHaveTextContent('Configure model routing separately')
    if (client === 'gemini-cli') expect(setup).toHaveTextContent('environment variables')
  })

  it('never generates CLI instructions with an invalid access point ID', async () => {
    const id = 'team with spaces'
    vi.mocked(overview.getConnect).mockResolvedValue({ ...connect, access_point_id: id, client: 'branchyard' })
    wrap(<ConnectWizard accessPointId={id} onClose={() => {}} />)
    fireEvent.change(screen.getByRole('combobox'), { target: { value: 'branchyard' } })
    fireEvent.click(screen.getByRole('button', { name: 'Show connection details' }))
    const details = await screen.findByLabelText('Connection details')
    expect(within(details).queryByRole('region', { name: 'Set up with the CLI' })).toBeNull()
  })
})
