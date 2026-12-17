// @ts-check
import { appendCaption, createAudio, parseLimits } from './audio.js'

/**
 * One microphone session from Start until it stops.
 * @typedef {object} Session
 * @property {AbortController} controller
 * @property {boolean} live
 * @property {import('./audio.js').VoiceAudio} [audio]
 * @property {WebSocket} [socket]
 * @property {boolean} [ready]
 * @property {boolean} [muted]
 * @property {boolean} [finishing]
 * @property {boolean} [input] A caption is in progress in the prompt.
 * @property {boolean} [output] A caption is in progress in the replies.
 * @property {number} [started]
 * @property {ReturnType<typeof setTimeout>} [deadline]
 * @property {ReturnType<typeof setInterval>} [clock]
 */

/** @typedef {{ type?: unknown, text?: unknown }} RelayEvent */

/** @param {string} id */
const get = id => /** @type {HTMLElement} */ (document.getElementById(id))
/** @param {string} id */
const button = id => /** @type {HTMLButtonElement} */ (get(id))

// The CLI renders its limits into the page. Without them, never start.
const limits = parseLimits(document.querySelector('meta[name="aiplex-voice-limits"]')?.getAttribute('content'))

// The launcher passes a local capability in the fragment. Never persist it.
const params = new URLSearchParams(location.hash.slice(1))
history.replaceState(null, '', location.pathname)
const key = params.get('key')
const print = params.get('print') === '1'
const modes = /** @type {HTMLFieldSetElement} */ (get('modes'))
const prompt = /** @type {HTMLTextAreaElement} */ (get('prompt'))
const replies = get('replies')
const note = get('note')
const copy = button('copy')
const handoff = button('return')
handoff.hidden = !print
const validLink = !!key && /^[A-Za-z0-9_-]+$/.test(key) && params.has('model') && params.has('point')
for (const id of ['point', 'model']) get(id).textContent = params.get(id) || '—'
const mode = () => /** @type {HTMLInputElement} */ (modes.querySelector(':checked')).value
const hint = () => {
  get('hint').textContent = mode() === 'live'
    ? 'Talk with Gemini Live. Only your words go into the prompt.'
    : 'Speak, review your prompt and paste it into Antigravity.'
}
/** @type {HTMLInputElement} */ (modes.querySelector(params.get('mode') === 'live' ? '[value=live]' : '[value=dictate]')).checked = true
modes.onchange = hint
hint()

// One bar per sample, moving outwards on either side of the microphone.
// The idle line and reduced-motion view never generate synthetic audio levels.
const wave = /** @type {HTMLCanvasElement} */ (get('wave'))
const ctx = /** @type {CanvasRenderingContext2D} */ (wave.getContext('2d'))
const historyBars = new Float32Array(42)
const reduced = matchMedia('(prefers-reduced-motion: reduce)')
/** @param {number | null} level */
function draw(level) {
  historyBars.copyWithin(1, 0, -1)
  historyBars[0] = Math.min(1, (level ?? 0) * 5)
  if (reduced.matches || level === null) historyBars.fill(0)
  ctx.clearRect(0, 0, wave.width, wave.height)
  ctx.fillStyle = getComputedStyle(wave).color
  historyBars.forEach((amplitude, i) => {
    const h = 5 + 175 * amplitude
    const offset = i * 14
    for (const x of [560 - offset, 640 + offset]) {
      ctx.fillRect(x - 2.5, 100 - h / 2, 5, h)
    }
  })
}
matchMedia('(prefers-color-scheme: dark)').onchange = () => draw(null)

/** @type {Session | null} */
let active = null
let complete = false
let sending = false
let sent = false

function editingControls() {
  const busy = !!active || sending
  const tooLong = print && !!limits && new TextEncoder().encode(prompt.value).length > limits.promptBytes
  button('start').disabled = !validLink || !limits || sending || sent
  modes.disabled = busy || sent
  prompt.readOnly = busy
  copy.disabled = busy || !prompt.value.trim()
  handoff.disabled = !print || copy.disabled || tooLong || !complete || sent
  get('clear').hidden = busy || (!prompt.value && !replies.textContent)
  get('confirm').hidden = true
  if (active) note.textContent = 'Finish to edit and copy your prompt.'
  else if (!print) note.textContent = 'Only the text you paste reaches Antigravity.'
  else if (sent) note.textContent = 'Prompt returned to the CLI. You can close this tab.'
  else if (sending) note.textContent = 'Returning your prompt…'
  else if (!complete) note.textContent = 'Finish a session to return your prompt to the CLI.'
  else if (tooLong) note.textContent = `Shorten your prompt to ${Math.floor((limits?.promptBytes ?? 0) / 1024)} KiB to return it to the CLI.`
  else note.textContent = 'Review your prompt before returning it to the CLI.'
}

