import type { Edge, Node } from "@xyflow/react"

import type { Positions } from "@/lib/api"

// Sizes to assume for nodes React Flow hasn't measured yet.
const fallbackSize: Record<string, Size> = {
  app: { width: 288, height: 110 },
  url: { width: 200, height: 30 },
  world: { width: 90, height: 34 },
  external: { width: 224, height: 52 },
}

export type Rect = { x: number; y: number; width: number; height: number }

export function sizeOf(n: Node) {
  const f = fallbackSize[n.type ?? "app"] ?? fallbackSize.app
  return { width: n.measured?.width ?? n.width ?? f.width, height: n.measured?.height ?? n.height ?? f.height }
}

export const rectOf = (n: Node): Rect => ({ ...n.position, ...sizeOf(n) })

const overlaps = (a: Rect, b: Rect, margin: number) =>
  a.x < b.x + b.width + margin && b.x < a.x + a.width + margin && a.y < b.y + b.height + margin && b.y < a.y + a.height + margin

export const intersects = (a: Rect, b: Rect) => overlaps(a, b, 0)

// --- Edge geometry, shared by the canvas and the layout ---

export type Side = "left" | "right" | "top" | "bottom"
export type Point = { x: number; y: number }

// borderPoint is where the line from a's center toward b's center leaves a's box, and the
// side it leaves from. Edges float: each end sits on the side facing the other node.
export function borderPoint(a: Rect, b: Rect): Point & { side: Side } {
  const acx = a.x + a.width / 2, acy = a.y + a.height / 2
  const dx = b.x + b.width / 2 - acx, dy = b.y + b.height / 2 - acy
  if (!dx && !dy) return { x: a.x + a.width, y: acy, side: "right" }
  const scale = 1 / Math.max(Math.abs(dx) / (a.width / 2 || 1), Math.abs(dy) / (a.height / 2 || 1))
  const x = acx + dx * scale, y = acy + dy * scale
  const side: Side = Math.abs(x - a.x) < 1 ? "left" : Math.abs(x - (a.x + a.width)) < 1 ? "right" : Math.abs(y - a.y) < 1 ? "top" : "bottom"
  return { x, y, side }
}

// spreadAlong moves a point along its side so several edges leaving the same side don't
// sit on top of each other. index and count place it among them.
export function spreadAlong(p: Point & { side: Side }, box: Rect, index: number, count: number): Point & { side: Side } {
  if (count < 2) return p
  const vertical = p.side === "left" || p.side === "right"
  const length = vertical ? box.height : box.width
  const gap = Math.min(16, Math.max(4, (length - 16) / count))
  const offset = (index - (count - 1) / 2) * gap
  if (vertical) return { ...p, y: Math.min(box.y + box.height - 6, Math.max(box.y + 6, p.y + offset)) }
  return { ...p, x: Math.min(box.x + box.width - 6, Math.max(box.x + 6, p.x + offset)) }
}

export type Size = { width: number; height: number }

// labelSize is a label's size: measured on screen when it has been drawn, otherwise
// estimated from its lines (10px text, monospace for addresses).
export function labelSize(e: Edge, measured?: Record<string, Size>): Size | null {
  if (measured?.[e.id]) return measured[e.id]
  const lines = (e.data as { lines?: { text: string }[] } | undefined)?.lines ?? []
  if (!lines.length) return null
  return { width: Math.min(288, Math.max(...lines.map((l) => l.text.length)) * 6.2 + 14), height: lines.length * 14 + 6 }
}

const MARGIN = 16 // Kept clear around nodes

