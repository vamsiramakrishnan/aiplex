import { useState, type FormEvent } from 'react'
import { authenticatedRequest } from '../api/client'
import { describeApiError, isRevisionConflict, isRevisionRequired } from '../api/errors'
import {
  describeSchemaPin,
  putToolConnectionSchemaPin,
  validateSchemaPin,
  type ToolConnectionRecord,
  type ToolSchemaPinPolicy,
} from '../api/toolAuth'
import { RevisionConflictNotice } from './RevisionConflictNotice'
import { ConfirmAction, Field, Notice, Panel, Section, StatusBadge, Button, Code, selectClass, textareaClass } from './ui'

function pinsToLines(pins?: Record<string, string> | null): string {
  if (!pins) return ''
  return Object.entries(pins)
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([tool, digest]) => `${tool}=${digest}`)
    .join('\n')
}

function parsePinLines(raw: string): { pins: Record<string, string>; error: string | null } {
  const pins: Record<string, string> = {}
  const lines = raw.split(/\r?\n/).map((line) => line.trim()).filter(Boolean)
  for (const line of lines) {
    const eq = line.indexOf('=')
    if (eq <= 0 || eq === line.length - 1) {
      return { pins: {}, error: `Pin line "${line}" must use tool_name=sha256:<64 hex characters>.` }
    }
    const tool = line.slice(0, eq).trim()
    const digest = line.slice(eq + 1).trim()
    if (tool in pins) {
      return { pins: {}, error: `Duplicate pin entry for "${tool}".` }
    }
    pins[tool] = digest
  }
  return { pins, error: null }
}

