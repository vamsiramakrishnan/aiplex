import { createContext, useContext, useState, useCallback, useEffect, useMemo, useRef, type ReactNode } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import type { PlatformPosture, ResolvedAccess } from '../api/client'

const TOKEN_KEY = 'aiplex_token'
export interface AuthUser {
  sub: string
  principal_id?: string
  subject?: string
  email?: string
  display_name?: string
  roles: string[]
  scopes: string[]
  azp?: string
  scope?: string
  actor_id?: string
  actor_subject?: string
  tenant_id?: string
  tenant_unresolved_reason?: string
  home_tenant?: string
  deployment_scoped?: boolean
  tenancy_mode?: string
  groups?: string[]
  groups_known?: boolean
  token_expires_at?: string
  platform?: PlatformPosture
  access_levels?: string[]
  provider?: string
}
interface AuthContextValue {
  isAuthenticated: boolean
  verifying: boolean
  error: string | null
  user: AuthUser | null
  token: string | null
  /** True when the server authenticated the browser without a stored token (for example the `aiplex dev` Console proxy or Google Cloud IAP). */
  ambient: boolean
  login: (token: string) => Promise<void>
  logout: () => void
}
const AuthContext = createContext<AuthContextValue | null>(null)
function storedToken(): string | null { try { return localStorage.getItem(TOKEN_KEY) } catch { return null } }

class RejectedCredential extends Error {}
type Session = Pick<AuthContextValue, 'token' | 'user' | 'verifying' | 'error' | 'ambient'>
const signedOut: Session = { token: null, user: null, verifying: false, error: null, ambient: false }
const failureMessage = (error: unknown) => error instanceof Error ? error.message : 'Identity verification failed.'

