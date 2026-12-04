import type { CapabilityDecision } from '../hooks/useCapability'
import { Notice } from './StatusBadge'

export default function CapabilityNotice({ decision }: { decision: CapabilityDecision }) {
  if (!decision.reason) return null
  return <div className="mb-3"><Notice tone={decision.simulated ? 'warning' : 'unknown'} role="status">{decision.reason}</Notice></div>
}
