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
    <div className="space-y-6">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="space-y-1">
          <h1 className="text-2xl font-bold tracking-tight">Proactive alerts</h1>
          <p className="text-sm text-gray-600 dark:text-gray-400">
            Deliver HMAC-SHA256 signed, SSRF-guarded webhook notifications to Slack, PagerDuty, or generic SIEM receivers when QuotaPlex budgets cross thresholds or unknown exposure ages.
          </p>
        </div>
        {access.isAdmin && (
          <button
            type="button"
            onClick={() => { setEditing(null); setForm(EMPTY_FORM); setShowForm(true) }}
            className="rounded-lg bg-brand-600 px-4 py-2 text-sm font-medium text-brand-contrast hover:bg-brand-700"
          >
            Add webhook
          </button>
        )}
      </header>

      {showForm && (
        <form onSubmit={handleSubmit} className="rounded-xl border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 p-5 space-y-4">
          <div className="flex items-center justify-between">
            <h2 className="text-base font-semibold">{editing ? `Edit webhook: ${editing.id}` : 'New alert webhook'}</h2>
            <button type="button" onClick={() => setShowForm(false)} className="text-xs text-gray-500">Cancel</button>
          </div>
          <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
            <div>
              <label htmlFor="wh-id" className="block text-xs font-medium mb-1">Webhook ID</label>
              <input id="wh-id" required disabled={!!editing} value={form.id} onChange={(e) => setForm({ ...form, id: e.target.value })} placeholder="finops-slack" className="w-full rounded-lg border border-gray-300 dark:border-gray-700 bg-transparent px-3 py-1.5 text-sm font-mono disabled:opacity-60" />
            </div>
            <div>
              <label htmlFor="wh-name" className="block text-xs font-medium mb-1">Display name</label>
              <input id="wh-name" required value={form.display_name} onChange={(e) => setForm({ ...form, display_name: e.target.value })} placeholder="FinOps Slack Alerts" className="w-full rounded-lg border border-gray-300 dark:border-gray-700 bg-transparent px-3 py-1.5 text-sm" />
            </div>
            <div>
              <label htmlFor="wh-format" className="block text-xs font-medium mb-1">Payload format</label>
              <select id="wh-format" value={form.format} onChange={(e) => setForm({ ...form, format: e.target.value as AlertFormat })} className="w-full rounded-lg border border-gray-300 dark:border-gray-700 bg-white dark:bg-gray-900 px-3 py-1.5 text-sm">
                <option value="slack">Slack Incoming Webhook</option>
                <option value="pagerduty">PagerDuty Events v2</option>
                <option value="generic">Generic JSON (HMAC-SHA256)</option>
              </select>
            </div>
            <div>
              <label htmlFor="wh-url" className="block text-xs font-medium mb-1">Endpoint URL (HTTPS)</label>
              <input id="wh-url" type="url" required value={form.url} onChange={(e) => setForm({ ...form, url: e.target.value })} placeholder="https://hooks.slack.com/services/…" className="w-full rounded-lg border border-gray-300 dark:border-gray-700 bg-transparent px-3 py-1.5 text-sm font-mono" />
            </div>
            <div>
              <label htmlFor="wh-secret" className="block text-xs font-medium mb-1">Signing secret reference (never raw key)</label>
              <input id="wh-secret" value={form.signing_secret_ref} onChange={(e) => setForm({ ...form, signing_secret_ref: e.target.value })} placeholder="aiplex-alert-hmac-key" className="w-full rounded-lg border border-gray-300 dark:border-gray-700 bg-transparent px-3 py-1.5 text-sm font-mono" />
            </div>
            <div>
              <label htmlFor="wh-budgets" className="block text-xs font-medium mb-1">Filter budget IDs (comma-separated, optional)</label>
              <input id="wh-budgets" value={form.budget_ids} onChange={(e) => setForm({ ...form, budget_ids: e.target.value })} placeholder="eng-monthly-usd" className="w-full rounded-lg border border-gray-300 dark:border-gray-700 bg-transparent px-3 py-1.5 text-sm font-mono" />
            </div>
          </div>
          <div>
            <p className="text-xs font-medium mb-2">Subscribed events</p>
            <div className="flex flex-wrap gap-2">
              {allEvents.map((ev) => {
                const active = form.events.includes(ev)
                return (
                  <button
                    key={ev}
                    type="button"
                    onClick={() => toggleEvent(ev)}
                    className={`rounded-md border px-2.5 py-1 text-xs font-mono transition-colors ${active ? 'border-brand-600 bg-brand-600 text-brand-contrast' : 'border-gray-300 dark:border-gray-700 text-gray-700 dark:text-gray-300'}`}
                  >
                    {ev}
                  </button>
                )
              })}
            </div>
          </div>
          <label className="inline-flex items-center gap-2 text-sm">
            <input type="checkbox" checked={form.enabled} onChange={(e) => setForm({ ...form, enabled: e.target.checked })} />
            <span>Webhook enabled</span>
          </label>
          <div className="flex justify-end gap-2">
            <button type="button" onClick={() => setShowForm(false)} className="rounded-lg border border-gray-300 dark:border-gray-700 px-3 py-1.5 text-sm">Cancel</button>
            <button type="submit" disabled={saveMut.isPending} className="rounded-lg bg-brand-600 px-4 py-1.5 text-sm font-medium text-brand-contrast hover:bg-brand-700">
              {saveMut.isPending ? 'Saving…' : 'Save webhook'}
            </button>
          </div>
        </form>
      )}

      {webhooksQuery.isError && <ErrorNotice error={webhooksQuery.error} need="operator" what="alert webhooks" onRetry={() => webhooksQuery.refetch()} />}

      <section className="rounded-xl border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 overflow-hidden">
        {webhooksQuery.isLoading ? (
          <p role="status" className="p-6 text-sm text-gray-500">Loading alert webhooks…</p>
        ) : webhooks.length === 0 ? (
          <div className="p-6 text-sm text-gray-500 space-y-1">
            <p className="font-medium text-gray-900 dark:text-gray-100">No alert webhooks configured yet</p>
            <p>Add a Slack, PagerDuty, or generic HTTPS webhook to receive proactive notifications when budgets approach exhaustion.</p>
          </div>
        ) : (
          <ul className="divide-y divide-gray-200 dark:divide-gray-800">
            {webhooks.map((rec) => {
              const ping = lastTest[rec.id]
              return (
                <li key={rec.id} className="p-4 flex flex-wrap items-start justify-between gap-4">
                  <div className="space-y-1.5 min-w-0">
                    <div className="flex items-center gap-2">
                      <span className="font-medium text-gray-900 dark:text-white">{rec.spec.display_name}</span>
                      <code className="font-mono text-xs text-gray-500">{rec.id}</code>
                      <span className="rounded bg-gray-100 dark:bg-gray-800 px-2 py-0.5 text-xs font-medium uppercase">{rec.spec.format}</span>
                      <span className={`rounded-full px-2 py-0.5 text-xs font-medium ${rec.spec.enabled ? 'bg-status-ok-bg text-status-ok-fg' : 'bg-status-unknown-bg text-status-unknown-fg'}`}>
                        {rec.spec.enabled ? 'Enabled' : 'Paused'}
                      </span>
                    </div>
                    <p className="font-mono text-xs text-gray-500 truncate">{rec.spec.url}</p>
                    <div className="flex flex-wrap gap-1.5">
                      {rec.spec.events.map((ev) => (
                        <span key={ev} className="rounded border border-gray-200 dark:border-gray-700 px-1.5 py-0.5 font-mono text-[11px] text-gray-600 dark:text-gray-400">{ev}</span>
                      ))}
                    </div>
                    {ping && (
                      <p className={`text-xs ${ping.delivered ? 'text-status-ok-fg' : 'text-status-denied-fg'}`}>
                        Last test ping: HTTP {ping.status_code || 'err'} ({ping.duration_ms} ms){ping.error ? ` — ${ping.error}` : ''}
                      </p>
                    )}
                  </div>
                  {access.isAdmin && (
                    <div className="flex items-center gap-2 shrink-0">
                      <button
                        type="button"
                        onClick={() => testMut.mutate(rec.id)}
                        disabled={testMut.isPending}
                        className="rounded-lg border border-gray-300 dark:border-gray-700 px-3 py-1 text-xs font-medium hover:bg-gray-50 dark:hover:bg-gray-800"
                      >
                        Send test ping
                      </button>
                      <button type="button" onClick={() => openEdit(rec)} className="text-xs text-brand-600 hover:underline">Edit</button>
                      <button type="button" onClick={() => delMut.mutate(rec)} className="text-xs text-status-denied-fg hover:underline">Delete</button>
                    </div>
                  )}
                </li>
              )
            })}
          </ul>
        )}
      </section>
    </div>
  )
}
