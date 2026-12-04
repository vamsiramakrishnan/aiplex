import { useState } from 'react'
import { describe, it, expect, vi } from 'vitest'
import { render, screen, fireEvent } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import {
  PageHeader, Section, Button, Tabs, TabNav, Field, Table, Th, Td, EmptyState, Loading, LoadError, CodeBlock, inputClass,
  ConfirmAction, Pager, Time, TextLink, Steps, SearchField, ListboxOption, Panel, buttonClass,
} from '../components/ui'
import { formatTime } from '../lib/format'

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

describe('ConfirmAction', () => {
  it('is an alertdialog named by its message, focuses the danger button, and escape cancels', () => {
    const onCancel = vi.fn(); const onConfirm = vi.fn()
    render(<ConfirmAction message="Delete hook x? Requests stop being checked." onConfirm={onConfirm} onCancel={onCancel} error="Conflict: changed" />)
    expect(screen.getByRole('alertdialog', { name: 'Delete hook x? Requests stop being checked.' })).toBeTruthy()
    const confirm = screen.getByRole('button', { name: 'Confirm delete' })
    expect(document.activeElement).toBe(confirm)
    const buttons = screen.getAllByRole('button').map((b) => b.textContent)
    expect(buttons).toEqual(['Confirm delete', 'Cancel'])
    expect(screen.getByText('Conflict: changed')).toBeTruthy()
    fireEvent.click(confirm)
    expect(onConfirm).toHaveBeenCalledTimes(1)
    fireEvent.keyDown(confirm, { key: 'Escape' })
    expect(onCancel).toHaveBeenCalledTimes(1)
  })
  it('disables both buttons while pending and uses a custom label', () => {
    render(<ConfirmAction message="m" confirmLabel="Confirm undeploy" pending onConfirm={() => {}} onCancel={() => {}} />)
    expect((screen.getByRole('button', { name: 'Working…' }) as HTMLButtonElement).disabled).toBe(true)
    expect((screen.getByRole('button', { name: 'Cancel' }) as HTMLButtonElement).disabled).toBe(true)
  })
  it('gives focus back to the button that opened it when it closes', () => {
    function Row() {
      const [open, setOpen] = useState(false)
      return <div><Button onClick={() => setOpen(true)}>Delete hook x</Button>{open && <ConfirmAction message="m" onConfirm={() => {}} onCancel={() => setOpen(false)} />}</div>
    }
    render(<Row />)
    const opener = screen.getByRole('button', { name: 'Delete hook x' })
    opener.focus()
    fireEvent.click(opener)
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Confirm delete' }))
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(screen.queryByRole('alertdialog')).toBeNull()
    expect(document.activeElement).toBe(opener)
  })
  it('renders a full-width row inside a table when given colSpan', () => {
    render(<table><tbody><ConfirmAction message="m" colSpan={4} onConfirm={() => {}} onCancel={() => {}} /></tbody></table>)
    expect(screen.getByRole('cell').getAttribute('colspan')).toBe('4')
  })
})

