import { act, renderHook, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider, useQuery } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { useState, type ReactNode } from 'react'
import { AuthProvider, useAuth } from '../hooks/useAuth'
const fetchMock = vi.fn()
const original = global.fetch
function setup() { const cache = new QueryClient(); const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={cache}><AuthProvider>{children}</AuthProvider></QueryClientProvider>; return { ...renderHook(() => useAuth(), { wrapper }), cache } }
beforeEach(() => { localStorage.clear(); global.fetch = fetchMock; fetchMock.mockReset() })
afterEach(() => { global.fetch = original })
describe('Verified Console sessions', () => {
  it('does not trust a decodable token when the server rejects its identity', async () => {
    localStorage.setItem('aiplex_token', 'header.eyJzdWIiOiJmb3JnZWQifQ.signature'); fetchMock.mockResolvedValue({ ok: false, status: 401 }); const hook = setup(); expect(hook.result.current.isAuthenticated).toBe(false)
    await waitFor(() => expect(hook.result.current.verifying).toBe(false)); expect(hook.result.current.isAuthenticated).toBe(false); expect(hook.result.current.error).toContain('server rejected'); expect(localStorage.getItem('aiplex_token')).toBeNull()
  })
  it('uses verified canonical IDs, clears session caches and ignores stale-token rejections', async () => {
    const id = 'principal-' + 'a'.repeat(64); fetchMock.mockResolvedValue({ ok: true, json: async () => ({ identity: { principal_id: id, subject: 'immutable-subject', email: 'display@example.com' }, scopes: ['llm:model:current'] }) }); const hook = setup(); hook.cache.setQueryData(['private-data'], 'old-session')
    await act(async () => { await hook.result.current.login('Bearer new-token') }); expect(hook.result.current.isAuthenticated).toBe(true); expect(hook.result.current.user?.sub).toBe(id); expect(hook.cache.getQueryData(['private-data'])).toBeUndefined(); expect(fetchMock).toHaveBeenCalledWith('/api/v1/iam/whoami', expect.objectContaining({ headers: { Authorization: 'Bearer new-token' } }))
    act(() => window.dispatchEvent(new CustomEvent('aiplex:session-invalid', { detail: { token: 'old-token' } }))); expect(hook.result.current.isAuthenticated).toBe(true)
    hook.cache.setQueryData(['private-data'], 'current-session'); act(() => window.dispatchEvent(new CustomEvent('aiplex:session-invalid', { detail: { token: 'new-token' } }))); expect(hook.result.current.isAuthenticated).toBe(false); expect(hook.cache.getQueryData(['private-data'])).toBeUndefined()
  })
})

const key = 'aiplex_token'
const verified = (letter: string) => ({
  ok: true,
  json: async () => ({ identity: { principal_id: 'principal-' + letter.repeat(64), subject: letter }, scopes: [] }),
})

// Let a late response arrive even after its AbortSignal has been canceled.
function pendingResponse() {
  let resolve!: (value: unknown) => void
  fetchMock.mockReturnValueOnce(new Promise(done => { resolve = done }))
  return (response: unknown) => act(async () => { resolve(response) })
}

function storageEvent(newValue: string | null, eventKey: string | null = key, storageArea = localStorage) {
  act(() => { window.dispatchEvent(new StorageEvent('storage', { key: eventKey, newValue, storageArea })) })
}

