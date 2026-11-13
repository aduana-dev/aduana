import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import {
  Background, ControlButton, Controls, Handle, MarkerType, MiniMap, Position, ReactFlow, ReactFlowProvider, useEdgesState, useNodesState,
  useReactFlow, type Edge, type Node, type NodeProps,
} from "@xyflow/react"
import "@xyflow/react/dist/style.css"
import { Bot, Box, Boxes, Braces, ChevronRight, Copy, History, Power, Redo2, ScrollText, Undo2, WandSparkles, CircleAlert, GitBranch, Globe, LayoutTemplate, Package, Plus, Network, Rocket, Search, Server, Settings2, Tags, Trash2 } from "lucide-react"
import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type FormEvent } from "react"
import { Link, useParams, useSearchParams } from "react-router-dom"
import { toast } from "@yusufceng1z/ding-react"

import { ActivityPanel, activityKey } from "@/components/activity-panel"
import { AgentPanel } from "@/components/agent-panel"
import { AppInspector } from "@/components/app-inspector"
import type { FocusTarget, PolicyFocus } from "@/components/network-policies"
import { ChangesBar, ChangesDialog, countChanges, useChanges } from "@/components/changes"
import { CreateAppDialog, type CreateStep } from "@/components/create-app-dialog"
import { DeleteAppDialog, restoreApp } from "@/components/delete-app-dialog"
import { InstanceDot } from "@/components/instance-dot"
import { dotOrder, dotState, slotDot, slotName, type DotState } from "@/lib/instances"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuSeparator, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { ConfirmDialog } from "@/components/name-dialog"
import { EmptyState, ErrorNotice } from "@/components/page"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Command, CommandDialog, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList } from "@/components/ui/command"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Switch } from "@/components/ui/switch"
import { Select, SelectContent, SelectGroup, SelectItem, SelectLabel, SelectSeparator, SelectTrigger, SelectValue } from "@/components/ui/select"
import { SidebarTrigger } from "@/components/ui/sidebar"
import { Skeleton } from "@/components/ui/skeleton"
import { api, type App, type Cluster, type LatestBuild, type ExternalLink, type Instance, type NetworkSpec, type Peer, type ExternalNode as ExternalNodeInfo, type Link as PolicyLink, type DeployRequest, type Environment, type Me, type Positions, type Project, routeURL, defaultPreviewHeader, defaultPreviewSuffix, defaultPreviewValue, previewHost } from "@/lib/api"
import { can } from "@/lib/auth"
import { autoLayout, intersects, placeNear, rectOf, type Rect } from "@/lib/canvas-layout"
import { cn } from "@/lib/utils"

type AppNodeData = { app: App; changeCount?: number }
type URLNodeData = { url: string; header?: string; slot?: string; appId: string }
type ExternalNodeData = { node: ExternalNodeInfo; blocked: ExternalLink[] }
type ObservedPolicy = { namespace: string; name: string; spec: unknown }
type External = { nodes: ExternalNodeInfo[]; links: ExternalLink[]; policies?: ObservedPolicy[] }

// toYaml writes JSON the way kubectl shows it, which is how people know these policies.
function toYaml(v: unknown, indent = ""): string {
  if (v === null || v === undefined) return "null"
  if (Array.isArray(v)) {
    if (!v.length) return "[]"
    return v.map((x) => {
      const inner = toYaml(x, indent + "  ")
      return `\n${indent}- ${inner.startsWith("\n") ? inner.trimStart().replace(/^/, "") : inner}`
    }).join("")
  }
  if (typeof v === "object") {
    const entries = Object.entries(v as Record<string, unknown>)
    if (!entries.length) return "{}"
    return entries.map(([k, x]) => {
      const inner = toYaml(x, indent + "  ")
      return `\n${indent}${k}:${inner.startsWith("\n") ? inner : ` ${inner}`}`
    }).join("")
  }
  return typeof v === "string" && /^[\w./-]+$/.test(v) ? v : JSON.stringify(v)
}

// ForeignPolicyDialog shows what another namespace configured about this environment.
// Its owners manage it; here it can only be read, and the apps' own side can be changed.
function ForeignPolicyDialog({ node, external, appName, canAllow, onAllow, onShowRule, onClose }: {
  node: ExternalNodeInfo | null; external: External; appName: (id: string) => string; canAllow: boolean
  onAllow: (node: ExternalNodeInfo, links: ExternalLink[]) => void; onShowRule: (link: ExternalLink) => void; onClose: () => void
}) {
  const links = node ? external.links.filter((l) => l.node === node.id) : []
  const names = new Set(links.flatMap((l) => l.theirs ?? []))
  const policies = (external.policies ?? []).filter((p) => names.has(`${p.namespace}/${p.name}`))
  const blocked = links.filter((l) => l.state === "blocked")
  return (
    <Dialog open={!!node} onOpenChange={(v) => !v && onClose()}>
      <DialogContent className="max-h-[85svh] overflow-y-auto sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle className="font-mono">{node?.label}</DialogTitle>
          <DialogDescription>
            This namespace is outside this environment. Its policies are managed by whoever owns it, so they can only be read here.
          </DialogDescription>
        </DialogHeader>
        <section className="grid gap-2">
          <h3 className="text-sm font-medium">Traffic with this environment</h3>
          {links.map((l) => (
            <div key={`${l.app}:${l.direction}`} className="flex items-center gap-2 rounded-md border px-3 py-2 text-sm">
              <span className={cn("size-2 shrink-0 rounded-full", l.state === "blocked" ? "bg-amber-500" : "bg-emerald-500")} />
              <span className="min-w-0 flex-1">
                {l.direction === "in" ? <>{node?.label} → <b>{appName(l.app)}</b></> : <><b>{appName(l.app)}</b> → {node?.label}</>}
                <span className="text-muted-foreground"> · {l.state === "blocked"
                  ? `blocked by ${appName(l.app)}'s ${l.direction === "in" ? "ingress" : "egress"} rules`
                  : l.ours && l.theirs?.length ? "allowed by both sides" : l.ours ? `allowed by ${appName(l.app)}'s rules` : "allowed by their policy"}</span>
              </span>
              {l.ours && <Button size="sm" variant="ghost" onClick={() => onShowRule(l)}>Show rule</Button>}
            </div>
          ))}
          {canAllow && blocked.length > 0 && node && (
            <Button size="sm" variant="outline" className="justify-self-start border-amber-500/50" onClick={() => { onAllow(node, blocked); onClose() }}>
              Allow on this environment's side
            </Button>
          )}
        </section>
        {policies.map((p) => (
          <section key={`${p.namespace}/${p.name}`} className="grid gap-2">
            <h3 className="text-sm font-medium">NetworkPolicy <span className="font-mono">{p.namespace}/{p.name}</span></h3>
            <pre className="bg-muted overflow-x-auto rounded-md p-3 font-mono text-xs leading-5">{`spec:${toYaml(p.spec, "  ")}`}</pre>
          </section>
        ))}
      </DialogContent>
    </Dialog>
  )
}

const buildActive = (app: App) => !!app.build && ["queued", "dispatched", "running"].includes(app.build.status)
// A repo app that never ran, whose latest build failed: it waits for a new commit or Build now.
const firstBuildFailed = (app: App) => app.deployedRevision === null && app.build?.status === "failed"

const ringColor = (app: App) => {
  if (firstBuildFailed(app)) return "border-dashed border-destructive"
  if (app.deployedRevision === null) return "border-dashed border-muted-foreground/50"
  if (app.stoppedAt) return "border-muted-foreground/40"
  if (app.deployStatus === "failed" || app.status?.phase === "degraded") return "border-destructive"
  if (app.status?.phase === "healthy") return "border-emerald-500"
  return "border-blue-500/25"
}

// replicaDots is one dot per instance. Agents that report pods give each one's real
// state; for older agents it's guessed from the Deployment's counts: before every
// instance runs the new revision, the slot after the updated ones is the one being
// replaced and the rest still serve the old revision. After that, whichever instances
// aren't ready yet are the ones starting.
function replicaDots(app: App, rolling: boolean): { key: string; state: DotState }[] {
  const instances = app.status?.instances ?? []
  if (instances.length > 0) {
    return instances.map((i) => ({ key: i.name, state: dotState(i) }))
      .sort((a, b) => dotOrder[a.state] - dotOrder[b.state] || a.key.localeCompare(b.key))
      .slice(0, 12)
  }
  return guessDots(app, rolling).map((state, i) => ({ key: String(i), state }))
}

function guessDots(app: App, rolling: boolean): DotState[] {
  const desired = Math.min(app.status?.desired ?? app.spec.instances.min, 12)
  const ready = app.status?.ready ?? 0
  const updated = app.status?.updated ?? 0
  return Array.from({ length: desired }, (_, i): DotState => {
    if (!rolling) return i < ready ? "ready" : "idle"
    if (updated < desired) {
      const current = Math.max(updated - 1, 0)
      if (i < current) return "ready"
      if (i === current) return "updating"
      return i < ready ? "old" : "idle"
    }
    return i < ready ? "ready" : "updating"
  })
}

// sortedDots is one dot per reported instance, up-to-date first.
function sortedDots(instances: Instance[]) {
  return instances.map((i) => ({ key: i.name, state: dotState(i) }))
    .sort((a, b) => dotOrder[a.state] - dotOrder[b.state] || a.key.localeCompare(b.key))
    .slice(0, 12)
}

const clock = (iso: string) => new Date(iso).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })

// rolloutActive tells whether a blue/green app is mid-rollout, with two slots worth showing.
const rolloutActive = (app: App) => !!app.rollout && app.rollout.phase !== "idle"

