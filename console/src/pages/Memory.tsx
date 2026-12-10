import { useMemo, useState, type FormEvent } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { describeApiError } from '../api/errors'
import {
  createMemoryNamespace,
  deleteMemoryEntry,
  deleteMemoryNamespace,
  listMemoryEntries,
  listMemoryNamespaces,
  putMemoryEntry,
  searchMemoryNamespace,
  updateMemoryNamespaceShares,
  type ListMemoryNamespacesFilter,
  type MemoryNamespace,
  type MemorySearchHit,
  type MemoryShareGrant,
  type MemoryVisibility,
} from '../api/memory'
import ShortId from '../components/ShortId'
import { useToast } from '../components/Toast'
import {
  Button,
  Code,
  ConfirmAction,
  DescriptionList,
  EmptyState,
  Field,
  FilterBar,
  Loading,
  Notice,
  Page,
  PageHeader,
  Panel,
  ReloadButton,
  Section,
  StatusBadge,
  Table,
  Tabs,
  Td,
  Th,
  Time,
  inputClass,
  selectClass,
  textareaClass,
  type TabItem,
  type Tone,
} from '../components/ui'

type WorkspaceTab = 'entries' | 'search' | 'sharing'

const WORKSPACE_TABS: readonly TabItem<WorkspaceTab>[] = [
  { id: 'entries', label: 'Entries' },
  { id: 'search', label: 'Search' },
  { id: 'sharing', label: 'Sharing' },
]

function visibilityTone(v: string): Tone {
  if (v === 'tenant') return 'ok'
  if (v === 'shared') return 'warning'
  return 'unknown'
}

function parseTagPairs(raw: string): Record<string, string> | undefined {
  const trimmed = raw.trim()
  if (!trimmed) return undefined
  const out: Record<string, string> = {}
  for (const part of trimmed.split(',')) {
    const seg = part.trim()
    if (!seg) continue
    const idx = seg.indexOf('=')
    if (idx <= 0 || idx === seg.length - 1) {
      throw new Error(`Invalid tag "${seg}": expected key=value`)
    }
    out[seg.slice(0, idx).trim()] = seg.slice(idx + 1).trim()
  }
  return Object.keys(out).length ? out : undefined
}

function formatGrantsLines(grants?: readonly MemoryShareGrant[]): string {
  if (!grants?.length) return ''
  return grants.map((g) => `${g.subject_kind}:${g.subject}=${g.verbs.join(',')}`).join('\n')
}

function parseGrantsLines(text: string): MemoryShareGrant[] {
  const out: MemoryShareGrant[] = []
  for (const rawLine of text.split('\n')) {
    const line = rawLine.trim()
    if (!line) continue
    const eq = line.indexOf('=')
    const colon = line.indexOf(':')
    if (colon <= 0 || eq <= colon + 1) {
      throw new Error(`Invalid grant "${line}": use kind:subject=verb1,verb2`)
    }
    const subject_kind = line.slice(0, colon).trim()
    const subject = line.slice(colon + 1, eq).trim()
    const verbs = line.slice(eq + 1).split(',').map((v) => v.trim()).filter(Boolean)
    if (!subject_kind || !subject || verbs.length === 0) {
      throw new Error(`Invalid grant "${line}": use kind:subject=verb1,verb2`)
    }
    out.push({ subject_kind, subject, verbs })
  }
  return out
}

