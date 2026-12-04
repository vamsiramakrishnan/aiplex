import { assertLocalPath, httpRequest, HTTPError } from '@aiplex/sdk/transport'
import { consumeSSE } from '@aiplex/sdk/sse'
export { consumeSSE }

// One connection; hooks retain reconnect and polling policy. This browser
// adapter owns session invalidation; framing and credential transport are shared.
export async function authenticatedSSE(path: string, token: string | null, signal: AbortSignal, onEvent: (event: string, data: string) => void): Promise<'closed' | 'denied'> {
  assertLocalPath(path)
  if (token !== null && !token) throw new Error('An authenticated local stream is required')
  try {
    await httpRequest<void>(path, {
      token, signal, headers: { Accept: 'text/event-stream' },
      onUnauthorized: () => window.dispatchEvent(new CustomEvent('aiplex:session-invalid', { detail: { token } })),
    }, async (response) => {
      if (!response.body) throw new Error('Event stream unavailable')
      if (response.headers?.get('Content-Type') && !response.headers.get('Content-Type')!.toLowerCase().startsWith('text/event-stream')) {
        await response.body.cancel(); throw new Error('Invalid event stream content type')
      }
      await consumeSSE(response.body, onEvent, signal)
    })
    return 'closed'
  } catch (error) {
    if (signal.aborted) return 'closed'
    if (error instanceof HTTPError && (error.status === 401 || error.status === 403)) return 'denied'
    throw error
  }
}