/**
 * @param {string} status
 * @param {string} [error]
 */
function render(status, error = '') {
  const listening = active?.ready && !active.muted && !active.finishing
  document.body.classList.toggle('listening', !!listening)
  draw(null)
  get('status').textContent = status
  get('error').textContent = error
  get('error').hidden = !error
  get('start').hidden = !!active || sent
  get('mute').hidden = get('finish').hidden = !active?.ready || !!active.finishing
  get('mute').textContent = active?.muted ? 'Unmute' : 'Mute'
  get('cancel').hidden = !active
  editingControls()
}

/**
 * @param {Session} s
 * @param {string} status
 * @param {string} [error]
 */
function stop(s, status, error) {
  if (s !== active) return
  active = null
  clearTimeout(s.deadline)
  clearInterval(s.clock)
  s.controller.abort()
  s.socket?.close()
  render(status, error)
}

/**
 * @param {Session} s
 * @param {string} error
 */
function fail(s, error) {
  stop(s, 'Session stopped', error)
}

/**
 * @param {Session} s
 * @param {VoiceLimits} limits
 * @param {ArrayBuffer | string} data
 */
function send(s, limits, data) {
  // Never build up several seconds of old speech and replay it on recovery.
  const socket = s.socket
  if (!socket || socket.readyState !== WebSocket.OPEN || socket.bufferedAmount > limits.sendBacklogBytes) {
    fail(s, 'Audio fell behind. Check your connection before starting again.')
    return
  }
  socket.send(data)
}

/** @param {Session} s */
function elapsed(s) {
  const seconds = Math.floor((performance.now() - (s.started ?? 0)) / 1000)
  get('elapsed').textContent = [Math.floor(seconds / 60), seconds % 60]
    .map(n => String(n).padStart(2, '0')).join(':')
}

/**
 * @param {Session} s
 * @param {unknown} data
 */
function receive(s, data) {
  if (s !== active) return
  if (data instanceof ArrayBuffer) {
    if (s.ready && !s.finishing && s.live) s.audio?.play(data)
    return
  }
  /** @type {RelayEvent | undefined} */
  let event
  try { event = JSON.parse(String(data)) } catch { /* refused below */ }
  if (event?.type === 'error') {
    return fail(s, typeof event.text === 'string' && event.text ? event.text : 'AIPlex could not complete this session.')
  }
  if (!s.ready && event?.type === 'ready') {
    clearTimeout(s.deadline)
    s.ready = true
    s.started = performance.now()
    s.clock = setInterval(() => elapsed(s), 500)
    s.audio?.mute(false)
    render('Listening')
    get('mute').focus({ preventScroll: true })
    return
  }
  if (!s.ready || !event) return fail(s, 'Unexpected reply while starting voice.')
  switch (event.type) {
    case 'input':
    case 'output': {
      const input = event.type === 'input'
      if (!input && !s.live) break
      if (typeof event.text !== 'string' || !event.text) break
      if (input) {
        prompt.value = appendCaption(prompt.value, event.text, !s.input)
        prompt.scrollTop = prompt.scrollHeight
        s.input = true
      } else {
        get('conversation').hidden = false
        replies.textContent = appendCaption(replies.textContent ?? '', event.text, !s.output)
        replies.scrollTop = replies.scrollHeight
        s.output = true
      }
      break
    }
    case 'interrupted':
      if (!s.finishing) s.audio?.interrupt()
      s.output = false
      break
    case 'turn':
      // No new speech can start while waiting for the final captions.
      if (!s.finishing) s.input = s.output = false
      break
    case 'done':
      complete = true
      stop(s, 'Session ended')
      prompt.focus({ preventScroll: true })
      break
    default:
      fail(s, 'Unexpected reply from AIPlex. Check your connection and try again.')
  }
}

/** @typedef {import('./audio.js').VoiceLimits} VoiceLimits */

