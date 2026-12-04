import { useCapability, type CapabilityDecision } from '../hooks/useCapability'
import CapabilityNotice from '../components/CapabilityNotice'
import { useState, useEffect } from 'react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useSearchParams } from 'react-router-dom'
import { deployInstance, getCatalog, type Template, type Manifest, applyManifest } from '../api/client'
import { useAccess } from '../hooks/useAccess'
import { useModules } from '../hooks/useModules'
import {
  Page, PageHeader, Panel, Button, Tabs, EmptyState, Loading, LoadError, Field, inputClass, textareaClass, radioClass,
  DescriptionList, CodeBlock, Notice, Badge, Steps, TextLink, ModuleName,
} from '../components/ui'
import { moduleMeta } from '../moduleMeta'

type Step = 'plane' | 'template' | 'config' | 'review'

export default function Deploy() {
  const [mode, setMode] = useState<'wizard' | 'manifest'>('wizard')
  const capability = useCapability('deployment.instances')

  return (
    <Page>
      <PageHeader
        title="Deploy"
        description="Deploy a template from a module catalog, or apply a JSON manifest."
      />
      <CapabilityNotice decision={capability} />
      <Tabs
        label="Deploy method"
        items={[{ id: 'wizard', label: 'Wizard' }, { id: 'manifest', label: 'JSON manifest' }] as const}
        value={mode}
        onChange={setMode}
      >
        <div className="max-w-2xl">{mode === 'wizard' ? <DeployWizard capability={capability} /> : <ManifestApply capability={capability} />}</div>
      </Tabs>
    </Page>
  )
}

