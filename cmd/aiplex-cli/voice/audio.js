// @ts-check

/**
 * Limits the CLI serves in index.html (cmd/aiplex-cli/voice_limits.go).
 * The page has no copies of these values.
 * @typedef {object} VoiceLimits
 * @property {number} connectMs Wait for the session to start.
 * @property {number} finishMs Wait for the final captions after Finish.
 * @property {number} returnMs Wait for the CLI to accept a returned prompt.
 * @property {number} promptBytes Largest prompt the CLI accepts.
 * @property {number} sendBacklogBytes Unsent audio allowed on the socket.
 * @property {number} captureRate Capture sample rate in Hz.
 * @property {number} captureFrameBytes PCM16 bytes in one capture packet.
 * @property {number} captureBacklog Unacknowledged capture packets.
 * @property {number} replyRate Reply audio sample rate in Hz.
 * @property {number} playbackSeconds Reply audio queued ahead of the speaker.
 * @property {number} playbackBuffers Reply buffers queued ahead of the speaker.
 */

/** @type {ReadonlyArray<keyof VoiceLimits>} */
const limitNames = [
  'connectMs', 'finishMs', 'returnMs', 'promptBytes', 'sendBacklogBytes', 'captureRate',
  'captureFrameBytes', 'captureBacklog', 'replyRate', 'playbackSeconds', 'playbackBuffers',
]

/**
 * Reads the limits the CLI rendered into the page. Anything missing or
 * malformed returns null, and the page refuses to start a session.
 * @param {string | null | undefined} content
 * @returns {VoiceLimits | null}
 */
export function parseLimits(content) {
  let value
  try { value = JSON.parse(content ?? '') } catch { return null }
  if (!value || typeof value !== 'object') return null
  for (const name of limitNames) {
    if (!Number.isSafeInteger(value[name]) || value[name] <= 0) return null
  }
  return value
}

/**
 * @typedef {object} CaptureMessage
 * @property {ArrayBuffer} pcm
 * @property {number} level
 * @property {number} epoch
 */

/**
 * @typedef {object} VoiceAudio
 * @property {(value: boolean) => void} mute
 * @property {(pcm: ArrayBuffer) => void} play
 * @property {() => void} interrupt
 * @property {() => void} close
 */

/**
 * Start both contexts in the user's click handler. Browser resamplers handle
 * the device -> capture rate and reply rate -> speaker independently.
 * @param {object} options
 * @param {VoiceLimits} options.limits
 * @param {(pcm: ArrayBuffer) => void} options.onChunk
 * @param {(level: number) => void} options.onLevel
 * @param {() => void} options.onError
 * @param {AbortSignal} [options.signal]
 * @returns {Promise<VoiceAudio>}
 */
