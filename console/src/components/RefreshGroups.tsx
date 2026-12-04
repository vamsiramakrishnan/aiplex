import { useState, type FormEvent } from 'react'
import { useMutation } from '@tanstack/react-query'
import { invalidateMembership, type UserProvider } from '../api/userIdentity'
import { Button, Code, Field, Notice, Panel, Section, Time, inputClass } from './ui'

/** Admin action: drop one user's cached directory groups so the next request re-resolves them. */
export default function RefreshGroups({ provider, onClose }: { provider: UserProvider; onClose: () => void }) {
  const [subject, setSubject] = useState('')
  const refresh = useMutation({ mutationFn: (s: string) => invalidateMembership(provider.id, s) })
  const submit = (e: FormEvent) => { e.preventDefault(); if (subject.trim()) refresh.mutate(subject.trim()) }
  const status = (refresh.error as { status?: number } | null)?.status
  return (
    <Panel>
      <Section
        level={3}
        title={`Refresh groups for a user of ${provider.id}`}
        description="Forces the next request from this user to look their groups up in the directory again. The cache is per server process: this applies only to the server replica that receives this request. Other replicas refresh when their cache expires."
        actions={<Button variant="ghost" size="sm" onClick={onClose}>Close</Button>}
      >
        <form onSubmit={submit} className="flex flex-wrap items-end gap-2">
          <Field label={`User's subject (${provider.subject_claim})`} className="min-w-64">
            {(c) => <input {...c} value={subject} onChange={e => setSubject(e.target.value)} className={inputClass + ' font-mono'} />}
          </Field>
          <Button type="submit" variant="primary" disabled={!subject.trim() || refresh.isPending}>{refresh.isPending ? 'Refreshing…' : 'Refresh groups'}</Button>
        </form>
        {refresh.isError && <Notice tone="denied" role="alert">{status === 403 ? 'Refreshing groups requires the admin role.' : `Could not refresh groups: ${(refresh.error as Error).message}`}</Notice>}
        {refresh.data && <Notice tone="ok" role="status">Refreshed groups for <Code>{refresh.data.principal_id}</Code> (not before <Time value={refresh.data.not_before} />). Scope: {refresh.data.scope}.</Notice>}
      </Section>
    </Panel>
  )
}
