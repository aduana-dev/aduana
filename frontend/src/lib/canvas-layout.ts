import type { Edge, Node } from "@xyflow/react"

import type { Positions } from "@/lib/api"

// Sizes to assume for nodes React Flow hasn't measured yet.
const fallbackSize: Record<string, { width: number; height: number }> = {
  app: { width: 240, height: 110 },
  url: { width: 200, height: 30 },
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

type Block = { app: Node; urls: Node[]; urlWidth: number; width: number; height: number }

// autoLayout arranges the canvas left to right, the way traffic flows: public URLs beside
// the app they reach, apps that call each other in columns from caller to callee, apps on
// their own in a grid beneath, and anything outside the environment in a column on the
// left (if it only calls in) or on the right. It returns every node's new position.
export function autoLayout(nodes: Node[], edges: Edge[]): Positions {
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
      x += urlWidth + appWidth + COL_GAP
    })
    y += tallest + SECTION_GAP
  }

  // Apps that don't talk to other apps go in a grid, in the order they were in.
  if (alone.length) {
    const perRow = Math.ceil(Math.sqrt(alone.length))
    const urlWidth = Math.max(0, ...alone.map((id) => blocks.get(id)!.urls.length ? blocks.get(id)!.urlWidth + URL_GAP : 0))
    const cell = urlWidth + Math.max(...alone.map((id) => sizeOf(blocks.get(id)!.app).width)) + COL_GAP
    for (let r = 0; r * perRow < alone.length; r++) {
      const row = alone.slice(r * perRow, (r + 1) * perRow)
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
  const externals = nodes.filter((n) => n.type === "external")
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
  const left = externals.filter((n) => linked.get(n.id)!.inOnly && linked.get(n.id)!.apps.length > 0 && (kind(n) === "namespace" || kind(n) === "selector"))
  const right = externals.filter((n) => !left.includes(n))
  column(left, (n) => minX - EXT_GAP - sizeOf(n).width)
  column(right, () => maxX + EXT_GAP)
  return out
}
