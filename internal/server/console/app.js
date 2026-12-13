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
let round = 0 // of refresh: answers to earlier ones are ignored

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
  const mine = ++round
  let next
  try {
    next = await overview()
  } catch (err) {
    if (mine !== round) return
    if (err instanceof WrongToken) return signOut('Wrong token.')
    $('summary').textContent = $('login-error').textContent = 'previewd does not answer. Trying again.'
    return schedule()
  }
  if (mine !== round) return
  data = next
  $('login').hidden = true
  render()
  schedule()
}

function schedule() {
  if (document.hidden) return
  const deploying = data?.previews.some(p => p.status === 'deploying' || p.status === 'deleting')
  timer = setTimeout(refresh, deploying ? REFRESH_DEPLOYING : REFRESH)
}

function signOut(reason = '') {
  clearTimeout(timer)
  round++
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

$('login').querySelector('form').onsubmit = e => {
  e.preventDefault()
  token.set($('token').value.trim())
  $('token').value = ''
  $('login-error').textContent = ''
  refresh()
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
document.addEventListener('visibilitychange', () => { if (token.get() && !document.hidden) refresh() })

if (token.get()) refresh()
else signOut()