// untangle pushes nodes down until no two overlap. Every move is downward and takes the
// nodes beneath along, so it always ends. Edges may cross or overlap; only nodes matter.
export function untangle(pos: Positions, sizes: Map<string, Size>) {
  const ids = Object.keys(pos).filter((id) => sizes.has(id))
  const rect = (id: string): Rect => ({ ...pos[id], ...sizes.get(id)! })
  // push moves a node down, with every node under it that shares some of its width.
  const push = (id: string, dy: number) => {
    const r = rect(id)
    ids.forEach((o) => {
      const q = rect(o)
      if (o === id || (q.x < r.x + r.width + MARGIN && r.x < q.x + q.width + MARGIN && q.y >= r.y)) pos[o] = { x: q.x, y: q.y + dy }
    })
  }
  const conflict = (): [string, number] | null => {
    for (let i = 0; i < ids.length; i++) {
      for (let j = i + 1; j < ids.length; j++) {
        const a = rect(ids[i]), b = rect(ids[j])
        if (overlaps(a, b, MARGIN)) return a.y <= b.y ? [ids[j], a.y + a.height + MARGIN * 1.5 - b.y] : [ids[i], b.y + b.height + MARGIN * 1.5 - a.y]
      }
    }
    return null
  }
  for (let i = 0; i < 500; i++) {
    const c = conflict()
    if (!c) return
    push(c[0], Math.max(Math.ceil(c[1]), 8))
  }
}

const appOf = (n: Node) => (n.data as { appId?: string }).appId

// Offsets to try around a point, nearest first, so a node lands as close to it as it can.
const STEP = 24
const RINGS = 40
const offsets = (() => {
  const out: { dx: number; dy: number; d: number }[] = []
  for (let i = -RINGS; i <= RINGS; i++) {
    for (let j = -RINGS; j <= RINGS; j++) out.push({ dx: i * STEP, dy: j * STEP, d: i * i + j * j })
  }
  return out.sort((a, b) => a.d - b.d)
})()

// placeNear moves each of these apps, with its public URLs, as close to the center of the
// area as it can without covering any other node. Each placed app counts as taken for
// the next. It returns the nodes with their new positions.
export function placeNear(nodes: Node[], appIds: string[], area: Rect, margin = 32): Node[] {
  const moving = new Set(appIds)
  const groupOf = (n: Node) => (n.type === "app" && moving.has(n.id) ? n.id : n.type === "url" && moving.has(appOf(n) ?? "") ? appOf(n)! : null)
  const taken = nodes.filter((n) => groupOf(n) === null).map(rectOf)
  const delta = new Map<string, { dx: number; dy: number }>()
  const cx = area.x + area.width / 2, cy = area.y + area.height / 2
  for (const id of appIds) {
    const group = nodes.filter((n) => groupOf(n) === id)
    if (!group.some((n) => n.id === id)) continue
    const rects = group.map(rectOf)
    const minX = Math.min(...rects.map((r) => r.x)), minY = Math.min(...rects.map((r) => r.y))
    const width = Math.max(...rects.map((r) => r.x + r.width)) - minX
    const height = Math.max(...rects.map((r) => r.y + r.height)) - minY
    // Snap to the background grid, so placed apps line up with each other.
    const startX = Math.round((cx - width / 2) / STEP) * STEP, startY = Math.round((cy - height / 2) / STEP) * STEP
    const spot = offsets.find(({ dx, dy }) => {
      const box = { x: startX + dx, y: startY + dy, width, height }
      return !taken.some((t) => overlaps(box, t, margin))
    }) ?? { dx: 0, dy: 0 }
    const d = { dx: startX + spot.dx - minX, dy: startY + spot.dy - minY }
    delta.set(id, d)
    rects.forEach((r) => taken.push({ ...r, x: r.x + d.dx, y: r.y + d.dy }))
  }
  return nodes.map((n) => {
    const g = groupOf(n)
    const d = g ? delta.get(g) : undefined
    return d ? { ...n, position: { x: n.position.x + d.dx, y: n.position.y + d.dy } } : n
  })
}

const URL_GAP = 72 // Between an app and its public URLs
const ROW_GAP = 48 // Between apps stacked in a column
const COL_GAP = 140 // Between columns of apps
const SECTION_GAP = 120 // Between groups of connected apps
const EXT_GAP = 160 // Between the apps and outside nodes
const EXT_ROW_GAP = 20
const WORLD_GAP = 200 // At least; wider when the domains on its edges need it

type Block = { app: Node; urls: Node[]; urlWidth: number; width: number; height: number }

// autoLayout arranges the canvas left to right, the way traffic flows: public URLs beside
// the app they reach, apps that call each other in columns from caller to callee, apps on
// their own in a grid beneath, the World node and anything outside the environment that only
// calls in on the left, and everything else on the right. It returns every node's new position.
export type Direction = "horizontal" | "vertical"

