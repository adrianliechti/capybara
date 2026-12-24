// Each request carries the current controls. Capybara returns a frame in
// the original palette and the same 1/35 second of sound from the IWAD.
const canvas = document.querySelector('canvas')
const context = canvas.getContext('2d', { alpha: false })
const picture = context.createImageData(320, 200)
const pixels = new Uint32Array(picture.data.buffer)
const colors = new Uint32Array(256)
const stats = document.querySelector('#stats')
const overlay = document.querySelector('#overlay')
const pauseButton = document.querySelector('#pause')
const soundButton = document.querySelector('#sound')
const fullButton = document.querySelector('#full')
const held = new Map()
const form = document.querySelector('form')
const cheat = document.querySelector('#cheat')
const taps = []
let code = '', previous = new Set()
let paused = false, pending = false, muted = false, audio
let turn = 0, buttons = 0, clicks = 0, playAt = 0
let frames = 0, start = performance.now()

function render(buffer) {
  if (buffer.byteLength !== 66028) throw Error('Incomplete frame')
  const data = new Uint8Array(buffer)
  for (let i = 0, p = 0; i < colors.length; i++, p += 3) {
    colors[i] = 0xff000000 | data[p] | data[p+1] << 8 | data[p+2] << 16
  }
  for (let i = 0; i < pixels.length; i++) pixels[i] = colors[data[768+i]]
  context.putImageData(picture, 0, 0)
  if (!audio || muted || audio.state !== 'running') return

  const samples = new Int16Array(buffer, 64768)
  const clip = audio.createBuffer(2, samples.length / 2, 11025)
  for (let c = 0; c < 2; c++) {
    const channel = clip.getChannelData(c)
    for (let i = 0; i < channel.length; i++) channel[i] = samples[2*i+c] / 32768
  }
  const source = audio.createBufferSource()
  source.buffer = clip
  source.connect(audio.destination)
  if (playAt < audio.currentTime || playAt > audio.currentTime + .2)
    playAt = audio.currentTime + .055
  source.start(playAt)
  playAt += clip.duration
}

function controls() {
  const bytes = new Uint8Array(20)
  if (code) {
    bytes.set(new TextEncoder().encode(code), 3)
    bytes[19] = 1
    code = ''
    previous.clear()
    return bytes
  }
  new DataView(bytes.buffer).setInt16(0, Math.max(-8192, Math.min(8191, turn)), true)
  bytes[2] = buttons | clicks
  // A tap may start and end between two requests.
  const down = new Set()
  while (taps.length && down.size < 16 && !previous.has(taps[0]) && !down.has(taps[0]))
    down.add(taps.shift())
  for (const key of held.values()) {
    if (!taps.includes(key) && down.size < 16) down.add(key)
  }
  bytes.set([...down], 3)
  previous = down
  turn = clicks = 0
  return bytes
}

async function refresh() {
  if (pending || paused) return
  pending = true
  try {
    while (!paused) {
      const response = await fetch('frame', {
        method: 'POST', headers: { 'Content-Type': 'application/octet-stream' },
        body: controls(), signal: AbortSignal.timeout(6000)
      })
      if (!response.ok) throw Error(response.statusText)
      const buffer = await response.arrayBuffer()
      if (paused) break
      overlay.hidden = true
      render(buffer)
      const now = performance.now()
      frames++
      if (now - start >= 1000) {
        const arch = response.headers.get('X-Capybara-Arch') || ''
        stats.textContent = arch.toUpperCase() + ' · ' + Math.round(frames * 1000 / (now - start)) + ' FPS'
        start = now
        frames = 0
      }
    }
  } catch {
    pause(true)
    overlay.textContent = 'Disconnected · Click to retry'
    stats.textContent = 'Offline'
  } finally {
    pending = false
  }
}

function toggle(button, active, label) {
  button.classList.toggle('active', active)
  button.title = label
  button.setAttribute('aria-label', label)
}

