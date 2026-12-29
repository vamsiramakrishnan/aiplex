import { useState } from 'react'
import { describe, it, expect, vi } from 'vitest'
import { render, screen, fireEvent } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import {
  PageHeader, Section, Button, Tabs, TabNav, Field, Table, Th, Td, EmptyState, Loading, LoadError, CodeBlock, inputClass,
  ConfirmAction, Pager, Time, TextLink, Steps, SearchField, ListboxOption, Panel, buttonClass,
  Badge, StatusBadge, Code, Stat, Meter, ModuleName, ReloadButton, FilterBar, TimeRangeField, selectClass,
} from '../components/ui'
import { formatTime } from '../lib/format'
import ShortId from '../components/ShortId'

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
    render(<div role="listbox" aria-label="Commands"><ListboxOption id="o1" selected detail="Start here" onSelect={onSelect}>Go</ListboxOption><ListboxOption id="o2" selected={false} onSelect={() => {}}>Other</ListboxOption></div>)
    const [a, b] = screen.getAllByRole('option')
    expect(a.getAttribute('aria-selected')).toBe('true')
    expect(b.getAttribute('aria-selected')).toBe('false')
    expect(a.className).toContain('border-brand-600')
    fireEvent.click(a)
    expect(onSelect).toHaveBeenCalled()
  })
  it('names the option by its content and describes it by its detail, with no aria-label', () => {
    render(<div role="listbox" aria-label="Commands"><ListboxOption id="o1" selected detail="Models" onSelect={() => {}}>Go to LLMPlex</ListboxOption></div>)
    const option = screen.getByRole('option', { name: 'Go to LLMPlex' })
    expect(option).toHaveAccessibleDescription('Models')
    expect(option.hasAttribute('aria-label')).toBe(false)
  })
})

describe('Meter', () => {
  it('is a named progress bar clamped to 0-100', () => {
    render(<><Meter label="Team budget consumed" value={42.4} /><Meter label="Over budget consumed" value={130} over /></>)
    const bar = screen.getByRole('progressbar', { name: 'Team budget consumed' })
    expect(bar.getAttribute('aria-valuenow')).toBe('42')
    expect(screen.getByRole('progressbar', { name: 'Over budget consumed' }).getAttribute('aria-valuenow')).toBe('100')
  })
})

describe('TextLink', () => {
  it('is underlined at rest, so colour is not the only cue', () => {
    render(<MemoryRouter><p>See <TextLink to="/usage">usage</TextLink>.</p></MemoryRouter>)
    expect(screen.getByRole('link', { name: 'usage' }).className).toMatch(/(^| )underline( |$)/)
  })
})

describe('Table row headers', () => {
  it('Th rowHeader sets scope row', () => {
    render(<Table><tbody><tr><Th rowHeader>Model</Th><Td>x</Td></tr></tbody></Table>)
    expect(screen.getByRole('rowheader', { name: 'Model' })).toBeTruthy()
  })
})