describe('Pager', () => {
  it('disables the ends with a reason and keeps them visible', () => {
    const onNext = vi.fn()
    render(<Pager page={1} hasPrevious={false} hasNext onPrevious={() => {}} onNext={onNext} previousLabel="Newer" nextLabel="Older" summary="25 events on this page" />)
    const prev = screen.getByRole('button', { name: 'Newer' }) as HTMLButtonElement
    expect(prev.disabled).toBe(true)
    expect(prev.title).toBe('This is the first page')
    expect(screen.getByText('Page 1')).toBeTruthy()
    expect(screen.getByText('25 events on this page')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Older' }))
    expect(onNext).toHaveBeenCalled()
  })
  it('says why there is no next page', () => {
    render(<Pager page={3} hasPrevious hasNext={false} onPrevious={() => {}} onNext={() => {}} />)
    expect((screen.getByRole('button', { name: 'Next' }) as HTMLButtonElement).title).toBe('No more records')
    expect((screen.getByRole('button', { name: 'Previous' }) as HTMLButtonElement).disabled).toBe(false)
  })
})

describe('Time and formatTime', () => {
  it('shows local time with the UTC ISO value in title', () => {
    render(<Time value="2026-12-03T22:16:14Z" />)
    const el = screen.getByText(formatTime('2026-12-03T22:16:14Z'))
    expect(el.getAttribute('title')).toBe('2026-12-03T22:16:14.000Z')
  })
  it('reads unknown for missing or unparseable values', () => {
    expect(formatTime(undefined)).toBe('unknown')
    expect(formatTime('')).toBe('unknown')
    expect(formatTime('not a date')).toBe('unknown')
    render(<Time value="nope" />)
    expect(screen.getByText('unknown').getAttribute('title')).toBeNull()
  })
})

describe('TextLink', () => {
  it('links to a route or an external address', () => {
    wrap(<><TextLink to="/a">Route</TextLink><TextLink href="https://x.test/c">Card</TextLink></>)
    expect(screen.getByRole('link', { name: 'Route' }).getAttribute('href')).toBe('/a')
    const ext = screen.getByRole('link', { name: 'Card' })
    expect(ext.getAttribute('href')).toBe('https://x.test/c')
    expect(ext.getAttribute('rel')).toBe('noreferrer')
  })
})

describe('Steps', () => {
  it('marks the current step and the finished ones', () => {
    render(<Steps label="Registration steps" current="b" steps={[{ id: 'a', label: 'Identity' }, { id: 'b', label: 'Access' }, { id: 'c', label: 'Review' }]} />)
    expect(screen.getByRole('list', { name: 'Registration steps' })).toBeTruthy()
    const items = screen.getAllByRole('listitem')
    expect(items.map((i) => i.textContent)).toEqual(['1. Identity (done)', '2. Access', '3. Review'])
    expect(items.map((i) => i.getAttribute('aria-current'))).toEqual([null, 'step', null])
  })
})

describe('Section layout', () => {
  it('supports level 4 and caps the description width', () => {
    render(<Section title="Rules" level={4} description="d" actions={<button>Add</button>}>x</Section>)
    expect(screen.getByRole('heading', { level: 4, name: 'Rules' })).toBeTruthy()
    expect(screen.getByText('d').className).toContain('max-w-3xl')
    expect(screen.getByRole('button', { name: 'Add' }).parentElement?.className).toContain('shrink-0')
  })
})

describe('CodeBlock maxHeight', () => {
  it('scrolls a long block when maxHeight is set', () => {
    render(<CodeBlock label="Body" maxHeight="md">x</CodeBlock>)
    const pre = screen.getByLabelText('Body')
    expect(pre.className).toContain('max-h-96')
    expect(pre.className).toContain('overflow-y-auto')
  })
})

describe('SearchField', () => {
  it('is a labelled search input that reports changes', () => {
    const onChange = vi.fn()
    render(<SearchField label="Search agents" value="" onChange={onChange} />)
    const input = screen.getByLabelText('Search agents') as HTMLInputElement
    expect(input.type).toBe('search')
    fireEvent.change(input, { target: { value: 'ab' } })
    expect(onChange).toHaveBeenCalledWith('ab')
  })
})

describe('Button ink and bare variants, Panel padding', () => {
  it('ink needs no important override and bare inherits colour', () => {
    render(<><Button variant="ink">Sign out</Button><Button variant="bare" size="sm">Dismiss</Button></>)
    expect(buttonClass('ink')).not.toContain('!')
    expect(screen.getByRole('button', { name: 'Sign out' }).className).toContain('focus-visible:outline-ink-fg')
    expect(screen.getByRole('button', { name: 'Dismiss' }).className).toContain('text-current')
  })
  it('Panel padding lg', () => {
    const { container } = render(<Panel padding="lg">x</Panel>)
    expect((container.firstChild as HTMLElement).className).toContain('p-8')
  })
})

describe('ListboxOption', () => {
  it('is an option whose selection is exposed and marked by more than a tint', () => {
    const onSelect = vi.fn()
    render(<div role="listbox" aria-label="Commands"><ListboxOption id="o1" selected label="Go" onSelect={onSelect}>Go</ListboxOption><ListboxOption id="o2" selected={false} onSelect={() => {}}>Other</ListboxOption></div>)
    const [a, b] = screen.getAllByRole('option')
    expect(a.getAttribute('aria-selected')).toBe('true')
    expect(b.getAttribute('aria-selected')).toBe('false')
    expect(a.className).toContain('border-brand-600')
    fireEvent.click(a)
    expect(onSelect).toHaveBeenCalled()
  })
})

describe('Table row headers', () => {
  it('Th rowHeader sets scope row', () => {
    render(<Table><tbody><tr><Th rowHeader>Model</Th><Td>x</Td></tr></tbody></Table>)
    expect(screen.getByRole('rowheader', { name: 'Model' })).toBeTruthy()
  })
})