// Use the server-verified canonical identity, rather than trusting JWT decoding.
async function verifyToken(token: string | null, signal?: AbortSignal): Promise<AuthUser> {
  const response = await fetch('/api/v1/iam/whoami', token ? { headers: { Authorization: `Bearer ${token}` }, signal } : { signal })
  if (response.status === 401) throw new RejectedCredential('The server rejected this credential. Sign in with a valid identity.')
  if (!response.ok) throw new Error('Identity verification unavailable. Check your server access and configuration.')
  const access = await response.json() as ResolvedAccess
  if (!/^principal-[0-9a-f]{64}$/.test(access.identity?.principal_id ?? '') || !Array.isArray(access.scopes)) throw new Error('The server returned an invalid verified identity.')
  return {
    sub: access.identity.principal_id,
    principal_id: access.identity.principal_id,
    ...(access.identity.subject ? { subject: access.identity.subject } : {}),
    ...(access.identity.email ? { email: access.identity.email } : {}),
    ...(access.identity.display_name ? { display_name: access.identity.display_name } : {}),
    roles: Array.isArray(access.roles) ? access.roles : [],
    scopes: access.scopes,
    azp: access.identity.authorized_party,
    scope: access.scopes.join(' '),
    ...(access.identity.actor_id ? { actor_id: access.identity.actor_id } : {}),
    ...(access.identity.actor_subject ? { actor_subject: access.identity.actor_subject } : {}),
    ...(access.tenant_id ? { tenant_id: access.tenant_id } : {}),
    ...(access.tenant_unresolved_reason ? { tenant_unresolved_reason: access.tenant_unresolved_reason } : {}),
    ...(access.home_tenant ? { home_tenant: access.home_tenant } : {}),
    ...(typeof access.deployment_scoped === 'boolean' ? { deployment_scoped: access.deployment_scoped } : {}),
    ...(access.tenancy_mode ? { tenancy_mode: access.tenancy_mode } : {}),
    ...(Array.isArray(access.identity.groups) ? { groups: access.identity.groups } : {}),
    ...(typeof access.identity.groups_known === 'boolean' ? { groups_known: access.identity.groups_known } : {}),
    ...(access.token_expires_at ? { token_expires_at: access.token_expires_at } : {}),
    ...(access.platform ? { platform: access.platform } : {}),
    ...(access.identity.access_levels?.length ? { access_levels: access.identity.access_levels } : {}),
    ...(access.identity.provider ? { provider: access.identity.provider } : {}),
  }
}
export function AuthProvider({ children }: { children: ReactNode }) {
  const cache = useQueryClient()
  const pending = useRef<AbortController | null>(null)
  const observed = useRef<string | null>(null)
  // A burst of unauthorized responses can arrive before React commits a
  // session change. Only a currently verified token can be invalidated.
  const verified = useRef<string | null>(null)
  const [session, setSession] = useState<Session>({ ...signedOut, verifying: true })
  const [remoteChange, setRemoteChange] = useState(0)

  // Shared storage is independent of this tab's UI and query cache. A reload
  // must leave the credential in place while the server verifies it.
  const reset = useCallback((token: string | null, verifying: boolean, clearCache = true) => {
    pending.current?.abort()
    pending.current = new AbortController()
    observed.current = token
    verified.current = null
    if (clearCache) cache.clear()
    setSession({ ...signedOut, verifying })
    return pending.current.signal
  }, [cache])

  const accept = useCallback((token: string | null, user: AuthUser) => {
    observed.current = token
    verified.current = token
    setSession({ ...signedOut, user, token, ambient: !token })
  }, [])

  const restore = useCallback(async function restore(allowAmbient = false, rejection: string | null = null): Promise<void> {
    const token = storedToken()
    // During the initial ambient probe there is no outgoing session. Child
    // queries may already be mounted, and clearing them detaches their observers.
    const initialAmbient = allowAmbient && !token && rejection === null
    const signal = reset(token, !!token || allowAmbient, !initialAmbient)
    // Remount local form and selection state on a cross-tab identity change,
    // including when React batches verification and rendering together.
    if (!allowAmbient) setRemoteChange(n => n + 1)
    if (!token && !allowAmbient) return

    // The storage event can still be queued when whoami completes.
    const superseded = () => {
      if (signal.aborted) return true
      if (storedToken() === token) return false
      void restore()
      return true
    }

    try {
      const user = await verifyToken(token, signal)
      if (!superseded()) accept(token, user)
    } catch (error) {
      if (superseded()) return
      if (token && error instanceof RejectedCredential) {
        // Only a rejected, still-current token may be removed. An outage
        // must not erase a working credential in every other tab.
        try { localStorage.removeItem(TOKEN_KEY) } catch {
          setSession({ ...signedOut, error: 'Browser credential storage is unavailable.' })
          return
        }
        // A stale credential can hide a server-side identity (dev proxy or IAP).
        return restore(true, error.message)
      }
      setSession({ ...signedOut, error: token ? failureMessage(error) : rejection })
    }
  }, [accept, reset])

  const logout = useCallback(() => {
    // A late 401 or click in an old tab cannot sign out the newer session.
    if (storedToken() !== observed.current) {
      void restore()
      return
    }
    if (observed.current) {
      try { localStorage.removeItem(TOKEN_KEY) } catch { /* storage may be disabled */ }
    }
    reset(null, false)
  }, [reset, restore])

  const login = useCallback(async (newToken: string) => {
    const raw = newToken.trim().replace(/^Bearer\s+/i, '')
    const previous = observed.current
    if (storedToken() !== previous) {
      void restore()
      throw new Error('Sign in was canceled.')
    }
    const signal = reset(previous, true)
    try {
      if (!raw || /\s/.test(raw)) throw new Error('Enter a bearer credential without whitespace.')
      const user = await verifyToken(raw, signal)
      if (signal.aborted) throw new Error('Sign in was canceled.')
      if (storedToken() !== previous) {
        void restore()
        throw new Error('Sign in was canceled.')
      }
      try { localStorage.setItem(TOKEN_KEY, raw) } catch {
        throw new Error('Browser credential storage is unavailable.')
      }
      accept(raw, user)
    } catch (error) {
      if (signal.aborted) throw new Error('Sign in was canceled.')
      setSession({ ...signedOut, error: failureMessage(error) })
      throw error
    }
  }, [accept, reset, restore])

  useEffect(() => {
    const sync = (event: StorageEvent) => {
      if (event.key !== null && event.key !== TOKEN_KEY) return
      if (event.storageArea && event.storageArea !== localStorage) return
      // Read storage itself: queued events may describe an older change.
      if (storedToken() !== observed.current) void restore()
    }
    window.addEventListener('storage', sync)
    void restore(true)
    return () => {
      window.removeEventListener('storage', sync)
      pending.current?.abort()
    }
  }, [restore])

  useEffect(() => {
    const invalid = (event: Event) => {
      const rejected = (event as CustomEvent<{ token: string | null }>).detail?.token
      if (rejected && rejected === verified.current) logout()
    }
    window.addEventListener('aiplex:session-invalid', invalid)
    return () => window.removeEventListener('aiplex:session-invalid', invalid)
  }, [logout])
  const value = useMemo<AuthContextValue>(() => ({ ...session, isAuthenticated: !!session.user, login, logout }), [session, login, logout])
  return <AuthContext.Provider key={remoteChange} value={value}>{children}</AuthContext.Provider>
}
/** The session when an AuthProvider is mounted, else null (component tests that render a screen alone). */
export function useOptionalAuth(): AuthContextValue | null { return useContext(AuthContext) }
export function useAuth(): AuthContextValue { const ctx = useContext(AuthContext); if (!ctx) throw new Error('useAuth must be used within AuthProvider'); return ctx }