describe('shared browser credential', () => {
  it('keeps child queries mounted during the initial ambient identity check', async () => {
    const cache = new QueryClient()
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={cache}><AuthProvider>{children}</AuthProvider></QueryClientProvider>
    )
    const finish = pendingResponse()
    const load = vi.fn(async () => 'ready')
    const hook = renderHook(() => useQuery({ queryKey: ['startup'], queryFn: load }), { wrapper })
    await finish(verified('a'))
    await waitFor(() => expect(hook.result.current.data).toBe('ready'))
    expect(load).toHaveBeenCalledTimes(1)
  })

  it('verifies a saved token in place, without logging other tabs out and in on reload', async () => {
    localStorage.setItem(key, 'saved')
    const finish = pendingResponse()
    const remove = vi.spyOn(Storage.prototype, 'removeItem')
    const write = vi.spyOn(Storage.prototype, 'setItem')
    try {
      const hook = setup()
      expect(localStorage.getItem(key)).toBe('saved')
      await finish(verified('a'))
      expect(hook.result.current.token).toBe('saved')
      expect(remove).not.toHaveBeenCalled()
      expect(write).not.toHaveBeenCalled()
    } finally {
      remove.mockRestore()
      write.mockRestore()
    }
  })

  it.each(['remove', 'clear'])('invalidates pending verification and cached private data on %s', async operation => {
    localStorage.setItem(key, 'old')
    const finish = pendingResponse()
    const hook = setup()
    hook.cache.setQueryData(['private'], 'old')
    if (operation === 'clear') localStorage.clear()
    else localStorage.removeItem(key)
    storageEvent(null, operation === 'clear' ? null : key)
    expect(hook.cache.getQueryData(['private'])).toBeUndefined()
    expect(hook.result.current.verifying).toBe(false)
    await finish(verified('a'))
    expect(hook.result.current.isAuthenticated).toBe(false)
    expect(localStorage.getItem(key)).toBeNull()
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })

  it('does not restore a token removed before the sign-out event is delivered', async () => {
    localStorage.setItem(key, 'old')
    const finish = pendingResponse()
    const hook = setup()
    localStorage.removeItem(key)
    await finish(verified('a'))
    expect(hook.result.current).toMatchObject({ verifying: false, isAuthenticated: false, user: null })
    expect(localStorage.getItem(key)).toBeNull()
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })

  it('drops the old UI and cache before accepting a verified replacement, then signs out on removal', async () => {
    localStorage.setItem(key, 'old')
    fetchMock.mockResolvedValueOnce(verified('a'))
    const hook = setup()
    await waitFor(() => expect(hook.result.current.user?.subject).toBe('a'))
    hook.cache.setQueryData(['private'], 'old')
    const finish = pendingResponse()
    localStorage.setItem(key, 'next')
    storageEvent('next')
    expect(hook.result.current).toMatchObject({ user: null, verifying: true, isAuthenticated: false, token: null })
    expect(hook.cache.getQueryData(['private'])).toBeUndefined()
    expect(fetchMock.mock.calls[1][1].headers.Authorization).toBe('Bearer next')
    await finish(verified('b'))
    expect(hook.result.current.user?.subject).toBe('b')
    expect(hook.result.current.token).toBe('next')
    hook.cache.setQueryData(['private'], 'next')
    localStorage.removeItem(key)
    storageEvent(null)
    expect(hook.result.current.user).toBeNull()
    expect(hook.cache.getQueryData(['private'])).toBeUndefined()
  })

  it.each([true, false])('reads current storage before a delayed event, even if an old verification succeeds = %s', async success => {
    localStorage.setItem(key, 'old')
    const finish = pendingResponse()
    const hook = setup()
    localStorage.setItem(key, 'latest')
    fetchMock.mockResolvedValueOnce(verified('c'))
    await finish(success ? verified('a') : { ok: false, status: 401 })
    expect(localStorage.getItem(key)).toBe('latest')
    expect(hook.result.current.user?.subject).toBe('c')
    expect(fetchMock.mock.calls[1][1].headers.Authorization).toBe('Bearer latest')
  })

  it('cancels a pending manual login when another tab signs in', async () => {
    fetchMock.mockResolvedValueOnce({ ok: false, status: 401 })
    const hook = setup()
    await waitFor(() => expect(hook.result.current.verifying).toBe(false))
    const finish = pendingResponse()
    let login!: Promise<void>
    act(() => { login = hook.result.current.login('mine') })
    const canceled = expect(login).rejects.toThrow('canceled')
    localStorage.setItem(key, 'other')
    fetchMock.mockResolvedValueOnce(verified('b'))
    storageEvent('other')
    await finish(verified('a'))
    await canceled
    expect(localStorage.getItem(key)).toBe('other')
    expect(hook.result.current.token).toBe('other')
  })

  it('does not persist a login response after the provider has unmounted', async () => {
    fetchMock.mockResolvedValueOnce({ ok: false, status: 401 })
    const hook = setup()
    await waitFor(() => expect(hook.result.current.verifying).toBe(false))
    const finish = pendingResponse()
    let login!: Promise<void>
    act(() => { login = hook.result.current.login('mine') })
    const canceled = expect(login).rejects.toThrow('canceled')
    hook.unmount()
    await finish(verified('a'))
    await canceled
    expect(localStorage.getItem(key)).toBeNull()
  })

  it('ignores unrelated storage events and does not let a late 401 erase another tab’s credential', async () => {
    localStorage.setItem(key, 'old')
    fetchMock.mockResolvedValueOnce(verified('a'))
    const hook = setup()
    await waitFor(() => expect(hook.result.current.isAuthenticated).toBe(true))
    storageEvent('other', 'theme')
    storageEvent('other', key, sessionStorage)
    expect(fetchMock).toHaveBeenCalledTimes(1)
    localStorage.setItem(key, 'next')
    fetchMock.mockResolvedValueOnce(verified('b'))
    act(() => { window.dispatchEvent(new CustomEvent('aiplex:session-invalid', { detail: { token: 'old' } })) })
    await waitFor(() => expect(hook.result.current.token).toBe('next'))
    expect(localStorage.getItem(key)).toBe('next')
  })

  it('does not let a burst of old unauthorized responses remove a replacement while it is being verified', async () => {
    localStorage.setItem(key, 'old')
    fetchMock.mockResolvedValueOnce(verified('a'))
    const hook = setup()
    await waitFor(() => expect(hook.result.current.token).toBe('old'))
    localStorage.setItem(key, 'next')
    const finish = pendingResponse()
    act(() => {
      for (let i = 0; i < 2; i++) {
        window.dispatchEvent(new CustomEvent('aiplex:session-invalid', { detail: { token: 'old' } }))
      }
    })
    expect(localStorage.getItem(key)).toBe('next')
    await finish(verified('b'))
    expect(hook.result.current.token).toBe('next')
  })

  it('keeps the new identity when an older ambient fallback finishes last', async () => {
    localStorage.setItem(key, 'expired')
    fetchMock.mockResolvedValueOnce({ ok: false, status: 401 })
    const finish = pendingResponse()
    const hook = setup()
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(2))
    expect(localStorage.getItem(key)).toBeNull()
    localStorage.setItem(key, 'next')
    fetchMock.mockResolvedValueOnce(verified('b'))
    storageEvent('next')
    await waitFor(() => expect(hook.result.current.token).toBe('next'))
    await finish(verified('a'))
    expect(hook.result.current.user?.subject).toBe('b')
    expect(hook.result.current.ambient).toBe(false)
  })

  it('remounts local form state on an account change and reads the latest credential, not the queued event value', async () => {
    const cache = new QueryClient()
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={cache}><AuthProvider>{children}</AuthProvider></QueryClientProvider>
    )
    localStorage.setItem(key, 'first')
    fetchMock.mockResolvedValueOnce(verified('a')).mockResolvedValueOnce(verified('c'))
    const hook = renderHook(() => {
      const [draft, setDraft] = useState('')
      return { auth: useAuth(), draft, setDraft }
    }, { wrapper })
    await waitFor(() => expect(hook.result.current.auth.token).toBe('first'))
    act(() => hook.result.current.setDraft('first session'))
    localStorage.setItem(key, 'latest')
    storageEvent('intermediate')
    await waitFor(() => expect(hook.result.current.auth.token).toBe('latest'))
    expect(hook.result.current.draft).toBe('')
    expect(fetchMock.mock.calls[1][1].headers.Authorization).toBe('Bearer latest')
  })

  it('does not erase the shared token or assume an ambient identity during an outage', async () => {
    localStorage.setItem(key, 'saved')
    fetchMock.mockResolvedValueOnce({ ok: false, status: 503 }).mockResolvedValueOnce(verified('b'))
    const hook = setup()
    await waitFor(() => expect(hook.result.current.verifying).toBe(false))
    expect(hook.result.current.user).toBeNull()
    expect(localStorage.getItem(key)).toBe('saved')
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })
})
