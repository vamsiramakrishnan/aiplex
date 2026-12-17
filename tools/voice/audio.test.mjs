// Run with node --test tools/voice/audio.test.mjs. No device or network required.
import assert from 'node:assert/strict'
import test from 'node:test'
import { appendCaption, createAudio, parseLimits } from '../../cmd/aiplex-cli/voice/audio.js'

// The page receives its limits from the CLI (cmd/aiplex-cli/voice_limits.go,
// checked by TestVoicePageLimits). These are the same values, for the test.
const limits = {
  connectMs: 25000, finishMs: 12000, returnMs: 13000, promptBytes: 65536, sendBacklogBytes: 32000,
  captureRate: 16000, captureFrameBytes: 1024, captureBacklog: 32, replyRate: 24000,
  playbackSeconds: 20, playbackBuffers: 512,
}
const captureOptions = {
  processorOptions: { frameBytes: limits.captureFrameBytes, backlog: limits.captureBacklog },
}

let Capture
globalThis.AudioWorkletProcessor = class {
  messages = []
  port = { postMessage: (data, transfer) => this.messages.push(structuredClone(data, { transfer })) }
}
globalThis.registerProcessor = (name, processor) => {
  assert.equal(name, 'voice-capture')
  Capture = processor
}
await import('../../cmd/aiplex-cli/voice/worklet.js')

test('capture spans arbitrary render quanta and clamps to signed little-endian PCM16', () => {
  const recorder = new Capture(captureOptions)
  recorder.process([[Float32Array.of(-2, 2, -0.5, 0.5)]])
  recorder.process([[new Float32Array(509)]])
  const [{ pcm, level }] = recorder.messages
  assert.equal(pcm.byteLength, 1024)
  assert.deepEqual([...new Uint8Array(pcm, 0, 8)], [0, 128, 255, 127, 0, 192, 0, 64])
  assert.equal(level, Math.sqrt(2.5 / 512))
  assert.equal(recorder.messages.length, 1)
})

test('a stalled consumer ends capture with bounded queued audio', () => {
  const recorder = new Capture(captureOptions)
  const packet = [[new Float32Array(512)]]
  for (let i = 0; i < 32; i++) assert.equal(recorder.process(packet), true)
  assert.equal(recorder.process(packet), false)
  assert.equal(recorder.messages.at(-1), 'overflow')
})

// Wire both sides of the actual capture protocol with a controllable delivery delay.
function device() {
  const track = { enabled: true, stops: 0, stop() { this.stops++ } }
  const stream = { getTracks: () => [track], getAudioTracks: () => [track] }
  const contexts = [], playback = [], received = [], errors = []
  const recorder = new Capture(captureOptions)
  const port = { postMessage: data => recorder.port.onmessage({ data }), close() {} }
  globalThis.window = globalThis
  navigator.mediaDevices = { getUserMedia: async () => stream }
  globalThis.AudioWorkletNode = class {
    port = port
    disconnect() {}
  }
  globalThis.AudioContext = class {
    currentTime = 0
    audioWorklet = { addModule: async () => {} }
    constructor({ sampleRate }) {
      this.sampleRate = sampleRate ?? 48000
      contexts.push(this)
    }
    async resume() { this.state = 'running' }
    async close() { this.state = 'closed' }
    createMediaStreamSource() { return { connect() {}, disconnect() {} } }
    createBuffer(channels, frames, rate) {
      assert.equal(channels, 1)
      assert.equal(rate, 24000)
      const data = new Float32Array(frames)
      return { duration: frames / rate, getChannelData: () => data }
    }
    createBufferSource() {
      const node = {
        connect() {}, disconnect() {},
        start(time) { this.time = time }, stop() { this.stopped = true },
      }
      playback.push(node)
      return node
    }
  }
  return {
    open: signal => createAudio({
      limits, signal, onChunk: chunk => received.push(chunk), onLevel() {}, onError: () => errors.push(true),
    }),
    deliver: () => recorder.messages.splice(0).forEach(data => port.onmessage({ data })),
    track, stream, recorder, playback, contexts, received, errors,
  }
}

