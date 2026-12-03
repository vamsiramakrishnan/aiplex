import { useState } from 'react'
import {
  CONNECTION_AUTH,
  applySelection,
  hasManagedExecution,
  isRevisionConflict,
  putToolConnection,
  validateAuthValues,
  valuesFromAuth,
  type AuthValues,
  type ToolAuthCatalog,
  type ToolAuthField,
  type ToolConnectionRecord,
} from '../api/toolAuth'
import { Button, Field, Notice, Panel, Section, checkboxClass, selectClass, textareaClass, inputClass } from './ui'

interface Props {
  record: ToolConnectionRecord
  catalog: ToolAuthCatalog
  onSaved: (record: ToolConnectionRecord) => void
  onReload: () => Promise<void>
  onCancel: () => void
}

export function FieldInput({ field, value, error, onChange, pattern, namespace }: {
  field: ToolAuthField
  value: string
  error?: string
  onChange: (value: string) => void
  pattern?: string
  namespace?: string
}) {
  const isSecret = !!field.secret_reference
  const isList = field.type.endsWith('[]')
  const label = (isSecret ? `${field.name} (secret reference)` : field.name) + (field.required ? ' (required)' : '')
  return (
    <Field
      label={label}
      hint={<>
        {field.description}
        {isSecret && <> Enter a reference name, not the secret value. The value is resolved by the gateway when a tool is called and is never shown here.{namespace ? ` Secrets are looked up in ${namespace}.` : ''}{pattern ? ` Allowed: ${pattern}` : ''}</>}
      </>}
      error={error && <span role="alert">{field.name}: {error}</span>}
    >
      {(c) => field.enum ? (
        <select {...c} value={value} onChange={(e) => onChange(e.target.value)} className={selectClass} aria-required={field.required}>
          <option value="">{field.required ? 'Select…' : 'Not set'}</option>
          {field.enum.map((option) => <option key={option} value={option}>{option}</option>)}
        </select>
      ) : (
        <input {...c} type="text" value={value} onChange={(e) => onChange(e.target.value)} className={inputClass}
          autoComplete="off" spellCheck={false} aria-required={field.required}
          placeholder={isSecret ? 'Name of a stored secret, e.g. search-key' : isList ? 'Comma separated' : undefined} />
      )}
    </Field>
  )
}

