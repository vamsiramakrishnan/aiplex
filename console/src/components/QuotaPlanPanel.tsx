import { useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { errorStatus, getQuotaPlan, type AccessPointSpec, type QuotaPlan } from '../api/accessPoints'
import { Button, CodeBlock, Notice, Section, TextLink } from './ui'

/** Renders the QuotaPlex fragment for an access point's QoS block. Read-only: applies nothing. */
export default function QuotaPlanPanel({ spec }: { spec: AccessPointSpec }) {
  const [plan, setPlan] = useState<QuotaPlan | null>(null)
  const render = useMutation({ mutationFn: () => getQuotaPlan(spec.id), onSuccess: setPlan })
  const forbidden = errorStatus(render.error) === 403

  // Without a QoS block there is no plan; the access point page says so under Quality of service.
  if (!spec.qos) return null
  return (
    <Section title="Quota plan">
      {
        <>
          <Notice tone="warning" role="note">
            This access point has a QoS block. If no active quota binding matches it, requests are rejected.
            Rendering a plan does not create one.
          </Notice>
          <p className="text-sm text-muted">
            Render the QuotaPlex policy fragment for QoS class <strong>{spec.qos.class}</strong> to review it. <strong>Nothing is applied</strong> by this
            view: copy the fragment into the QuotaPlex policy flow (<TextLink to="/quotaplex">QuotaPlex</TextLink>) to activate it.
          </p>
          <div>
            <Button variant="secondary" onClick={() => render.mutate()} disabled={render.isPending}>
              {render.isPending ? 'Rendering…' : plan ? 'Render again' : 'Render quota plan'}
            </Button>
          </div>
          {render.isError && (
            <Notice tone="denied" role="alert">
              {forbidden ? 'You do not have access to quota plans for this access point (administrator role required).' : `Could not render the quota plan: ${(render.error as Error).message}`}
            </Notice>
          )}
          {plan && <PlanView plan={plan} />}
        </>
      }
    </Section>
  )
}

function PlanView({ plan }: { plan: QuotaPlan }) {
  const fragment = JSON.stringify({ fragment: plan.fragment, ...(plan.scheduler ? { scheduler: plan.scheduler } : {}) }, null, 2)
  return (
    <div aria-label="Rendered quota plan" className="space-y-2">
      <p className="text-sm font-medium text-fg">Not applied. Read-only preview.</p>
      <Notice tone={plan.validation.valid ? 'ok' : 'denied'} role="note">
        {plan.validation.valid ? `Valid (checked by ${plan.validation.validator}).` : `Not valid (${plan.validation.validator}): ${plan.validation.error ?? 'unknown reason'}`}
      </Notice>
      {plan.warnings.length > 0 && (
        <Section level={3} title="Warnings">
          <Notice tone="warning" role="note"><ul className="ml-5 list-disc">{plan.warnings.map(w => <li key={w}>{w}</li>)}</ul></Notice>
        </Section>
      )}
      <CodeBlock label="Quota policy fragment" copyText={fragment} copyLabel="quota policy fragment" maxHeight="md">{fragment}</CodeBlock>
    </div>
  )
}