export default function ToolSchemaPinPanel({
  record: initial,
  disabled,
  disabledReason,
  onUpdated,
  onClose,
}: {
  record: ToolConnectionRecord
  disabled?: boolean
  disabledReason?: string
  onUpdated: () => void
  onClose: () => void
}) {
  const [record, setRecord] = useState(initial)
  const [mode, setMode] = useState<string>(initial.spec.schema_pin?.mode ?? '')
  const [pinsText, setPinsText] = useState<string>(pinsToLines(initial.spec.schema_pin?.pins))
  const [saving, setSaving] = useState(false)
  const [reloading, setReloading] = useState(false)
  const [confirmClear, setConfirmClear] = useState(false)
  const [conflictError, setConflictError] = useState<unknown>(null)
  const [error, setError] = useState<string | null>(null)
  const [notice, setNotice] = useState<string | null>(null)

  const unknownRevision = typeof record.revision !== 'number' || !Number.isFinite(record.revision)
  const writeBlocked = !!disabled || unknownRevision || conflictError != null
  const writeReason = disabledReason ?? (unknownRevision ? 'Revision is unknown; reload before saving.' : undefined)

  async function reloadLatest() {
    setReloading(true)
    setError(null)
    try {
      const latest = await authenticatedRequest<ToolConnectionRecord>(
        `/api/v1/mcp/connections/${encodeURIComponent(record.id)}`,
      )
      setRecord(latest)
      setMode(latest.spec.schema_pin?.mode ?? '')
      setPinsText(pinsToLines(latest.spec.schema_pin?.pins))
      setConflictError(null)
      onUpdated()
    } catch (e) {
      setError(describeApiError(e).summary)
    } finally {
      setReloading(false)
    }
  }

  async function handleSubmit(e: FormEvent) {
    e.preventDefault()
    setError(null)
    setNotice(null)
    const parsed = parsePinLines(pinsText)
    if (parsed.error) {
      setError(parsed.error)
      return
    }
    const candidate: ToolSchemaPinPolicy = { mode, pins: parsed.pins }
    if (mode || Object.keys(parsed.pins).length > 0) {
      const validation = validateSchemaPin(candidate)
      if (validation) {
        setError(validation)
        return
      }
    }
    setSaving(true)
    try {
      const updated = await putToolConnectionSchemaPin(record, mode || Object.keys(parsed.pins).length > 0 ? candidate : null)
      setRecord(updated)
      setMode(updated.spec.schema_pin?.mode ?? '')
      setPinsText(pinsToLines(updated.spec.schema_pin?.pins))
      setNotice('Schema pin policy saved.')
      onUpdated()
    } catch (err) {
      if (isRevisionConflict(err) || isRevisionRequired(err)) {
        setConflictError(err)
      } else {
        setError(describeApiError(err).summary)
      }
    } finally {
      setSaving(false)
    }
  }

  async function handleClear() {
    setError(null)
    setNotice(null)
    setSaving(true)
    try {
      const updated = await putToolConnectionSchemaPin(record, null)
      setRecord(updated)
      setMode('')
      setPinsText('')
      setConfirmClear(false)
      setNotice('Schema pin policy cleared.')
      onUpdated()
    } catch (err) {
      if (isRevisionConflict(err) || isRevisionRequired(err)) {
        setConflictError(err)
        setConfirmClear(false)
      } else {
        setError(describeApiError(err).summary)
      }
    } finally {
      setSaving(false)
    }
  }

  const currentPin = record.spec.schema_pin
  return (
    <Panel className="space-y-4">
      <Section
        level={3}
        title={`Schema pin for ${record.id}`}
        description="Pin expected MCP tool definitions by SHA-256 digest to detect upstream schema drift or rug-pull mutations."
        actions={<Button size="sm" onClick={onClose}>Close</Button>}
      >
        <div className="flex flex-wrap items-center gap-3 text-sm">
          <StatusBadge
            tone={currentPin?.mode === 'enforce' ? 'ok' : currentPin ? 'warning' : 'unknown'}
            status={describeSchemaPin(currentPin)}
          />
          {typeof record.revision === 'number' && (
            <span className="text-xs text-muted">Revision {record.revision}</span>
          )}
        </div>

        {conflictError != null && (
          <RevisionConflictNotice
            error={conflictError}
            loading={reloading}
            onReload={() => void reloadLatest()}
          />
        )}
        {error && <Notice tone="denied" role="alert">{error}</Notice>}
        {notice && <Notice tone="ok" role="status">{notice}</Notice>}

        <form onSubmit={handleSubmit} className="space-y-4" aria-label={`Schema pin policy for ${record.id}`}>
          <Field
            label="Verification mode"
            hint="Audit records drift metrics and events; Enforce blocks calls whose schema digest mismatches."
          >
            {(c) => (
              <select
                {...c}
                className={selectClass}
                value={mode}
                onChange={(e) => setMode(e.target.value)}
              >
                <option value="">Not configured (disabled)</option>
                <option value="audit">Audit (warn on drift)</option>
                <option value="enforce">Enforce (block mismatched tool calls)</option>
              </select>
            )}
          </Field>

          <Field
            label="Pinned tool digests"
            hint={<span>One entry per line as <Code>tool_name=sha256:&lt;64 lowercase hex&gt;</Code>. Wildcards are not permitted.</span>}
          >
            {(c) => (
              <textarea
                {...c}
                className={textareaClass}
                rows={4}
                value={pinsText}
                onChange={(e) => setPinsText(e.target.value)}
                spellCheck={false}
                placeholder="search=sha256:0123456789abcdef..."
              />
            )}
          </Field>

          <div className="flex flex-wrap items-center gap-2">
            <Button
              type="submit"
              variant="primary"
              disabled={writeBlocked || saving}
              disabledReason={writeReason}
            >
              {saving ? 'Saving…' : 'Save schema pin'}
            </Button>
            {currentPin && !confirmClear && (
              <Button
                variant="danger"
                disabled={saving || writeBlocked}
                disabledReason={writeReason}
                onClick={() => setConfirmClear(true)}
              >
                Clear schema pin
              </Button>
            )}
            <Button onClick={onClose} disabled={saving}>Close</Button>
          </div>
        </form>

        {confirmClear && (
          <ConfirmAction
            message={`Clear schema pin policy from ${record.id}? Upstream schema changes will no longer be checked.`}
            confirmLabel="Confirm clear"
            pendingLabel="Clearing…"
            pending={saving}
            onCancel={() => setConfirmClear(false)}
            onConfirm={() => void handleClear()}
          />
        )}
      </Section>
    </Panel>
  )
}
