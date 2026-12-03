import { useState, type FormEvent } from 'react'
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
import { ErrorNotice } from '../components/Forbidden'
import { useToast } from '../components/Toast'
import {
  Badge, Button, Code, EmptyState, Field, Loading, Page, PageHeader, Panel, Section, StatusBadge,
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

export default function Alerts() {
  const qc = useQueryClient()
  const toast = useToast()
  const access = useAccess()
  const [showForm, setShowForm] = useState(false)
  const [editing, setEditing] = useState<AlertWebhookRecord | null>(null)
  const [form, setForm] = useState(EMPTY_FORM)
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
    onError: (err) => toast.error(err instanceof Error ? err.message : 'Failed to save alert webhook.'),
  })

  const delMut = useMutation({
    mutationFn: (rec: AlertWebhookRecord) => deleteAlertWebhook(rec.id, rec.revision),
    onSuccess: (_, rec) => {
      qc.invalidateQueries({ queryKey: ['alert-webhooks'] })
      toast.success(`Webhook "${rec.id}" deleted.`)
    },
    onError: (err) => toast.error(err instanceof Error ? err.message : 'Failed to delete webhook.'),
  })

  const testMut = useMutation({
    mutationFn: (id: string) => testAlertWebhook(id),
    onSuccess: (res) => {
      setLastTest((prev) => ({ ...prev, [res.webhook_id]: res }))
      if (res.delivered) {
        toast.success(`Test alert delivered (${res.status_code} in ${res.duration_ms} ms).`)
      } else {
        toast.error(`Test delivery returned ${res.status_code || 'error'}.`)
      }
    },
    onError: (err) => toast.error(err instanceof Error ? err.message : 'Test delivery failed.'),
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

  const allEvents = typesQuery.data?.events ?? [
    'budget.threshold.50',
    'budget.threshold.80',
    'budget.threshold.100',
    'budget.exhausted',
    'quota.unknown_exposure',
    'policy.denial',
  ]
  const webhooks = webhooksQuery.data ?? []

  return (
    <Page>
      <PageHeader
        title="Proactive alerts"
        description="Webhook notifications to Slack, PagerDuty or a generic HTTPS receiver when QuotaPlex budgets cross thresholds or unknown exposure ages."
        actions={access.isAdmin && (
          <Button variant="primary" onClick={() => { setEditing(null); setForm(EMPTY_FORM); setShowForm(true) }}>Add webhook</Button>
        )}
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
                <div className="flex flex-wrap gap-x-6 gap-y-2">
                  {allEvents.map((ev) => (
                    <label key={ev} className="inline-flex items-center gap-2 font-mono text-xs text-fg">
                      <input type="checkbox" className={checkboxClass} checked={form.events.includes(ev)} onChange={() => toggleEvent(ev)} />
                      {ev}
                    </label>
                  ))}
                </div>
              </fieldset>
              <label className="inline-flex items-center gap-2 text-sm text-fg">
                <input type="checkbox" className={checkboxClass} checked={form.enabled} onChange={(e) => setForm({ ...form, enabled: e.target.checked })} />
                Enabled
              </label>
              <div className="flex justify-end gap-2">
                <Button variant="secondary" onClick={() => setShowForm(false)}>Cancel</Button>
                <Button type="submit" variant="primary" disabled={saveMut.isPending}>{saveMut.isPending ? 'Saving…' : 'Save webhook'}</Button>
              </div>
            </form>
          </Panel>
        </Section>
      )}

      <Section title="Webhooks">
        {webhooksQuery.isError && <ErrorNotice error={webhooksQuery.error} need="operator" what="alert webhooks" onRetry={() => webhooksQuery.refetch()} />}
        {webhooksQuery.isLoading ? (
          <Loading label="Loading alert webhooks" />
        ) : webhooks.length === 0 ? (
          <EmptyState>
            {access.isAdmin
              ? 'No alert webhooks yet. Add a Slack, PagerDuty or generic HTTPS endpoint to be told when budgets approach exhaustion.'
              : 'No alert webhooks yet. An administrator can add one.'}
          </EmptyState>
        ) : (
          <Table caption="Alert webhooks">
            <thead>
              <tr>
                <Th>Name</Th>
                <Th>Format</Th>
                <Th>Status</Th>
                <Th>Endpoint</Th>
                <Th>Events</Th>
                {access.isAdmin && <Th><span className="sr-only">Actions</span></Th>}
              </tr>
            </thead>
            <tbody>
              {webhooks.map((rec) => {
                const ping = lastTest[rec.id]
                return (
                  <tr key={rec.id} className="align-top">
                    <Td>
                      <p className="font-medium">{rec.spec.display_name}</p>
                      <Code>{rec.id}</Code>
                      {ping && (
                        <p className={`mt-1 text-xs ${ping.delivered ? 'text-status-ok-fg' : 'text-status-denied-fg'}`}>
                          Last test ping: HTTP {ping.status_code || 'err'} ({ping.duration_ms} ms){ping.error ? ` — ${ping.error}` : ''}
                        </p>
                      )}
                    </Td>
                    <Td><Badge>{rec.spec.format}</Badge></Td>
                    <Td>{rec.spec.enabled ? <StatusBadge status="Enabled" tone="ok" /> : <Badge>Paused</Badge>}</Td>
                    <Td className="max-w-64 break-all"><Code>{rec.spec.url}</Code></Td>
                    <Td>
                      <div className="flex flex-wrap gap-1">
                        {rec.spec.events.map((ev) => <Code key={ev}>{ev}</Code>)}
                      </div>
                    </Td>
                    {access.isAdmin && (
                      <Td>
                        <div className="flex justify-end gap-2 whitespace-nowrap">
                          <Button size="sm" variant="secondary" onClick={() => testMut.mutate(rec.id)} disabled={testMut.isPending}>Send test ping</Button>
                          <Button size="sm" variant="ghost" aria-label={`Edit webhook ${rec.id}`} onClick={() => openEdit(rec)}>Edit</Button>
                          <Button size="sm" variant="danger" aria-label={`Delete webhook ${rec.id}`} onClick={() => delMut.mutate(rec)}>Delete</Button>
                        </div>
                      </Td>
                    )}
                  </tr>
                )
              })}
            </tbody>
          </Table>
        )}
      </Section>
    </Page>
  )
}
