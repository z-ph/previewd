const SVG = 'http://www.w3.org/2000/svg'

// el creates an element. Attributes that start with "on" are event handlers.
export function el(tag, attributes = {}, ...children) {
  const e = document.createElement(tag)
  for (const [name, value] of Object.entries(attributes)) {
    if (name.startsWith('on')) e[name] = value
    else if (value != null) e.setAttribute(name, value)
  }
  e.append(...children.filter(c => c != null))
  return e
}

export function svg(tag, attributes = {}, ...children) {
  const e = document.createElementNS(SVG, tag)
  for (const [name, value] of Object.entries(attributes)) e.setAttribute(name, value)
  e.append(...children)
  return e
}

// put positions an element. The policy of the page forbids style attributes.
export function put(e, box) {
  for (const [name, value] of Object.entries(box)) e.style[name] = value + 'px'
  return e
}

const icons = {
  root: 'M4 7h16M4 12h16M4 17h10',
  address: 'M3 12a9 9 0 1 0 18 0a9 9 0 1 0-18 0M3 12h18M12 3c3 3 3.5 6 3.5 9s-.5 6-3.5 9c-3-3-3.5-6-3.5-9s.5-6 3.5-9',
  service: 'M12 3l8 4.5v9L12 21l-8-4.5v-9zM4 7.5l8 4.5 8-4.5M12 12v9',
  job: 'M7 4h10a3 3 0 0 1 3 3v10a3 3 0 0 1-3 3H7a3 3 0 0 1-3-3V7a3 3 0 0 1 3-3zM8 12l3 3 5-6',
  volume: 'M5 6c0-1.7 3.1-3 7-3s7 1.3 7 3-3.1 3-7 3-7-1.3-7-3v12c0 1.7 3.1 3 7 3s7-1.3 7-3V6',
}

export const icon = name => svg('svg', {
  width: 22, height: 22, viewBox: '0 0 24 24', fill: 'none', stroke: 'currentColor', 'stroke-width': 1.8,
  'stroke-linejoin': 'round', 'stroke-linecap': 'round', 'aria-hidden': true,
}, svg('path', { d: icons[name] }))

export const badge = ({ level, text }) => el('span', { class: 'status ' + level }, text)