// autoLayout arranges the canvas so traffic flows left to right, or top to bottom when
// vertical. Vertical is the same layout turned on its side: it lays out every node and
// label with width and height swapped, then swaps the result back.
export function autoLayout(nodes: Node[], edges: Edge[], labels?: Record<string, Size>, direction: Direction = "horizontal"): Positions {
  if (direction === "horizontal") return flowRight(nodes, edges, labels)
  const turned = nodes.map((n) => {
    const s = sizeOf(n)
    return { ...n, position: { x: n.position.y, y: n.position.x }, measured: { width: s.height, height: s.width }, width: undefined, height: undefined }
  })
  const turnedLabels: Record<string, Size> = {}
  edges.forEach((e) => {
    const s = labelSize(e, labels)
    if (s) turnedLabels[e.id] = { width: s.height, height: s.width }
  })
  const out = flowRight(turned, edges, turnedLabels)
  return Object.fromEntries(Object.entries(out).map(([id, p]) => [id, { x: p.y, y: p.x }]))
}

function flowRight(nodes: Node[], edges: Edge[], labels?: Record<string, Size>): Positions {
  const byId = new Map(nodes.map((n) => [n.id, n]))
  const top = (a: Node, b: Node) => a.position.y - b.position.y || a.position.x - b.position.x
  const apps = nodes.filter((n) => n.type === "app").sort(top)
  const out: Positions = {}

  const urlsOf = new Map<string, Node[]>()
  nodes.filter((n) => n.type === "url").sort(top).forEach((n) => {
    const app = appOf(n)
    if (app) urlsOf.set(app, [...(urlsOf.get(app) ?? []), n])
  })
  const blocks = new Map<string, Block>(apps.map((app) => {
    const urls = urlsOf.get(app.id) ?? []
    const urlWidth = Math.max(0, ...urls.map((u) => sizeOf(u).width))
    const urlHeight = urls.reduce((h, u) => h + sizeOf(u).height, 0) + Math.max(urls.length - 1, 0) * 12
    const a = sizeOf(app)
    return [app.id, { app, urls, urlWidth, width: (urls.length ? urlWidth + URL_GAP : 0) + a.width, height: Math.max(a.height, urlHeight) }]
  }))

  // Places an app at (x, y), its URLs stacked to its left and centered on it. x is where
  // the app itself starts; urlX is where the column's widest URL starts.
  const put = (b: Block, appX: number, y: number) => {
    const a = sizeOf(b.app)
    out[b.app.id] = { x: appX, y: y + (b.height - a.height) / 2 }
    const urlsHeight = b.urls.reduce((h, u) => h + sizeOf(u).height, 0) + Math.max(b.urls.length - 1, 0) * 12
    let uy = y + (b.height - urlsHeight) / 2
    b.urls.forEach((u) => {
      const s = sizeOf(u)
      out[u.id] = { x: appX - URL_GAP - s.width, y: uy }
      uy += s.height + 12
    })
  }

  // Links between apps, and the groups of apps they connect.
  const succ = new Map<string, Set<string>>(apps.map((a) => [a.id, new Set()]))
  const pred = new Map<string, Set<string>>(apps.map((a) => [a.id, new Set()]))
  edges.forEach((e) => {
    if (e.source === e.target || !succ.has(e.source) || !succ.has(e.target)) return
    succ.get(e.source)!.add(e.target)
    pred.get(e.target)!.add(e.source)
  })
  const group = new Map<string, number>()
  const groups: string[][] = []
  apps.forEach((a) => {
    if (group.has(a.id)) return
    const members: string[] = []
    const stack = [a.id]
    group.set(a.id, groups.length)
    while (stack.length) {
      const id = stack.pop()!
      members.push(id)
      for (const next of [...succ.get(id)!, ...pred.get(id)!]) {
        if (!group.has(next)) { group.set(next, groups.length); stack.push(next) }
      }
    }
    groups.push(members)
  })
  const order = new Map(apps.map((a, i) => [a.id, i]))
  const connected = groups.filter((g) => g.length > 1).sort((a, b) => b.length - a.length)
  const alone = groups.filter((g) => g.length === 1).map((g) => g[0])

  let y = 0
  for (const members of connected) {
    // Columns by how many hops each app is from a caller nobody calls. Following calls from
    // those callers first, a link back to an app already on the way is a cycle, and doesn't
    // push that app further right.
    const back = new Set<string>()
    const seen = new Map<string, "open" | "done">()
    const follow = (id: string) => {
      seen.set(id, "open")
      for (const next of succ.get(id)!) {
        if (seen.get(next) === "open") back.add(`${id}>${next}`)
        else if (!seen.has(next)) follow(next)
      }
      seen.set(id, "done")
    }
    const byOrder = [...members].sort((a, b) => order.get(a)! - order.get(b)!)
    byOrder.filter((id) => pred.get(id)!.size === 0).forEach(follow)
    byOrder.filter((id) => !seen.has(id)).forEach(follow)
    const rank = new Map<string, number>()
    const depth = (id: string): number => {
      if (!rank.has(id)) {
        let r = 0
        for (const p of pred.get(id)!) if (!back.has(`${p}>${id}`)) r = Math.max(r, depth(p) + 1)
        rank.set(id, r)
      }
      return rank.get(id)!
    }
    members.forEach(depth)
    const cols: string[][] = []
    members.sort((a, b) => order.get(a)! - order.get(b)!).forEach((id) => (cols[rank.get(id)!] ??= []).push(id))
    // Order each column by where its neighbors sit, a few sweeps each way, so links cross less.
    const index = new Map<string, number>()
    const reindex = () => cols.forEach((col) => col.forEach((id, i) => index.set(id, i)))
    reindex()
    const sweep = (col: string[], near: Map<string, Set<string>>) => {
      const bary = new Map(col.map((id, i) => {
        const ns = [...near.get(id)!].filter((n) => members.includes(n))
        return [id, ns.length ? ns.reduce((s, n) => s + index.get(n)!, 0) / ns.length : i]
      }))
      col.sort((a, b) => bary.get(a)! - bary.get(b)!)
      col.forEach((id, i) => index.set(id, i))
    }
    for (let pass = 0; pass < 4; pass++) {
      for (let c = 1; c < cols.length; c++) sweep(cols[c], pred)
      for (let c = cols.length - 2; c >= 0; c--) sweep(cols[c], succ)
    }
    reindex()
    const heights = cols.map((col) => col.reduce((h, id) => h + blocks.get(id)!.height, 0) + (col.length - 1) * ROW_GAP)
    const tallest = Math.max(...heights)
    // Columns sit far enough apart for the labels on the links between them.
    const gapAfter = (c: number) => Math.max(COL_GAP, ...edges.filter((e) => {
      const a = rank.get(e.source), b = rank.get(e.target)
      return a !== undefined && b !== undefined && Math.min(a, b) === c && Math.abs(a - b) === 1
    }).map((e) => (labelSize(e, labels)?.width ?? 0) + 2 * MARGIN))
    let x = 0
    cols.forEach((col, c) => {
      const urlWidth = Math.max(0, ...col.map((id) => blocks.get(id)!.urls.length ? blocks.get(id)!.urlWidth + URL_GAP : 0))
      const appWidth = Math.max(...col.map((id) => sizeOf(blocks.get(id)!.app).width))
      let cy = y + (tallest - heights[c]) / 2
      col.forEach((id) => {
        const b = blocks.get(id)!
        put(b, x + urlWidth, cy)
        cy += b.height + ROW_GAP
      })
      x += urlWidth + appWidth + gapAfter(c)
    })
    y += tallest + SECTION_GAP
  }

  // Apps that only talk to the outside (public domains, other namespaces) stack in one
  // column, so their edges run straight out without crossing other apps.
  const outside = new Set(nodes.filter((n) => n.type !== "app").map((n) => n.id))
  const reachesOut = (id: string) => edges.some((e) => (e.source === id && outside.has(e.target)) || (e.target === id && outside.has(e.source)))
  const stacked = alone.filter(reachesOut)
  if (stacked.length) {
    const urlWidth = Math.max(0, ...stacked.map((id) => blocks.get(id)!.urls.length ? blocks.get(id)!.urlWidth + URL_GAP : 0))
    stacked.forEach((id) => {
      const b = blocks.get(id)!
      put(b, urlWidth, y)
      y += b.height + ROW_GAP * 2
    })
    y += SECTION_GAP - ROW_GAP * 2
  }

  // Apps that talk to nothing go in a grid, in the order they were in.
  const bare = alone.filter((id) => !reachesOut(id))
  if (bare.length) {
    const perRow = Math.ceil(Math.sqrt(bare.length))
    const urlWidth = Math.max(0, ...bare.map((id) => blocks.get(id)!.urls.length ? blocks.get(id)!.urlWidth + URL_GAP : 0))
    const cell = urlWidth + Math.max(...bare.map((id) => sizeOf(blocks.get(id)!.app).width)) + COL_GAP
    for (let r = 0; r * perRow < bare.length; r++) {
      const row = bare.slice(r * perRow, (r + 1) * perRow)
      const height = Math.max(...row.map((id) => blocks.get(id)!.height))
      row.forEach((id, i) => {
        const b = blocks.get(id)!
        put(b, i * cell + urlWidth, y + (height - b.height) / 2)
      })
      y += height + ROW_GAP
    }
  }

  // Outside nodes line up with the apps they talk to.
  const placed = Object.entries(out).map(([id, p]) => ({ ...p, ...sizeOf(byId.get(id)!) }))
  const minX = placed.length ? Math.min(...placed.map((r) => r.x)) : 0
  const maxX = placed.length ? Math.max(...placed.map((r) => r.x + r.width)) : 0
  const externals = nodes.filter((n) => n.type === "external" || n.type === "world")
  const linked = new Map<string, { apps: string[]; inOnly: boolean }>(externals.map((n) => [n.id, { apps: [], inOnly: true }]))
  edges.forEach((e) => {
    const from = linked.get(e.source), to = linked.get(e.target)
    if (from && out[e.target]) from.apps.push(e.target)
    if (to && out[e.source]) { to.apps.push(e.source); to.inOnly = false }
  })
  const centerY = (id: string) => out[id].y + sizeOf(byId.get(id)!).height / 2
  const column = (list: Node[], x: (n: Node) => number) => {
    const want = list.map((n) => {
      const l = linked.get(n.id)!
      const h = sizeOf(n).height
      return { n, h, y: (l.apps.length ? l.apps.reduce((s, a) => s + centerY(a), 0) / l.apps.length : 0) - h / 2 }
    }).sort((a, b) => a.y - b.y)
    let floor = -Infinity
    want.forEach(({ n, h, y: wy }) => {
      const ny = Math.max(wy, floor)
      out[n.id] = { x: x(n), y: ny }
      floor = ny + h + EXT_ROW_GAP
    })
  }
  const kind = (n: Node) => (n.data as { node?: { kind?: string } }).node?.kind
  // The World node and what only calls in share the left column; the rest go right. Each
  // column sits far enough out for the labels on its edges.
  const left = externals.filter((n) => n.type === "world" || (linked.get(n.id)!.inOnly && linked.get(n.id)!.apps.length > 0 && (kind(n) === "namespace" || kind(n) === "selector")))
  const right = externals.filter((n) => !left.includes(n))
  const gapFor = (list: Node[], min: number) => {
    const ids = new Set(list.map((n) => n.id))
    return Math.max(min, ...edges.filter((e) => ids.has(e.source) || ids.has(e.target)).map((e) => (labelSize(e, labels)?.width ?? 0) + 2 * MARGIN))
  }
  const leftGap = gapFor(left, left.some((n) => n.type === "world") ? WORLD_GAP : EXT_GAP), rightGap = gapFor(right, EXT_GAP)
  column(left, (n) => minX - leftGap - sizeOf(n).width)
  column(right, () => maxX + rightGap)

  // Last, make sure no two nodes overlap.
  untangle(out, new Map(nodes.filter((n) => out[n.id]).map((n) => [n.id, sizeOf(n)])))
  return out
}