describe('words never wrap', () => {
  it('Badge, StatusBadge and ShortId keep their text on one line', () => {
    render(<><Badge>stream-query</Badge><StatusBadge status="effect confirmed" /><ShortId value="principal-a66d1b2c3d4e5f6a7b8c9d0e" /><ShortId value="short-id" /></>)
    expect(screen.getByText('stream-query').className).toContain('whitespace-nowrap')
    expect(screen.getByText('effect confirmed').className).toContain('whitespace-nowrap')
    expect(screen.getByTitle('principal-a66d1b2c3d4e5f6a7b8c9d0e').className).toContain('whitespace-nowrap')
    expect(screen.getByText('short-id').className).toContain('whitespace-nowrap')
  })
  it('Td mono does not wrap unless it opts in with wrap; Code takes nowrap', () => {
    render(<Table><tbody><tr><Td mono>research-agent</Td><Td mono wrap>https://example.test/a/long/path</Td><Td>plain</Td></tr></tbody></Table>)
    expect(screen.getByRole('cell', { name: 'research-agent' }).className).toContain('whitespace-nowrap')
    const wrapped = screen.getByRole('cell', { name: 'https://example.test/a/long/path' }).className
    expect(wrapped).toContain('[overflow-wrap:anywhere]')
    expect(wrapped).not.toContain('whitespace-nowrap')
    expect(screen.getByRole('cell', { name: 'plain' }).className).not.toContain('whitespace-nowrap')
    render(<><Code nowrap>claude-haiku-4-5</Code><Code>https://x.test</Code></>)
    expect(screen.getByText('claude-haiku-4-5').className).toContain('whitespace-nowrap')
    expect(screen.getByText('https://x.test').className).toContain('[overflow-wrap:anywhere]')
  })
  it('cells and row headers share a text baseline', () => {
    render(<Table><tbody><tr><Th rowHeader>Model</Th><Td mono>x</Td></tr></tbody></Table>)
    expect(screen.getByRole('rowheader').className).toContain('align-baseline')
    expect(screen.getByRole('cell').className).toContain('align-baseline')
    expect(screen.getByRole('cell').className).not.toContain('align-top')
  })
})

describe('Field errors are announced', () => {
  it('gives the error role alert, still linked to the control', () => {
    render(<Field label="Token" error="Token rejected">{(c) => <input {...c} />}</Field>)
    const alert = screen.getByRole('alert')
    expect(alert.textContent).toBe('Token rejected')
    expect(alert.id.endsWith('-error')).toBe(true)
    expect(screen.getByLabelText('Token').getAttribute('aria-describedby')).toContain(alert.id)
    expect(screen.getByLabelText('Token').getAttribute('aria-invalid')).toBe('true')
  })
  it('announceError={false} keeps the link but is not an alert, for validation while typing', () => {
    render(<Field label="Name" error="Too short" announceError={false}>{(c) => <input {...c} />}</Field>)
    expect(screen.queryByRole('alert')).toBeNull()
    const input = screen.getByLabelText('Name')
    expect(document.getElementById(input.getAttribute('aria-describedby')!)?.textContent).toBe('Too short')
  })
})

describe('CodeBlock copy sits outside the scrolling area', () => {
  it('renders the Copy button beside, not inside, the pre', () => {
    render(<CodeBlock label="Cmd" copyText="x" copyLabel="command">{'aiplex '.repeat(80)}</CodeBlock>)
    const pre = screen.getByLabelText('Cmd')
    const button = screen.getByRole('button', { name: 'Copy command' })
    expect(pre.contains(button)).toBe(false)
    expect(pre.className).not.toContain('pr-20')
    expect(pre.parentElement?.contains(button)).toBe(true)
  })
})

describe('Code copy', () => {
  it('puts a Copy button beside the identifier', () => {
    render(<Code copyText="agent-1" copyLabel="agent ID">agent-1</Code>)
    expect(screen.getByRole('button', { name: 'Copy agent ID' })).toBeTruthy()
    expect(screen.getByText('agent-1').tagName).toBe('CODE')
  })
  it('has no button without copyText', () => {
    render(<Code>agent-1</Code>)
    expect(screen.queryByRole('button')).toBeNull()
  })
})

describe('Stat', () => {
  it('renders its value in a div, so a list can be a value', () => {
    render(<Stat label="Cost" value="12" detail="of 20" />)
    expect(screen.getByText('12').tagName).toBe('DIV')
  })
  it('renders lines as a list', () => {
    render(<Stat label="Cost" lines={['USD 1.20', 'EUR 0.40']} />)
    expect(screen.getAllByRole('listitem').map((li) => li.textContent)).toEqual(['USD 1.20', 'EUR 0.40'])
    expect(document.querySelector('p ul, p div')).toBeNull()
  })
})

describe('ModuleName', () => {
  it('shows the module label with its dot, from moduleMeta', () => {
    const { container } = render(<ModuleName module="a2aplex" />)
    expect(screen.getByText('A2APlex')).toBeTruthy()
    expect(container.querySelector('[aria-hidden="true"]')?.className).toContain('bg-module-a2aplex')
  })
  it('throws for an unregistered module', () => {
    const quiet = vi.spyOn(console, 'error').mockImplementation(() => {})
    expect(() => render(<ModuleName module="nope" />)).toThrow()
    quiet.mockRestore()
  })
})

describe('ReloadButton', () => {
  it('says Reloading and disables while fetching', () => {
    const onClick = vi.fn()
    const { rerender } = render(<ReloadButton onClick={onClick} />)
    fireEvent.click(screen.getByRole('button', { name: 'Reload' }))
    expect(onClick).toHaveBeenCalledTimes(1)
    rerender(<ReloadButton onClick={onClick} fetching />)
    const busy = screen.getByRole('button', { name: 'Reloading…' }) as HTMLButtonElement
    expect(busy.disabled).toBe(true)
  })
})

describe('Pager rule', () => {
  it('renders nothing when there is one page', () => {
    const { container } = render(<Pager page={1} hasPrevious={false} hasNext={false} onPrevious={() => {}} onNext={() => {}} summary="3 events" />)
    expect(container.firstChild).toBeNull()
  })
  it('disables both buttons while a page loads', () => {
    render(<Pager page={2} hasPrevious hasNext disabled onPrevious={() => {}} onNext={() => {}} />)
    expect((screen.getByRole('button', { name: 'Previous' }) as HTMLButtonElement).disabled).toBe(true)
    expect((screen.getByRole('button', { name: 'Next' }) as HTMLButtonElement).disabled).toBe(true)
  })
})

describe('FilterBar', () => {
  it('is a named form of Fields with Apply and Reset', () => {
    const onApply = vi.fn(); const onReset = vi.fn()
    render(<FilterBar label="Run filters" onApply={onApply} onReset={onReset}><Field label="Agent">{(c) => <input {...c} />}</Field></FilterBar>)
    expect(screen.getByRole('form', { name: 'Run filters' })).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Apply filters' }))
    expect(onApply).toHaveBeenCalledTimes(1)
    fireEvent.click(screen.getByRole('button', { name: 'Reset fields' }))
    expect(onReset).toHaveBeenCalledTimes(1)
  })
  it('names Apply for a form that runs something, and disables it and Enter with a reason', () => {
    const onApply = vi.fn()
    const { rerender } = render(<FilterBar label="Run settings" onApply={onApply} applyLabel="Reconcile" applyDisabledReason="Correct the tolerance first."><Field label="Tolerance">{(c) => <input {...c} />}</Field></FilterBar>)
    const button = screen.getByRole('button', { name: 'Reconcile' })
    expect(button).toBeDisabled()
    expect(button).toHaveAttribute('title', 'Correct the tolerance first.')
    fireEvent.submit(screen.getByRole('form', { name: 'Run settings' }))
    expect(onApply).not.toHaveBeenCalled()
    rerender(<FilterBar label="Run settings" onApply={onApply} applyLabel="Reconcile"><Field label="Tolerance">{(c) => <input {...c} />}</Field></FilterBar>)
    fireEvent.submit(screen.getByRole('form', { name: 'Run settings' }))
    expect(onApply).toHaveBeenCalledTimes(1)
  })
  it('has no buttons when nothing applies or resets', () => {
    render(<FilterBar label="Filters"><Field label="Agent">{(c) => <input {...c} />}</Field></FilterBar>)
    expect(screen.queryByRole('button')).toBeNull()
  })
  it('TimeRangeField offers every preset, or the subset asked for', () => {
    const onChange = vi.fn()
    const { rerender } = render(<TimeRangeField value="24h" onChange={onChange} />)
    expect(screen.getAllByRole('option').map((o) => o.textContent)).toEqual(['Last hour', 'Last 24 hours', 'Last 7 days', 'Last 30 days', 'All retained'])
    rerender(<TimeRangeField value="24h" onChange={onChange} presets={['24h', '7d', '30d']} />)
    expect(screen.getAllByRole('option').map((o) => o.textContent)).toEqual(['Last 24 hours', 'Last 7 days', 'Last 30 days'])
    fireEvent.change(screen.getByLabelText('Time range'), { target: { value: '7d' } })
    expect(onChange).toHaveBeenCalledWith('7d')
    expect(selectClass).toContain('h-9')
  })
})

describe('TextLink tone inherit', () => {
  it('takes the colour of the text around it', () => {
    wrap(<><TextLink to="/a" tone="inherit">In a notice</TextLink><TextLink to="/b">Normal</TextLink></>)
    const inherit = screen.getByRole('link', { name: 'In a notice' }).className
    expect(inherit).toContain('underline')
    expect(inherit).not.toContain('text-brand-600')
    expect(screen.getByRole('link', { name: 'Normal' }).className).toContain('text-brand-600')
  })
})

describe('Section as div', () => {
  it('is a heading with no landmark', () => {
    render(<Section as="div" title="New role binding" level={3} />)
    expect(screen.getByRole('heading', { level: 3, name: 'New role binding' })).toBeTruthy()
    expect(screen.queryByRole('region')).toBeNull()
  })
})
