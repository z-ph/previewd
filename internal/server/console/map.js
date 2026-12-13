import { badge, el, icon, put, svg } from './dom.js'
import { NODE, layout } from './layout.js'
import { previewStatus, serviceStatus, since } from './status.js'

function drawBox({ id, preview, x, y, width, height }, selected, select) {
  const status = previewStatus(preview)
  const head = el('button', { 'data-id': id, onclick: () => select(id) },
    el('b', {}, `${preview.repo} #${preview.number}`), badge(status),
    el('span', {}, `${preview.sha.slice(0, 7)} · ${since(preview.pushedAt)} ago`))
  return put(el('div', { class: `box ${status.level}${selected === id ? ' selected' : ''}` }, head), { left: x, top: y, width, height })
}

function label(node, domain) {
  switch (node.kind) {
    case 'root': return ['previewd', el('small', {}, '*.' + domain)]
    case 'address': return ['Address', el('small', {}, `port ${node.port}`)]
    case 'volume': return [node.name, el('small', {}, 'volume')]
    default: return [node.service.name, badge(serviceStatus(node.preview, node.service))]
  }
}

const isBad = node => Boolean(node.service) && serviceStatus(node.preview, node.service).level === 'bad'

function drawNode(node, domain, selected, select) {
  const [name, detail] = label(node, domain)
  const classes = ['node', node.kind, isBad(node) && 'bad', selected === node.id && 'selected'].filter(Boolean)
  // An address has nothing to show that its preview does not.
  const target = node.kind === 'address' ? node.id.replace(/\/address$/, '') : node.id
  return put(el('button', { class: classes.join(' '), 'data-id': node.id, title: name, onclick: () => select(target) },
    icon(node.kind), el('div', {}, el('b', {}, name), detail)), { left: node.x, top: node.y, width: NODE.width, height: NODE.height })
}

function drawEdge({ from, to }, selected) {
  const x1 = from.x + NODE.width, y1 = from.y + NODE.height / 2
  const x2 = to.x, y2 = to.y + NODE.height / 2
  const bend = Math.max(24, (x2 - x1) / 2)
  const classes = [(from.id === selected || to.id === selected) && 'selected', isBad(to) && 'bad'].filter(Boolean)
  return svg('path', { class: classes.join(' '), d: `M${x1} ${y1}C${x1 + bend} ${y1} ${x2 - bend} ${y2} ${x2} ${y2}` })
}

// draw shows previews in world and returns their layout.
export function draw(world, { previews, domain, selected, select }) {
  const map = layout(previews)
  const focused = world.contains(document.activeElement) ? document.activeElement.dataset.id : null
  world.replaceChildren(
    ...map.boxes.map(b => drawBox(b, selected, select)),
    svg('svg', { class: 'edges', 'aria-hidden': true }, ...map.edges.map(e => drawEdge(e, selected))),
    ...map.nodes.map(n => drawNode(n, domain, selected, select)),
  )
  if (focused) [...world.querySelectorAll('[data-id]')].find(e => e.dataset.id === focused)?.focus({ preventScroll: true })
  return map
}
