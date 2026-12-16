// Start both contexts in the user's click handler. Browser resamplers handle
// the device -> 16 kHz capture and 24 kHz reply -> speaker independently.
export async function createAudio({ onChunk, onLevel, onError, signal }) {
  signal?.throwIfAborted()
  if (!navigator.mediaDevices?.getUserMedia || !window.AudioWorkletNode) {
    throw new DOMException('Microphone or AudioWorklet unavailable', 'NotSupportedError')
  }
  let capture, speaker, stream, source, recorder
  let closed = false
  let muted = false
  let epoch = 0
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

  function mute(value) {
    if (closed || value === muted) return
    muted = value
    stream.getAudioTracks().forEach(track => { track.enabled = !muted })
    // Discard both a partially filled packet and any already queued packet.
    recorder.port.postMessage({ muted, epoch: ++epoch })
    if (muted) onLevel(0)
  }

  function play(pcm) {
    if (closed) return
    const frames = pcm.byteLength / 2
    const now = speaker.currentTime
    const start = next > now ? next : now + 0.04
    // Bound duration and node count separately, even for tiny audio frames.
    if (!Number.isInteger(frames) || !frames || pending.size >= 512 ||
        start + frames / 24000 > now + 20) return fail()
    try {
      const view = new DataView(pcm)
      const buffer = speaker.createBuffer(1, frames, 24000)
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
  let abort
  const cancelled = new Promise((_, reject) => {
    abort = () => { close(); reject(signal.reason) }
    signal?.addEventListener('abort', abort, { once: true })
  })
  try {
    capture = new AudioContext({ sampleRate: 16000, latencyHint: 'interactive' })
    speaker = new AudioContext({ latencyHint: 'interactive' })
    if (capture.sampleRate !== 16000) throw new Error('Unsupported microphone sample rate')
    const microphone = navigator.mediaDevices.getUserMedia({
      audio: { channelCount: 1, echoCancellation: true, noiseSuppression: true },
    }).then(media => {
      if (closed) media.getTracks().forEach(track => track.stop())
      else stream = media
    })
    await Promise.race([cancelled, Promise.all([
      microphone, capture.resume(), speaker.resume(),
      capture.audioWorklet.addModule(new URL('./worklet.js', import.meta.url)),
    ])])
    signal?.throwIfAborted()
    const track = stream.getAudioTracks()[0]
    if (!track || track.readyState === 'ended') throw new Error('Microphone unavailable')
    track.onended = fail
    source = capture.createMediaStreamSource(stream)
    recorder = new AudioWorkletNode(capture, 'voice-capture', {
      numberOfOutputs: 0, channelCount: 1, channelCountMode: 'explicit',
    })
    recorder.onprocessorerror = fail
    recorder.port.onmessage = ({ data }) => {
      if (closed) return
      if (data === 'overflow') return fail()
      recorder.port.postMessage('ack')
      if (muted || data.epoch !== epoch) return
      onLevel(data.level)
      onChunk(data.pcm)
    }
    for (const ctx of [capture, speaker]) {
      ctx.onstatechange = () => { if (ctx.state !== 'running') fail() }
    }
    source.connect(recorder)
    return { mute, play, interrupt, close }
  } catch (error) {
    close()
    throw error
  }
}

// Captions can trail the turn marker. Preserve deltas, including partial
// words. A leading space or punctuation can finish the previous sentence.
export function appendCaption(previous, delta, boundary) {
  if (!previous) return delta
  if (previous.endsWith(' ')) delta = delta.replace(/^ +/, '')
  const split = boundary && delta && !/\s$/.test(previous) && !/^[\s\p{P}]/u.test(delta)
  return previous + (split ? '\n' : '') + delta
}
