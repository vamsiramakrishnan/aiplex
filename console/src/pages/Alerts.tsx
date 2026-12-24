import { Fragment, useState, type FormEvent } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  deleteAlertWebhook,
  listAlertEventTypes,
  listAlertWebhooks,
  putAlertWebhook,
  testAlertWebhook,
  type AlertDeliveryResult,
  type AlertFormat,
  type AlertWebhookRecord,
} from '../api/alerts'
import { describeApiError, isRevisionConflict, isRevisionRequired } from '../api/errors'
import { ErrorNotice, isForbidden } from '../components/Forbidden'
import { RevisionConflictNotice } from '../components/RevisionConflictNotice'
import { errorStatus } from '../api/roleBindings'
import { useToast } from '../components/Toast'
import {
  Badge, Button, Code, ConfirmAction, EmptyState, Field, LoadError, Loading, Notice, Page, PageHeader, Panel, Section, StatusBadge,
  Table, Td, Th, checkboxClass, inputClass, selectClass,
} from '../components/ui'
import { useAccess } from '../hooks/useAccess'

const EMPTY_FORM = {
  id: '',
  display_name: '',
  enabled: true,
  format: 'slack' as AlertFormat,
  url: '',
  signing_secret_ref: '',
  events: ['budget.threshold.80', 'budget.exhausted'] as string[],
  budget_ids: '',
  timeout_ms: '5000',
}

/** The origin and the start of the path: Slack and PagerDuty put the secret in the rest of the path. */
function shortUrl(raw: string): string {
  try {
    const u = new URL(raw)
    const first = u.pathname.split('/').filter(Boolean)[0]
    return `${u.host}${first ? '/' + first : ''}${u.pathname.length > 1 + (first?.length ?? 0) || u.search ? '/…' : ''}`
  } catch {
    return 'unknown'
  }
}

