import { remove, usage } from './api.js'
import { badge, el } from './dom.js'
import { ROOT, previewID, serviceID, volumeID } from './layout.js'
import { logView } from './logs.js'
import { gigabytes, previewStatus, serviceStatus, since, until } from './status.js'

const USAGE_INTERVAL = 5000

const facts = entries => el('dl', {}, ...Object.entries(entries).filter(([, value]) => value)
  .flatMap(([name, value]) => [el('dt', {}, name), el('dd', {}, value)]))

const link = (href, text, attributes = {}) => el('a', { href, target: '_blank', rel: 'noopener noreferrer', ...attributes }, text)

// Compose reports every step that worked before the one that failed.
const progress = /^\s*(Container|Network|Volume|Image) \S+\s+(Creating|Created|Starting|Started|Waiting|Healthy|Running|Recreated?|Building|Built|Pulling|Pulled|Exited)\s*$/
const reason = error => error.split('\n').filter(line => !progress.test(line)).map(line => line.trim()).join('\n')

// replace updates what differs, so that the rest keeps its focus, selection
// and scroll position.
function replace(parent, children) {
  children.forEach((child, i) => {
    const old = parent.children[i]
    if (!old) parent.append(child)
    else if (old.isEqualNode(child)) return
    else if (old.tagName === 'DL' && child.tagName === 'DL') replace(old, [...child.children])
    else old.replaceWith(child)
  })
  while (parent.children.length > children.length) parent.lastElementChild.remove()
}

// Each of these describes one kind of thing: its title, a line below it, and
// what changes with every refresh. once() adds what must survive a refresh.

const server = data => ({
  title: 'previewd',
  status: badge({ level: 'ok', text: 'running' }),
  body: () => [facts({
    Version: data.version,
    Domain: data.domain,
    Previews: `${data.previews.length} of ${data.maxPreviews}`,
    'Disk free': data.diskFree && gigabytes(data.diskFree),
  })],
})

const preview = (p, { changed }) => ({
  title: `${p.repo} #${p.number}`,
  status: badge(previewStatus(p)),
  body: () => [
    el('div', { class: 'actions' },
      p.status === 'ready' ? link(p.url, 'Open preview', { class: 'primary' }) : null,
      link(`https://github.com/${p.repo}/pull/${p.number}`, 'Pull request')),
    p.error ? el('section', {}, el('h3', {}, 'Why it failed'), el('pre', { class: 'error', tabindex: 0 }, reason(p.error))) : null,
    facts({
      Address: p.url,
      Commit: p.sha.slice(0, 12),
      Pushed: p.pushedAt && since(p.pushedAt) + ' ago',
      Expires: p.expiresAt && 'in ' + until(p.expiresAt),
    }),
  ],
  once: () => deleteButton(p, changed),
})

const service = (p, s, { current }) => ({
  title: s.name,
  status: badge(serviceStatus(p, s)),
  body: measured => [facts({
    Preview: previewID(p).replace('#', ' #'),
    Image: s.dockerfile ? `built from ${s.dockerfile}` : s.image,
    Running: s.state === 'running' && 'for ' + since(s.startedAt),
    Restarts: s.startedAt && String(s.restarts ?? 0),
    Memory: s.state === 'running' && (measured.memory || '…'),
    CPU: s.state === 'running' && (measured.cpu || '…'),
    'Depends on': s.dependsOn?.join(', '),
    Volumes: s.volumes?.join(', '),
  })],
  once: signal => logView(p, () => current(p, s.name), signal),
  measure: s.state === 'running' && (signal => usage(p, s.name, signal)),
})

const volume = (p, name) => ({
  title: name,
  status: el('span', {}, 'Volume'),
  body: () => [facts({
    Preview: previewID(p).replace('#', ' #'),
    'Used by': p.services.filter(s => s.volumes?.includes(name)).map(s => s.name).join(', '),
  })],
})

// describe finds what id names, if it still exists.
function describe(id, data, actions) {
  if (id === ROOT) return server(data)
  for (const p of data.previews) {
    if (id === previewID(p)) return preview(p, actions)
    for (const s of p.services) {
      if (id === serviceID(p, s.name)) return service(p, s, actions)
      for (const v of s.volumes ?? []) if (id === volumeID(p, v)) return volume(p, v)
    }
  }
  return null
}

function deleteButton(p, changed) {
  const error = el('small', { role: 'alert' })
  let sure = false
  const button = el('button', {
    class: 'delete',
    onblur: () => ask(false),
    onclick: async () => {
      if (!sure) return ask(true)
      button.disabled = true
      error.textContent = ''
      try {
        await remove(p)
        await changed()
      } catch (err) {
        error.textContent = err.message || 'Deleting failed.'
      }
      button.disabled = false
      ask(false)
    },
  })
  function ask(now) {
    sure = now
    button.classList.toggle('sure', sure)
    button.textContent = sure ? 'Delete with its data?' : 'Delete preview'
  }
  ask(false)
  return el('div', { class: 'actions' }, button, error)
}

// panel shows the details of one thing at a time in aside.
export function panel(aside, { close, changed }) {
  let shown = null // id, the part that changes, what was measured
  let data = null
  const current = (p, name) => data.previews.find(q => previewID(q) === previewID(p))?.services.find(s => s.name === name)
  const actions = { changed, current }

  function render() {
    const found = describe(shown.id, data, actions)
    if (!found) return
    shown.measure = found.measure
    replace(shown.title, [el('h2', {}, found.title), found.status])
    replace(shown.body, found.body(shown.measured).filter(Boolean))
  }

  async function measure(view) {
    while (!view.abort.signal.aborted) {
      try {
        if (view.measure && !document.hidden) {
          view.measured = await view.measure(view.abort.signal)
          if (view === shown) render()
        }
      } catch { /* shown by the next refresh */ }
      await new Promise(resolve => setTimeout(resolve, USAGE_INTERVAL))
    }
  }

  function open(id) {
    const view = { id, abort: new AbortController(), measured: {}, title: el('div'), body: el('div', { class: 'body' }) }
    const found = describe(id, data, actions)
    shown = view
    aside.hidden = false
    aside.scrollTop = 0
    aside.replaceChildren(...[
      el('div', { class: 'head' }, view.title, el('button', { onclick: close, 'aria-label': 'Close', title: 'Close' }, '✕')),
      view.body, found.once?.(view.abort.signal)].filter(Boolean))
    render()
    if ('measure' in found) measure(view)
  }

  function hide() {
    shown = null
    aside.hidden = true
    aside.replaceChildren()
  }

  return {
    // show updates the panel and reports whether id still exists.
    show(id, next) {
      data = next
      const exists = id != null && describe(id, data, actions) != null
      if (shown && shown.id !== id || !exists) {
        shown?.abort.abort()
        hide()
      }
      if (exists && shown) render()
      else if (exists) open(id)
      return exists
    },
  }
}
