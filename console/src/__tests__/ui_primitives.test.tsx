import { useState } from 'react'
import { describe, it, expect, vi } from 'vitest'
import { render, screen, fireEvent } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import {
  PageHeader, Section, Button, Tabs, TabNav, Field, Table, Th, Td, EmptyState, Loading, LoadError, CodeBlock, inputClass,
} from '../components/ui'

const wrap = (ui: React.ReactElement, path = '/') => render(<MemoryRouter initialEntries={[path]}>{ui}</MemoryRouter>)

describe('PageHeader', () => {
  it('renders one h1, description, actions and back link', () => {
    wrap(<PageHeader title="Agents" description="All agents" actions={<button>New</button>} back={{ to: '/x', label: 'Back to x' }} module="a2aplex" />)
    expect(screen.getAllByRole('heading', { level: 1 })).toHaveLength(1)
    expect(screen.getByText('All agents')).toBeTruthy()
    expect(screen.getByRole('button', { name: 'New' })).toBeTruthy()
    expect(screen.getByRole('link', { name: /Back to x/ }).getAttribute('href')).toBe('/x')
  })
})

describe('Section', () => {
  it('uses h2 by default and h3 at level 3, labelled by the heading', () => {
    const { rerender } = render(<Section title="One">body</Section>)
    expect(screen.getByRole('heading', { level: 2, name: 'One' })).toBeTruthy()
    expect(screen.getByRole('region', { name: 'One' })).toBeTruthy()
    rerender(<Section title="Two" level={3}>body</Section>)
    expect(screen.getByRole('heading', { level: 3, name: 'Two' })).toBeTruthy()
    expect(screen.getByRole('region', { name: 'Two' })).toBeTruthy()
  })
})

describe('Button', () => {
  it('defaults to type=button and applies variants', () => {
    render(<Button variant="primary">Go</Button>)
    const b = screen.getByRole('button', { name: 'Go' })
    expect(b.getAttribute('type')).toBe('button')
    expect(b.className).toContain('bg-brand-600')
  })
  it('disabledReason disables and describes', () => {
    render(<Button disabledReason="Needs a name">Save</Button>)
    const b = screen.getByRole('button', { name: 'Save' }) as HTMLButtonElement
    expect(b.disabled).toBe(true)
    expect(b.title).toBe('Needs a name')
    const id = b.getAttribute('aria-describedby')!
    expect(document.getElementById(id)?.textContent).toBe('Needs a name')
  })
})

function Harness({ counts }: { counts?: boolean }) {
  const [v, setV] = useState<'a' | 'b' | 'c'>('a')
  return (
    <Tabs label="Sections" value={v} onChange={setV} items={[{ id: 'a', label: 'A', count: counts ? 3 : undefined }, { id: 'b', label: 'B' }, { id: 'c', label: 'C' }]}>
      <p>panel {v}</p>
    </Tabs>
  )
}

describe('Tabs', () => {
  it('names the tablist and marks the active tab', () => {
    render(<Harness />)
    expect(screen.getByRole('tablist', { name: 'Sections' })).toBeTruthy()
    expect(screen.getByRole('tab', { name: 'A' }).getAttribute('aria-selected')).toBe('true')
    expect(screen.getByRole('tabpanel').getAttribute('aria-labelledby')).toBe(screen.getByRole('tab', { name: 'A' }).id)
  })
  it('moves with arrows, Home and End and focuses', () => {
    render(<Harness />)
    const list = screen.getByRole('tablist')
    fireEvent.keyDown(list, { key: 'ArrowRight' })
    expect(screen.getByRole('tab', { name: 'B' }).getAttribute('aria-selected')).toBe('true')
    expect(document.activeElement).toBe(screen.getByRole('tab', { name: 'B' }))
    fireEvent.keyDown(list, { key: 'End' })
    expect(screen.getByRole('tab', { name: 'C' }).getAttribute('aria-selected')).toBe('true')
    fireEvent.keyDown(list, { key: 'ArrowRight' })
    expect(screen.getByRole('tab', { name: 'A' }).getAttribute('aria-selected')).toBe('true')
    fireEvent.keyDown(list, { key: 'ArrowLeft' })
    expect(screen.getByRole('tab', { name: 'C' }).getAttribute('aria-selected')).toBe('true')
    fireEvent.keyDown(list, { key: 'Home' })
    expect(screen.getByRole('tab', { name: 'A' }).getAttribute('aria-selected')).toBe('true')
    expect(document.activeElement).toBe(screen.getByRole('tab', { name: 'A' }))
  })
  it('shows a count only when it is a number', () => {
    const { unmount } = render(<Harness counts />)
    expect(screen.getByRole('tab', { name: 'A (3)' })).toBeTruthy()
    unmount()
    render(<Harness />)
    const tab = screen.getByRole('tab', { name: 'A' })
    expect(tab.textContent).toBe('A')
    expect(tab.textContent).not.toContain('0')
  })
})