test('mute cuts off the mic and drops queued and partial packets even after unmute', async () => {
  const d = device()
  const audio = await d.open()
  assert.equal(d.contexts[0].sampleRate, 16000)
  d.recorder.process([[new Float32Array(600).fill(1)]])
  audio.mute(true)
  assert.equal(d.track.enabled, false)
  d.recorder.process([[new Float32Array(512).fill(1)]])
  audio.mute(false)
  d.recorder.process([[new Float32Array(512)]])
  d.deliver()
  assert.deepEqual(d.received, [new ArrayBuffer(1024)])
  d.track.onended()
  audio.close()
  assert.equal(d.track.stops, 1)
  assert.equal(d.errors.length, 1)
  assert.ok(d.contexts.every(ctx => ctx.state === 'closed'))
})

test('24 kHz audio queues continuously, interruption drops every future packet', async () => {
  const d = device()
  const audio = await d.open()
  const pcm = new Uint8Array(4800)
  pcm.set([0, 128, 0, 64])
  audio.play(pcm.buffer)
  audio.play(pcm.buffer)
  const [a, b] = d.playback
  assert.deepEqual([...a.buffer.getChannelData(0).slice(0, 2)], [-1, 0.5])
  assert.equal(b.time, a.time + 0.1)
  audio.interrupt()
  assert.ok(a.stopped && b.stopped)
  audio.play(pcm.buffer)
  assert.equal(d.playback[2].time, a.time)
  audio.close()
  assert.ok(d.playback[2].stopped)
  assert.equal(d.errors.length, 0)
})

test('odd-sized and excessive audio both stop the session without scheduling playback', async () => {
  for (const length of [3, 21 * 24000 * 2]) {
    const d = device()
    const audio = await d.open()
    audio.play(new ArrayBuffer(length))
    audio.play(new ArrayBuffer(2))
    assert.equal(d.errors.length, 1)
    assert.equal(d.track.stops, 1)
    assert.equal(d.playback.length, 0)
  }
})

test('cancel during permission prompt closes contexts and stops a late mic grant', async () => {
  const d = device()
  const request = Promise.withResolvers()
  navigator.mediaDevices.getUserMedia = () => request.promise
  const controller = new AbortController()
  const pending = d.open(controller.signal)
  controller.abort()
  await assert.rejects(pending, { name: 'AbortError' })
  assert.ok(d.contexts.every(ctx => ctx.state === 'closed'))
  request.resolve(d.stream)
  await request.promise
  assert.equal(d.track.stops, 1)
  assert.equal(d.errors.length, 0)
})

test('caption deltas preserve split words, late punctuation and new turns', () => {
  let text = ''
  for (const [delta, boundary] of [
    ['Check ', true], [' the pa', false], ['tch', false],
    ['?', true], ['Proceed', true], [' carefully.', true],
  ]) text = appendCaption(text, delta, boundary)
  assert.equal(text, 'Check the patch?\nProceed carefully.')
})

test('the page refuses to start without complete, positive limits from the CLI', () => {
  assert.deepEqual(parseLimits(JSON.stringify(limits)), limits)
  for (const content of [null, undefined, '', '{', 'null', '[]', '{}']) {
    assert.equal(parseLimits(content), null)
  }
  for (const name of Object.keys(limits)) {
    for (const value of [0, -1, 1.5, '1', null]) {
      assert.equal(parseLimits(JSON.stringify({ ...limits, [name]: value })), null, `${name}=${value}`)
    }
    const missing = { ...limits }
    delete missing[name]
    assert.equal(parseLimits(JSON.stringify(missing)), null, `missing ${name}`)
  }
})

test('the worklet takes its packet size and backlog from the limits', () => {
  const recorder = new Capture({ processorOptions: { frameBytes: 8, backlog: 1 } })
  assert.equal(recorder.process([[new Float32Array(4)]]), true)
  assert.equal(recorder.messages[0].pcm.byteLength, 8)
  assert.equal(recorder.process([[new Float32Array(4)]]), false)
  assert.equal(recorder.messages.at(-1), 'overflow')
})
