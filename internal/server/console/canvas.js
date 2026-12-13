// Moving and zooming the map with mouse, touch pad or fingers.

const MIN_ZOOM = 0.2
const MAX_ZOOM = 2
const READABLE = 0.78
const CLICK = 4 // pixels that a pointer may move and still click

export function canvas(view, world) {
  let x = 0, y = 0, scale = 1
  let size = { width: 1, height: 1 }
  let moved = false // by the user: do not fit again on our own
  let distance = 0
  const pointers = new Map()

  const apply = () => { world.style.transform = `translate(${x}px,${y}px) scale(${scale})` }

  function fit(min) {
    const free = { width: view.clientWidth - 32, height: view.clientHeight - 80 }
    scale = Math.min(1.1, Math.max(min, Math.min(free.width / size.width, free.height / size.height)))
    x = Math.max(16, (view.clientWidth - size.width * scale) / 2)
    y = 16
    apply()
  }

  function zoom(factor, cx = view.clientWidth / 2, cy = view.clientHeight / 2) {
    const next = Math.min(MAX_ZOOM, Math.max(MIN_ZOOM, scale * factor))
    x = cx - (cx - x) * next / scale
    y = cy - (cy - y) * next / scale
    scale = next
    moved = true
    apply()
  }

  function pan(dx, dy) {
    x += dx
    y += dy
    moved = true
    apply()
  }

  function pinch(from, to, other) {
    const before = Math.hypot(from[0] - other[0], from[1] - other[1])
    const after = Math.hypot(to[0] - other[0], to[1] - other[1])
    const r = view.getBoundingClientRect()
    if (before) zoom(after / before, other[0] - r.left, other[1] - r.top)
  }

  view.addEventListener('pointerdown', e => {
    if (e.button) return // only the main one
    if (!pointers.size) distance = 0
    pointers.set(e.pointerId, [e.clientX, e.clientY])
  })
  const release = e => {
    pointers.delete(e.pointerId)
    if (!pointers.size) view.classList.remove('dragging')
  }
  addEventListener('pointermove', e => {
    const from = pointers.get(e.pointerId)
    if (!from) return
    if (!e.buttons) return release(e) // let go where nobody told us
    const to = [e.clientX, e.clientY]
    pointers.set(e.pointerId, to)
    distance += Math.abs(to[0] - from[0]) + Math.abs(to[1] - from[1])
    if (pointers.size === 2) {
      pinch(from, to, [...pointers].find(([id]) => id !== e.pointerId)[1])
    } else if (distance > CLICK) {
      view.classList.add('dragging')
      pan(to[0] - from[0], to[1] - from[1])
    }
  })
  addEventListener('pointerup', release)
  addEventListener('pointercancel', release)
  view.addEventListener('click', e => {
    if (distance <= CLICK || !e.detail) return // detail is 0 for the keyboard
    e.stopPropagation()
    e.preventDefault()
  }, true)
  view.addEventListener('wheel', e => {
    e.preventDefault()
    const r = view.getBoundingClientRect()
    const wheel = !e.deltaX && Math.abs(e.deltaY) >= 50 // rather than a touch pad
    if (e.ctrlKey || e.metaKey || wheel) zoom(Math.exp(-e.deltaY / 400), e.clientX - r.left, e.clientY - r.top)
    else pan(-e.deltaX, -e.deltaY)
  }, { passive: false })
  new ResizeObserver(() => { if (!moved) fit(READABLE) }).observe(view)

  return {
    zoom,
    busy: () => pointers.size > 0,
    resize(next) {
      size = next
      if (!moved) fit(READABLE)
    },
    // refit gives up where the user was.
    refit() { moved = false },
    fitAll() {
      moved = true
      fit(MIN_ZOOM)
    },
    // reveal moves the map as little as needed to show a node.
    reveal(node, { width, height }) {
      const clamp = (offset, at, length, room) =>
        Math.max(16 - at * scale, Math.min(offset, room - 16 - (at + length) * scale))
      x = clamp(x, node.x, width, view.clientWidth)
      y = clamp(y, node.y, height, view.clientHeight - 60)
      apply()
    },
  }
}