function DeployWizard({ capability }: { capability: CapabilityDecision }) {
  const queryClient = useQueryClient()
  const developmentMode = useAccess().platform?.development_mode === true
  const { enabled, loading: modulesLoading, error: modulesError } = useModules()
  // The same order, name and description as the navigation and each module's page: all from the module registry.
  const navOrder = (name: string) => moduleMeta.find((m) => m.name === name)?.navOrder ?? Number.MAX_SAFE_INTEGER
  const deployable = enabled.filter((module) => ['mcplex', 'a2aplex', 'llmplex', 'skillsplex'].includes(module.name)).sort((a, b) => navOrder(a.name) - navOrder(b.name))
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
      if (!capability.allowed) throw new Error(capability.reason ?? 'Deployment is unavailable.')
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

  const steps: { id: Step; label: string }[] = [
    { id: 'plane', label: 'Choose module' },
    { id: 'template', label: 'Pick template' },
    { id: 'config', label: 'Configure' },
    { id: 'review', label: 'Review and deploy' },
  ]

  if (modulesLoading) return <Loading label="Loading modules" />
  if (modulesError) return <LoadError what="modules" error={modulesError} />
  if (deployable.length === 0) return <EmptyState>No deployable modules are enabled.</EmptyState>

  const stepHeader = (text: string) => <p className="text-sm text-muted">{text}</p>
  const backButton = (to: Step) => <Button onClick={() => setStep(to)}>Back</Button>
  const planeLabel = deployable.find((d) => d.name === plane)?.label ?? plane
  // Only a DEPLOY_ERROR whose body names the stored failed instance may claim one was recorded.
  const failedError = deploy.error as (Error & { code?: string; details?: { instance_id?: unknown } }) | null
  const failedInstanceId = failedError?.code === 'DEPLOY_ERROR' && typeof failedError.details?.instance_id === 'string' && failedError.details.instance_id ? failedError.details.instance_id : undefined

  return (
    <div className="space-y-6">
      {deploy.isSuccess && deploy.data && (
        <Notice tone={developmentMode ? 'unknown' : 'ok'} role="status">
          Deployment request completed for <TextLink tone="inherit" to={`/instances/${encodeURIComponent(deploy.data.id)}`}>{deploy.data.id}</TextLink>. Reported status: {deploy.data.status}.
          {developmentMode && ' Development mode records this instance without applying anything to a cluster.'}
        </Notice>
      )}

      <Steps label="Steps" steps={steps} current={step} />

      {step === 'plane' && (
        <div className="space-y-4">
          <p className="text-sm text-muted">What do you want to deploy?</p>
          <div role="radiogroup" aria-label="Module to deploy to" className="grid gap-3">
            {deployable.map(({ name: p, label }) => {
              const meta = moduleMeta.find((m) => m.name === p)
              return (
              <div key={p} className={'rounded-md border bg-canvas p-4 ' + (plane === p ? 'border-brand-600' : 'border-line')}>
                <label className="flex cursor-pointer items-start gap-3">
                  <input
                    type="radio"
                    name="deploy-module"
                    value={p}
                    checked={plane === p}
                    onChange={() => setPlane(p)}
                    className={radioClass + ' mt-0.5 shrink-0'}
                  />
                  <span className="min-w-0">
                    <span className="block text-sm font-medium text-fg">
                      {meta ? <ModuleName module={p} /> : label}
                    </span>
                    {meta && <span className="mt-1 block text-sm text-muted">{meta.description}</span>}
                  </span>
                </label>
              </div>
              )
            })}
          </div>
          <Button variant="primary" disabledReason={plane ? undefined : 'Choose a module first.'} onClick={() => setStep('template')}>Choose template</Button>
        </div>
      )}

      {step === 'template' && (
        <div className="space-y-4">
          {stepHeader(`Choose a template from the ${planeLabel} catalog`)}
          {isLoading ? (
            <Loading label="Loading catalog" />
          ) : (catalog?.templates ?? []).length === 0 ? (
            <EmptyState>No templates found for {planeLabel}.</EmptyState>
          ) : (
            <div className="grid gap-3">
              {(catalog?.templates ?? []).map(t => (
                <div key={t.id} className={'rounded-md border bg-canvas p-4 ' + (selectedTemplate?.id === t.id ? 'border-brand-600' : 'border-line')}>
                  <div className="flex items-start justify-between gap-3">
                    <div className="min-w-0 space-y-1">
                      <div className="flex items-center gap-2">
                        <span className="text-sm font-medium text-fg">{t.name}</span>
                        {t.verified && <Badge>Verified</Badge>}
                      </div>
                      <p className="text-xs text-muted">{t.description}</p>
                      {t.provider && <p className="text-xs text-muted">Provider: {t.provider}</p>}
                    </div>
                    <Button size="sm" aria-label={`Use template ${t.name}`} onClick={() => { setSelectedTemplate(t); setStep('config') }}>Use template</Button>
                  </div>
                </div>
              ))}
            </div>
          )}
          <div className="flex gap-2">{backButton('plane')}</div>
        </div>
      )}

      {step === 'config' && selectedTemplate && (
        <div className="space-y-4">
          {stepHeader(`Configure ${selectedTemplate.name}`)}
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

          <div className="flex gap-2">
            {backButton('template')}
            <Button variant="primary" onClick={() => setStep('review')}>Review</Button>
          </div>
        </div>
      )}

      {step === 'review' && selectedTemplate && (
        <div className="space-y-4">
          {stepHeader('Review your deployment')}
          <Panel>
            <DescriptionList items={[
              { term: 'Module', detail: planeLabel },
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

          {deploy.error && (
            <Notice tone="denied" role="alert">
              {deploy.error.message}
              {failedInstanceId && (
                <> A failed instance was recorded: <TextLink tone="inherit" to={`/instances/${encodeURIComponent(failedInstanceId)}`}>{failedInstanceId}</TextLink>.</>
              )}
            </Notice>
          )}
          {developmentMode && !deploy.isSuccess && (
            <Notice tone="warning" role="note">Development mode records this instance without applying anything to a cluster.</Notice>
          )}

          <div className="flex gap-2">
          {backButton('config')}
          <Button
            variant="primary"
            onClick={() => deploy.mutate({
              plane,
              template_id: selectedTemplate.id,
              display_name: displayName || undefined,
              config: Object.keys(config).length > 0 ? config : undefined,
            })}
            disabled={deploy.isPending || !capability.allowed}
          >
            {deploy.isPending ? 'Deploying…' : 'Deploy'}
          </Button>
          </div>
        </div>
      )}
    </div>
  )
}

function ManifestApply({ capability }: { capability: CapabilityDecision }) {
  const queryClient = useQueryClient()
  const { enabled } = useModules()
  const [manifestInput, setManifestInput] = useState('')
  const [result, setResult] = useState<{ applied: number; failed: string[] } | null>(null)
  const needsDeployment = (() => {
    try { const value = JSON.parse(manifestInput) as Manifest; return !!value.instances?.length || !!value.routes?.length }
    catch { return false }
  })()

  const apply = useMutation({
    mutationFn: async () => {
      let manifest: Manifest
      try {
        manifest = JSON.parse(manifestInput) as Manifest
      } catch {
        throw new Error('Invalid JSON. Paste a valid JSON manifest.')
      }
      if (!manifest || typeof manifest !== 'object') throw new Error('A JSON manifest object is required.')
      if ((manifest.instances?.length || manifest.routes?.length) && !capability.allowed) throw new Error(capability.reason ?? 'Deployment is unavailable.')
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
        <Button variant="primary" onClick={() => apply.mutate()} disabled={apply.isPending || (needsDeployment && !capability.allowed)}
          disabledReason={manifestInput.trim() ? undefined : 'Paste a JSON manifest to apply it.'}>
          {apply.isPending ? 'Applying…' : 'Apply manifest'}
        </Button>
        <Button onClick={() => { setManifestInput(JSON.stringify({ version: 'v1', instances: [], agents: [], routes: [] }, null, 2)); setResult(null) }}>Insert empty schema</Button>
      </div>
    </div>
  )
}
