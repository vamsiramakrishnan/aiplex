import { useState } from 'react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import ScopeSelector from '../components/ScopeSelector'
import { authenticatedRequest, listInstances } from '../api/client'
import { useAuth } from '../hooks/useAuth'
import NativeGovernance from './NativeGovernance'
import RoleBindings from './RoleBindings'
import { Button, Code, Field, Notice, Page, PageHeader, Section, Tabs, inputClass } from '../components/ui'

const canonicalPrincipal = /^principal-\p{Hex_Digit}{64}$/u
interface UserScopes { user_id: string; scopes: string[]; by_plane: Record<string, string[]>; revision?: number }
export default function Permissions() {
  const cache = useQueryClient()
  const { user } = useAuth()
  const [tab, setTab] = useState<'users' | 'bindings' | 'native'>('users')
  const [principal, setPrincipal] = useState('')
  const [loadedPrincipal, setLoadedPrincipal] = useState('')
  const [selected, setSelected] = useState<string[]>([])
  // The server requires the revision the grants were read at (If-Match); a stale one is a 409, never a silent overwrite.
  const [revision, setRevision] = useState(0)
  const scopes = useQuery({ queryKey: ['permission-scope-options'], queryFn: () => listInstances(), enabled: tab === 'users' })
  const available = [...new Set(scopes.data?.flatMap((instance) => instance.scopes ?? []) ?? [])]
  const load = useMutation({
    mutationFn: (id: string) => authenticatedRequest<UserScopes>(`/auth/users/${encodeURIComponent(id)}/scopes`),
    onSuccess: (result, id) => { if (result.user_id !== id) throw new Error('Permission response identity mismatch.'); setLoadedPrincipal(id); setSelected(result.scopes ?? []); setRevision(result.revision ?? 0) },
  })
  const save = useMutation({
    mutationFn: ({ id, values }: { id: string; values: string[] }) => authenticatedRequest<void>(`/auth/users/${encodeURIComponent(id)}/scopes`, { method: 'PUT', body: JSON.stringify({ scopes: values }), headers: { 'If-Match': String(revision) } }),
    onSuccess: (_r, { id }) => { void cache.invalidateQueries({ queryKey: ['userScopes'] }); load.mutate(id) },
  })
  function changePrincipal(value: string) { setPrincipal(value); setLoadedPrincipal(''); setSelected([]); load.reset(); save.reset() }
  const busy = load.isPending || save.isPending
  const principalValid = canonicalPrincipal.test(principal)
  return <Page>
    <PageHeader title="Permissions" description="Set the scopes a user may be granted, bind identity-provider groups to roles, and review native cloud governance. Admin access is required." />
    <Tabs
      label="Permission settings"
      value={tab}
      onChange={setTab}
      items={[{ id: 'users', label: 'User scopes' }, { id: 'bindings', label: 'Role bindings' }, { id: 'native', label: 'Native governance' }]}
    >
      {tab === 'native' ? <NativeGovernance /> : tab === 'bindings' ? <RoleBindings /> : <Section
        title="Manual grants for a user"
        description="Grants are keyed by the server's canonical principal ID, not an email address or a cloud principal URI. Groups get their grants from role bindings."
      >
        <Field label="Canonical principal ID" hint="principal- followed by 64 lowercase hex characters.">
          {(c) => <input {...c} value={principal} disabled={busy} onChange={(e) => changePrincipal(e.target.value.trim())} placeholder="principal-…" className={inputClass + ' font-mono text-xs'} />}
        </Field>
        <div className="flex flex-wrap gap-2">
          <Button
            disabled={busy}
            disabledReason={!busy && !principalValid ? 'Enter a canonical principal ID first: principal- followed by 64 lowercase hex characters.' : undefined}
            onClick={() => { setLoadedPrincipal(''); setSelected([]); save.reset(); load.mutate(principal) }}
          >{load.isPending ? 'Loading…' : 'Load scopes'}</Button>
          {canonicalPrincipal.test(user?.sub ?? '') && <Button disabled={busy} onClick={() => changePrincipal(user!.sub)}>Use my principal</Button>}
        </div>
        {load.error && <Notice tone="denied" role="alert">{load.error.message}</Notice>}
        {loadedPrincipal !== '' && loadedPrincipal === principal && <div className="space-y-3">
          <p className="break-all text-sm">Editing manual grants for <Code>{loadedPrincipal}</Code>.</p>
          <p className="text-xs text-muted">Options come from deployed instance scopes. Add exact scopes for other configured capabilities.</p>
          {scopes.error && <Notice tone="warning" role="alert">Scope discovery unavailable: {scopes.error.message}. Existing scopes and explicit custom scopes remain available.</Notice>}
          <ScopeSelector available={available} selected={selected} disabled={busy} onChange={(values) => { setSelected(values); save.reset() }} />
          <div className="flex flex-wrap items-center gap-3">
            <Button variant="primary" onClick={() => save.mutate({ id: loadedPrincipal, values: [...selected] })} disabled={busy}>{save.isPending ? 'Saving…' : 'Save permissions'}</Button>
            {save.isSuccess && <p role="status" className="text-sm text-status-ok-fg">Manual grants saved.</p>}
          </div>
          {save.error && <Notice tone="denied" role="alert">{save.error.message}</Notice>}
        </div>}
      </Section>}
    </Tabs>
  </Page>
}
