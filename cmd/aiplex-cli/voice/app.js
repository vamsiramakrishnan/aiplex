import { appendCaption, createAudio } from './audio.js'

// The launcher passes a local capability in the fragment. Never persist it.
const params = new URLSearchParams(location.hash.slice(1))
history.replaceState(null, '', location.pathname)
const key = params.get('key')
const print = params.get('print') === '1'
const get = id => document.getElementById(id)
const modes = get('modes')
const prompt = get('prompt')
const replies = get('replies')
const note = get('note')
const copy = get('copy')
const handoff = get('return')
handoff.hidden = !print
const validLink = !!key && /^[A-Za-z0-9_-]+$/.test(key) && params.has('model') && params.has('point')
for (const id of ['point', 'model']) get(id).textContent = params.get(id) || '—'
const mode = () => modes.querySelector(':checked').value
const hint = () => {
  get('hint').textContent = mode() === 'live'
    ? 'Talk with Gemini Live. Only your words go into the prompt.'
    : 'Speak, review your prompt and paste it into Antigravity.'
}
modes.querySelector(params.get('mode') === 'live' ? '[value=live]' : '[value=dictate]').checked = true
modes.onchange = hint
hint()

// One bar per sample, moving outwards on either side of the microphone.
// The idle line and reduced-motion view never generate synthetic audio levels.
const wave = get('wave')
const ctx = wave.getContext('2d')
const historyBars = new Float32Array(42)
const reduced = matchMedia('(prefers-reduced-motion: reduce)')
function draw(level) {
  historyBars.copyWithin(1, 0, -1)
  historyBars[0] = Math.min(1, level * 5)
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

let active = null
let complete = false
let sending = false
let sent = false

function editingControls() {
  const busy = !!active || sending
  const tooLong = print && new TextEncoder().encode(prompt.value).length > 65536
  get('start').disabled = !validLink || sending || sent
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
  else if (tooLong) note.textContent = 'Shorten your prompt to 64 KiB to return it to the CLI.'
  else note.textContent = 'Review your prompt before returning it to the CLI.'
}

function render(status, error = '') {
  const listening = active?.ready && !active.muted && !active.finishing
  document.body.classList.toggle('listening', !!listening)
  draw(null)
  get('status').textContent = status
  get('error').textContent = error
  get('error').hidden = !error
  get('start').hidden = !!active || sent
  get('mute').hidden = get('finish').hidden = !active?.ready || active.finishing
  get('mute').textContent = active?.muted ? 'Unmute' : 'Mute'
  get('cancel').hidden = !active
  editingControls()
}

function stop(s, status, error) {
  if (s !== active) return
  active = null
  clearTimeout(s.deadline)
  clearInterval(s.clock)
  s.controller.abort()
  s.socket?.close()
  render(status, error)
}

function fail(s, error) {
  stop(s, 'Session stopped', error)
}

function send(s, data) {
  // Never build up several seconds of old speech and replay it on recovery.
  if (s.socket.readyState !== WebSocket.OPEN || s.socket.bufferedAmount > 32000) {
    fail(s, 'Audio fell behind. Check your connection before starting again.')
    return
  }
  s.socket.send(data)
}

function elapsed(s) {
  const seconds = Math.floor((performance.now() - s.started) / 1000)
  get('elapsed').textContent = [Math.floor(seconds / 60), seconds % 60]
    .map(n => String(n).padStart(2, '0')).join(':')
}

function receive(s, data) {
  if (s !== active) return
  if (data instanceof ArrayBuffer) {
    if (s.ready && !s.finishing && s.live) s.audio.play(data)
    return
  }
  let event
  try { event = JSON.parse(data) } catch {}
  if (event?.type === 'error') {
    return fail(s, event.text || 'AIPlex could not complete this session.')
  }
  if (!s.ready && event?.type === 'ready') {
    clearTimeout(s.deadline)
    s.ready = true
    s.started = performance.now()
    s.clock = setInterval(() => elapsed(s), 500)
    s.audio.mute(false)
    render('Listening')
    get('mute').focus({preventScroll: true})
    return
  }
  if (!s.ready || !event) return fail(s, 'Unexpected reply while starting voice.')
  switch (event.type) {
    case 'input':
    case 'output': {
      const input = event.type === 'input'
      if (!input && !s.live) break
      if (typeof event.text !== 'string' || !event.text) break
      const el = input ? prompt : replies
      const prop = input ? 'value' : 'textContent'
      if (!input) get('conversation').hidden = false
      el[prop] = appendCaption(el[prop], event.text, !s[event.type])
      el.scrollTop = el.scrollHeight
      s[event.type] = true
      break
    }
    case 'interrupted':
      if (!s.finishing) s.audio.interrupt()
      s.output = false
      break
    case 'turn':
      // No new speech can start while waiting for the final captions.
      if (!s.finishing) s.input = s.output = false
      break
    case 'done':
      complete = true
      stop(s, 'Session ended')
      prompt.focus({preventScroll: true})
      break
    default:
      fail(s, 'Unexpected reply from AIPlex. Check your connection and try again.')
  }
}

get('start').onclick = async () => {
  if (!validLink || active || sending || sent) return
  complete = false
  const s = { controller: new AbortController(), live: mode() === 'live' }
  active = s
  get('elapsed').textContent = '00:00'
  render('Waiting for microphone')
  get('cancel').focus({preventScroll: true})
  const canSend = () => s === active && s.ready && !s.muted && !s.finishing
  try {
    s.audio = await createAudio({
      signal: s.controller.signal,
      onChunk(data) { if (canSend()) send(s, data) },
      onLevel(rms) { if (canSend()) draw(rms) },
      onError() { fail(s, 'Audio stopped. Check your microphone and speakers before starting again.') }
    })
  } catch (e) {
    fail(s, e?.name === 'NotAllowedError'
      ? 'Microphone permission was denied. Allow access in this browser and try again.'
      : 'Could not start audio. Check your microphone and use a browser with AudioWorklet support.')
    return
  }
  if (active !== s) return s.audio.close()
  s.audio.mute(true)
  render('Connecting')
  try {
    s.socket = new WebSocket('ws://' + location.host + '/session?mode=' + mode(), 'aiplex.' + key)
  } catch {
    return fail(s, 'Could not connect. Open the local link printed by aiplex voice.')
  }
  s.socket.binaryType = 'arraybuffer'
  s.socket.onmessage = e => receive(s, e.data)
  s.socket.onclose = () => fail(s, 'Connection closed. Your text may be incomplete. Check that aiplex voice is running.')
  s.socket.onerror = () => fail(s, 'Connection failed. Check that aiplex voice is running and use its latest link.')
  s.deadline = setTimeout(() => fail(s, 'Voice took too long to connect. Try again.'), 25000)
}

get('mute').onclick = () => {
  const s = active
  if (!s?.ready || s.finishing) return
  s.muted = !s.muted
  s.audio.mute(s.muted)
  render(s.muted ? 'Muted' : 'Listening')
  if (s.muted) send(s, 'pause')
}

get('finish').onclick = () => {
  const s = active
  if (!s?.ready || s.finishing) return
  s.finishing = true
  s.audio.close()
  render('Finishing')
  get('cancel').focus({preventScroll: true})
  s.deadline = setTimeout(() => fail(s, 'Final text did not arrive. Check your prompt before copying.'), 12000)
  send(s, 'finish')
}

function cancel() {
  if (active) stop(active, 'Cancelled')
}
get('cancel').onclick = cancel
window.addEventListener('pagehide', cancel)
window.addEventListener('keydown', e => {
  if (e.key === 'Escape' && !e.isComposing) cancel()
})

prompt.oninput = editingControls
get('clear').onclick = () => {
  get('clear').hidden = true
  get('confirm').hidden = false
  get('keep').focus()
}
get('keep').onclick = () => {
  editingControls()
  get('clear').focus()
}
get('discard').onclick = () => {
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
  if (handoff.disabled) return
  sending = true
  editingControls()
  try {
    const result = await fetch('/prompt', {
      method: 'POST', redirect: 'error', credentials: 'omit', signal: AbortSignal.timeout(12000),
      headers: { 'Content-Type': 'text/plain; charset=utf-8', 'X-AIPlex-Voice': key },
      body: prompt.value
    })
    sent = result.status === 204
  } catch {
    sent = false
  }
  sending = false
  render(sent ? 'Prompt returned' : 'Delivery unconfirmed',
    sent ? '' : 'Check the CLI before trying again. Your text is still available.')
}

render('Microphone off', validLink ? '' : 'Open the full link from aiplex voice to start a session.')
