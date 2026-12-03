import { useEffect, useRef, useState, type FormEvent } from 'react'
import { Button, Code, DescriptionList, Field, Notice, Panel, Section, StatusBadge, selectClass, textareaClass } from './ui'
import type { Tone } from './ui'
import { verifyUserToken, type UserProvider, type UserVerifyResult } from '../api/userIdentity'

const CHECK_LABEL = { pass: 'Pass', fail: 'Fail', skipped: 'Skipped' } as const
const CHECK_TONE: Record<string, Tone> = { pass: 'ok', fail: 'denied', skipped: 'unknown' }

function describe(error: unknown): string {
  const status = (error as { status?: number } | null)?.status
  if (status === 403) return 'Could not test the token: testing requires the admin or deployer role.'
  return `Could not test the token: ${error instanceof Error ? error.message : 'unexpected error'}`
}

/**
 * Dry-runs a user token against the configured providers.
 *
 * The token lives only in this component's state and the request body. It is
 * cleared the moment it is submitted and is never written to storage, the URL,
 * react-query's mutation cache or the console; the call is deliberately made
 * outside useMutation, which would retain its variables.
 */
export default function UserTokenTest({ providers, initialProvider = '' }: { providers: UserProvider[]; initialProvider?: string }) {
  const [token, setToken] = useState('')
  const [provider, setProvider] = useState(initialProvider)
  const [result, setResult] = useState<UserVerifyResult | null>(null)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const run = useRef(0)
  useEffect(() => setProvider(initialProvider), [initialProvider])
  useEffect(() => () => { run.current++ }, [])

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    const submitted = token.trim()
    if (!submitted || busy) return
    setToken('')
    setResult(null)
    setError('')
    setBusy(true)
    const id = ++run.current
    try {
      const res = await verifyUserToken(submitted, provider || undefined)
      if (id === run.current) setResult(res)
    } catch (err) {
      if (id === run.current) setError(describe(err))
    } finally {
      if (id === run.current) setBusy(false)
    }
  }

  return (
    <Panel>
      <Section level={3} title="Test a token" description="Paste a user's ID or access token to see which checks pass and who it would authenticate as. It is sent once for this test, never stored, and the box is cleared on submit.">
        <form onSubmit={submit} className="space-y-3">
          <Field label="Check against">
            {(c) => (
              <select {...c} value={provider} onChange={e => setProvider(e.target.value)} className={selectClass}>
                <option value="">Any provider (match by issuer)</option>
                {providers.map(p => <option key={p.id} value={p.id}>{p.display_name ? `${p.display_name} (${p.id})` : p.id}</option>)}
              </select>
            )}
          </Field>
          <Field label="User token">
            {(c) => (
              <textarea {...c} rows={3} value={token} onChange={e => setToken(e.target.value)}
                autoComplete="off" autoCorrect="off" autoCapitalize="off" spellCheck={false} name="user-token-test"
                className={textareaClass} />
            )}
          </Field>
          <Button type="submit" variant="primary" disabled={!token.trim() || busy}>{busy ? 'Testing…' : 'Test token'}</Button>
        </form>
        {error && <Notice tone="denied" role="alert">{error}</Notice>}
        {result && <VerifyResult result={result} />}
      </Section>
    </Panel>
  )
}

function groupsSource(src: string): string {
  if (src === 'token') return "the token's group claim"
  if (src.startsWith('directory:')) return `the directory (${src.slice('directory:'.length)})`
  if (src === 'unavailable') return 'nowhere: unavailable'
  return src
}

export function VerifyResult({ result }: { result: UserVerifyResult }) {
  return (
    <div aria-label="Token test result" className="space-y-3">
      <Notice tone={result.valid ? 'ok' : 'denied'}>{result.valid ? 'Token is valid for this provider.' : 'Token is not valid.'}</Notice>
      <ul className="space-y-1 text-sm">
        {result.checks.map((c, i) => (
          <li key={`${i}-${c.name}`} className="flex flex-wrap items-center gap-2">
            <StatusBadge status={CHECK_LABEL[c.status] ?? c.status} tone={CHECK_TONE[c.status] ?? 'unknown'} />
            <Code>{c.name}</Code>
            <span className="text-muted">{c.reason}</span>
          </li>
        ))}
      </ul>
      {result.valid && (
        <DescriptionList items={[
          { term: 'Principal', detail: result.principal_id ? <Code>{result.principal_id}</Code> : 'unknown' },
          ...(result.client_id ? [{ term: 'Client application', detail: <Code>{result.client_id}</Code> }] : []),
          {
            term: 'Groups',
            detail: result.groups_available
              ? (result.groups && result.groups.length > 0
                ? <ul className="list-disc pl-4">{result.groups.map(g => <li key={g}><Code>{g}</Code></li>)}</ul>
                : 'The token carries an empty group list (verified: this user is in no groups).')
              : <span role="note" className="text-status-warning-fg">Groups unavailable. {result.groups_note || 'This token did not provide verified group membership.'} Unavailable is not the same as empty: group-based access will not match.</span>,
          },
          ...(result.groups_source ? [{ term: 'Groups came from', detail: groupsSource(result.groups_source) }] : []),
        ]} />
      )}
      {!result.live_authentication && <Notice tone="warning">Live authentication is off: this is a dry run and the token would not yet authenticate real requests.</Notice>}
    </div>
  )
}