function pause(value) {
  form.hidden = true
  paused = value
  toggle(pauseButton, paused, paused ? 'Resume display' : 'Pause display')
  overlay.hidden = !paused
  overlay.textContent = 'Paused · Click to resume'
  if (paused) {
    held.clear()
    taps.length = 0
    turn = buttons = clicks = 0
    stats.textContent = 'Paused'
    document.exitPointerLock?.()
  } else {
    start = performance.now()
    frames = 0
    stats.textContent = ''
    refresh()
  }
}

function enableSound() {
  if (muted || !window.AudioContext) return
  audio ??= new AudioContext()
  if (audio.state === 'suspended') audio.resume()
}

const keys = {
  ArrowLeft: 172, ArrowUp: 173, ArrowRight: 174, ArrowDown: 175,
  ControlLeft: 157, ControlRight: 157, ShiftLeft: 182, ShiftRight: 182,
  AltLeft: 184, AltRight: 184, Escape: 27, Enter: 13, NumpadEnter: 13,
  Space: 32, Tab: 9, Backspace: 127, Pause: 255, F11: 215, F12: 216
}
for (let i = 1; i <= 10; i++) keys['F'+i] = 186 + i

function press(id, key) {
  enableSound()
  if (paused) pause(false)
  held.set(id, key)
  if (taps.length < 32) taps.push(key)
}

// A shortcut for typing a code without firing or moving. The original
// status bar in DOOM still recognizes and applies the sequence.
function enterCode() {
  pause(true)
  overlay.hidden = true
  form.hidden = false
  cheat.value = ''
  cheat.focus()
}
document.querySelector('#code').onclick = enterCode
document.querySelector('#cancel').onclick = () => pause(false)
form.onsubmit = e => {
  e.preventDefault()
  code = cheat.value.toLowerCase()
  pause(false)
}

window.addEventListener('keydown', e => {
  if (!form.hidden) {
    if (e.key === 'Escape') pause(false)
    return
  }
  if (e.metaKey) return
  if (e.code === 'Backquote' || e.key === '`') {
    e.preventDefault()
    enterCode()
    return
  }
  if (e.target instanceof HTMLButtonElement && e.key === 'Enter') return
  let key = keys[e.code]
  if (!key && e.key.length === 1) key = e.key.toLowerCase().charCodeAt(0)
  if (!key || key > 255) return
  e.preventDefault()
  if (!e.repeat) press(e.code, key)
})
window.addEventListener('keyup', e => held.delete(e.code))
window.addEventListener('blur', () => pause(true))
document.addEventListener('visibilitychange', () => { if (document.hidden) pause(true) })
canvas.oncontextmenu = e => e.preventDefault()
canvas.onpointerdown = e => {
  enableSound()
  if (e.pointerType !== 'mouse') return
  if (!document.pointerLockElement) canvas.requestPointerLock?.()?.catch(() => {})
  clicks |= buttons = e.buttons & 7
}
window.addEventListener('pointerup', e => { buttons = e.buttons & 7 })
document.addEventListener('mousemove', e => {
  if (document.pointerLockElement === canvas) turn += e.movementX
})
document.addEventListener('pointerlockchange', () => { turn = buttons = 0 })

for (const button of document.querySelectorAll('[data-key]')) {
  button.onpointerdown = e => {
    e.preventDefault()
    button.setPointerCapture(e.pointerId)
    press(e.pointerId, Number(button.dataset.key))
  }
  button.onlostpointercapture = e => held.delete(e.pointerId)
}
for (const button of document.querySelectorAll('button')) {
  button.addEventListener('click', () => button.blur())
}
pauseButton.onclick = () => pause(!paused)
overlay.onclick = () => { enableSound(); pause(false) }
soundButton.onclick = () => {
  muted = !muted
  toggle(soundButton, muted, muted ? 'Enable sound effects' : 'Mute sound effects')
  enableSound()
}
const main = document.querySelector('main')
fullButton.hidden = !main.requestFullscreen
fullButton.onclick = () => main.requestFullscreen()
document.onfullscreenchange = () => toggle(fullButton, !!document.fullscreenElement, 'Full screen')
refresh()