export default function Alerts() {
  const qc = useQueryClient()
  const toast = useToast()
  const access = useAccess()
  const [showForm, setShowForm] = useState(false)
  const [editing, setEditing] = useState<AlertWebhookRecord | null>(null)
  const [form, setForm] = useState(EMPTY_FORM)
  const [confirming, setConfirming] = useState<string | null>(null)
  const [lastTest, setLastTest] = useState<Record<string, AlertDeliveryResult>>({})

  const typesQuery = useQuery({ queryKey: ['alert-event-types'], queryFn: listAlertEventTypes, retry: false })
  const webhooksQuery = useQuery({ queryKey: ['alert-webhooks'], queryFn: listAlertWebhooks, retry: false })

  const saveMut = useMutation({
    mutationFn: () => {
      const id = (editing ? editing.id : form.id).trim().toLowerCase()
      const budgetIds = form.budget_ids.split(',').map((s) => s.trim()).filter(Boolean)
      return putAlertWebhook(
        id,
        {
          display_name: form.display_name.trim() || id,
          enabled: form.enabled,
          format: form.format,
          url: form.url.trim(),
          signing_secret_ref: form.signing_secret_ref.trim() || undefined,
          events: form.events,
          budget_ids: budgetIds.length ? budgetIds : undefined,
          timeout_ms: Number(form.timeout_ms) || 5000,
        },
        editing?.revision,
      )
    },
    onSuccess: (saved) => {
      qc.invalidateQueries({ queryKey: ['alert-webhooks'] })
      toast.success(`Webhook "${saved.id}" saved.`)
      setShowForm(false)
      setEditing(null)
      setForm(EMPTY_FORM)
    },
  })

  const delMut = useMutation({
    mutationFn: (rec: AlertWebhookRecord) => deleteAlertWebhook(rec.id, rec.revision),
    onSuccess: (_, rec) => {
      qc.invalidateQueries({ queryKey: ['alert-webhooks'] })
      setConfirming(null)
      toast.success(`Webhook "${rec.id}" deleted.`)
    },
  })

  const testMut = useMutation({
    mutationFn: (id: string) => testAlertWebhook(id),
    onSuccess: (res) => {
      setLastTest((prev) => ({ ...prev, [res.webhook_id]: res }))
    },
  })

  function toggleEvent(ev: string) {
    setForm((f) => ({
      ...f,
      events: f.events.includes(ev) ? f.events.filter((x) => x !== ev) : [...f.events, ev],
    }))
  }

  function openEdit(rec: AlertWebhookRecord) {
    setEditing(rec)
    setForm({
      id: rec.id,
      display_name: rec.spec.display_name,
      enabled: rec.spec.enabled,
      format: rec.spec.format,
      url: rec.spec.url,
      signing_secret_ref: rec.spec.signing_secret_ref ?? '',
      events: rec.spec.events,
      budget_ids: (rec.spec.budget_ids ?? []).join(', '),
      timeout_ms: String(rec.spec.timeout_ms ?? 5000),
    })
    setShowForm(true)
  }

  function handleSubmit(e: FormEvent) {
    e.preventDefault()
    saveMut.mutate()
  }

  // The server says which events exist. A selected event the server did not list
  // stays visible, so a save cannot change it unseen.
  const listed: { type: string; description?: string }[] =
    typesQuery.data?.event_types ?? typesQuery.data?.events.map((type) => ({ type })) ?? []
  const allEvents = [
    ...listed,
    ...form.events.filter((type) => !listed.some((ev) => ev.type === type)).map((type) => ({ type, description: undefined })),
  ]
  const webhooks = webhooksQuery.data ?? []

  return (
    <Page>
      <PageHeader
        title="Alerts"
        description="Webhooks that receive alerts about budgets, quota, policy denials, trust and approvals."
        actions={
          <Button variant="primary" disabledReason={access.reason('admin')} onClick={() => { setEditing(null); setForm(EMPTY_FORM); setShowForm(true) }}>Add webhook</Button>
        }
      />

      {showForm && (
        <Section title={editing ? `Edit webhook ${editing.id}` : 'New webhook'}>
          <Panel>
            <form onSubmit={handleSubmit} className="space-y-6">
              <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
                <Field label="Webhook ID" hint={editing ? 'The ID cannot change after the webhook is created.' : undefined}>
                  {(control) => (
                    <input {...control} required disabled={!!editing} value={form.id} onChange={(e) => setForm({ ...form, id: e.target.value })}
                      placeholder="finops-slack" className={inputClass + ' font-mono'} />
                  )}
                </Field>
                <Field label="Display name">
                  {(control) => (
                    <input {...control} required value={form.display_name} onChange={(e) => setForm({ ...form, display_name: e.target.value })}
                      placeholder="FinOps Slack alerts" className={inputClass} />
                  )}
                </Field>
                <Field label="Payload format">
                  {(control) => (
                    <select {...control} value={form.format} onChange={(e) => setForm({ ...form, format: e.target.value as AlertFormat })} className={selectClass}>
                      <option value="slack">Slack Incoming Webhook</option>
                      <option value="pagerduty">PagerDuty Events v2</option>
                      <option value="generic">Generic JSON</option>
                    </select>
                  )}
                </Field>
                <Field label="Endpoint URL" hint="HTTPS only.">
                  {(control) => (
                    <input {...control} type="url" required value={form.url} onChange={(e) => setForm({ ...form, url: e.target.value })}
                      placeholder="https://hooks.slack.com/services/…" className={inputClass + ' font-mono'} />
                  )}
                </Field>
                <Field label="Signing secret reference" hint="A reference to the secret, not the key itself. When set, each delivery is signed with HMAC-SHA256.">
                  {(control) => (
                    <input {...control} value={form.signing_secret_ref} onChange={(e) => setForm({ ...form, signing_secret_ref: e.target.value })}
                      placeholder="aiplex-alert-hmac-key" className={inputClass + ' font-mono'} />
                  )}
                </Field>
                <Field label="Budget IDs" hint="Comma-separated. Leave empty to receive alerts for every budget.">
                  {(control) => (
                    <input {...control} value={form.budget_ids} onChange={(e) => setForm({ ...form, budget_ids: e.target.value })}
                      placeholder="eng-monthly-usd" className={inputClass + ' font-mono'} />
                  )}
                </Field>
              </div>
              <fieldset className="space-y-2">
                <legend className="text-sm font-medium text-fg">Subscribed events</legend>
                {typesQuery.isLoading && <Loading label="Loading alert events" />}
                {typesQuery.isError && <LoadError what="alert events" error={typesQuery.error} onRetry={() => void typesQuery.refetch()} />}
                <div className="grid grid-cols-1 gap-2 md:grid-cols-2">
                  {allEvents.map((ev) => (
                    <label key={ev.type} className="flex items-start gap-2 text-fg">
                      <input type="checkbox" className={checkboxClass} aria-label={ev.type}
                        aria-describedby={ev.description ? `alert-event-${ev.type}` : undefined}
                        checked={form.events.includes(ev.type)} onChange={() => toggleEvent(ev.type)} />
                      <span>
                        <span className="block font-mono text-xs">{ev.type}</span>
                        {ev.description && <span id={`alert-event-${ev.type}`} className="block text-xs text-muted">{ev.description}</span>}
                      </span>
                    </label>
                  ))}
                </div>
              </fieldset>
              <label className="inline-flex items-center gap-2 text-sm text-fg">
                <input type="checkbox" className={checkboxClass} checked={form.enabled} onChange={(e) => setForm({ ...form, enabled: e.target.checked })} />
                Enabled
              </label>
              {saveMut.isError && ((editing && (isRevisionConflict(saveMut.error) || isRevisionRequired(saveMut.error))) ? (
                <RevisionConflictNotice
                  error={saveMut.error}
                  onReload={async () => {
                    saveMut.reset()
                    const res = await webhooksQuery.refetch()
                    const latest = res.data?.find((w) => w.id === editing.id)
                    if (latest) openEdit(latest)
                    else { setShowForm(false); setEditing(null) }
                  }}
                  resource={`webhook ${editing.id}`}
                />
              ) : (
                <Notice tone="denied" role="alert">{describeApiError(saveMut.error).summary}</Notice>
              ))}
              <div className="flex gap-2">
                <Button type="submit" variant="primary" disabled={saveMut.isPending}>{saveMut.isPending ? 'Saving…' : 'Save webhook'}</Button>
                <Button variant="secondary" onClick={() => setShowForm(false)}>Cancel</Button>
              </div>
            </form>
          </Panel>
        </Section>
      )}

      <Section title="Webhooks">
        {webhooksQuery.isError ? (
          isForbidden(webhooksQuery.error)
            ? <ErrorNotice error={webhooksQuery.error} need="operator" what="alert webhooks" />
            : <LoadError what="alert webhooks" error={webhooksQuery.error} onRetry={() => webhooksQuery.refetch()} />
        ) : !webhooksQuery.data ? (
          <Loading label="Loading alert webhooks" />
        ) : webhooks.length === 0 ? (
          <EmptyState>
            {access.isAdmin
              ? 'No alert webhooks yet. Add a Slack, PagerDuty or generic HTTPS endpoint.'
              : 'No alert webhooks yet. An administrator can add one.'}
          </EmptyState>
        ) : (
          <>
          {testMut.isError && <Notice tone="denied" role="alert">{describeApiError(testMut.error).summary}</Notice>}
          <Table caption="Alert webhooks">
            <thead>
              <tr>
                <Th>Name</Th>
                <Th>Format</Th>
                <Th>Status</Th>
                <Th>Endpoint</Th>
                <Th>Events</Th>
                <Th><span className="sr-only">Actions</span></Th>
              </tr>
            </thead>
            <tbody>
              {webhooks.map((rec) => {
                const ping = lastTest[rec.id]
                const isConfirming = confirming === rec.id
                const conflict = isConfirming && delMut.isError && (isRevisionConflict(delMut.error) || isRevisionRequired(delMut.error) || errorStatus(delMut.error) === 404)
                return (
                  <Fragment key={rec.id}>
                  <tr className="align-top">
                    <Td>
                      <p className="font-medium">{rec.spec.display_name}</p>
                      <Code>{rec.id}</Code>
                      {ping && (
                        <p className="mt-1 flex flex-wrap items-center gap-1.5 text-xs text-muted">
                          <StatusBadge status={ping.delivered ? 'delivered' : 'failed'} tone={ping.delivered ? 'ok' : 'denied'} />
                          {ping.delivered
                            ? `Last test: HTTP ${ping.status_code} in ${ping.duration_ms} ms`
                            : `Last test failed: ${ping.error || (ping.status_code ? `HTTP ${ping.status_code}` : 'no response')}`}
                        </p>
                      )}
                    </Td>
                    <Td><Badge>{rec.spec.format}</Badge></Td>
                    <Td>{rec.spec.enabled ? <StatusBadge status="enabled" /> : <StatusBadge status="paused" />}</Td>
                    <Td><Code title={access.isAdmin ? rec.spec.url : undefined}>{shortUrl(rec.spec.url)}</Code></Td>
                    <Td>
                      <div className="flex flex-wrap gap-1">
                        {rec.spec.events.map((ev) => <Code key={ev}>{ev}</Code>)}
                      </div>
                    </Td>
                    <Td>
                      <div className="flex gap-2 whitespace-nowrap">
                        <Button size="sm" variant="secondary" aria-label={`Send test ping to ${rec.id}`} disabledReason={access.reason('admin')} onClick={() => testMut.mutate(rec.id)} disabled={testMut.isPending && testMut.variables === rec.id}>Send test ping</Button>
                        <Button size="sm" variant="secondary" aria-label={`Edit webhook ${rec.id}`} disabledReason={access.reason('admin')} onClick={() => openEdit(rec)}>Edit</Button>
                        <Button size="sm" variant="danger" aria-label={`Delete webhook ${rec.id}`} disabledReason={access.reason('admin')} onClick={() => { delMut.reset(); setConfirming(rec.id) }}>Delete</Button>
                      </div>
                    </Td>
                  </tr>
                  {isConfirming && (conflict ? (
                    <tr>
                      <Td colSpan={6} className="bg-surface">
                        {errorStatus(delMut.error) === 404 ? (
                          <Notice tone="denied" role="alert">
                            <p>This webhook no longer exists. Nothing was deleted.</p>
                            <div className="mt-2"><Button size="sm" variant="secondary" onClick={() => { setConfirming(null); delMut.reset(); void webhooksQuery.refetch() }}>Reload latest version</Button></div>
                          </Notice>
                        ) : (
                          <RevisionConflictNotice
                            error={delMut.error}
                            onReload={() => { setConfirming(null); delMut.reset(); void webhooksQuery.refetch() }}
                            resource={`webhook ${rec.id}`}
                          />
                        )}
                      </Td>
                    </tr>
                  ) : (
                    <ConfirmAction
                      colSpan={6}
                      message={<>Delete alert webhook <strong>{rec.id}</strong>? Alerts stop going to this endpoint.</>}
                      pending={delMut.isPending}
                      pendingLabel="Deleting…"
                      error={delMut.isError ? `Could not delete: ${describeApiError(delMut.error).summary}` : undefined}
                      onConfirm={() => delMut.mutate(rec)}
                      onCancel={() => { setConfirming(null); delMut.reset() }}
                    />
                  ))}
                  </Fragment>
                )
              })}
            </tbody>
          </Table>
          </>
        )}
      </Section>
    </Page>
  )
}