/** @param {VoiceLimits} limits */
async function start(limits) {
  complete = false
  /** @type {Session} */
  const s = { controller: new AbortController(), live: mode() === 'live' }
  active = s
  get('elapsed').textContent = '00:00'
  render('Waiting for microphone')
  get('cancel').focus({ preventScroll: true })
  const canSend = () => s === active && s.ready && !s.muted && !s.finishing
  /** @type {import('./audio.js').VoiceAudio} */
  let audio
  try {
    audio = await createAudio({
      limits,
      signal: s.controller.signal,
      onChunk(data) { if (canSend()) send(s, limits, data) },
      onLevel(rms) { if (canSend()) draw(rms) },
      onError() { fail(s, 'Audio stopped. Check your microphone and speakers before starting again.') },
    })
  } catch (e) {
    fail(s, /** @type {{ name?: unknown } | undefined} */ (e)?.name === 'NotAllowedError'
      ? 'Microphone permission was denied. Allow access in this browser and try again.'
      : 'Could not start audio. Check your microphone and use a browser with AudioWorklet support.')
    return
  }
  s.audio = audio
  if (active !== s) return audio.close()
  audio.mute(true)
  render('Connecting')
  /** @type {WebSocket} */
  let socket
  try {
    socket = new WebSocket('ws://' + location.host + '/session?mode=' + mode(), 'aiplex.' + key)
  } catch {
    return fail(s, 'Could not connect. Open the local link printed by aiplex voice.')
  }
  s.socket = socket
  socket.binaryType = 'arraybuffer'
  socket.onmessage = e => receive(s, e.data)
  socket.onclose = () => fail(s, 'Connection closed. Your text may be incomplete. Check that aiplex voice is running.')
  socket.onerror = () => fail(s, 'Connection failed. Check that aiplex voice is running and use its latest link.')
  s.deadline = setTimeout(() => fail(s, 'Voice took too long to connect. Try again.'), limits.connectMs)
}

button('start').onclick = () => {
  if (!validLink || !limits || active || sending || sent) return
  void start(limits)
}

button('mute').onclick = () => {
  const s = active
  if (!limits || !s?.ready || s.finishing) return
  s.muted = !s.muted
  s.audio?.mute(s.muted)
  render(s.muted ? 'Muted' : 'Listening')
  if (s.muted) send(s, limits, 'pause')
}

button('finish').onclick = () => {
  const s = active
  if (!limits || !s?.ready || s.finishing) return
  s.finishing = true
  s.audio?.close()
  render('Finishing')
  get('cancel').focus({ preventScroll: true })
  s.deadline = setTimeout(() => fail(s, 'Final text did not arrive. Check your prompt before copying.'), limits.finishMs)
  send(s, limits, 'finish')
}

function cancel() {
  if (active) stop(active, 'Cancelled')
}
button('cancel').onclick = cancel
window.addEventListener('pagehide', cancel)
window.addEventListener('keydown', e => {
  if (e.key === 'Escape' && !e.isComposing) cancel()
})

prompt.oninput = editingControls
button('clear').onclick = () => {
  get('clear').hidden = true
  get('confirm').hidden = false
  get('keep').focus()
}
button('keep').onclick = () => {
  editingControls()
  get('clear').focus()
}
button('discard').onclick = () => {
  complete = false
  prompt.value = replies.textContent = ''
  get('conversation').hidden = true
  editingControls()
  prompt.focus()
}

copy.onclick = async () => {
  const text = prompt.value
  let copied = false
  try {
    await navigator.clipboard.writeText(text)
    copied = true
  } catch {
    if (!active && text === prompt.value) prompt.select()
  }
  if (!active && !sending && text === prompt.value) note.textContent = copied
    ? 'Copied. Paste into Antigravity when ready.'
    : 'Copy the selected text manually and paste it into Antigravity.'
}

// Return the reviewed text only on this explicit action. A lost response
// leaves delivery uncertain, so never automatically resend the prompt.
handoff.onclick = async () => {
  if (handoff.disabled || !limits || !key) return
  sending = true
  editingControls()
  try {
    const result = await fetch('/prompt', {
      method: 'POST', redirect: 'error', credentials: 'omit', signal: AbortSignal.timeout(limits.returnMs),
      headers: { 'Content-Type': 'text/plain; charset=utf-8', 'X-AIPlex-Voice': key },
      body: prompt.value,
    })
    sent = result.status === 204
  } catch {
    sent = false
  }
  sending = false
  render(sent ? 'Prompt returned' : 'Delivery unconfirmed',
    sent ? '' : 'Check the CLI before trying again. Your text is still available.')
}

if (!limits) render('Microphone off', 'Restart aiplex voice and open its new link.')
else render('Microphone off', validLink ? '' : 'Open the full link from aiplex voice to start a session.')
