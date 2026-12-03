import type { ReactNode } from 'react'
import { qosScopeLabel, type AccessPointSpec } from '../api/accessPoints'
import { DescriptionList, Section } from './ui'

/**
 * The facts of one access point: caller kinds, resource counts, QoS class and limit scope.
 * With `titled` (the default) the card also names the access point, for lists that show
 * several; a page that already carries the name passes `titled={false}` and gets the facts only.
 */
export default function AccessPointSummaryCard({ spec, revision, footer, titled = true }: {
  spec: AccessPointSpec
  revision?: number
  footer?: ReactNode
  titled?: boolean
}) {
  const items = [
    { term: 'Callers', detail: spec.caller_kinds.join(', ') || '—' },
    { term: 'Models', detail: spec.models?.length ?? 0 },
    { term: 'Tools', detail: spec.tools?.length ?? 0 },
    { term: 'Skills', detail: spec.skills?.length ?? 0 },
    { term: 'QoS class', detail: spec.qos ? spec.qos.class : 'none' },
    ...(spec.qos ? [{ term: 'Limit scope', detail: qosScopeLabel(spec.qos.scope) }] : []),
    ...(revision !== undefined ? [{ term: 'Revision', detail: revision }] : []),
  ]
  return (
    <article aria-label={`Access point ${spec.display_name || spec.id}`} className="rounded-md border border-line bg-canvas p-4">
      {titled && (
        <Section level={3} title={spec.display_name || spec.id} description={spec.display_name ? <span className="font-mono text-xs">{spec.id}</span> : undefined} className="mb-2" />
      )}
      <DescriptionList items={items} />
      {footer && <div className="mt-3">{footer}</div>}
    </article>
  )
}
