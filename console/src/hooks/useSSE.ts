import { useEffect, useState } from 'react'
import { useAuth } from './useAuth'
import { authenticatedSSE } from '../sse'

/** A figure is null when the server could not read it: unknown, never 0. */
interface SSEStats {
  total_instances: number | null
  running: number | null
  mcplex: number | null
  a2aplex: number | null
  llmplex: number | null
  skillsplex?: number | null
  agents: number | null
  delegations: number | null
  denials: number | null
  timestamp: string
}

export function useSSE(enabled = true): SSEStats | null {
  const { token, isAuthenticated: authed } = useAuth()
  const isAuthenticated = authed ?? !!token
  const [snapshot, setSnapshot] = useState<{ token: string; stats: SSEStats } | null>(null)

  useEffect(() => {
    if (!enabled || !isAuthenticated) return
    const controller = new AbortController()
    let retry: ReturnType<typeof setTimeout> | undefined

    const connect = async () => {
      try {
        const outcome = await authenticatedSSE('/events/stream', token, controller.signal, (event, data) => {
          if (event !== 'stats' || controller.signal.aborted) return
          try { setSnapshot({ token: token ?? '', stats: JSON.parse(data) as SSEStats }) } catch { /* ignore malformed event */ }
        })
        if (outcome === 'denied') return
      } catch {
        // Dashboard polling remains available while the stream reconnects.
      }
      if (!controller.signal.aborted) retry = setTimeout(() => { void connect() }, 3000)
    }
    void connect()
    return () => { controller.abort(); if (retry !== undefined) clearTimeout(retry) }
  }, [enabled, token, isAuthenticated])

  return enabled && snapshot?.token === (token ?? '') ? snapshot.stats : null
}
