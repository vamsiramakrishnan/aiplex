import { useState } from 'react'
import { isRevisionConflict, type ToolConnectionRecord } from '../api/toolAuth'
import { errorCode, errorMessage, knownRevision, parseRulesInput, putRules, rulesOf, type ToolRule } from '../api/toolConnections'
import ToolRulesDryRun from './ToolRulesDryRun'
import { Badge, Button, Code, Field, Notice, Panel, Section, Table, Td, Th, checkboxClass, inputClass, selectClass, textareaClass } from './ui'

interface Props {
  record: ToolConnectionRecord
  /** The list this record came from may be out of date: no writes until a reload succeeds. */
  stale: boolean
  onSaved: (record: ToolConnectionRecord) => void
  onReload: () => Promise<void>
  onClose: () => void
}

/**
 * Policy rules of one connection: list in evaluation order, add, remove, replace
 * the whole set, and a dry run. Expressions are compiled and evaluated by the
 * server only. When it refuses a rule, its message is shown unchanged and nothing
 * is saved. Every write sends the whole connection with the revision read, so a
 * concurrent change is a conflict and members this page does not know are kept.
 * The parent keys this panel by connection id.
 */
export default function ToolRulesPanel({ record, stale, onSaved, onReload, onClose }: Props) {
  const rules = rulesOf(record.spec)
  const revisionKnown = knownRevision(record.revision)
  const writable = !stale && revisionKnown
  const why = stale ? 'Reload first: the connection may be out of date.' : !revisionKnown ? 'The revision is unknown, so a change cannot be checked against it. Reload first.' : undefined

  const [conflictAt, setConflictAt] = useState<number | null>(null)
  const conflict = conflictAt === record.revision
  const [busy, setBusy] = useState(false)
  const [failure, setFailure] = useState<{ message: string; code?: string } | null>(null)
  const [removing, setRemoving] = useState<string | null>(null)
  const [replacing, setReplacing] = useState<{ text: string; parsed: Record<string, unknown>[] | null } | null>(null)
  const [replaceError, setReplaceError] = useState<string | null>(null)
  const [draft, setDraft] = useState({ id: '', effect: 'deny', when: '', message: '', description: '', before: '', replace: false })
  const [draftError, setDraftError] = useState<string | null>(null)

  const write = async (next: Record<string, unknown>[]): Promise<boolean> => {
    if (busy || !writable) return false
    setBusy(true)
    setFailure(null)
    try {
      onSaved(await putRules(record, next))
      return true
    } catch (e) {
      if (isRevisionConflict(e)) setConflictAt(record.revision)
      else setFailure({ message: errorMessage(e), code: errorCode(e) })
      return false
    } finally { setBusy(false) }
  }

  const reload = async () => {
    setBusy(true)
    // A reload ends the attempt: the failure banner and an open confirmation belong to the version that was replaced.
    setFailure(null)
    setRemoving(null)
    try { await onReload() } catch (e) { setFailure({ message: errorMessage(e), code: errorCode(e) }) } finally { setBusy(false) }
  }

  const add = async (event: React.FormEvent) => {
    event.preventDefault()
    setDraftError(null)
    const id = draft.id.trim()
    if (!id) return setDraftError('A rule id is required')
    if (!draft.when.trim()) return setDraftError('An expression is required')
    const at = rules.findIndex((r) => r.id === id)
    if (at >= 0 && !draft.replace) return setDraftError(`A rule ${id} already exists. Tick "Replace the rule with this ID", or remove it first.`)
    // A replaced rule keeps the members of the stored rule the Console does not model; only the optional fields the user emptied are cleared.
    const rule: ToolRule = { ...(at >= 0 ? rules[at] : {}), id, effect: draft.effect, when: draft.when }
    if (draft.message.trim()) rule.message = draft.message
    else delete rule.message
    if (draft.description.trim()) rule.description = draft.description
    else delete rule.description
    const next = [...rules]
    if (at >= 0 && (!draft.before || draft.before === id)) {
      // Replacing with "before itself" keeps its place; the default position moves it to the end as a new rule would go.
      if (draft.before === id) next[at] = rule
      else { next.splice(at, 1); next.push(rule) }
    } else {
      // The position is resolved against the list as shown, then the replaced rule is taken out.
      const pos = draft.before ? rules.findIndex((r) => r.id === draft.before) : -1
      if (draft.before && pos < 0) return setDraftError(`${draft.before} is not a rule of ${record.id}`)
      if (draft.before) next.splice(pos, 0, rule)
      else next.push(rule)
      if (at >= 0) next.splice(at < pos ? at : at + 1, 1)
    }
    if (await write(next)) setDraft({ id: '', effect: 'deny', when: '', message: '', description: '', before: '', replace: false })
  }

  const remove = async (id: string) => {
    if (await write(rules.filter((r) => r.id !== id))) setRemoving(null)
  }

  const startReplace = (event: React.FormEvent) => {
    event.preventDefault()
    const parsed = parseRulesInput(replacing?.text ?? '')
    if (!parsed.ok) { setReplaceError(parsed.error); return }
    setReplaceError(null)
    setReplacing({ text: replacing?.text ?? '', parsed: parsed.rules })
  }
  const confirmReplace = async () => {
    if (replacing?.parsed && await write(replacing.parsed)) { setReplacing(null) }
  }

  return (
    <Panel>
      <div className="space-y-6">
        <Section
          level={3}
          title={`Policy rules of ${record.id}`}
          description={`Revision ${revisionKnown ? record.revision : 'unknown'}`}
          actions={<Button variant="ghost" onClick={onClose}>Close</Button>}
        >
          <p className="text-sm text-muted">
            Rules decide allow or deny on a tool call from the tool, its arguments, the caller and the time. They run in order after the allow and deny lists, the caller&rsquo;s
            scope and read-only. The first matching deny refuses; once any allow rule exists, a call that matches none is refused. A rule that cannot be evaluated refuses the call.
            Expressions are checked by the server when saved: this page does not evaluate them.
          </p>
          {stale && <Notice tone="denied" role="alert">This connection was read earlier and may be out of date. Reload before changing rules.</Notice>}
          {conflict && (
            <Notice tone="warning" role="alert" className="space-y-2">
              <p className="font-medium">This connection was changed by someone else.</p>
              <p>Your change was not saved. Reload the latest version, review it, then make the change again.</p>
              <Button onClick={reload} disabled={busy}>Reload latest version</Button>
            </Notice>
          )}
          {failure && (
            <Notice tone="denied" role="alert" className="space-y-1">
              <p className="font-medium">Could not save. Nothing was changed. The server said:</p>
              <pre className="whitespace-pre-wrap font-mono text-xs">{failure.message}</pre>
              {failure.code && <p className="text-xs">Code: {failure.code}</p>}
            </Notice>
          )}

          {rules.length === 0 ? <p role="status" className="text-sm text-muted">No rules on {record.id}.</p> : (
            <Table caption={`Rules of ${record.id} in evaluation order`}>
              <thead><tr>
                <Th align="right">#</Th><Th>ID</Th><Th>Effect</Th><Th>When</Th><Th>Message</Th><Th><span className="sr-only">Actions</span></Th>
              </tr></thead>
              <tbody>
                {rules.map((r, i) => (
                  <tr key={`${r.id}-${i}`}>
                    <Td numeric muted>{i + 1}</Td>
                    <Td mono>{String(r.id)}</Td>
                    <Td><Badge>{String(r.effect)}</Badge></Td>
                    <Td><Code>{String(r.when)}</Code></Td>
                    <Td muted>{r.message ? String(r.message) : 'none'}</Td>
                    <Td className="text-right">
                      <Button size="sm" variant="danger" disabledReason={!writable ? why : undefined} disabled={busy} aria-label={`Remove rule ${r.id}`} onClick={() => setRemoving(String(r.id))}>Remove</Button>
                    </Td>
                  </tr>
                ))}
              </tbody>
            </Table>
          )}
          {removing && (
            <Panel>
              <div role="group" aria-label="Confirm rule removal" className="space-y-3 text-sm">
                <p>Remove rule <strong>{removing}</strong> from {record.id}? Calls it refused are no longer refused.</p>
                <div className="flex gap-2">
                  <Button variant="danger" disabled={busy || !writable} onClick={() => void remove(removing)}>{busy ? 'Removing…' : 'Confirm remove'}</Button>
                  <Button disabled={busy} onClick={() => setRemoving(null)}>Cancel</Button>
                </div>
              </div>
            </Panel>
          )}
        </Section>

        <form onSubmit={add} aria-label="Add a rule" noValidate className="border-t border-line pt-6">
          <Section level={3} title="Add a rule">
            <div className="grid grid-cols-1 gap-4 sm:grid-cols-3">
              <Field label="Rule ID">
                {(c) => <input {...c} className={inputClass} value={draft.id} onChange={(e) => setDraft({ ...draft, id: e.target.value })} autoComplete="off" spellCheck={false} />}
              </Field>
              <Field label="Effect">
                {(c) => <select {...c} className={selectClass} value={draft.effect} onChange={(e) => setDraft({ ...draft, effect: e.target.value })}><option value="deny">deny</option><option value="allow">allow</option></select>}
              </Field>
              <Field label="Position">
                {(c) => (
                  <select {...c} className={selectClass} value={draft.before} onChange={(e) => setDraft({ ...draft, before: e.target.value })}>
                    <option value="">At the end</option>
                    {rules.map((r) => <option key={String(r.id)} value={String(r.id)}>Before {String(r.id)}</option>)}
                  </select>
                )}
              </Field>
            </div>
            <Field label="Expression (when)" hint={<>A CEL boolean over tool, args, caller, access_point and request, for example <Code>path_under(args.path, &#39;/etc&#39;)</Code>. The server checks it when you save and refuses one that does not type-check.</>}>
              {(c) => <textarea {...c} className={textareaClass} rows={3} value={draft.when} onChange={(e) => setDraft({ ...draft, when: e.target.value })} spellCheck={false} />}
            </Field>
            <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
              <Field label="Message to the caller (optional)" hint="Shown to the caller when this rule refuses a call. Write it as something safe to publish.">
                {(c) => <input {...c} className={inputClass} value={draft.message} onChange={(e) => setDraft({ ...draft, message: e.target.value })} autoComplete="off" />}
              </Field>
              <Field label="Description (optional, operators only)">
                {(c) => <input {...c} className={inputClass} value={draft.description} onChange={(e) => setDraft({ ...draft, description: e.target.value })} autoComplete="off" />}
              </Field>
            </div>
            <label className="flex items-center gap-2 text-sm text-fg"><input type="checkbox" className={checkboxClass} checked={draft.replace} onChange={(e) => setDraft({ ...draft, replace: e.target.checked })} /> Replace the rule with this ID</label>
            {draftError && <p role="alert" className="text-xs text-status-denied-fg">{draftError}</p>}
            <div><Button type="submit" variant="primary" disabledReason={!writable ? why : undefined} disabled={busy}>{busy && !removing && !replacing?.parsed ? 'Saving…' : 'Add rule'}</Button></div>
          </Section>
        </form>

        <div className="border-t border-line pt-6">
          <Section level={3} title="Replace all rules">
            {!replacing ? (
              <div><Button disabledReason={!writable ? why : undefined} disabled={busy} onClick={() => setReplacing({ text: JSON.stringify(rules, null, 2), parsed: null })}>Replace the whole set…</Button></div>
            ) : !replacing.parsed ? (
              <form onSubmit={startReplace} aria-label="Replace rules" noValidate className="space-y-3">
                <Field label="Rules (JSON list, or an object with a “rules” list)">
                  {(c) => <textarea {...c} className={textareaClass} rows={10} value={replacing.text} onChange={(e) => setReplacing({ text: e.target.value, parsed: null })} spellCheck={false} />}
                </Field>
                {replaceError && <p role="alert" className="text-xs text-status-denied-fg">{replaceError}</p>}
                <div className="flex gap-2">
                  <Button type="submit">Review replacement</Button>
                  <Button variant="ghost" onClick={() => { setReplacing(null); setReplaceError(null) }}>Cancel</Button>
                </div>
              </form>
            ) : (
              <Panel>
                <div role="group" aria-label="Confirm replacement" className="space-y-3 text-sm">
                  <p>Replace all {rules.length} rules of {record.id} with the {replacing.parsed.length} you entered? Rules that are not in the list are removed{replacing.parsed.length === 0 ? ' (an empty list removes every rule)' : ''}.</p>
                  <div className="flex gap-2">
                    <Button variant="danger" disabled={busy || !writable} onClick={() => void confirmReplace()}>{busy ? 'Replacing…' : 'Confirm replace'}</Button>
                    <Button disabled={busy} onClick={() => setReplacing({ text: replacing.text, parsed: null })}>Back</Button>
                  </div>
                </div>
              </Panel>
            )}
          </Section>
        </div>

        <ToolRulesDryRun connectionId={record.id} />
      </div>
    </Panel>
  )
}