// SlotRows shows both slots of a blue/green app while a rollout runs: what serves, and
// what's coming in or kept for a rollback, each with its own instances.
function SlotRows({ app }: { app: App }) {
  const r = app.rollout!
  const other = r.activeSlot === "blue" ? "green" : "blue"
  const own = app.status?.instances ?? []
  const theirs = r.other?.instances ?? []
  type Row = { key: string; slot?: string; label: string; note: string; instances: Instance[]; tone?: "ok" | "bad" | "busy" }
  let rows: Row[]
  switch (r.phase) {
    case "entering":
      rows = [
        { key: "current", label: "Current", note: "serving", instances: own },
        { key: r.activeSlot, slot: r.activeSlot, label: slotName(r.activeSlot), note: "starting", instances: theirs, tone: "busy" },
      ]
      break
    case "leaving":
      rows = [
        { key: "current", label: "New", note: "starting", instances: own, tone: "busy" },
        { key: r.activeSlot, slot: r.activeSlot, label: slotName(r.activeSlot), note: "previous", instances: theirs },
      ]
      break
    case "promoted":
      rows = [
        { key: r.activeSlot, slot: r.activeSlot, label: slotName(r.activeSlot), note: `live · rev ${r.liveRevision}`, instances: own, tone: "ok" },
        { key: other, slot: other, label: slotName(other), note: `rev ${r.previousRevision}${r.scaleDownAt ? ` · until ${clock(r.scaleDownAt)}` : ""}`, instances: theirs },
      ]
      break
    default:
      rows = [
        { key: r.activeSlot, slot: r.activeSlot, label: slotName(r.activeSlot), note: `live · rev ${r.liveRevision}`, instances: own, tone: "ok" },
        { key: other, slot: other, label: slotName(other), instances: theirs,
          note: `rev ${r.candidateRevision} · ${r.phase === "ready" ? "ready" : r.phase === "failed" ? "failing" : "starting"}`,
          tone: r.phase === "ready" ? "ok" : r.phase === "failed" ? "bad" : "busy" },
      ]
  }
  return (
    <div className="mt-2 grid gap-1.5">
      {rows.map((row) => (
        <div key={row.key} className="flex items-center gap-2 text-[11px]" aria-label={`${row.label}: ${row.note}`}>
          <span className="flex w-14 shrink-0 items-center gap-1.5 font-medium">
            <span className={cn("size-2 shrink-0 rounded-full", row.slot ? slotDot[row.slot] : "bg-muted-foreground/50")} />
            {row.label}
          </span>
          <span className="flex min-w-0 flex-1 items-center gap-1">
            {row.instances.length
              ? sortedDots(row.instances).map((d) => <InstanceDot key={d.key} state={d.state} className="size-2.5" />)
              : <InstanceDot state="idle" className="size-2.5" />}
          </span>
          <span className={cn("shrink-0 truncate", row.tone === "bad" ? "text-destructive" : row.tone === "busy" ? "text-amber-600 dark:text-amber-400" : "text-muted-foreground")}>
            {row.note}
          </span>
        </div>
      ))}
    </div>
  )
}

// rolloutLine says where a blue/green rollout is, in place of the usual status line.
function rolloutLine(app: App) {
  const r = app.rollout!
  const other = slotName(r.activeSlot === "blue" ? "green" : "blue").toLowerCase()
  switch (r.phase) {
    case "entering": return "Moving onto blue/green"
    case "leaving": return "Moving off blue/green"
    case "deploying": return `Starting revision ${r.candidateRevision} in ${other}`
    case "ready": return `Revision ${r.candidateRevision} is ready to promote`
    case "failed": return r.message || `Revision ${r.candidateRevision} isn't healthy`
    case "promoted": return "Promoted · rolling back is instant"
  }
  return ""
}

// buildLine describes a repo app's latest build: always before the app first runs, and
// afterwards only while a new build is underway.
function buildLine(app: App): string | null {
  const b = app.build
  if (!b) return null
  const sha = b.commitSha.slice(0, 7)
  if (b.status === "queued") return `Waiting to build ${sha}`
  if (b.status === "dispatched" || b.status === "running") return `Building ${sha}…`
  if (app.deployedRevision !== null) return null
  if (b.status === "failed") return b.message ? `Build failed · ${b.message}` : "Build failed"
  return `Built ${sha} · deploying…`
}

function statusLine(app: App) {
  if (app.stoppedAt && app.deployStatus !== "pending") return "Shut down"
  if (rolloutActive(app) && app.deployStatus !== "failed") return rolloutLine(app)
  if (app.deployedRevision === null) return app.fromRepo ? buildLine(app) ?? "Deploy to start its first build" : "Not deployed yet"
  if (app.deployStatus === "failed") return "Deploy failed"
  if (app.deployStatus === "pending") return "Deploying…"
  const building = buildLine(app)
  if (building) return building
  if (app.status?.message) return app.status.message
  if (app.status?.phase === "healthy") return "Running"
  return "Starting…"
}

const formatCPU = (m: number) => (m >= 1000 ? `${(m / 1000).toFixed(m >= 10000 ? 0 : 1)} cores` : `${m}m`)

function formatBytes(b: number) {
  const mib = b / 2 ** 20
  return mib >= 1024 ? `${(mib / 1024).toFixed(1)} GiB` : `${Math.round(mib)} MiB`
}

// UsageMeter shows live usage against what the app reserved. CPU can go past its request,
// since apps have no CPU limit; memory past ~90% risks the app being killed.
function UsageMeter({ label, used, of, format, warnAt }: { label: string; used: number; of: number; format: (n: number) => string; warnAt: number }) {
  const share = of > 0 ? used / of : 0
  return (
    <div className="grid gap-1" title={of > 0 ? `${format(used)} of ${format(of)} (${Math.round(share * 100)}%)` : format(used)}>
      <div className="flex items-baseline justify-between gap-1 text-[10px]">
        <span className="text-muted-foreground uppercase tracking-wide">{label}</span>
        <span className="tabular-nums">{format(used)}</span>
      </div>
      <div className="bg-muted h-1 overflow-hidden rounded-full">
        <div className={cn("h-full rounded-full transition-[width] duration-500", share >= warnAt ? "bg-destructive" : share >= warnAt * 0.8 ? "bg-amber-500" : "bg-emerald-500")}
          style={{ width: `${Math.min(share, 1) * 100}%` }} />
      </div>
    </div>
  )
}