export async function createAudio({ limits, onChunk, onLevel, onError, signal }) {
  signal?.throwIfAborted()
  if (!navigator.mediaDevices?.getUserMedia || !window.AudioWorkletNode) {
    throw new DOMException('Microphone or AudioWorklet unavailable', 'NotSupportedError')
  }
  /** @type {AudioContext | undefined} */
  let capture
  /** @type {AudioContext | undefined} */
  let speaker
  /** @type {MediaStream | undefined} */
  let stream
  /** @type {MediaStreamAudioSourceNode | undefined} */
  let source
  /** @type {AudioWorkletNode | undefined} */
  let recorder
  let closed = false
  let muted = false
  let epoch = 0
  /** @type {Set<AudioBufferSourceNode>} */
  const pending = new Set()
  let next = 0

  function interrupt() {
    for (const node of pending) {
      node.onended = null
      node.stop()
      node.disconnect()
    }
    pending.clear()
    next = 0
  }

  function close() {
    if (closed) return
    closed = true
    signal?.removeEventListener('abort', abort)
    stream?.getTracks().forEach(track => track.stop())
    source?.disconnect()
    recorder?.port.close()
    recorder?.disconnect()
    interrupt()
    for (const ctx of [capture, speaker]) {
      if (ctx && ctx.state !== 'closed') void ctx.close().catch(() => {})
    }
  }

  function fail() {
    if (closed) return
    close()
    onError()
  }

  /** @param {boolean} value */
  function mute(value) {
    if (closed || value === muted || !stream || !recorder) return
    muted = value
    stream.getAudioTracks().forEach(track => { track.enabled = !muted })
    // Discard both a partially filled packet and any already queued packet.
    recorder.port.postMessage({ muted, epoch: ++epoch })
    if (muted) onLevel(0)
  }

  /** @param {ArrayBuffer} pcm */
  function play(pcm) {
    if (closed || !speaker) return
    const frames = pcm.byteLength / 2
    const now = speaker.currentTime
    const start = next > now ? next : now + 0.04
    // Bound duration and node count separately, even for tiny audio frames.
    if (!Number.isInteger(frames) || !frames || pending.size >= limits.playbackBuffers ||
        start + frames / limits.replyRate > now + limits.playbackSeconds) return fail()
    try {
      const view = new DataView(pcm)
      const buffer = speaker.createBuffer(1, frames, limits.replyRate)
      const channel = buffer.getChannelData(0)
      for (let i = 0; i < frames; i++) channel[i] = view.getInt16(i * 2, true) / 32768
      const node = speaker.createBufferSource()
      node.buffer = buffer
      node.connect(speaker.destination)
      node.onended = () => {
        pending.delete(node)
        node.disconnect()
      }
      node.start(start)
      pending.add(node)
      next = start + buffer.duration
    } catch {
      fail()
    }
  }

  // A browser permission prompt may outlive the page's current session.
  // Cancel immediately and stop any device granted after cancellation.
  /** @type {() => void} */
  let abort = () => {}
  /** @type {Promise<never>} */
  const cancelled = new Promise((_, reject) => {
    abort = () => { close(); reject(signal?.reason) }
    signal?.addEventListener('abort', abort, { once: true })
  })
  try {
    const capturing = new AudioContext({ sampleRate: limits.captureRate, latencyHint: 'interactive' })
    const speaking = new AudioContext({ latencyHint: 'interactive' })
    capture = capturing
    speaker = speaking
    if (capturing.sampleRate !== limits.captureRate) throw new Error('Unsupported microphone sample rate')
    const microphone = navigator.mediaDevices.getUserMedia({
      audio: { channelCount: 1, echoCancellation: true, noiseSuppression: true },
    }).then(media => {
      if (closed) media.getTracks().forEach(track => track.stop())
      else stream = media
    })
    await Promise.race([cancelled, Promise.all([
      microphone, capturing.resume(), speaking.resume(),
      capturing.audioWorklet.addModule(new URL('./worklet.js', import.meta.url)),
    ])])
    signal?.throwIfAborted()
    const track = stream?.getAudioTracks()[0]
    if (!stream || !track || track.readyState === 'ended') throw new Error('Microphone unavailable')
    track.onended = fail
    source = capturing.createMediaStreamSource(stream)
    const node = new AudioWorkletNode(capturing, 'voice-capture', {
      numberOfOutputs: 0, channelCount: 1, channelCountMode: 'explicit',
      processorOptions: { frameBytes: limits.captureFrameBytes, backlog: limits.captureBacklog },
    })
    recorder = node
    node.onprocessorerror = fail
    node.port.onmessage = ({ data }) => {
      if (closed) return
      if (data === 'overflow') return fail()
      node.port.postMessage('ack')
      const packet = /** @type {CaptureMessage} */ (data)
      if (muted || packet.epoch !== epoch) return
      onLevel(packet.level)
      onChunk(packet.pcm)
    }
    for (const ctx of [capturing, speaking]) {
      ctx.onstatechange = () => { if (ctx.state !== 'running') fail() }
    }
    source.connect(node)
    return { mute, play, interrupt, close }
  } catch (error) {
    close()
    throw error
  }
}

/**
 * Captions can trail the turn marker. Preserve deltas, including partial
 * words. A leading space or punctuation can finish the previous sentence.
 * @param {string} previous
 * @param {string} delta
 * @param {boolean} boundary
 * @returns {string}
 */
export function appendCaption(previous, delta, boundary) {
  if (!previous) return delta
  if (previous.endsWith(' ')) delta = delta.replace(/^ +/, '')
  const split = boundary && delta && !/\s$/.test(previous) && !/^[\s\p{P}]/u.test(delta)
  return previous + (split ? '\n' : '') + delta
}