export default function ToolAuthEditor({ record, catalog, onSaved, onReload, onCancel }: Props) {
  const spec = record.spec
  const managed = hasManagedExecution(spec)
  const lockedToAuth = spec.execution?.credential_mode === CONNECTION_AUTH
  const initialType = spec.auth?.type ?? ''
  const [authType, setAuthType] = useState(initialType)
  const [values, setValues] = useState<AuthValues>(() => valuesFromAuth(catalog.types.find((t) => t.type === initialType), spec.auth))
  const [allow, setAllow] = useState((spec.tools?.allow ?? []).join('\n'))
  const [deny, setDeny] = useState((spec.tools?.deny ?? []).join('\n'))
  const [readOnly, setReadOnly] = useState(!!spec.tools?.read_only)
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [saving, setSaving] = useState(false)
  const [failure, setFailure] = useState<string | null>(null)
  const [conflict, setConflict] = useState(false)
  const [reloading, setReloading] = useState(false)

  const selected = catalog.types.find((t) => t.type === authType)
  const changeType = (next: string) => {
    setAuthType(next)
    setValues(valuesFromAuth(catalog.types.find((t) => t.type === next), spec.auth))
    setErrors({})
  }

  const save = async (event: React.FormEvent) => {
    event.preventDefault()
    if (saving) return
    setFailure(null)
    if (selected) {
      const found = validateAuthValues(catalog, selected, values)
      setErrors(found)
      if (Object.keys(found).length) return
    }
    setSaving(true)
    try {
      const next = applySelection(spec, catalog, { authType, values, allow, deny, readOnly })
      onSaved(await putToolConnection(record.id, next, record.revision))
    } catch (e) {
      if (isRevisionConflict(e)) setConflict(true)
      else setFailure(e instanceof Error ? `${e.message}${(e as { code?: string }).code ? ` (code ${(e as { code?: string }).code})` : ''}` : 'Could not save the connection')
    } finally {
      setSaving(false)
    }
  }

  const reload = async () => {
    setReloading(true)
    try { await onReload() } catch (e) {
      setFailure(e instanceof Error ? e.message : 'Could not reload the connection')
    } finally { setReloading(false) }
  }

  return (
    <Panel>
      <form onSubmit={save} aria-label={`Edit auth for ${record.id}`} className="space-y-4">
        <Section level={3} title={`Auth and tool policy: ${record.id}`} description={`Revision ${record.revision}`} />

        {conflict && (
          <Notice tone="warning" role="alert" className="space-y-2">
            <p className="font-medium">This connection was changed by someone else.</p>
            <p>Your edits were not saved. Reload the latest version, then review it and make your changes again.</p>
            <Button variant="primary" onClick={reload} disabled={reloading}>{reloading ? 'Reloading…' : 'Reload latest'}</Button>
          </Notice>
        )}
        {failure && <Notice tone="denied" role="alert">Could not save: {failure}</Notice>}

        <Field
          label="Auth type"
          hint={<>
            {selected ? selected.description : catalog.default_behaviour}
            {!managed && ' This connection has no managed execution, so only delegated user OAuth can be selected.'}
          </>}
        >
          {(c) => (
            <select {...c} value={authType} onChange={(e) => changeType(e.target.value)} className={selectClass} disabled={conflict}>
              <option value="" disabled={lockedToAuth}>Default for this connection ({catalog.default_type})</option>
              {catalog.types.map((t) => (
                <option key={t.type} value={t.type} disabled={!managed && t.execution_credential_mode === CONNECTION_AUTH}>{t.title} ({t.type})</option>
              ))}
            </select>
          )}
        </Field>

        {selected && selected.fields.length === 0 && <p className="text-sm text-muted">This auth type has no settings.</p>}
        {selected?.fields.map((field) => (
          <FieldInput key={`${selected.type}.${field.name}`} field={field} value={values[field.name] ?? ''} error={errors[field.name]}
            onChange={(v) => setValues((prev) => ({ ...prev, [field.name]: v }))}
            pattern={catalog.secret_references.pattern} namespace={catalog.secret_references.namespace} />
        ))}

        <fieldset className="space-y-4 border-t border-line pt-4" disabled={!managed || conflict}>
          <legend className="text-sm font-semibold text-fg">Tool policy</legend>
          {!managed && <p className="text-xs text-muted">A tool policy needs managed execution, which this connection does not have.</p>}
          <Field label="Allowed tools" hint="One per line. Exact tool names or prefixes ending in *, such as files.*. Leave empty to allow every tool the caller is granted.">
            {(c) => <textarea {...c} value={allow} onChange={(e) => setAllow(e.target.value)} rows={3} className={textareaClass} spellCheck={false} />}
          </Field>
          <Field label="Denied tools" hint="One per line, same format. Deny always wins over allow.">
            {(c) => <textarea {...c} value={deny} onChange={(e) => setDeny(e.target.value)} rows={3} className={textareaClass} spellCheck={false} />}
          </Field>
          <Field label="Read-only" hint="Only tools the server annotates as read-only can be called. Tools with an unknown annotation are denied until tools are listed through the gateway.">
            {(c) => <input {...c} type="checkbox" checked={readOnly} onChange={(e) => setReadOnly(e.target.checked)} className={checkboxClass} />}
          </Field>
        </fieldset>

        <div className="flex gap-2">
          <Button type="submit" variant="primary" disabled={saving || conflict}>{saving ? 'Saving…' : 'Save'}</Button>
          <Button onClick={onCancel}>Cancel</Button>
        </div>
      </form>
    </Panel>
  )
}