export default function Memory() {
  const qc = useQueryClient()
  const toast = useToast()

  const [filter, setFilter] = useState<ListMemoryNamespacesFilter>({ visibility: '', q: '' })
  const [applied, setApplied] = useState<ListMemoryNamespacesFilter>({ visibility: '', q: '' })
  const [selectedId, setSelectedId] = useState<string>('')
  const [tab, setTab] = useState<WorkspaceTab>('entries')
  const [showCreate, setShowCreate] = useState(false)
  const [confirmDeleteNs, setConfirmDeleteNs] = useState(false)

  // Create namespace form state
  const [newId, setNewId] = useState('')
  const [newName, setNewName] = useState('')
  const [newVisibility, setNewVisibility] = useState<MemoryVisibility>('private')
  const [newMaxEntries, setNewMaxEntries] = useState('')
  const [newMaxTTL, setNewMaxTTL] = useState('')
  const [createError, setCreateError] = useState<string | null>(null)

  // Entries tab state
  const [prefix, setPrefix] = useState('')
  const [entryKey, setEntryKey] = useState('')
  const [entryText, setEntryText] = useState('')
  const [entryTags, setEntryTags] = useState('')
  const [entryTTL, setEntryTTL] = useState('')
  const [entryError, setEntryError] = useState<string | null>(null)
  const [deleteEntryKey, setDeleteEntryKey] = useState<string | null>(null)

  // Search tab state
  const [searchQuery, setSearchQuery] = useState('')
  const [searchLimit, setSearchLimit] = useState('10')
  const [searchTags, setSearchTags] = useState('')
  const [searchHits, setSearchHits] = useState<MemorySearchHit[] | null>(null)
  const [searchError, setSearchError] = useState<string | null>(null)

  // Sharing tab state
  const [shareVisibility, setShareVisibility] = useState<MemoryVisibility | null>(null)
  const [shareGrantsText, setShareGrantsText] = useState<string | null>(null)
  const [shareError, setShareError] = useState<string | null>(null)

  const nsQuery = useQuery({
    queryKey: ['memory', 'namespaces', applied],
    queryFn: () => listMemoryNamespaces(applied),
    retry: false,
  })

  const namespaces = useMemo(() => nsQuery.data ?? [], [nsQuery.data])
  const selected: MemoryNamespace | null = useMemo(
    () => namespaces.find((n) => n.id === selectedId) ?? namespaces[0] ?? null,
    [namespaces, selectedId],
  )

  const entriesQuery = useQuery({
    queryKey: ['memory', 'entries', selected?.id, prefix],
    enabled: !!selected && tab === 'entries',
    queryFn: () => listMemoryEntries(selected!.id, { prefix: prefix || undefined }),
    retry: false,
  })

  const createMutation = useMutation({
    mutationFn: createMemoryNamespace,
    onSuccess: (ns) => {
      setCreateError(null)
      setShowCreate(false)
      setNewId('')
      setNewName('')
      setSelectedId(ns.id)
      toast.success(`Created namespace ${ns.id}.`)
      void qc.invalidateQueries({ queryKey: ['memory', 'namespaces'] })
    },
    onError: (err) => setCreateError(describeApiError(err, { action: 'create memory namespace' }).summary),
  })

  const deleteNsMutation = useMutation({
    mutationFn: (ns: MemoryNamespace) => deleteMemoryNamespace(ns.id, ns.revision),
    onSuccess: (_void, ns) => {
      setConfirmDeleteNs(false)
      if (selectedId === ns.id) setSelectedId('')
      toast.success(`Deleted namespace ${ns.id}.`)
      void qc.invalidateQueries({ queryKey: ['memory', 'namespaces'] })
    },
    onError: (err) => toast.error(describeApiError(err, { action: 'delete memory namespace' }).summary),
  })

  const putEntryMutation = useMutation({
    mutationFn: (vars: { ns: string; key: string; text: string; tags?: Record<string, string>; ttl?: number }) =>
      putMemoryEntry(vars.ns, vars.key, {
        text: vars.text,
        tags: vars.tags,
        ttl_seconds: vars.ttl,
      }),
    onSuccess: (entry) => {
      setEntryError(null)
      setEntryKey('')
      setEntryText('')
      setEntryTags('')
      setEntryTTL('')
      toast.success(`Saved memory entry ${entry.key}.`)
      void qc.invalidateQueries({ queryKey: ['memory', 'entries', entry.namespace] })
    },
    onError: (err) => setEntryError(describeApiError(err, { action: 'write memory entry' }).summary),
  })

  const deleteEntryMutation = useMutation({
    mutationFn: (vars: { ns: string; key: string; revision: number | bigint }) =>
      deleteMemoryEntry(vars.ns, vars.key, vars.revision),
    onSuccess: (_void, vars) => {
      setDeleteEntryKey(null)
      toast.success(`Deleted memory entry ${vars.key}.`)
      void qc.invalidateQueries({ queryKey: ['memory', 'entries', vars.ns] })
    },
    onError: (err) => setEntryError(describeApiError(err, { action: 'delete memory entry' }).summary),
  })

  const searchMutation = useMutation({
    mutationFn: (vars: { ns: string; query: string; tags?: Record<string, string>; limit?: number }) =>
      searchMemoryNamespace(vars.ns, { query: vars.query, tags: vars.tags, limit: vars.limit }),
    onSuccess: (hits) => {
      setSearchError(null)
      setSearchHits(hits)
    },
    onError: (err) => setSearchError(describeApiError(err, { action: 'search memory' }).summary),
  })

  const shareMutation = useMutation({
    mutationFn: (vars: { ns: MemoryNamespace; visibility: MemoryVisibility; grants: MemoryShareGrant[] }) =>
      updateMemoryNamespaceShares(vars.ns.id, vars.ns.revision, {
        visibility: vars.visibility,
        grants: vars.grants,
      }),
    onSuccess: (updated) => {
      setShareError(null)
      setShareVisibility(null)
      setShareGrantsText(null)
      toast.success(`Updated sharing on ${updated.id}.`)
      void qc.invalidateQueries({ queryKey: ['memory', 'namespaces'] })
    },
    onError: (err) => setShareError(describeApiError(err, { action: 'update namespace shares' }).summary),
  })

  function handleCreateNamespace(e: FormEvent) {
    e.preventDefault()
    setCreateError(null)
    const maxEntriesNum = newMaxEntries.trim() ? Number(newMaxEntries.trim()) : undefined
    const maxTTLNum = newMaxTTL.trim() ? Number(newMaxTTL.trim()) : undefined
    createMutation.mutate({
      id: newId.trim(),
      display_name: newName.trim() || undefined,
      visibility: newVisibility,
      max_entries: maxEntriesNum,
      max_ttl_seconds: maxTTLNum,
    })
  }

  function handlePutEntry(e: FormEvent) {
    e.preventDefault()
    if (!selected) return
    setEntryError(null)
    try {
      const tags = parseTagPairs(entryTags)
      const ttl = entryTTL.trim() ? Number(entryTTL.trim()) : undefined
      putEntryMutation.mutate({
        ns: selected.id,
        key: entryKey.trim(),
        text: entryText,
        tags,
        ttl,
      })
    } catch (err) {
      setEntryError((err as Error).message)
    }
  }

  function handleSearch(e: FormEvent) {
    e.preventDefault()
    if (!selected) return
    setSearchError(null)
    try {
      const tags = parseTagPairs(searchTags)
      const limit = searchLimit.trim() ? Number(searchLimit.trim()) : undefined
      searchMutation.mutate({
        ns: selected.id,
        query: searchQuery.trim(),
        tags,
        limit,
      })
    } catch (err) {
      setSearchError((err as Error).message)
    }
  }

  function handleSaveShares(e: FormEvent) {
    e.preventDefault()
    if (!selected) return
    setShareError(null)
    try {
      const vis = shareVisibility ?? (selected.visibility as MemoryVisibility)
      const grants = parseGrantsLines(shareGrantsText ?? formatGrantsLines(selected.grants))
      shareMutation.mutate({ ns: selected, visibility: vis, grants })
    } catch (err) {
      setShareError((err as Error).message)
    }
  }

  return (
    <Page>
      <PageHeader
        title="Memory"
        description="ACL-governed durable MemPlex namespaces with pre-write secret hooks, bounded quotas, TTLs, and hybrid search."
        actions={
          <>
            <ReloadButton onClick={() => void nsQuery.refetch()} fetching={nsQuery.isFetching} />
            <Button variant="primary" onClick={() => setShowCreate((v) => !v)}>
              {showCreate ? 'Close form' : 'Create namespace'}
            </Button>
          </>
        }
      />

      {showCreate && (
        <Section title="Create namespace">
          <Panel className="space-y-4">
            {createError && <Notice tone="denied" role="alert">{createError}</Notice>}
            <form onSubmit={handleCreateNamespace} className="space-y-4">
              <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
                <Field label="Namespace ID">
                  {(c) => (
                    <input
                      {...c}
                      required
                      type="text"
                      className={inputClass}
                      placeholder="e.g. team-notes"
                      value={newId}
                      onChange={(e) => setNewId(e.target.value)}
                    />
                  )}
                </Field>
                <Field label="Display name">
                  {(c) => (
                    <input
                      {...c}
                      type="text"
                      className={inputClass}
                      placeholder="e.g. Team Notes"
                      value={newName}
                      onChange={(e) => setNewName(e.target.value)}
                    />
                  )}
                </Field>
                <Field label="Visibility">
                  {(c) => (
                    <select
                      {...c}
                      className={selectClass}
                      value={newVisibility}
                      onChange={(e) => setNewVisibility(e.target.value as MemoryVisibility)}
                    >
                      <option value="private">private</option>
                      <option value="shared">shared</option>
                      <option value="tenant">tenant</option>
                    </select>
                  )}
                </Field>
                <Field label="Max entries" hint="Optional quota cap.">
                  {(c) => (
                    <input
                      {...c}
                      type="number"
                      min={1}
                      className={inputClass}
                      value={newMaxEntries}
                      onChange={(e) => setNewMaxEntries(e.target.value)}
                    />
                  )}
                </Field>
                <Field label="Max TTL seconds" hint="Optional maximum entry lifetime.">
                  {(c) => (
                    <input
                      {...c}
                      type="number"
                      min={1}
                      className={inputClass}
                      value={newMaxTTL}
                      onChange={(e) => setNewMaxTTL(e.target.value)}
                    />
                  )}
                </Field>
              </div>
              <Button type="submit" variant="primary" disabled={createMutation.isPending}>
                {createMutation.isPending ? 'Creating…' : 'Create namespace'}
              </Button>
            </form>
          </Panel>
        </Section>
      )}

      <FilterBar
        label="Namespace filters"
        onApply={() => setApplied({ ...filter })}
        onReset={() => {
          const empty: ListMemoryNamespacesFilter = { visibility: '', q: '' }
          setFilter(empty)
          setApplied(empty)
        }}
      >
        <Field label="Visibility">
          {(c) => (
            <select
              {...c}
              className={selectClass}
              value={filter.visibility ?? ''}
              onChange={(e) => setFilter((f) => ({ ...f, visibility: e.target.value as MemoryVisibility | '' }))}
            >
              <option value="">Any visibility</option>
              <option value="private">private</option>
              <option value="shared">shared</option>
              <option value="tenant">tenant</option>
            </select>
          )}
        </Field>
        <Field label="Search namespaces">
          {(c) => (
            <input
              {...c}
              type="search"
              className={inputClass}
              placeholder="ID, display name, or description…"
              value={filter.q ?? ''}
              onChange={(e) => setFilter((f) => ({ ...f, q: e.target.value }))}
            />
          )}
        </Field>
      </FilterBar>

      <Section title="Memory namespaces">
        {nsQuery.isError ? (
          <Notice tone="denied" role="alert">
            Could not load memory namespaces: {describeApiError(nsQuery.error, { action: 'list memory namespaces' }).summary}
          </Notice>
        ) : !nsQuery.data ? (
          <Loading label="Loading memory namespaces" />
        ) : namespaces.length === 0 ? (
          <EmptyState>No MemPlex namespaces match the current filter.</EmptyState>
        ) : (
          <Table caption="Memory namespaces">
            <thead>
              <tr>
                <Th>ID</Th>
                <Th>Visibility</Th>
                <Th>Max entries</Th>
                <Th>Max TTL</Th>
                <Th>Hooks</Th>
                <Th align="right">Actions</Th>
              </tr>
            </thead>
            <tbody>
              {namespaces.map((ns) => (
                <tr key={ns.id}>
                  <Td mono>{ns.id}</Td>
                  <Td><StatusBadge status={ns.visibility} tone={visibilityTone(ns.visibility)} /></Td>
                  <Td numeric mono>{ns.max_entries ?? '—'}</Td>
                  <Td numeric mono>{ns.max_ttl_seconds ? `${ns.max_ttl_seconds}s` : '—'}</Td>
                  <Td>{ns.enable_hooks === undefined || ns.enable_hooks === null ? 'unknown' : ns.enable_hooks ? 'enabled' : 'off'}</Td>
                  <Td align="right">
                    <Button
                      size="sm"
                      variant={selected?.id === ns.id ? 'primary' : 'secondary'}
                      onClick={() => {
                        setSelectedId(ns.id)
                        setConfirmDeleteNs(false)
                        setSearchHits(null)
                        setShareVisibility(null)
                        setShareGrantsText(null)
                        setShareError(null)
                      }}
                    >
                      Open
                    </Button>
                  </Td>
                </tr>
              ))}
            </tbody>
          </Table>
        )}
      </Section>

      {selected && (
        <Section title={`Namespace ${selected.id}`}>
          <Panel className="space-y-4">
            <div className="flex flex-wrap items-center justify-between gap-3">
              <div className="flex flex-wrap items-center gap-2">
                <StatusBadge status={selected.visibility} tone={visibilityTone(selected.visibility)} />
                <Code>{selected.id}</Code>
              </div>
              {!confirmDeleteNs && (
                <Button size="sm" variant="danger" onClick={() => setConfirmDeleteNs(true)}>
                  Delete namespace
                </Button>
              )}
            </div>

            {confirmDeleteNs && (
              <ConfirmAction
                message={<>Delete namespace <Code>{selected.id}</Code> and all stored entries?</>}
                confirmLabel="Confirm delete"
                pending={deleteNsMutation.isPending}
                onConfirm={() => deleteNsMutation.mutate(selected)}
                onCancel={() => setConfirmDeleteNs(false)}
              />
            )}

            <DescriptionList
              items={[
                { term: 'Display name', detail: selected.display_name || '—' },
                { term: 'Description', detail: selected.description || '—' },
                { term: 'Owner principal', detail: selected.owner?.principal_id ? <Code>{selected.owner.principal_id}</Code> : '—' },
                { term: 'Owner group', detail: selected.owner?.group ? <Code>{selected.owner.group}</Code> : '—' },
                { term: 'Revision', detail: <Code>{String(selected.revision)}</Code> },
                { term: 'Pre-write hooks', detail: selected.enable_hooks === undefined || selected.enable_hooks === null ? 'unknown' : selected.enable_hooks ? 'enabled' : 'disabled' },
              ]}
            />

            <Tabs
              label="Namespace workspace"
              items={WORKSPACE_TABS}
              value={tab}
              onChange={(next) => setTab(next)}
            >
              {tab === 'entries' && (
                <div className="space-y-6">
                  {entryError && <Notice tone="denied" role="alert">{entryError}</Notice>}
                  <form onSubmit={handlePutEntry} className="space-y-3 rounded-md border border-line bg-surface p-4">
                    <div className="grid gap-4 sm:grid-cols-3">
                      <Field label="Entry key">
                        {(c) => (
                          <input
                            {...c}
                            required
                            type="text"
                            className={inputClass}
                            placeholder="e.g. runbook/deploy"
                            value={entryKey}
                            onChange={(e) => setEntryKey(e.target.value)}
                          />
                        )}
                      </Field>
                      <Field label="Tags" hint="Optional key=value, comma-separated.">
                        {(c) => (
                          <input
                            {...c}
                            type="text"
                            className={inputClass}
                            placeholder="e.g. env=prod"
                            value={entryTags}
                            onChange={(e) => setEntryTags(e.target.value)}
                          />
                        )}
                      </Field>
                      <Field label="TTL seconds" hint="Optional expiration override.">
                        {(c) => (
                          <input
                            {...c}
                            type="number"
                            min={1}
                            className={inputClass}
                            value={entryTTL}
                            onChange={(e) => setEntryTTL(e.target.value)}
                          />
                        )}
                      </Field>
                    </div>
                    <Field label="Content">
                      {(c) => (
                        <textarea
                          {...c}
                          required
                          rows={3}
                          className={textareaClass}
                          placeholder="Plaintext memory content (inspected by secret/PII hooks)…"
                          value={entryText}
                          onChange={(e) => setEntryText(e.target.value)}
                        />
                      )}
                    </Field>
                    <Button type="submit" variant="primary" disabled={putEntryMutation.isPending}>
                      {putEntryMutation.isPending ? 'Saving…' : 'Put entry'}
                    </Button>
                  </form>

                  <div className="flex flex-wrap items-end gap-3">
                    <Field label="Filter by key prefix">
                      {(c) => (
                        <input
                          {...c}
                          type="search"
                          className={inputClass}
                          placeholder="e.g. runbook/"
                          value={prefix}
                          onChange={(e) => setPrefix(e.target.value)}
                        />
                      )}
                    </Field>
                    <ReloadButton onClick={() => void entriesQuery.refetch()} fetching={entriesQuery.isFetching} />
                  </div>

                  {entriesQuery.isError ? (
                    <Notice tone="denied" role="alert">
                      Could not load entries: {describeApiError(entriesQuery.error, { action: 'list entries' }).summary}
                    </Notice>
                  ) : !entriesQuery.data ? (
                    <Loading label="Loading memory entries" />
                  ) : entriesQuery.data.entries.length === 0 ? (
                    <EmptyState>No live entries in this namespace.</EmptyState>
                  ) : (
                    <Table caption="Memory entries">
                      <thead>
                        <tr>
                          <Th>Key</Th>
                          <Th>Content</Th>
                          <Th>Updated</Th>
                          <Th>Expires</Th>
                          <Th align="right">Actions</Th>
                        </tr>
                      </thead>
                      <tbody>
                        {entriesQuery.data.entries.map((entry) => (
                          <tr key={entry.key}>
                            <Td mono wrap>{entry.key}</Td>
                            <Td>{entry.text || (entry.value !== undefined ? JSON.stringify(entry.value) : '—')}</Td>
                            <Td><Time value={entry.updated_at} /></Td>
                            <Td><Time value={entry.expires_at} /></Td>
                            <Td align="right">
                              {deleteEntryKey === entry.key ? (
                                <ConfirmAction
                                  message={<>Delete entry <Code>{entry.key}</Code>?</>}
                                  pending={deleteEntryMutation.isPending}
                                  onConfirm={() =>
                                    deleteEntryMutation.mutate({
                                      ns: selected.id,
                                      key: entry.key,
                                      revision: entry.revision,
                                    })
                                  }
                                  onCancel={() => setDeleteEntryKey(null)}
                                />
                              ) : (
                                <Button size="sm" variant="danger" onClick={() => setDeleteEntryKey(entry.key)}>
                                  Delete
                                </Button>
                              )}
                            </Td>
                          </tr>
                        ))}
                      </tbody>
                    </Table>
                  )}
                </div>
              )}

              {tab === 'search' && (
                <div className="space-y-4">
                  {searchError && <Notice tone="denied" role="alert">{searchError}</Notice>}
                  <form onSubmit={handleSearch} className="grid gap-4 sm:grid-cols-3">
                    <Field label="Search query">
                      {(c) => (
                        <input
                          {...c}
                          required
                          type="search"
                          className={inputClass}
                          placeholder="e.g. canary ring"
                          value={searchQuery}
                          onChange={(e) => setSearchQuery(e.target.value)}
                        />
                      )}
                    </Field>
                    <Field label="Tags" hint="Optional key=value filter.">
                      {(c) => (
                        <input
                          {...c}
                          type="text"
                          className={inputClass}
                          value={searchTags}
                          onChange={(e) => setSearchTags(e.target.value)}
                        />
                      )}
                    </Field>
                    <Field label="Limit">
                      {(c) => (
                        <input
                          {...c}
                          type="number"
                          min={1}
                          max={50}
                          className={inputClass}
                          value={searchLimit}
                          onChange={(e) => setSearchLimit(e.target.value)}
                        />
                      )}
                    </Field>
                    <div>
                      <Button type="submit" variant="primary" disabled={searchMutation.isPending}>
                        {searchMutation.isPending ? 'Searching…' : 'Run search'}
                      </Button>
                    </div>
                  </form>

                  {searchHits !== null && (
                    searchHits.length === 0 ? (
                      <EmptyState>No memory entries matched your search.</EmptyState>
                    ) : (
                      <Table caption="Memory search results">
                        <thead>
                          <tr>
                            <Th>Score</Th>
                            <Th>Key</Th>
                            <Th>Content</Th>
                            <Th>Updated</Th>
                          </tr>
                        </thead>
                        <tbody>
                          {searchHits.map((hit) => (
                            <tr key={hit.entry.key}>
                              <Td numeric mono>{hit.score.toFixed(3)}</Td>
                              <Td mono wrap>{hit.entry.key}</Td>
                              <Td>{hit.entry.text || '—'}</Td>
                              <Td><Time value={hit.entry.updated_at} /></Td>
                            </tr>
                          ))}
                        </tbody>
                      </Table>
                    )
                  )}
                </div>
              )}

              {tab === 'sharing' && (
                <form onSubmit={handleSaveShares} className="space-y-4">
                  {shareError && <Notice tone="denied" role="alert">{shareError}</Notice>}
                  <Field label="Visibility">
                    {(c) => (
                      <select
                        {...c}
                        className={selectClass}
                        value={shareVisibility ?? selected.visibility}
                        onChange={(e) => setShareVisibility(e.target.value as MemoryVisibility)}
                      >
                        <option value="private">private (owner only)</option>
                        <option value="shared">shared (explicit grants)</option>
                        <option value="tenant">tenant (all tenant callers)</option>
                      </select>
                    )}
                  </Field>
                  <Field label="Share grants" hint="One grant per line: kind:subject=verb1,verb2 (e.g. group:eng=read,use or principal:bob@acme.test=read,use,manage).">
                    {(c) => (
                      <textarea
                        {...c}
                        rows={4}
                        className={textareaClass}
                        value={shareGrantsText ?? formatGrantsLines(selected.grants)}
                        onChange={(e) => setShareGrantsText(e.target.value)}
                      />
                    )}
                  </Field>
                  <div className="flex flex-wrap items-center gap-3">
                    <Button type="submit" variant="primary" disabled={shareMutation.isPending}>
                      {shareMutation.isPending ? 'Saving…' : 'Save shares'}
                    </Button>
                    <span className="text-xs text-muted">Uses optimistic revision <ShortId value={String(selected.revision)} />.</span>
                  </div>
                </form>
              )}
            </Tabs>
          </Panel>
        </Section>
      )}
    </Page>
  )
}