describe('TabNav', () => {
  it('marks the current route', () => {
    wrap(<TabNav label="Sub" items={[{ to: '/one', label: 'One' }, { to: '/two', label: 'Two' }]} />, '/two')
    expect(screen.getByRole('link', { name: 'Two' }).getAttribute('aria-current')).toBe('page')
    expect(screen.getByRole('link', { name: 'One' }).getAttribute('aria-current')).toBeNull()
  })
})

describe('Field', () => {
  it('wires label, hint and error', () => {
    render(<Field label="Name" hint="Hint" error="Bad">{(c) => <input className={inputClass} {...c} />}</Field>)
    const input = screen.getByLabelText('Name')
    expect(input.getAttribute('aria-invalid')).toBe('true')
    const ids = input.getAttribute('aria-describedby')!.split(' ')
    expect(ids.map((i) => document.getElementById(i)?.textContent)).toEqual(['Hint', 'Bad'])
  })
  it('omits aria-invalid and describedby without hint or error', () => {
    render(<Field label="Name">{(c) => <input {...c} />}</Field>)
    const input = screen.getByLabelText('Name')
    expect(input.getAttribute('aria-invalid')).toBeNull()
    expect(input.getAttribute('aria-describedby')).toBeNull()
  })
})

describe('Table', () => {
  it('renders column headers and right-aligns numeric cells', () => {
    render(<Table caption="Rows"><thead><tr><Th>Name</Th></tr></thead><tbody><tr><Td numeric>5</Td></tr></tbody></Table>)
    expect(screen.getByRole('columnheader', { name: 'Name' }).getAttribute('scope')).toBe('col')
    expect(screen.getByRole('cell', { name: '5' }).className).toContain('text-right')
  })
})

describe('EmptyState, Loading, LoadError, CodeBlock', () => {
  it('EmptyState renders its action', () => {
    render(<EmptyState action={<button>Add</button>}>Nothing</EmptyState>)
    expect(screen.getByRole('button', { name: 'Add' })).toBeTruthy()
  })
  it('Loading has role status and one ellipsis', () => {
    const { rerender } = render(<Loading label="Loading agents" />)
    expect(screen.getByRole('status').textContent).toBe('Loading agents…')
    rerender(<Loading label="Loading agents…" />)
    expect(screen.getByRole('status').textContent).toBe('Loading agents…')
  })
  it('LoadError reports and retries', () => {
    const retry = vi.fn()
    render(<LoadError what="agents" error={new Error('boom')} onRetry={retry} />)
    expect(screen.getByRole('alert').textContent).toContain('Could not load agents: boom')
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(retry).toHaveBeenCalled()
  })
  it('CodeBlock is a named tab stop so a keyboard can scroll it', () => {
    render(<CodeBlock label="Quota plan">{'x'.repeat(400)}</CodeBlock>)
    const pre = screen.getByLabelText('Quota plan')
    expect(pre.tagName).toBe('PRE')
    expect(pre).toHaveAttribute('tabindex', '0')
  })

  it('CodeBlock shows copy only with copyText', () => {
    const { rerender } = render(<CodeBlock>x</CodeBlock>)
    expect(screen.queryByRole('button')).toBeNull()
    rerender(<CodeBlock copyText="x" copyLabel="command">x</CodeBlock>)
    expect(screen.getByRole('button', { name: 'Copy command' })).toBeTruthy()
  })
})
