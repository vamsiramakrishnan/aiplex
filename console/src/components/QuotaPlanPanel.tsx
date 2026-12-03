import { useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { Link } from 'react-router-dom'
import { errorStatus, getQuotaPlan, type AccessPointSpec, type QuotaPlan } from '../api/accessPoints'
import { Button, CodeBlock, Notice, Section, toneText } from './ui'

/** Renders the QuotaPlex fragment for an access point's QoS block. Read-only: applies nothing. */
export default function QuotaPlanPanel({ spec }: { spec: AccessPointSpec }) {
  const [plan, setPlan] = useState<QuotaPlan | null>(null)
  const render = useMutation({ mutationFn: () => getQuotaPlan(spec.id), onSuccess: setPlan })
  const forbidden = errorStatus(render.error) === 403

  return (
    <Section title="Quota plan">
      {!spec.qos ? (
        <p className="text-sm text-muted">This access point has no QoS block, so there is nothing to render. Requests are not subject to access-point limits.</p>
      ) : (
        <>
          <Notice tone="warning" role="note">
            This access point has a QoS block, so requests through it are rejected until a matching quota binding is active.
            Rendering a plan does not create one.
          </Notice>
          <p className="text-sm text-muted">
            Render the QuotaPlex policy fragment for QoS class <strong>{spec.qos.class}</strong> to review it. <strong>Nothing is applied</strong> by this
            view: copy the fragment into the QuotaPlex policy flow (<Link className="text-brand-600 underline-offset-2 hover:underline" to="/quotaplex">QuotaPlex</Link>) to activate it.
          </p>
          <div>
            <Button variant="secondary" onClick={() => render.mutate()} disabled={render.isPending}>
              {render.isPending ? 'Rendering…' : plan ? 'Render again' : 'Render quota plan'}
            </Button>
          </div>
          {render.isError && (
            <p role="alert" className={'text-sm ' + toneText('denied')}>
              {forbidden ? 'You do not have access to quota plans for this access point (administrator role required).' : `Could not render the quota plan: ${(render.error as Error).message}`}
            </p>
          )}
          {plan && <PlanView plan={plan} />}
        </>
      )}
    </Section>
  )
}

function PlanView({ plan }: { plan: QuotaPlan }) {
  const fragment = JSON.stringify({ fragment: plan.fragment, ...(plan.scheduler ? { scheduler: plan.scheduler } : {}) }, null, 2)
  return (
    <div aria-label="Rendered quota plan" className="space-y-2">
      <p className="text-sm font-medium text-fg">Not applied. Read-only preview.</p>
      <p className={'text-sm ' + toneText(plan.validation.valid ? 'ok' : 'denied')}>
        {plan.validation.valid ? `Valid (checked by ${plan.validation.validator}).` : `Not valid (${plan.validation.validator}): ${plan.validation.error ?? 'unknown reason'}`}
      </p>
      {plan.warnings.length > 0 && (
        <Section level={3} title="Warnings">
          <ul className={'ml-5 list-disc text-sm ' + toneText('warning')}>{plan.warnings.map(w => <li key={w}>{w}</li>)}</ul>
        </Section>
      )}
      <div aria-label="Quota policy fragment" role="group">
        <CodeBlock copyText={fragment} copyLabel="quota policy fragment">{fragment}</CodeBlock>
      </div>
    </div>
  )
}
