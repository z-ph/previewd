// Where everything is on the map: previewd, then a box for each preview with
// its address, its services by how far they are from the address, and volumes.

export const NODE = { width: 200, height: 56 }
const COLUMN = 248
const ROW = 72
const HEAD = 50
const PADDING = 16
const GAP = 26
const MIN_BOX = 420

export const previewID = p => `${p.repo}#${p.number}`
export const serviceID = (p, name) => `${previewID(p)}/service/${name}`
export const volumeID = (p, name) => `${previewID(p)}/volume/${name}`
export const ROOT = 'previewd'

// columnsOf returns the column of each service: one more than the services
// that depend on it. Compose refuses cycles, but do not rely on it.
function columnsOf(p) {
  const columns = new Map(p.services.map(s => [s.name, 1]))
  for (let pass = 0; pass < p.services.length; pass++) {
    let changed = false
    for (const s of p.services) {
      for (const needed of s.dependsOn ?? []) {
        const column = columns.get(s.name) + 1
        if (columns.has(needed) && columns.get(needed) < column) {
          columns.set(needed, column)
          changed = true
        }
      }
    }
    if (!changed) break
  }
  return columns
}

// nodesOf returns the nodes of a preview in columns. to lists the ids that a
// node is connected to.
function nodesOf(p) {
  if (!p.services.length) return []
  const columns = [[]]
  const add = (column, node) => (columns[column] ??= []).push({ ...node, preview: p })
  if (p.expose) {
    add(0, { kind: 'address', id: previewID(p) + '/address', port: p.expose.port, to: [serviceID(p, p.expose.service)] })
  }
  const at = columnsOf(p)
  const volumes = new Map()
  for (const s of p.services) {
    const own = [...new Set(s.volumes ?? [])]
    add(at.get(s.name), {
      kind: s.done ? 'job' : 'service', id: serviceID(p, s.name), service: s,
      to: [...(s.dependsOn ?? []).map(n => serviceID(p, n)), ...own.map(v => volumeID(p, v))],
    })
    for (const v of own) volumes.set(v, Math.max(volumes.get(v) ?? 0, at.get(s.name) + 1))
  }
  for (const [name, column] of volumes) add(column, { kind: 'volume', id: volumeID(p, name), name, to: [] })
  return Array.from(columns, c => c ?? [])
}

// place gives the nodes of a column their position, next to what they are
// connected to in the columns before.
function place(columns, left, top, rows) {
  const placed = []
  columns.forEach((column, i) => {
    const wanted = new Map(column.map(n => {
      const from = placed.filter(m => m.to.includes(n.id))
      return [n, from.length ? from.reduce((sum, m) => sum + m.y, 0) / from.length : Infinity]
    }))
    column.sort((a, b) => wanted.get(a) === wanted.get(b) ? 0 : wanted.get(a) - wanted.get(b))
    column.forEach((n, j) => {
      n.x = left + PADDING + i * COLUMN
      n.y = top + HEAD + (rows - column.length) * ROW / 2 + j * ROW
    })
    placed.push(...column)
  })
  return placed
}

export function layout(previews) {
  const boxes = []
  const nodes = []
  const edges = []
  let top = 0
  for (const p of previews) {
    const columns = nodesOf(p)
    const rows = Math.max(0, ...columns.map(c => c.length))
    const box = {
      id: previewID(p), preview: p, x: COLUMN + 10, y: top,
      width: Math.max(MIN_BOX, (columns.length - 1) * COLUMN + NODE.width + 2 * PADDING),
      height: HEAD + rows * ROW + (rows ? 10 : 0),
    }
    const placed = place(columns, box.x, top, rows)
    const byID = new Map(placed.map(n => [n.id, n]))
    for (const from of placed) {
      for (const id of from.to) if (byID.has(id)) edges.push({ from, to: byID.get(id) })
    }
    const entry = columns[0]?.[0] ?? { id: box.id, x: box.x, y: top + (box.height - NODE.height) / 2 }
    edges.push({ from: null, to: entry })
    boxes.push(box)
    nodes.push(...placed)
    top += box.height + GAP
  }
  const height = Math.max(NODE.height, top - GAP)
  const root = { kind: 'root', id: ROOT, x: 0, y: (height - NODE.height) / 2 }
  for (const e of edges) e.from ??= root
  nodes.push(root)
  return { boxes, nodes, edges, width: Math.max(NODE.width, ...boxes.map(b => b.x + b.width)), height }
}
