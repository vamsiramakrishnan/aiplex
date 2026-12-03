import { useState, useEffect } from 'react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { Link, useSearchParams } from 'react-router-dom'
import { deployInstance, getCatalog, type Template, type Manifest, applyManifest } from '../api/client'
import { useModules } from '../hooks/useModules'
import {
  Page, PageHeader, Panel, Button, Tabs, EmptyState, Loading, LoadError, Field, inputClass, textareaClass, checkboxClass,
  DescriptionList, CodeBlock, Notice, StatusBadge,
} from '../components/ui'

type Step = 'plane' | 'template' | 'config' | 'review'

export default function Deploy() {
  const [mode, setMode] = useState<'wizard' | 'manifest'>('wizard')

  return (
    <Page>
      <PageHeader
        title="Deploy"
        description="Deploy a template from a module catalog, or apply a JSON manifest."
      />
      <Tabs
        label="Deploy method"
        items={[{ id: 'wizard', label: 'Wizard' }, { id: 'manifest', label: 'JSON manifest' }] as const}
        value={mode}
        onChange={setMode}
      >
        <div className="max-w-2xl">{mode === 'wizard' ? <DeployWizard /> : <ManifestApply />}</div>
      </Tabs>
    </Page>
  )
}

function DeployWizard() {
  const queryClient = useQueryClient()
  const { enabled, loading: modulesLoading, error: modulesError } = useModules()
  const deployable = enabled.filter((module) => ['mcplex', 'a2aplex', 'llmplex', 'skillsplex'].includes(module.name))
  const availablePlanes = deployable.map((module) => module.name)
  const availableKey = availablePlanes.join(',')
  const [searchParams] = useSearchParams()
  const [step, setStep] = useState<Step>('plane')
  const [plane, setPlane] = useState('')
  const [selectedTemplate, setSelectedTemplate] = useState<Template | null>(null)
  const [displayName, setDisplayName] = useState('')
  const [config, setConfig] = useState<Record<string, string>>({})

  const { data: catalog, isLoading } = useQuery({
    queryKey: ['catalog', plane],
    queryFn: () => getCatalog(plane),
    enabled: availablePlanes.includes(plane),
  })

  // Pre-populate from URL params
  useEffect(() => {
    const urlPlane = searchParams.get('plane')
    const urlTemplate = searchParams.get('template')

    const available = availableKey.split(',').filter(Boolean)
    if (urlPlane && available.includes(urlPlane)) {
      setPlane(urlPlane)
      if (urlTemplate) {
        // Move to template step and wait for catalog to load
        setStep('template')
      }
    } else {
      setPlane((current) => available.includes(current) ? current : available[0] ?? '')
      setStep('plane')
      setSelectedTemplate(null)
    }
  }, [searchParams, availableKey])

  // Auto-select template when catalog loads if template param is present
  useEffect(() => {
    const urlTemplate = searchParams.get('template')
    if (urlTemplate && catalog?.templates && !selectedTemplate) {
      const template = catalog.templates.find(t => t.id === urlTemplate)
      if (template) {
        setSelectedTemplate(template)
        setStep('config')
      }
    }
  }, [catalog, searchParams, selectedTemplate])

  const deploy = useMutation({
    mutationFn: (request: Parameters<typeof deployInstance>[0]) => {
      if (!availablePlanes.includes(request.plane)) throw new Error('Selected module is not enabled')
      return deployInstance(request)
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['instances'] })
      setStep('plane')
      setSelectedTemplate(null)
      setDisplayName('')
      setConfig({})
    },
  })

  const steps: { key: Step; label: string }[] = [
    { key: 'plane', label: 'Choose module' },
    { key: 'template', label: 'Pick template' },
    { key: 'config', label: 'Configure' },
    { key: 'review', label: 'Review and deploy' },
  ]
  const stepIndex = steps.findIndex((x) => x.key === step)

  const planeDescriptions: Record<string, string> = {
    mcplex: 'Deploy MCP servers that expose tools to AI agents (search, database, APIs)',
    a2aplex: 'Deploy A2A agents that other agents can delegate tasks to',
    llmplex: 'Configure LLM model routing, failover, and cost budgets',
    skillsplex: 'Deploy skill servers that host invokable skill bundles for agents',
  }

  if (modulesLoading) return <Loading label="Loading modules" />
  if (modulesError) return <LoadError what="modules" error={modulesError} />
  if (deployable.length === 0) return <EmptyState>No deployable modules are enabled.</EmptyState>

  const stepHeader = (text: string, back?: { to: Step; label?: string }) => (
    <div className="flex items-center justify-between gap-3">
      <p className="text-sm text-muted">{text}</p>
      {back && <Button variant="link" onClick={() => setStep(back.to)}>Back</Button>}
    </div>
  )

  return (
    <div className="space-y-6">
      {deploy.isSuccess && deploy.data && (
        <Notice tone="ok" role="status">
          Deployment request completed for <Link className="underline" to={`/instances/${encodeURIComponent(deploy.data.id)}`}>{deploy.data.id}</Link>. Reported status: {deploy.data.status}.
        </Notice>
      )}

      <ol aria-label="Steps" className="flex flex-wrap gap-x-4 gap-y-2">
        {steps.map((s, i) => {
          const current = step === s.key
          const done = stepIndex > i
          return (
            <li key={s.key} aria-current={current ? 'step' : undefined} className="flex items-center gap-2">
              <span className={'flex h-6 w-6 items-center justify-center rounded-full text-xs font-medium '
                + (current ? 'bg-brand-600 text-brand-contrast' : done ? 'bg-surface text-fg' : 'border border-line text-muted')}>
                {done ? '\u2713' : i + 1}
              </span>
              <span className={'text-sm ' + (current ? 'font-medium text-fg' : 'text-muted')}>{s.label}</span>
            </li>
          )
        })}
      </ol>

      {step === 'plane' && (
        <div className="space-y-4">
          <p className="text-sm text-muted">What do you want to deploy?</p>
          <div role="radiogroup" aria-label="Module to deploy to" className="grid gap-3">
            {deployable.map(({ name: p, label }) => (
              <Panel key={p} className={plane === p ? 'border-brand-600' : ''}>
                <label className="flex cursor-pointer items-start gap-3">
                  <input
                    type="radio"
                    name="deploy-module"
                    value={p}
                    checked={plane === p}
                    onChange={() => setPlane(p)}
                    className={checkboxClass + ' mt-0.5'}
                  />
                  <span className="min-w-0">
                    <span className="block text-sm font-medium text-fg">{label}</span>
                    <span className="mt-1 block text-sm text-muted">{planeDescriptions[p]}</span>
                  </span>
                </label>
              </Panel>
            ))}
          </div>
          <Button variant="primary" disabledReason={plane ? undefined : 'Choose a module first.'} onClick={() => setStep('template')}>Choose template</Button>
        </div>
      )}

      {step === 'template' && (
        <div className="space-y-4">
          {stepHeader(`Choose a template from the ${plane} catalog`, { to: 'plane' })}
          {isLoading ? (
            <Loading label="Loading catalog" />
          ) : (catalog?.templates ?? []).length === 0 ? (
            <EmptyState>No templates found for {plane}.</EmptyState>
          ) : (
            <div className="grid gap-3">
              {(catalog?.templates ?? []).map(t => (
                <Panel key={t.id} className={selectedTemplate?.id === t.id ? 'border-brand-600' : ''}>
                  <div className="flex items-start justify-between gap-3">
                    <div className="min-w-0 space-y-1">
                      <div className="flex items-center gap-2">
                        <span className="text-sm font-medium text-fg">{t.name}</span>
                        {t.verified && <StatusBadge status="verified" tone="ok" />}
                      </div>
                      <p className="text-xs text-muted">{t.description}</p>
                      {t.provider && <p className="text-xs text-muted">Provider: {t.provider}</p>}
                    </div>
                    <Button size="sm" aria-label={`Use template ${t.name}`} onClick={() => { setSelectedTemplate(t); setStep('config') }}>Use template</Button>
                  </div>
                </Panel>
              ))}
            </div>
          )}
        </div>
      )}

      {step === 'config' && selectedTemplate && (
        <div className="space-y-4">
          {stepHeader(`Configure ${selectedTemplate.name}`, { to: 'template' })}
          <Field label="Display name">
            {(control) => (
              <input {...control} value={displayName} onChange={e => setDisplayName(e.target.value)} className={inputClass} placeholder={selectedTemplate.name} />
            )}
          </Field>

          {selectedTemplate.pricing && (
            <Panel>
              <p className="text-sm font-medium text-fg">Pricing</p>
              <p className="text-sm text-muted">
                {selectedTemplate.pricing.input == null ? 'unknown' : `$${selectedTemplate.pricing.input}`}/M input tokens,{' '}
                {selectedTemplate.pricing.output == null ? 'unknown' : `$${selectedTemplate.pricing.output}`}/M output tokens
              </p>
            </Panel>
          )}

          <Button variant="primary" onClick={() => setStep('review')}>Review</Button>
        </div>
      )}

      {step === 'review' && selectedTemplate && (
        <div className="space-y-4">
          {stepHeader('Review your deployment', { to: 'config' })}
          <Panel>
            <DescriptionList items={[
              { term: 'Module', detail: plane },
              { term: 'Template', detail: selectedTemplate.name },
              ...(displayName ? [{ term: 'Name', detail: displayName }] : []),
              ...(selectedTemplate.provider ? [{ term: 'Provider', detail: selectedTemplate.provider }] : []),
            ]} />
          </Panel>

          <details className="text-sm">
            <summary className="cursor-pointer text-muted hover:text-fg">View as JSON</summary>
            <div className="mt-2">
              <CodeBlock>{JSON.stringify({ version: 'v1', instances: [{ name: displayName || selectedTemplate.name, plane, template: selectedTemplate.id, config: Object.keys(config).length > 0 ? config : undefined }] }, null, 2)}</CodeBlock>
            </div>
          </details>

          {deploy.error && <Notice tone="denied" role="alert">{deploy.error.message}</Notice>}

          <Button
            variant="primary"
            onClick={() => deploy.mutate({
              plane,
              template_id: selectedTemplate.id,
              display_name: displayName || undefined,
              config: Object.keys(config).length > 0 ? config : undefined,
            })}
            disabled={deploy.isPending}
          >
            {deploy.isPending ? 'Deploying…' : 'Deploy'}
          </Button>
        </div>
      )}
    </div>
  )
}