function AppNode({ data, selected }: NodeProps<Node<AppNodeData>>) {
  const { app, changeCount = 0 } = data
  const desired = app.status?.desired ?? app.spec.instances.min
  const ready = app.status?.ready ?? 0
  const usage = app.deployedRevision !== null && ready > 0 ? app.status?.usage : null
  const changed = changeCount > 0
  const phase = app.rollout?.phase
  const rolling = app.deployedRevision !== null && (app.deployStatus === "pending" || app.status?.phase === "progressing"
    || phase === "deploying" || phase === "entering" || phase === "leaving")
  // A first build animates the card like a rollout: Deploy started it, and the app goes live when it ends.
  const busy = rolling || (app.deployedRevision === null && buildActive(app))
  return (
    <div className={cn(
      "group bg-card text-card-foreground relative w-60 rounded-xl border-2 p-3 shadow-sm transition-[box-shadow,border-color] duration-200",
      busy ? "border-blue-500/25" : changed ? "border-violet-500/70" : phase === "failed" ? "border-destructive" : phase === "ready" ? "border-amber-500" : ringColor(app), selected && "ring-ring ring-2 ring-offset-2 ring-offset-background",
    )}>
      {changed && (
        <span className="absolute -top-2.5 right-3 rounded border border-violet-500/40 bg-violet-100 px-1.5 py-px text-[10px] font-medium text-violet-700 dark:bg-violet-950 dark:text-violet-300">
          {app.deployedRevision === null ? "New" : "Edited"}
        </span>
      )}
      {busy && <span aria-hidden className="deploy-border" />}
      {/* Links come from network policies, so handles only anchor them. */}
      <Handle type="source" position={Position.Right} className="!opacity-0" isConnectable={false} />
      <Handle type="target" position={Position.Left} className="!opacity-0" isConnectable={false} />
      <Handle id="right-in" type="target" position={Position.Right} className="!opacity-0" isConnectable={false} />
      <div className="flex items-center gap-2">
        <Box className="text-muted-foreground size-4 shrink-0" />
        <span className="truncate font-medium">{app.name}</span>
        {app.rollout && (
          <span className="text-muted-foreground ml-auto flex shrink-0 items-center gap-1 rounded border px-1.5 py-px text-[10px]" title="Deployed blue/green">
            <span className={cn("size-1.5 rounded-full", slotDot.blue, app.rollout.activeSlot !== "blue" && !rolloutActive(app) && "opacity-30")} />
            <span className={cn("size-1.5 rounded-full", slotDot.green, app.rollout.activeSlot !== "green" && !rolloutActive(app) && "opacity-30")} />
            Blue/Green
          </span>
        )}
      </div>
      <p className="text-muted-foreground mt-1 truncate font-mono text-xs" title={app.source ? `${app.source.url} @ ${app.source.branch}` : app.spec.image}>
        {app.source ? <>{app.source.url.replace(/^https?:\/\//, "")} <span className="text-foreground/70">@ {app.source.branch}</span></> : app.fromRepo ? "Built from a repo" : app.spec.image}
      </p>
      {app.stoppedAt ? (
        <p className="text-muted-foreground mt-2 flex items-center gap-1.5 text-xs"><Power className="size-3.5" /> Shut down · no instances running</p>
      ) : rolloutActive(app) ? <SlotRows app={app} /> : (
        <div className="mt-2 flex items-center gap-1.5" aria-label={`${ready} of ${desired} instances ready`}>
          {replicaDots(app, rolling).map((d) => <InstanceDot key={d.key} state={d.state} className="size-2.5" />)}
        </div>
      )}
      {usage && (
        <div className="mt-2 grid grid-cols-2 gap-3">
          <UsageMeter label="CPU" used={usage.cpuMillicores} of={usage.cpuRequestedMillicores} format={formatCPU} warnAt={1.5} />
          <UsageMeter label="Memory" used={usage.memoryBytes} of={usage.memoryLimitBytes} format={formatBytes} warnAt={0.9} />
        </div>
      )}
      {changed ? (
        <p className="mt-2 flex items-center gap-1.5 text-xs text-violet-600 dark:text-violet-400">
          <CircleAlert className="size-3.5" /> {changeCount} {changeCount === 1 ? "change" : "changes"} to apply
        </p>
      ) : (
        <p className={cn("mt-2 line-clamp-2 text-xs", firstBuildFailed(app) ? "text-destructive" : "text-muted-foreground")}>{statusLine(app)}</p>
      )}
    </div>
  )
}

function URLNode({ data }: NodeProps<Node<URLNodeData>>) {
  return (
    <div className={cn("bg-card text-card-foreground hover:border-foreground/30 flex cursor-pointer items-center gap-2 rounded-full border px-3 py-1.5 text-xs shadow-sm", data.header ? "max-w-[26rem]" : "max-w-64")}>
      <Handle type="source" position={Position.Right} className="!opacity-0" isConnectable={false} />
      {data.slot ? <span className={cn("size-2 shrink-0 rounded-full", slotDot[data.slot])} /> : <Globe className="text-muted-foreground size-3.5 shrink-0" />}
      <span className={data.header ? "shrink-0" : "truncate"}>{data.url}</span>
      {data.header && <span className="text-muted-foreground shrink-0 truncate font-mono text-[10px]" title={`Requests with ${data.header}`}>+ {data.header}</span>}
    </div>
  )
}

const externalIcons = { namespace: Boxes, destination: Server, cidr: Network, selector: Tags }
const externalKinds = { namespace: "Namespace", destination: "Destination", cidr: "IP block", selector: "Selector" }

// ExternalNode stands for something outside the environment: another namespace, a named
// destination, an IP block, or a namespace selector.
// AllowContext lets an external node with blocked traffic add the rules that allow it.
const AllowContext = createContext<{ can: boolean; pending: boolean; appName: (id: string) => string; run: (node: ExternalNodeInfo, links: ExternalLink[]) => void } | null>(null)

function ExternalNode({ data }: NodeProps<Node<ExternalNodeData>>) {
  const allow = useContext(AllowContext)
  const Icon = externalIcons[data.node.kind]
  return (
    <div className="bg-muted/60 text-card-foreground flex w-56 cursor-pointer items-center gap-2 rounded-lg border border-dashed px-3 py-2 text-xs shadow-sm"
      title={data.node.detail ? `${data.node.label} (${data.node.detail})` : data.node.label}>
      <Handle type="target" position={Position.Left} className="!opacity-0" isConnectable={false} />
      <Handle type="source" position={Position.Right} className="!opacity-0" isConnectable={false} />
      <Handle id="left-out" type="source" position={Position.Left} className="!opacity-0" isConnectable={false} />
      <Icon className="text-muted-foreground size-4 shrink-0" />
      <div className="grid min-w-0">
        <span className="text-muted-foreground text-[10px] uppercase tracking-wide">{externalKinds[data.node.kind]}</span>
        <span className="truncate font-mono">{data.node.label}</span>
        {data.node.detail && <span className="text-muted-foreground truncate">{data.node.detail}</span>}
      </div>
      {allow?.can && data.blocked.length > 0 && (
        <Button size="sm" variant="outline" className="nodrag ml-auto h-7 shrink-0 border-amber-500/50 px-2 text-xs"
          disabled={allow.pending} onClick={(e) => { e.stopPropagation(); allow.run(data.node, data.blocked) }}
          title={`Add a rule to ${[...new Set(data.blocked.map((l) => allow.appName(l.app)))].join(", ")} so this traffic is allowed`}>
          Allow
        </Button>
      )}
    </div>
  )
}

const nodeTypes = { app: AppNode, url: URLNode, external: ExternalNode }

const slotStroke: Record<string, string> = { blue: "#3b82f6", green: "#10b981" }

// trafficEdge styles a public route's edge by the slot its traffic reaches.
function trafficEdge(slot: string | undefined, label: string, preview = false): Partial<Edge> {
  const color = slot ? slotStroke[slot] : "#a1a1aa"
  return {
    label, style: { stroke: color, strokeWidth: 1.5, ...(preview ? { strokeDasharray: "5 4" } : {}) },
    labelStyle: { fontSize: 10, fill: color, fontWeight: 500 },
    labelBgStyle: { fill: "var(--card)" }, labelBgPadding: [4, 2] as [number, number], labelBgBorderRadius: 4,
  }
}

type Preview = { url: string; header?: string }

// slotTraffic is where a blue/green app's public traffic goes: the live slot for its
// routes and, while a new revision waits for promotion, the preview that reaches it.
function slotTraffic(app: App): { live: { slot?: string; label: string }; preview?: Preview[] & { slot: string; label: string } } | null {
  const r = app.rollout
  if (!r) return null
  const other = r.activeSlot === "blue" ? "green" : "blue"
  if (r.phase === "entering") return { live: { label: `current + ${slotName(r.activeSlot).toLowerCase()}` } }
  if (r.phase === "leaving") return { live: { label: `new + ${slotName(r.activeSlot).toLowerCase()}` } }
  const live = { slot: r.activeSlot, label: `${slotName(r.activeSlot).toLowerCase()} · live` }
  const waiting = r.phase === "deploying" || r.phase === "ready" || r.phase === "failed"
  const p = app.spec.deploy?.blueGreen?.preview
  if (!waiting || !p || !p.mode || p.mode === "none" || !app.spec.routes.length) return { live }
  const list: Preview[] = p.mode === "header"
    ? app.spec.routes.map((route) => ({ url: routeURL(route), header: `${p.headerName || defaultPreviewHeader}: ${p.headerValue ?? defaultPreviewValue}` }))
    : app.spec.routes.map((route) => ({ url: routeURL({ ...route, host: previewHost(route.host, p.suffix || defaultPreviewSuffix) }) }))
  return { live, preview: Object.assign(list, { slot: other, label: `${slotName(other).toLowerCase()} · preview` }) }
}

function layoutFor(apps: App[], links: PolicyLink[], external: External, positions: Positions, changeCounts: Record<string, number> = {}) {
  const nodes: Node[] = []
  const edges: Edge[] = []
  apps.forEach((app, i) => {
    const saved = positions[app.id]
    const pos = saved ?? { x: 360 + (i % 3) * 300, y: 80 + Math.floor(i / 3) * 200 }
    nodes.push({ id: app.id, type: "app", position: pos, data: { app, changeCount: changeCounts[app.id] ?? 0 } })
    const traffic = slotTraffic(app)
    app.spec.routes.forEach((route, j) => {
      const url = routeURL(route)
      const id = `url:${url}`
      nodes.push({ id, type: "url", position: positions[id] ?? { x: pos.x - (traffic ? 360 : 300), y: pos.y + j * (traffic ? 64 : 44) },
        data: { url, slot: traffic?.live.slot, appId: app.id }, selectable: false })
      edges.push({ id: `${id}->${app.id}`, source: id, target: app.id, animated: app.deployStatus === "pending", selectable: false, deletable: false,
        ...(traffic && trafficEdge(traffic.live.slot, traffic.live.label)) })
    })
    // While a new revision waits for promotion, its public preview gets its own node.
    traffic?.preview?.forEach((p, k) => {
      const id = `preview:${app.id}:${p.url}`
      const j = app.spec.routes.length + k
      nodes.push({ id, type: "url", position: positions[id] ?? { x: pos.x - (p.header ? 480 : 360), y: pos.y + j * 64 + 16 },
        data: { url: p.url, header: p.header, slot: traffic.preview!.slot, appId: app.id }, selectable: false })
      edges.push({ id: `${id}->${app.id}`, source: id, target: app.id, animated: true, selectable: false, deletable: false,
        ...trafficEdge(traffic.preview!.slot, traffic.preview!.label, true) })
    })
  })
  const names = new Map(apps.map((a) => [a.id, a.name]))
  links.forEach((l) => {
    const from = names.get(l.from) ?? "?", to = names.get(l.to) ?? "?"
    const state = l.state || l.liveState
    const pending = l.state !== l.liveState
    const removing = l.state === "" && l.liveState !== ""
    const partial = state !== "open"
    const color = removing ? "var(--destructive)" : partial ? "#f59e0b" : pending ? "#8b5cf6" : "#10b981"
    const why = state === "ingress-only" ? `${from}'s egress rules block it` : state === "egress-only" ? `${to}'s ingress rules don't allow it` : ""
    edges.push({
      id: `link:${l.from}->${l.to}`, data: { link: l }, interactionWidth: 16, source: l.from, target: l.to, animated: pending && !removing,
      selectable: false, deletable: false, focusable: false,
      markerEnd: { type: MarkerType.ArrowClosed, color },
      style: policyEdge(color, 2),
      label: removing ? "closing on deploy" : partial ? "blocked" : undefined,
      labelStyle: { fontSize: 10 },
      ariaLabel: removing ? `${from} to ${to} closes on the next deploy`
        : partial ? `${from} to ${to} is blocked: ${why}`
        : `${from} can reach ${to}${pending ? " after the next deploy" : ""}`,
    })
  })
  // Things outside the environment sit in columns: what only calls in on the left, past
  // the public URLs, and everything the apps call out to on the right.
  // Destinations and IP blocks are where apps go out to, so they always sit on the right.
  const inboundOnly = new Set(external.nodes
    .filter((n) => n.kind === "namespace" || n.kind === "selector")
    .map((n) => n.id).filter((id) => external.links.every((l) => l.node !== id || l.direction === "in")))
  const appX = new Map(nodes.filter((n) => n.type === "app").map((n) => [n.id, n.position.x]))
  const xs = nodes.map((n) => n.position.x), ys = nodes.map((n) => n.position.y)
  const minX = xs.length ? Math.min(...xs) : 0, maxX = xs.length ? Math.max(...xs) : 0, top = ys.length ? Math.min(...ys) : 80
  let left = 0, right = 0
  external.nodes.forEach((n) => {
    const id = `ext:${n.id}`
    const fallback = inboundOnly.has(n.id) ? { x: minX - 320, y: top + left++ * 90 } : { x: maxX + 400, y: top + right++ * 90 }
    nodes.push({ id, type: "external", position: positions[id] ?? fallback, data: { node: n, blocked: external.links.filter((l) => l.node === n.id && l.state === "blocked") }, selectable: false })
  })
  const extX = new Map(nodes.filter((n) => n.type === "external").map((n) => [n.id, n.position.x]))
  const labels = new Map(external.nodes.map((n) => [n.id, n.label]))
  external.links.forEach((l) => {
    const app = names.get(l.app) ?? "?", other = labels.get(l.node) ?? "?"
    const ext = `ext:${l.node}`
    const state = l.state || l.liveState
    const pending = l.state !== l.liveState
    const removing = l.state === "" && l.liveState !== ""
    const blocked = state === "blocked"
    const color = removing ? "var(--destructive)" : blocked ? "#f59e0b" : pending ? "#8b5cf6" : "#10b981"
    const [from, to] = l.direction === "in" ? [other, app] : [app, other]
    const theirs = l.theirs?.length ? ` Allowed on their side by ${l.theirs.join(", ")}.` : ""
    edges.push({
      id: `ext:${l.node}:${l.app}:${l.direction}`, data: { ext: l }, interactionWidth: 16,
      source: l.direction === "in" ? ext : l.app, target: l.direction === "in" ? l.app : ext,
      // Traffic from a node on the right comes in on the app's right side, so arrows never loop around.
      ...(l.direction === "in" && (extX.get(ext) ?? 0) > (appX.get(l.app) ?? 0) ? { sourceHandle: "left-out", targetHandle: "right-in" } : {}),
      animated: pending && !removing, selectable: false, deletable: false, focusable: false,
      markerEnd: { type: MarkerType.ArrowClosed, color },
      style: policyEdge(color, 1.5),
      label: removing ? "closing on deploy" : blocked ? "blocked" : !l.ours && l.theirs?.length ? "their policy" : undefined,
      labelStyle: { fontSize: 10 },
      ariaLabel: (removing ? `${from} to ${to} closes on the next deploy.`
        : blocked ? `${from} to ${to} is blocked: ${l.direction === "in" ? `${app}'s ingress rules don't allow it` : `${app}'s egress rules don't allow it`}.`
        : `${from} can reach ${to}${pending ? " after the next deploy" : ""}.`) + theirs,
    })
  })
  return { nodes, edges }
}

// Edges that come from network policies are dotted, so they read differently from the
// solid lines of public routes. Color carries their state.
const policyEdge = (color: string, width: number) => ({ stroke: color, strokeWidth: width, strokeDasharray: "1 5", strokeLinecap: "round" as const })

const noExternal: External = { nodes: [], links: [] }

const refPattern = /\$\{\{/

// referencesFor lists what an app can reference: other apps' plain variables (not ones
// that are references themselves) and secret names.
function referencesFor(apps: App[], secretNames: Record<string, string[]>, self: string): string[] {
  const out: string[] = []
  for (const a of apps) {
    if (a.id === self) continue
    for (const [k, v] of Object.entries(a.spec.variables)) if (!refPattern.test(v)) out.push(`${a.name}.${k}`)
    for (const k of secretNames[a.id] ?? []) out.push(`${a.name}.${k}`)
  }
  return out.sort()
}

function useApps(projectId: string, envId: string | undefined) {
  return useQuery({
    queryKey: ["apps", envId],
    enabled: !!envId,
    queryFn: () => api.get<{ apps: App[]; repoApps: string[]; repoSources?: Record<string, { url: string; branch: string; dockerfile: string }>; builds?: Record<string, LatestBuild>; secretNames?: Record<string, string[]>; links: PolicyLink[]; external?: External; positions: Positions }>(`/projects/${projectId}/environments/${envId}/apps`)
      .then((r) => ({ ...r, apps: r.apps.map((a) => ({ ...a, fromRepo: r.repoApps.includes(a.id), source: r.repoSources?.[a.id], build: r.builds?.[a.id] })) })),
    refetchInterval: 15_000, // A safety net; live events do the real work.
  })
}

// Refreshes as soon as the backend reports a change, at most a few times a second.
function useLiveEvents(projectId: string, envId: string) {
  const queryClient = useQueryClient()
  useEffect(() => {
    const source = new EventSource(`/api/v1/projects/${projectId}/environments/${envId}/events`)
    let timer: number | undefined
    source.onmessage = () => {
      window.clearTimeout(timer)
      timer = window.setTimeout(() => {
        void queryClient.invalidateQueries({ queryKey: ["apps", envId] })
        void queryClient.invalidateQueries({ queryKey: activityKey(projectId) })
      }, 150)
    }
    return () => {
      window.clearTimeout(timer)
      source.close()
    }
  }, [projectId, envId, queryClient])
}

type Requests = { requests: DeployRequest[]; requested: boolean; requireApproval: boolean; allowSelfApproval: boolean }

// useRequests also follows the app list, since an edit changes whether the changes are
// already waiting for approval.
function useRequests(base: string | undefined, appsUpdatedAt: number) {
  return useQuery({
    queryKey: ["requests", base, appsUpdatedAt], enabled: !!base, refetchInterval: 5000,
    queryFn: () => api.get<Requests>(`${base}/requests`),
    placeholderData: (prev) => prev,
  })
}

function Canvas({ me, projectId, env, onCreate, selectedId, setSelectedId }: {
  me: Me; projectId: string; env: Environment; onCreate: (step?: CreateStep) => void
  selectedId: string | null; setSelectedId: (id: string | null) => void
}) {
  const queryClient = useQueryClient()
  const base = `/projects/${projectId}/environments/${env.id}`
  const { fitView, getNodes, screenToFlowPosition } = useReactFlow()
  const data = useApps(projectId, env.id)
  // Apps deleted in the last days, which can still be restored.
  const deleted = useQuery({
    queryKey: ["deleted-apps", env.id],
    queryFn: () => api.get<{ apps: { appId: string; name: string; deletedAt: string; deletedByEmail: string | null }[] }>(`${base}/deleted-apps`).then((r) => r.apps),
  })
  const [inspectorTab, setInspectorTab] = useState<string | undefined>(undefined)
  const [policyFocus, setPolicyFocus] = useState<PolicyFocus | undefined>(undefined)
  const openTab = useRef<string | undefined>(undefined) // The tab a click asked for, kept across the switch
  useEffect(() => { setInspectorTab(openTab.current); openTab.current = undefined }, [selectedId])
  // focusPolicy opens an app's Network policies tab at the rules behind a link or node.
  const focusPolicy = (appId: string, direction: "ingress" | "egress", target: FocusTarget) => {
    if (appId === selectedId) setInspectorTab("policies")
    else openTab.current = "policies"
    setSelectedId(appId)
    setPolicyFocus({ direction, target, nonce: Date.now() })
  }
  const focusExternal = (nodeId: string, link?: ExternalLink) => {
    const ext = data.data?.external
    const node = ext?.nodes.find((n) => n.id === nodeId)
    const l = link ?? ext?.links.find((x) => x.node === nodeId && x.state === "blocked") ?? ext?.links.find((x) => x.node === nodeId)
    if (!node || !l) return
    const target: FocusTarget = node.kind === "namespace" && node.environment ? { kind: "workload", envId: node.environment }
      : node.kind === "namespace" ? { kind: "namespace", name: node.detail ?? node.label }
      : node.kind === "destination" ? { kind: "destination", id: nodeId.replace(/^dest:/, "") }
      : node.kind === "cidr" ? { kind: "cidr", cidr: node.label }
      : { kind: "selector", label: node.label }
    focusPolicy(l.app, l.direction === "in" ? "ingress" : "egress", target)
  }
  // Nodes and edges that only another namespace's policy explains open its details, since
  // there's nothing of ours to edit and its project may be out of reach.
  const [foreignNode, setForeignNode] = useState<ExternalNodeInfo | null>(null)
  const isForeign = (nodeId: string, link?: ExternalLink) => {
    const ext = data.data?.external
    if (ext?.nodes.find((n) => n.id === nodeId)?.kind !== "namespace") return false
    if (link) return !link.ours && !!link.theirs?.length
    return !!ext.links.some((l) => l.node === nodeId && l.theirs?.length)
  }
  const openExternal = (nodeId: string, link?: ExternalLink) => {
    if (isForeign(nodeId, link)) setForeignNode(data.data?.external?.nodes.find((n) => n.id === nodeId) ?? null)
    else focusExternal(nodeId, link)
  }
  const focusLink = (l: PolicyLink) => {
    const apps = data.data?.apps ?? []
    const from = apps.find((a) => a.id === l.from), to = apps.find((a) => a.id === l.to)
    if (!from || !to) return
    // The target's ingress rule makes the link, unless only the caller's egress names it.
    const state = l.state || l.liveState
    if (state === "egress-only") focusPolicy(from.id, "egress", { kind: "app", name: to.name, envId: env.id })
    else focusPolicy(to.id, "ingress", { kind: "app", name: from.name, envId: env.id })
  }
  useLiveEvents(projectId, env.id)
  const canWrite = can(me, "app:write", projectId)
  const [nodes, setNodes, onNodesChange] = useNodesState<Node>([])
  const [edges, setEdges, onEdgesChange] = useEdgesState<Edge>([])
  const selectedRef = useRef(selectedId)
  useEffect(() => { selectedRef.current = selectedId }, [selectedId])
  const pane = useRef<HTMLDivElement>(null)
  const dragged = useRef<Positions>({})
  const fitted = useRef(false)
  const shown = useRef<Set<string> | null>(null) // The apps on the canvas, once it has loaded
  const dark = document.documentElement.classList.contains("dark")

  const changes = useChanges(base, data.dataUpdatedAt)
  const layout = useMemo(
    () => layoutFor(data.data?.apps ?? [], data.data?.links ?? [], data.data?.external ?? noExternal, data.data?.positions ?? {}, countChanges(changes.data).byApp),
    [data.data, changes.data],
  )

  // Saving refetches the apps, so edges pick the handles that suit where nodes now are.
  const { mutate: saveLayout } = useMutation({
    mutationFn: (positions: Positions) => api.put(`${base}/layout`, { positions }),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["apps", env.id] }),
  })
  const persist = useCallback((positions: Positions) => {
    dragged.current = positions
    if (canWrite) saveLayout(positions)
  }, [canWrite, saveLayout])

  // visibleArea is the part of the canvas people can see, in canvas coordinates, leaving
  // out what an open app panel covers.
  const visibleArea = useCallback((): Rect | null => {
    const box = pane.current?.getBoundingClientRect()
    if (!box?.width || !box.height) return null
    let right = box.right
    if (selectedRef.current && window.innerWidth >= 768) {
      const panel = Math.max(window.innerWidth * 0.6, 576) // As wide as the app inspector
      if (window.innerWidth - panel - box.left > 240) right = Math.min(right, window.innerWidth - panel)
    }
    const a = screenToFlowPosition({ x: box.left, y: box.top }), b = screenToFlowPosition({ x: right, y: box.bottom })
    return { x: a.x, y: a.y, width: b.x - a.x, height: b.y - a.y }
  }, [screenToFlowPosition])

  // Refresh node contents from the server without moving anything someone just dragged.
  useEffect(() => {
    const byId = new Map(getNodes().map((n) => [n.id, n]))
    let next = layout.nodes.map((n) => {
      const old = byId.get(n.id)
      return old ? { ...old, data: n.data } : { ...n, position: dragged.current[n.id] ?? n.position }
    })
    const loaded = data.data
    if (loaded) {
      const ids = loaded.apps.map((a) => a.id)
      const before = shown.current
      shown.current = new Set(ids)
      // An app that shows up after the canvas loaded (created, duplicated, restored) lands
      // in the middle of what people are looking at, clear of other nodes, unless it already
      // has a place they can see.
      const area = before && visibleArea()
      const fresh = area ? ids.filter((id) => {
        const node = next.find((n) => n.id === id)
        return !before!.has(id) && node && (!loaded.positions[id] || !intersects(rectOf(node), area))
      }) : []
      if (area && fresh.length) {
        next = placeNear(next, fresh, area)
        setNodes(next)
        persist({ ...dragged.current, ...positionsOf(next) })
        return
      }
    }
    setNodes(next)
  }, [layout, data.data, getNodes, setNodes, visibleArea, persist])

  useEffect(() => {
    setEdges((current) => {
      const selected = new Set(current.filter((e) => e.selected).map((e) => e.id))
      return layout.edges.map((e) => ({ ...e, selected: selected.has(e.id) }))
    })
  }, [layout, setEdges])

  useEffect(() => {
    if (!fitted.current && layout.nodes.length > 0) {
      fitted.current = true
      requestAnimationFrame(() => fitView({ padding: 0.2, maxZoom: 1 }))
    }
  }, [layout, fitView])

  // Moves on the canvas (drags, auto layout) can be undone and redone. Each entry is where
  // every node was before or after one move.
  const history = useRef<{ past: Positions[]; future: Positions[] }>({ past: [], future: [] })
  const [canTravel, setCanTravel] = useState({ undo: false, redo: false })
  const setHistory = useCallback((h: { past: Positions[]; future: Positions[] }) => {
    history.current = h
    setCanTravel({ undo: h.past.length > 0, redo: h.future.length > 0 })
  }, [])
  const remember = useCallback((before: Positions) => setHistory({ past: [...history.current.past.slice(-49), before], future: [] }), [setHistory])

  // moveTo glides nodes to new positions, then saves them.
  const frame = useRef(0)
  const saveTimer = useRef<number | undefined>(undefined)
  useEffect(() => () => { cancelAnimationFrame(frame.current); window.clearTimeout(saveTimer.current) }, [])
  const moveTo = useCallback((target: Positions, done?: () => void) => {
    cancelAnimationFrame(frame.current)
    window.clearTimeout(saveTimer.current)
    const from = positionsOf(getNodes())
    const final = Object.fromEntries(Object.entries(from).map(([id, p]) => [id, target[id] ?? p]))
    const duration = window.matchMedia("(prefers-reduced-motion: reduce)").matches ? 0 : 320
    const start = performance.now()
    const tick = (now: number) => {
      const k = duration ? Math.min((now - start) / duration, 1) : 1
      const e = 1 - (1 - k) ** 3
      setNodes((ns) => ns.map((n) => {
        const a = from[n.id], b = target[n.id]
        return a && b ? { ...n, position: { x: a.x + (b.x - a.x) * e, y: a.y + (b.y - a.y) * e } } : n
      }))
      if (k < 1) frame.current = requestAnimationFrame(tick)
      else {
        persist({ ...dragged.current, ...final })
        done?.()
      }
    }
    frame.current = requestAnimationFrame(tick)
  }, [getNodes, persist, setNodes])

  const travel = useCallback((to: "undo" | "redo") => {
    const { past, future } = history.current
    const target = (to === "undo" ? past : future).at(-1)
    if (!target) return
    const now = positionsOf(getNodes())
    setHistory(to === "undo"
      ? { past: past.slice(0, -1), future: [...future, now] }
      : { past: [...past, now], future: future.slice(0, -1) })
    moveTo(target)
  }, [getNodes, moveTo, setHistory])

  const arrange = () => {
    const current = getNodes()
    if (!current.length) return
    const target = autoLayout(current, edges)
    const show = () => requestAnimationFrame(() => fitView({ padding: 0.2, maxZoom: 1, duration: 400 }))
    if (current.every((n) => !target[n.id] || (Math.abs(target[n.id].x - n.position.x) < 1 && Math.abs(target[n.id].y - n.position.y) < 1))) {
      show() // Already tidy
      return
    }
    remember(positionsOf(current))
    moveTo(target, show)
  }

  useEffect(() => {
    function onKey(e: KeyboardEvent) {
      if (!(e.metaKey || e.ctrlKey) || e.altKey) return
      const key = e.key.toLowerCase()
      const redo = key === "y" || (key === "z" && e.shiftKey)
      if (key !== "z" && !redo) return
      // Text fields and dialogs keep their own undo.
      if ((e.target as HTMLElement).closest("input, textarea, select, [contenteditable=true], [role=dialog]")) return
      e.preventDefault()
      travel(redo ? "redo" : "undo")
    }
    window.addEventListener("keydown", onKey)
    return () => window.removeEventListener("keydown", onKey)
  }, [travel])

  const dragStart = useRef<Positions | null>(null)
  const onNodeDragStart = useCallback(() => { dragStart.current = positionsOf(getNodes()) }, [getNodes])
  const onNodeDragStop = useCallback(() => {
    const before = dragStart.current
    dragStart.current = null
    const moved = before && getNodes().some((n) => before[n.id] && (before[n.id].x !== n.position.x || before[n.id].y !== n.position.y))
    if (moved) remember(before)
    window.clearTimeout(saveTimer.current)
    saveTimer.current = window.setTimeout(() => persist(positionsOf(getNodes())), 800)
  }, [getNodes, persist, remember])

  // Allow adds, to each app whose rules block the traffic, a rule for the other namespace.
  // It saves like any other edit and goes live with Apply.
  const allowTraffic = useMutation({
    mutationFn: async ({ node, links }: { node: ExternalNodeInfo; links: ExternalLink[] }) => {
      if (node.kind !== "namespace") throw new Error("Only traffic with another namespace can be allowed from here")
      // An aduana environment is named by project and environment; other namespaces by label.
      const peer: Peer = node.environment ? { kind: "workload", environment: node.environment, app: "*", ports: [] }
        : { kind: "selector", namespaceSelector: { matchLabels: { "kubernetes.io/metadata.name": node.detail ?? node.label } }, podSelector: {}, ports: [] }
      const byApp = new Map<string, ExternalLink[]>()
      links.forEach((l) => byApp.set(l.app, [...(byApp.get(l.app) ?? []), l]))
      for (const [appId, ls] of byApp) {
        const app = data.data?.apps.find((a) => a.id === appId)
        if (!app) continue
        const net: NetworkSpec = { ingress: [], egressRestricted: false, egress: [], ...app.spec.network }
        if (ls.some((l) => l.direction === "in")) net.ingress = [...net.ingress, { peers: [peer] }]
        if (ls.some((l) => l.direction === "out")) net.egress = [...net.egress, { peers: [peer] }]
        await api.put(`${base}/apps/${appId}/network`, net)
      }
    },
    onSuccess: (_, { node }) => { toast.success(`Allowed ${node.label}. Apply to deploy it.`); return queryClient.invalidateQueries({ queryKey: ["apps", env.id] }) },
    onError: (e) => toast.error(e.message),
  })
  const allowCtx = {
    can: can(me, "app:network_policies", projectId),
    pending: allowTraffic.isPending,
    appName: (id: string) => data.data?.apps.find((a) => a.id === id)?.name ?? "the app",
    run: (node: ExternalNodeInfo, links: ExternalLink[]) => allowTraffic.mutate({ node, links }),
  }

  const [menuAt, setMenuAt] = useState<{ x: number; y: number } | null>(null)
  // The menu a right click on an app opens, and what its items lead to.
  const [appMenu, setAppMenu] = useState<{ x: number; y: number; appId: string } | null>(null)
  const [logsFor, setLogsFor] = useState<string | null>(null) // An app whose logs open once its panel is up
  const [duplicating, setDuplicating] = useState<App | null>(null)
  const [deleting, setDeleting] = useState<App | null>(null)
  const [stopping, setStopping] = useState<App | null>(null)
  const clearLogsFor = useCallback(() => setLogsFor(null), [])
  const [networkingFocus, setNetworkingFocus] = useState<{ id: string; nonce: number } | undefined>()
  const openApp = (appId: string, tab: string) => {
    if (appId === selectedId) setInspectorTab(tab)
    else openTab.current = tab
    setSelectedId(appId)
  }

  if (data.isError) return <div className="p-6"><ErrorNotice error={data.error} /></div>
  const apps = data.data?.apps ?? []
  const selected = apps.find((a) => a.id === selectedId) ?? null
  const canLogs = can(me, "app:logs", projectId)
  const canDelete = can(me, "app:delete", projectId)
  const canDeploy = can(me, "app:deploy", projectId)
  const start = async (a: App) => {
    try {
      await api.post(`${base}/apps/${a.id}/start`)
      toast.success(`Starting ${a.name}`)
      await refresh()
    } catch (e) {
      toast.error((e as Error).message)
    }
  }
  const menuApp = apps.find((a) => a.id === appMenu?.appId) ?? null
  const refresh = () => queryClient.invalidateQueries({ queryKey: ["apps", env.id] })

  return (
    <div ref={pane} className="relative min-h-0 flex-1">
      <DropdownMenu open={menuAt !== null} onOpenChange={(v) => !v && setMenuAt(null)} modal={false}>
        <DropdownMenuTrigger asChild>
          <span aria-hidden className="pointer-events-none absolute size-0" style={{ left: menuAt?.x ?? 0, top: menuAt?.y ?? 0 }} />
        </DropdownMenuTrigger>
        <DropdownMenuContent align="start" className="w-52">
          <DropdownMenuLabel className="text-muted-foreground text-xs font-normal">New app</DropdownMenuLabel>
          <DropdownMenuItem onSelect={() => onCreate("repo")}><GitBranch /> From a repo</DropdownMenuItem>
          <DropdownMenuItem onSelect={() => onCreate("image")}><Package /> From an image</DropdownMenuItem>
          <DropdownMenuItem disabled><LayoutTemplate /> From a template <span className="ml-auto text-[10px]">Soon</span></DropdownMenuItem>
          {canDelete && (deleted.data?.length ?? 0) > 0 && (
            <>
              <DropdownMenuSeparator />
              <DropdownMenuLabel className="text-muted-foreground text-xs font-normal">Recently deleted</DropdownMenuLabel>
              {deleted.data!.slice(0, 5).map((d) => (
                <DropdownMenuItem key={d.appId} title={`Deleted ${new Date(d.deletedAt).toLocaleString()}${d.deletedByEmail ? ` by ${d.deletedByEmail}` : ""}`}
                  onSelect={() => void restoreApp(base, { id: d.appId, name: d.name }, () => { void refresh(); void deleted.refetch() })}>
                  <Undo2 /> <span className="truncate">Restore {d.name}</span>
                </DropdownMenuItem>
              ))}
            </>
          )}
        </DropdownMenuContent>
      </DropdownMenu>
      <DropdownMenu open={menuApp !== null} onOpenChange={(v) => !v && setAppMenu(null)} modal={false}>
        <DropdownMenuTrigger asChild>
          <span aria-hidden className="pointer-events-none absolute size-0" style={{ left: appMenu?.x ?? 0, top: appMenu?.y ?? 0 }} />
        </DropdownMenuTrigger>
        {menuApp && (
          <DropdownMenuContent align="start" className="w-52">
            <DropdownMenuLabel className="text-muted-foreground truncate text-xs font-normal">{menuApp.name}</DropdownMenuLabel>
            <DropdownMenuItem disabled={!canLogs || menuApp.deployedRevision === null}
              onSelect={() => { openApp(menuApp.id, "deploys"); setLogsFor(menuApp.id) }}>
              <ScrollText /> View logs
            </DropdownMenuItem>
            <DropdownMenuItem onSelect={() => openApp(menuApp.id, "settings")}><Settings2 /> View settings</DropdownMenuItem>
            <DropdownMenuItem onSelect={() => openApp(menuApp.id, "variables")}><Braces /> View variables</DropdownMenuItem>
            <DropdownMenuItem onSelect={() => openApp(menuApp.id, "policies")}><Network /> View network policies</DropdownMenuItem>
            <DropdownMenuSeparator />
            <DropdownMenuItem disabled={!canWrite} onSelect={() => setDuplicating(menuApp)}><Copy /> Duplicate</DropdownMenuItem>
            <DropdownMenuSeparator />
            {menuApp.stoppedAt ? (
              <DropdownMenuItem disabled={!canDeploy} onSelect={() => void start(menuApp)}><Power /> Start</DropdownMenuItem>
            ) : (
              <DropdownMenuItem disabled={!canDeploy || menuApp.deployedRevision === null} onSelect={() => setStopping(menuApp)}><Power /> Shutdown</DropdownMenuItem>
            )}
            <DropdownMenuItem variant="destructive" disabled={!canDelete} onSelect={() => setDeleting(menuApp)}><Trash2 /> Delete service</DropdownMenuItem>
          </DropdownMenuContent>
        )}
      </DropdownMenu>
      <DuplicateDialog app={duplicating} base={base} onClose={() => setDuplicating(null)}
        onDone={(created) => { void refresh(); setSelectedId(created.id) }} />
      <ConfirmDialog open={stopping !== null} onOpenChange={(v) => !v && setStopping(null)}
        title={`Shut down ${stopping?.name ?? "app"}?`}
        description="Every instance stops, so it can't serve requests or run jobs until you start it again. Its settings stay as they are."
        confirmLabel="Shut down"
        onConfirm={async () => {
          if (!stopping) return
          await api.post(`${base}/apps/${stopping.id}/stop`)
          toast.success(`Shutting down ${stopping.name}`)
          await refresh()
        }} />
      <DeleteAppDialog app={deleting} envBase={base} open={deleting !== null} onOpenChange={(v) => !v && setDeleting(null)}
        onDeleted={() => { if (deleting && selectedId === deleting.id) setSelectedId(null); void refresh(); void deleted.refetch() }}
        onRestored={() => { void refresh(); void deleted.refetch() }} />
      <AllowContext.Provider value={allowCtx}>
      <ReactFlow
        nodes={nodes} edges={edges} nodeTypes={nodeTypes} onNodesChange={onNodesChange} onEdgesChange={onEdgesChange}
        onNodeDragStart={onNodeDragStart} onNodeDragStop={onNodeDragStop} onNodeClick={(_, n) => {
          if (n.type === "app") setSelectedId(n.id)
          else if (n.type === "url") {
            // A domain opens its app's Networking settings, where routes are edited.
            const appId = (n.data as URLNodeData).appId
            openApp(appId, "settings")
            setNetworkingFocus({ id: "networking", nonce: Date.now() })
          }
          else if (n.type === "external") openExternal(n.id.replace(/^ext:/, ""))
        }}
        onEdgeClick={(_, e) => {
          const d = e.data as { link?: PolicyLink; ext?: ExternalLink } | undefined
          if (d?.link) focusLink(d.link)
          else if (d?.ext) openExternal(d.ext.node, d.ext)
        }}
        onNodeContextMenu={(e, n) => {
          if (n.type !== "app") return
          e.preventDefault()
          const box = (e.currentTarget as HTMLElement).closest(".react-flow")?.getBoundingClientRect()
          setMenuAt(null)
          setAppMenu({ x: e.clientX - (box?.left ?? 0), y: e.clientY - (box?.top ?? 0), appId: n.id })
        }}
        onPaneContextMenu={(e) => {
          if (!canWrite) return
          e.preventDefault()
          const box = (e.currentTarget as HTMLElement).closest(".react-flow")?.getBoundingClientRect()
          setMenuAt({ x: e.clientX - (box?.left ?? 0), y: e.clientY - (box?.top ?? 0) })
        }}
        onPaneClick={() => setSelectedId(null)} nodesConnectable={false} edgesFocusable={false} zoomOnDoubleClick={false}
        deleteKeyCode={canWrite ? ["Backspace", "Delete"] : null}
        onDoubleClick={(e) => { if (canWrite && (e.target as HTMLElement).classList.contains("react-flow__pane")) onCreate() }}
        colorMode={dark ? "dark" : "light"} proOptions={{ hideAttribution: true }} minZoom={0.3} maxZoom={1.5}
        aria-label="Apps in this environment"
      >
        <Background gap={24} />
        <Controls showInteractive={false}>
          {apps.length > 0 && (
            <>
              <ControlButton onClick={() => travel("undo")} disabled={!canTravel.undo} title={`Undo (${modKey}Z)`} aria-label="Undo"><Undo2 style={controlIcon} /></ControlButton>
              <ControlButton onClick={() => travel("redo")} disabled={!canTravel.redo} title={`Redo (${modKey}⇧Z)`} aria-label="Redo"><Redo2 style={controlIcon} /></ControlButton>
              <ControlButton onClick={arrange} title="Auto layout: arrange apps and links so traffic reads left to right" aria-label="Auto layout"><WandSparkles style={controlIcon} /></ControlButton>
            </>
          )}
        </Controls>
        {apps.length > 6 && <MiniMap pannable zoomable />}
      </ReactFlow>
      </AllowContext.Provider>
      <ForeignPolicyDialog node={foreignNode} external={data.data?.external ?? noExternal} appName={allowCtx.appName} canAllow={allowCtx.can}
        onAllow={allowCtx.run} onShowRule={(l) => { setForeignNode(null); focusExternal(l.node, l) }} onClose={() => setForeignNode(null)} />
      {data.isSuccess && apps.length === 0 && (
        <div className="pointer-events-none absolute inset-0 flex items-center justify-center p-4">
          <div className="bg-background/80 pointer-events-auto w-full max-w-md rounded-xl backdrop-blur">
            <EmptyState
              title="Nothing running here yet"
              body={canWrite ? "Add your first app. You can also double-click anywhere on the canvas." : "Apps will appear here once your team adds them."}
              action={canWrite ? <Button onClick={() => onCreate()}><Plus /> New app</Button> : undefined}
            />
          </div>
        </div>
      )}
      {selected && (
        <AppInspector
          key={selected.id}
          me={me} projectId={projectId} env={env} app={selected}
          appNames={apps.map((a) => a.name)}
          references={referencesFor(data.data?.apps ?? [], data.data?.secretNames ?? {}, selected.id)}
          tab={inspectorTab} onTabChange={setInspectorTab} policyFocus={policyFocus}
          openLogs={logsFor === selected.id} onLogsOpened={clearLogsFor} focusSection={networkingFocus}
          onClose={() => setSelectedId(null)}
          onChanged={() => queryClient.invalidateQueries({ queryKey: ["apps", env.id] })}
        />
      )}
    </div>
  )
}

const positionsOf = (nodes: Node[]): Positions => Object.fromEntries(nodes.map((n) => [n.id, n.position]))

const modKey = typeof navigator !== "undefined" && /Mac|iPhone|iPad/.test(navigator.platform) ? "⌘" : "Ctrl+"

// Lucide icons are drawn with strokes, which React Flow's control buttons would fill in.
const controlIcon = { fill: "none", maxWidth: 14, maxHeight: 14 }

// DuplicateDialog names the copy of an app. Routes and secrets stay with the original.
function DuplicateDialog({ app, base, onClose, onDone }: { app: App | null; base: string; onClose: () => void; onDone: (created: { id: string }) => void }) {
  const [name, setName] = useState("")
  useEffect(() => { if (app) setName(`${app.name}-copy`.slice(0, 40)) }, [app])
  const run = useMutation({
    mutationFn: () => api.post<{ id: string }>(`${base}/apps/${app!.id}/duplicate`, { name: name.trim() }),
    onSuccess: (created) => { toast.success(`Created ${name.trim()}. Apply to deploy it.`); onClose(); onDone(created) },
  })
  const submit = (e: FormEvent) => { e.preventDefault(); run.mutate() }
  return (
    <Dialog open={app !== null} onOpenChange={(v) => { if (!v) { onClose(); run.reset() } }}>
      <DialogContent>
        <form onSubmit={submit} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>Duplicate {app?.name}</DialogTitle>
            <DialogDescription>
              The copy gets the same settings and variables, ready to deploy with your other changes. Routes and secrets stay with {app?.name}: add them to the copy yourself.
            </DialogDescription>
          </DialogHeader>
          {run.error && <Alert variant="destructive"><AlertDescription>{run.error.message}</AlertDescription></Alert>}
          <div className="grid gap-2">
            <Label htmlFor="duplicate-name">Name</Label>
            <Input id="duplicate-name" autoFocus required maxLength={40} value={name} onChange={(e) => setName(e.target.value)} />
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose}>Cancel</Button>
            <Button type="submit" disabled={run.isPending || !name.trim()}>Duplicate</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function ApprovalSettings({ base, requests }: { base: string; requests: Requests }) {
  const queryClient = useQueryClient()
  const save = useMutation({
    mutationFn: (v: { requireApproval: boolean; allowSelfApproval: boolean }) => api.put(`${base}/approval`, v),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["requests", base] }),
    onError: (e) => toast.error(e.message),
  })
  return (
    <Dialog>
      <DialogTrigger asChild><Button variant="ghost" size="icon" aria-label="Environment settings"><Settings2 /></Button></DialogTrigger>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Environment settings</DialogTitle>
          <DialogDescription>Control how changes reach this environment.</DialogDescription>
        </DialogHeader>
        <div className="flex items-center gap-3">
          <Switch id="req-approval" checked={requests.requireApproval}
            onCheckedChange={(v) => save.mutate({ requireApproval: v, allowSelfApproval: requests.allowSelfApproval })} />
          <Label htmlFor="req-approval">Require deploy approval</Label>
        </div>
        <div className="flex items-center gap-3">
          <Switch id="self-approval" checked={requests.allowSelfApproval} disabled={!requests.requireApproval}
            onCheckedChange={(v) => save.mutate({ requireApproval: requests.requireApproval, allowSelfApproval: v })} />
          <Label htmlFor="self-approval">Let people approve their own deploys</Label>
        </div>
      </DialogContent>
    </Dialog>
  )
}

function NewEnvironmentDialog({ projectId, onCreated, open: controlled, onOpenChange }: {
  projectId: string; onCreated: (id: string) => void; open?: boolean; onOpenChange?: (v: boolean) => void
}) {
  const queryClient = useQueryClient()
  const [own, setOwn] = useState(false)
  const open = controlled ?? own
  const setOpen = onOpenChange ?? setOwn
  const [name, setName] = useState("")
  const [clusterId, setClusterId] = useState("")
  const clusters = useQuery({
    queryKey: ["clusters"], enabled: open,
    queryFn: () => api.get<{ clusters: Cluster[] }>("/clusters").then((r) => r.clusters),
  })
  const save = useMutation({
    mutationFn: () => api.post<Environment>(`/projects/${projectId}/environments`, { name, clusterId }),
    onSuccess: async (e) => {
      setOpen(false)
      setName("")
      await queryClient.invalidateQueries({ queryKey: ["environments", projectId] })
      onCreated(e.id)
    },
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    save.mutate()
  }
  return (
    <Dialog open={open} onOpenChange={(v) => { setOpen(v); save.reset() }}>
      {controlled === undefined && <DialogTrigger asChild><Button variant="outline" size="sm"><Plus /> New environment</Button></DialogTrigger>}
      <DialogContent>
        <form onSubmit={submit} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>New environment</DialogTitle>
            <DialogDescription>A place for this project's apps to run, such as staging.</DialogDescription>
          </DialogHeader>
          {save.error && <Alert variant="destructive"><AlertDescription>{save.error.message}</AlertDescription></Alert>}
          <div className="grid gap-2">
            <Label htmlFor="env-name">Name</Label>
            <Input id="env-name" required maxLength={22} value={name} onChange={(e) => setName(e.target.value)} />
          </div>
          <div className="grid gap-2">
            <Label>Cluster</Label>
            <Select value={clusterId} onValueChange={setClusterId}>
              <SelectTrigger aria-label="Cluster"><SelectValue placeholder="Choose a cluster" /></SelectTrigger>
              <SelectContent>
                {clusters.data?.map((c) => <SelectItem key={c.id} value={c.id}>{c.name}</SelectItem>)}
              </SelectContent>
            </Select>
          </div>
          <DialogFooter><Button type="submit" disabled={save.isPending || !clusterId}>Create environment</Button></DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

const NEW_ENV = "__new_environment__"

// The side panel beside the canvas, remembered across visits on this browser.
type SidePanel = "activity" | "agent" | null
function readPanel(): SidePanel {
  try {
    const v = localStorage.getItem("aduana.canvasPanel")
    return v === "activity" || v === "agent" ? v : null
  } catch {
    return null
  }
}
function savePanel(p: SidePanel) {
  try {
    if (p) localStorage.setItem("aduana.canvasPanel", p)
    else localStorage.removeItem("aduana.canvasPanel")
  } catch { /* Storage blocked: the panel just isn't remembered */ }
}

export function CanvasPage({ me }: { me: Me }) {
  const { projectId = "" } = useParams()
  const queryClient = useQueryClient()
  const [searchParams] = useSearchParams()
  const [chosen, setChosen] = useState<string | null>(() => searchParams.get("env")) // Set by the projects page
  const [creating, setCreating] = useState(false)
  const [creatingEnv, setCreatingEnv] = useState(false)
  const [createStep, setCreateStep] = useState<CreateStep>("source")
  const [reviewing, setReviewing] = useState(false)
  const [palette, setPalette] = useState(false)
  const [selectedId, setSelectedId] = useState<string | null>(null)
  const [panel, setPanel] = useState<SidePanel>(readPanel)
  const togglePanel = (p: Exclude<SidePanel, null>) => setPanel((cur) => { const next = cur === p ? null : p; savePanel(next); return next })
  const projects = useQuery({
    queryKey: ["projects"],
    queryFn: () => api.get<{ projects: Project[] }>("/projects").then((r) => r.projects),
  })
  const envs = useQuery({
    queryKey: ["environments", projectId],
    queryFn: () => api.get<{ environments: Environment[] }>(`/projects/${projectId}/environments`).then((r) => r.environments),
    refetchInterval: 15_000,
  })
  const project = projects.data?.find((p) => p.id === projectId)
  const env = envs.data?.find((e) => e.id === chosen) ?? envs.data?.[0]
  const canEnv = can(me, "environment:manage", projectId) && can(me, "cluster:read")
  const canWrite = can(me, "app:write", projectId)
  const apps = useApps(projectId, env?.id)
  const appCount = apps.data?.apps.length
  const changes = useChanges(env ? `/projects/${projectId}/environments/${env.id}` : undefined, apps.dataUpdatedAt)
  const changeTotal = countChanges(changes.data).total
  const canDeploy = can(me, "app:deploy", projectId)
  const envBase = env ? `/projects/${projectId}/environments/${env.id}` : undefined
  const requests = useRequests(envBase, apps.dataUpdatedAt)
  const waiting = requests.data?.requests.length ?? 0
  const startCreate = useCallback((step: CreateStep = "source") => { setCreateStep(step); setCreating(true) }, [])

  async function deleteEnvironment() {
    await api.delete(`/projects/${projectId}/environments/${env?.id}`)
    setChosen(null)
    await queryClient.invalidateQueries({ queryKey: ["environments", projectId] })
  }

  useEffect(() => {
    function onKey(e: KeyboardEvent) {
      if (e.key.toLowerCase() === "k" && (e.metaKey || e.ctrlKey)) {
        e.preventDefault()
        setPalette((v) => !v)
        return
      }
      const target = e.target as HTMLElement
      if (e.key.toLowerCase() === "n" && !e.metaKey && !e.ctrlKey && !target.closest("input, textarea, [role=dialog]") && env && canWrite) {
        e.preventDefault()
        startCreate()
      }
    }
    window.addEventListener("keydown", onKey)
    return () => window.removeEventListener("keydown", onKey)
  }, [env, canWrite, startCreate])

  return (
    <div className="bg-sidebar flex h-svh flex-col">
      <header className="flex flex-wrap items-center gap-1.5 px-3 py-2">
        <SidebarTrigger />
        <span aria-hidden className="bg-border mx-1 h-4 w-px" />
        <nav aria-label="Breadcrumb" className="flex min-w-0 items-center gap-1 text-sm">
          <Link to="/projects" className="text-muted-foreground hover:text-foreground hidden transition-colors sm:inline">Projects</Link>
          <ChevronRight aria-hidden className="text-muted-foreground hidden size-3.5 sm:inline" />
          <h1 className="truncate font-semibold tracking-tight">{project?.name ?? "Project"}</h1>
        </nav>
        {envs.data && envs.data.length > 0 && (
          <>
            <ChevronRight aria-hidden className="text-muted-foreground size-3.5" />
            <Select value={env?.id ?? ""} onValueChange={(v) => (v === NEW_ENV ? setCreatingEnv(true) : setChosen(v))}>
              <SelectTrigger size="sm" className="w-auto min-w-28 border-transparent bg-transparent shadow-none hover:bg-accent dark:bg-transparent" aria-label="Environment"><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectGroup>
                  <SelectLabel>Environments</SelectLabel>
                  {envs.data.map((e) => <SelectItem key={e.id} value={e.id}>{e.name}</SelectItem>)}
                </SelectGroup>
                {canEnv && (
                  <>
                    <SelectSeparator />
                    <SelectItem value={NEW_ENV} className="text-muted-foreground"><Plus className="text-violet-500" /> New environment</SelectItem>
                  </>
                )}
              </SelectContent>
            </Select>
          </>
        )}
        {env && can(me, "environment:manage", projectId) && (
          appCount === 0 ? (
            <ConfirmDialog
              trigger={<Button variant="ghost" size="icon" className="size-8" aria-label={`Delete ${env.name}`}><Trash2 /></Button>}
              title={`Delete ${env.name}?`}
              description="Everything aduana created for this environment is removed from the cluster. This can't be undone."
              confirmLabel="Delete environment"
              onConfirm={deleteEnvironment}
            />
          ) : (
            <span title="Delete this environment's apps first">
              <Button variant="ghost" size="icon" className="size-8" disabled aria-label={`Delete ${env.name}, unavailable while it has apps`}><Trash2 /></Button>
            </span>
          )
        )}
        {envBase && requests.data && can(me, "environment:manage", projectId) && <ApprovalSettings base={envBase} requests={requests.data} />}
        {env && !env.connected && <Badge variant="destructive">Unreachable, deploys will wait</Badge>}
        <div className="ml-auto flex items-center gap-1">
          {canEnv && <NewEnvironmentDialog projectId={projectId} onCreated={setChosen} open={creatingEnv} onOpenChange={setCreatingEnv} />}
          <Button variant="ghost" size="sm" onClick={() => setPalette(true)} aria-label="Search">
            <Search /> <kbd className="text-muted-foreground hidden text-xs sm:inline">⌘K</kbd>
          </Button>
          {env && waiting > 0 && (
            <Button size="sm" onClick={() => setReviewing(true)}>
              <Rocket /> {waiting} to approve
            </Button>
          )}
          <span aria-hidden className="bg-border mx-1 h-4 w-px" />
          <Button variant={panel === "activity" ? "secondary" : "ghost"} size="sm" aria-pressed={panel === "activity"} onClick={() => togglePanel("activity")}>
            <History /> <span className="hidden sm:inline">Activity</span>
          </Button>
          <Button variant={panel === "agent" ? "secondary" : "ghost"} size="sm" aria-pressed={panel === "agent"} onClick={() => togglePanel("agent")}>
            <Bot /> <span className="hidden sm:inline">Agent</span>
          </Button>
        </div>
      </header>
      <div className="flex min-h-0 flex-1 gap-2 px-2 pb-2">
      <main className="bg-background relative flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden rounded-xl border">
      {envs.isPending && <div className="p-6"><Skeleton className="h-64" /></div>}
      {envs.isError && <div className="p-6"><ErrorNotice error={envs.error} /></div>}
      {envs.data?.length === 0 && (
        <div className="p-6">
          <EmptyState
            title="No environments yet"
            body={canEnv ? "Create an environment to start adding apps." : "Ask your Platform team to create an environment for this project."}
            action={canEnv ? <NewEnvironmentDialog projectId={projectId} onCreated={setChosen} /> : undefined}
          />
        </div>
      )}
      {env && (
        <div className="relative flex min-h-0 flex-1 flex-col">
          <ReactFlowProvider key={env.id}>
            <Canvas me={me} projectId={projectId} env={env} onCreate={startCreate} selectedId={selectedId} setSelectedId={setSelectedId} />
          </ReactFlowProvider>
          <ChangesBar base={`/projects/${projectId}/environments/${env.id}`} changes={changes.data} canDeploy={canDeploy} canWrite={canWrite}
            requireApproval={!!requests.data?.requireApproval} requested={!!requests.data?.requested} onDetails={() => setReviewing(true)}
            hidden={reviewing || creating || palette} onAction={() => setSelectedId(null)}
            onChanged={() => Promise.all([
              queryClient.invalidateQueries({ queryKey: ["apps", env.id] }),
              queryClient.invalidateQueries({ queryKey: ["requests", envBase] }),
            ])} />
        </div>
      )}
      </main>
      {panel && (
        <div className="max-md:bg-sidebar flex w-80 shrink-0 flex-col max-md:fixed max-md:inset-0 max-md:z-40 max-md:w-auto max-md:p-2 xl:w-96">
          {panel === "activity" ? (
            <ActivityPanel projectId={projectId} environmentId={env?.id} appIds={new Set(apps.data?.apps.map((a) => a.id) ?? [])}
              onOpenApp={setSelectedId} onClose={() => togglePanel("activity")} />
          ) : (
            <AgentPanel projectName={project?.name ?? "this project"} onClose={() => togglePanel("agent")} />
          )}
        </div>
      )}
      </div>
      {env && (
        <CreateAppDialog
          open={creating} onOpenChange={setCreating} projectId={projectId} env={env} initialStep={createStep}
          onCreated={async () => {
            await queryClient.invalidateQueries({ queryKey: ["apps", env.id] })
          }}
        />
      )}
      {env && (
        <ChangesDialog
          open={reviewing} onOpenChange={setReviewing} changes={changes.data} base={`/projects/${projectId}/environments/${env.id}`}
          me={me} canDeploy={canDeploy} canWrite={canWrite} canApprove={can(me, "app:approve", projectId)} requests={requests.data}
          onChanged={() => queryClient.invalidateQueries({ queryKey: ["apps", env.id] })}
          onAction={() => setSelectedId(null)}
        />
      )}
      <CommandDialog open={palette} onOpenChange={setPalette}>
        <Command>
        <CommandInput placeholder="Find an app or action…" />
        <CommandList>
          <CommandEmpty>Nothing matches.</CommandEmpty>
          <CommandGroup heading="Actions">
            {env && canWrite && <CommandItem onSelect={() => { setPalette(false); startCreate() }}>New app</CommandItem>}
            {changeTotal > 0 && <CommandItem onSelect={() => { setPalette(false); setReviewing(true) }}>Review changes</CommandItem>}
          </CommandGroup>
          <CommandGroup heading="Apps">
            {apps.data?.apps.map((a) => (
              <CommandItem key={a.id} value={a.name} onSelect={() => { setPalette(false); setSelectedId(a.id) }}>{a.name}</CommandItem>
            ))}
          </CommandGroup>
        </CommandList>
        </Command>
      </CommandDialog>
    </div>
  )
}
