import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { pathId, pathSegment, runRedrive, runCancel, getAgent } from '../api/client'
import { quotaAttempt, quotaReconciliation } from '../api/quota'

const fetchMock = vi.fn()
const original = global.fetch
beforeEach(() => { global.fetch = fetchMock as never; fetchMock.mockReset(); localStorage.clear() })
afterEach(() => { global.fetch = original })

describe('pathSegment', () => {
  it.each(['', '.', '..', 'a/b', 'a\\b', 'a?b', 'a#b', 'a\nb', 'a\u0000b', 'a\u007fb'])('refuses %j', (id) => {
    expect(() => pathSegment(id)).toThrow(/not a valid ID/)
  })
  it('encodes other IDs as Go prints a path, leaving : and @ raw', () => {
    expect(pathSegment('run-1')).toBe('run-1')
    expect(pathSegment('user:alice@example.com')).toBe('user:alice@example.com')
    expect(pathSegment('a%2Fb')).toBe('a%252Fb')
    expect(pathSegment('...')).toBe('...')
  })
  it('stops typed lookups before any request', () => {
    expect(() => quotaAttempt('..')).toThrow(/not a valid ID/)
    expect(() => quotaReconciliation('a/b')).toThrow(/not a valid ID/)
    expect(fetchMock).not.toHaveBeenCalled()
  })
})

describe('pathId', () => {
  it.each(['', '.', '..'])('refuses %j', (id) => {
    expect(() => pathId(id)).toThrow(/not a valid ID/)
  })
  it('encodes everything else as Go prints a path', () => {
    expect(pathId('a/b')).toBe('a%2Fb')
    expect(pathId('a?b#c')).toBe('a%3Fb%23c')
    expect(pathId('user:alice@example.com')).toBe('user:alice@example.com')
    // Go leaves these sub-delimiters raw in a path and escapes ! ' ( ) *.
    expect(pathId("$&+,;=")).toBe("$&+,;=")
    expect(pathId("a!b'c(d)e*f")).toBe('a%21b%27c%28d%29e%2Af')
    expect(pathId('a b%c')).toBe('a%20b%25c')
    expect(pathId('é')).toBe('%C3%A9')
    expect(pathId('...')).toBe('...')
  })
  it('sends an agent ID with @ the way the API router reads it', async () => {
    fetchMock.mockResolvedValueOnce(new Response(JSON.stringify({ client_id: 'svc@example' }), { status: 200, headers: { 'Content-Type': 'application/json' } }))
    await getAgent('svc@example')
    expect(String(fetchMock.mock.calls[0][0])).toMatch(/\/api\/v1\/agents\/svc@example$/)
  })
  it('stops a dot-segment ID before any request', () => {
    expect(() => getAgent('..')).toThrow(/not a valid ID/)
    expect(fetchMock).not.toHaveBeenCalled()
  })
})

describe('run action errors', () => {
  it('shows the message of a JSON 502 TAPE_ERROR', async () => {
    fetchMock.mockResolvedValueOnce(new Response(JSON.stringify({ code: 'TAPE_ERROR', message: 'tape admin call failed: connection refused' }), { status: 502, statusText: 'Bad Gateway', headers: { 'Content-Type': 'application/json' } }))
    await expect(runRedrive('run-1')).rejects.toMatchObject({ message: 'tape admin call failed: connection refused', code: 'TAPE_ERROR', status: 502 })
  })
  it('does not show the markup of a proxy HTML 502 page', async () => {
    fetchMock.mockResolvedValueOnce(new Response('<html><body>502</body></html>', { status: 502, statusText: 'Bad Gateway', headers: { 'Content-Type': 'text/html' } }))
    await expect(runRedrive('run-1')).rejects.toMatchObject({ message: 'Bad Gateway', status: 502 })
  })
  it('still parses a JSON 503 TAPE_UNAVAILABLE', async () => {
    fetchMock.mockResolvedValueOnce(new Response(JSON.stringify({ message: 'Tape admin is not configured', code: 'TAPE_UNAVAILABLE' }), { status: 503, statusText: 'Service Unavailable' }))
    await expect(runCancel('run-1', 'why')).rejects.toMatchObject({ message: 'Tape admin is not configured', code: 'TAPE_UNAVAILABLE', status: 503 })
  })
})
