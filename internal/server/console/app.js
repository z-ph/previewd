import { WrongToken, overview, token } from './api.js'
import { canvas } from './canvas.js'
import { el } from './dom.js'
import { NODE } from './layout.js'
import { draw } from './map.js'
import { panel } from './panel.js'
import { gigabytes, hasProblem, matches } from './status.js'

const REFRESH = 5000
const REFRESH_DEPLOYING = 2000

const $ = id => document.getElementById(id)
const world = $('world')
const map = canvas($('view'), world)
const details = panel($('panel'), { close: () => select(null), changed: refresh })

let data = null // the newest overview, null when signed out
let selected = null
let query = ''
let onlyProblems = false
let drawn = '' // what the map shows
let timer = null

function summary() {
  const problems = data.previews.filter(hasProblem).length
  return [
    `${data.previews.length} of ${data.maxPreviews} previews`,
    problems ? `${problems} with problems` : null,
    data.diskFree ? `${gigabytes(data.diskFree)} disk free` : null,
  ].filter(Boolean).join(' · ')
}

function emptyText() {
  if (!data.previews.length) return 'No previews yet. Label a pull request to get one.'
  return onlyProblems ? 'No preview has a problem.' : 'Nothing matches.'
}

function render() {
  if (!details.show(selected, data)) selected = null
  $('summary').textContent = summary()
  // Drawing replaces what the pointer is on. The minute keeps ages right.
  const state = JSON.stringify([data.previews, selected, query, onlyProblems, Math.floor(Date.now() / 60000)])
  if (state === drawn || map.busy()) return
  drawn = state
  const previews = data.previews.filter(p => (!onlyProblems || hasProblem(p)) && matches(p, query))
  const result = draw(world, { previews, domain: data.domain, selected, select })
  if (!previews.length) world.append(el('p', { class: 'empty' }, emptyText()))
  map.resize(result)
  return result
}

function select(id) {
  selected = id
  const node = render()?.nodes.find(n => n.id === id)
  if (node) map.reveal(node, NODE)
}

// refresh loads the overview and plans the next time.
async function refresh() {
  clearTimeout(timer)
  const used = token.get()
  try {
    const next = await overview()
    if (token.get() !== used) return // signed out in the meantime
    data = next
    render()
  } catch (err) {
    if (err instanceof WrongToken) return signOut('Wrong token.')
    if (!data) throw err
    $('summary').textContent = 'previewd does not answer. Trying again.'
  }
  schedule()
}

function schedule() {
  clearTimeout(timer)
  if (document.hidden) return
  const deploying = data.previews.some(p => p.status === 'deploying' || p.status === 'deleting')
  timer = setTimeout(refresh, deploying ? REFRESH_DEPLOYING : REFRESH)
}

function signOut(reason = '') {
  clearTimeout(timer)
  token.clear()
  if (data) details.show(null, data)
  data = null
  selected = null
  drawn = ''
  world.replaceChildren()
  $('summary').textContent = ''
  $('login-error').textContent = reason
  $('login').hidden = false
  $('token').focus()
}

async function signIn(secret) {
  token.set(secret)
  try {
    await refresh()
    if (data) $('login').hidden = true
  } catch {
    signOut('previewd does not answer. Try again.')
  }
}

$('login').querySelector('form').onsubmit = async e => {
  e.preventDefault()
  const secret = $('token').value.trim()
  $('token').value = ''
  await signIn(secret)
}
$('signout').onclick = () => signOut()
$('query').oninput = e => {
  query = e.target.value
  map.refit()
  if (data) render()
}
$('problems').onclick = e => {
  onlyProblems = !onlyProblems
  e.currentTarget.setAttribute('aria-pressed', onlyProblems)
  map.refit()
  if (data) render()
}
for (const button of document.querySelectorAll('[data-zoom]')) {
  const factor = Number(button.dataset.zoom)
  button.onclick = () => factor ? map.zoom(factor) : map.fitAll()
}
addEventListener('keydown', e => { if (e.key === 'Escape' && selected) select(null) })
document.addEventListener('visibilitychange', () => { if (data && !document.hidden) refresh() })

if (token.get()) signIn(token.get())
else signOut()