function ManifestApply() {
  const queryClient = useQueryClient()
  const { enabled } = useModules()
  const [manifestInput, setManifestInput] = useState('')
  const [result, setResult] = useState<{ applied: number; failed: string[] } | null>(null)

  const apply = useMutation({
    mutationFn: async () => {
      let manifest: Manifest
      try {
        manifest = JSON.parse(manifestInput) as Manifest
      } catch {
        throw new Error('Invalid JSON. Paste a valid JSON manifest.')
      }
      if (!manifest || typeof manifest !== 'object') throw new Error('A JSON manifest object is required.')
      const planes = enabled.map((module) => module.name)
      if (Array.isArray(manifest.instances) && manifest.instances.some((instance) => !planes.includes(instance.plane))) throw new Error('The manifest selects a deployment module that is not enabled.')
      if (Array.isArray(manifest.routes) && manifest.routes.length > 0 && !planes.includes('llmplex')) throw new Error('LLMPlex is not enabled for route configuration.')
      if (Array.isArray(manifest.agents) && manifest.agents.some((agent) => agent.auth_method === 'client_credentials')) throw new Error('Register client-credentials agents on the Agents page so you can securely receive their one-time issued secret.')
      return applyManifest(manifest)
    },
    onSuccess: (data) => {
      setResult(data)
      queryClient.invalidateQueries()
    },
  })

  return (
    <div className="space-y-4">
      <p className="text-sm text-muted">
        Paste a JSON manifest to request deployments, register public OAuth clients, and configure routes. Resources are applied sequentially; each failure is reported.
      </p>

      <Field label="Deployment manifest">
        {(control) => (
          <textarea
            {...control}
            value={manifestInput}
            onChange={e => setManifestInput(e.target.value)}
            rows={16}
            className={textareaClass}
            placeholder="Paste a JSON manifest using template IDs and modules available on this server."
          />
        )}
      </Field>

      {apply.error && <Notice tone="denied" role="alert">{(apply.error as Error).message}</Notice>}

      {result && (
        <Notice tone={result.failed.length > 0 ? 'warning' : 'ok'} role="status">
          <p>
            Applied {result.applied} resource(s)
            {result.failed.length > 0 && `, ${result.failed.length} failed`}
          </p>
          {result.failed.map((f, i) => (
            <p key={i} className="mt-1 text-xs">{f}</p>
          ))}
        </Notice>
      )}

      <div className="flex flex-wrap items-center gap-2">
        <Button variant="primary" onClick={() => apply.mutate()} disabled={apply.isPending}
          disabledReason={manifestInput.trim() ? undefined : 'Paste a JSON manifest to apply it.'}>
          {apply.isPending ? 'Applying…' : 'Apply manifest'}
        </Button>
        <Button onClick={() => { setManifestInput(JSON.stringify({ version: 'v1', instances: [], agents: [], routes: [] }, null, 2)); setResult(null) }}>Insert empty schema</Button>
      </div>
    </div>
  )
}
