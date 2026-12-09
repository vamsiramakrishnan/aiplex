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

// Use the server-verified canonical identity, rather than trusting JWT decoding.
async function verifyToken(token: string | null, signal?: AbortSignal): Promise<AuthUser> {
  const response = await fetch('/api/v1/iam/whoami', token ? { headers: { Authorization: `Bearer ${token}` }, signal } : { signal })
  if (!response.ok) throw new Error(response.status === 401 ? 'The server rejected this credential. Sign in with a valid identity.' : 'Identity verification unavailable. Check your server access and configuration.')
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
  const initialToken = useRef(storedToken())
  const generation = useRef(0)
  const activeToken = useRef<string | null>(null)
  const [session, setSession] = useState<{ token: string | null; user: AuthUser | null; verifying: boolean; error: string | null; ambient: boolean }>({ token: null, user: null, verifying: true, error: null, ambient: false })
  const clear = useCallback(() => { activeToken.current = null; try { localStorage.removeItem(TOKEN_KEY) } catch { /* storage may be disabled */ }; cache.clear() }, [cache])
  const logout = useCallback(() => { generation.current++; clear(); setSession({ token: null, user: null, verifying: false, error: null, ambient: false }) }, [clear])
  const login = useCallback(async (newToken: string) => {
    const raw = newToken.trim().replace(/^Bearer\s+/i, '')
    const current = ++generation.current
    clear()
    setSession({ token: null, user: null, verifying: true, error: null, ambient: false })
    try {
      if (!raw || /\s/.test(raw)) throw new Error('Enter a bearer credential without whitespace.')
      const user = await verifyToken(raw)
      if (generation.current !== current) throw new Error('Sign in was canceled.')
      localStorage.setItem(TOKEN_KEY, raw)
      activeToken.current = raw
      setSession({ token: raw, user, verifying: false, error: null, ambient: false })
    } catch (error) {
      if (generation.current === current) setSession({ token: null, user: null, verifying: false, error: error instanceof Error ? error.message : 'Identity verification failed.', ambient: false })
      throw error
    }
  }, [clear])
  useEffect(() => {
    const controller = new AbortController()
    if (!initialToken.current) {
      // No stored credential. A server in front of the Console may still
      // authenticate this browser (the local development proxy adds the
      // developer token), so ask who we are before showing a sign-in form.
      const current = ++generation.current
      verifyToken(null, controller.signal).then((user) => {
        if (generation.current !== current || controller.signal.aborted) return
        setSession({ token: null, user, verifying: false, error: null, ambient: true })
      }, () => {
        if (generation.current !== current || controller.signal.aborted) return
        setSession({ token: null, user: null, verifying: false, error: null, ambient: false })
      })
      return () => { controller.abort() }
    }
    const current = ++generation.current
    clear()
    setSession({ token: null, user: null, verifying: true, error: null, ambient: false })
    verifyToken(initialToken.current, controller.signal).then((user) => {
      if (generation.current !== current || controller.signal.aborted) return
      try { localStorage.setItem(TOKEN_KEY, initialToken.current!) } catch { setSession({ token: null, user: null, verifying: false, error: 'Browser credential storage is unavailable.', ambient: false }); return }
      activeToken.current = initialToken.current
      setSession({ token: initialToken.current, user, verifying: false, error: null, ambient: false })
    }, (error: unknown) => {
      if (generation.current !== current || controller.signal.aborted) return
      const message = error instanceof Error ? error.message : 'Identity verification failed.'
      // A stale stored credential must not hide a server-side identity.
      verifyToken(null, controller.signal).then((user) => {
        if (generation.current !== current || controller.signal.aborted) return
        setSession({ token: null, user, verifying: false, error: null, ambient: true })
      }, () => {
        if (generation.current !== current || controller.signal.aborted) return
        setSession({ token: null, user: null, verifying: false, error: message, ambient: false })
      })
    })
    return () => { controller.abort() }
  }, [clear])
  useEffect(() => { const invalid = (event: Event) => { const rejected = (event as CustomEvent<{ token: string | null }>).detail?.token; if (activeToken.current && rejected === activeToken.current) logout() }; window.addEventListener('aiplex:session-invalid', invalid); return () => window.removeEventListener('aiplex:session-invalid', invalid) }, [logout])
  const value = useMemo<AuthContextValue>(() => ({ ...session, isAuthenticated: !!session.user, login, logout }), [session, login, logout])
  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>
}
/** The session when an AuthProvider is mounted, else null (component tests that render a screen alone). */
export function useOptionalAuth(): AuthContextValue | null { return useContext(AuthContext) }
export function useAuth(): AuthContextValue { const ctx = useContext(AuthContext); if (!ctx) throw new Error('useAuth must be used within AuthProvider'); return ctx }
