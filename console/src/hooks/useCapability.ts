import { useQuery } from '@tanstack/react-query'
import { listCapabilities, type CapabilityAvailability } from '../api/client'
import { useOptionalAuth } from './useAuth'

export interface CapabilityDecision {
  allowed: boolean
  simulated: boolean
  loading: boolean
  reason: string | null
}

export function capabilityDecision(capability: CapabilityAvailability | undefined): CapabilityDecision {
  const live = capability?.enabled === true && capability.configured === true && capability.ready === true && capability.simulated === false && capability.state === 'ready'
  const simulated = capability?.enabled === true && capability.simulated === true && capability.ready === false && capability.state === 'simulated'
  return { allowed: live || simulated, simulated, loading: false,
    reason: live ? null : capability?.reason || (simulated ? 'This action is simulated in development.' : 'This action is unavailable on this server.') }
}

/** Capability metadata explains operations; the server still authorizes them. */
export function useCapability(id: string): CapabilityDecision {
  const auth = useOptionalAuth()
  const query = useQuery({
    queryKey: ['capabilities', auth?.user?.sub ?? 'ambient', auth?.user?.tenant_id ?? '', auth?.user?.actor_id ?? ''],
    queryFn: ({ signal }) => listCapabilities(signal),
    enabled: auth === null || auth.isAuthenticated,
    staleTime: 15_000,
    refetchInterval: 30_000,
    retry: false,
  })
  if (auth && !auth.isAuthenticated) return { allowed: false, simulated: false, loading: false, reason: 'Sign in to check action availability.' }
  if (query.isPending) return { allowed: false, simulated: false, loading: true, reason: 'Checking action availability…' }
  if (query.error) return { allowed: false, simulated: false, loading: false, reason: 'Action availability could not be verified. Refresh to try again.' }
  return capabilityDecision(query.data?.capabilities.find((capability) => capability.id === id))
}
