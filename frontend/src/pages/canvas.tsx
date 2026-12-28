import { useMutation, useQueries, useQuery, useQueryClient } from "@tanstack/react-query"
import {
  Background, BaseEdge, ControlButton, Controls, EdgeLabelRenderer, getBezierPath, Handle, MarkerType, MiniMap, Position, ReactFlow, ReactFlowProvider, SelectionMode, useEdgesState, useNodesState,
  useConnection, useReactFlow, useStore, type Connection, type Edge, type EdgeProps, type InternalNode, type Node, type NodeProps, type ReactFlowState,
} from "@xyflow/react"
import "@xyflow/react/dist/style.css"
import { ChartLine, Workflow, Hammer, ArrowDown, ArrowDownToLine, ArrowRight, SlidersHorizontal, ArrowUpFromLine, Boxes, Braces, ChevronRight, Copy, FileCode, FileText, HardDrive, Activity, GitPullRequest, Power, Redo2, ScrollText, Undo2, WandSparkles, CircleAlert, GitBranch, Globe, LayoutTemplate, Package, Plus, Network, RefreshCw, Rocket, Server, Settings2, Tags, Trash2, Ungroup, BellOff, TriangleAlert, Ellipsis, Settings, Eye, Pencil, Waypoints } from "lucide-react"
import { Spinner } from "@/components/ui/spinner"
import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type CSSProperties, type FormEvent, type ReactNode } from "react"
import { Link, useParams, useSearchParams } from "react-router-dom"
import { toast } from "@yusufceng1z/ding-react"

import { BrandMark } from "@/components/brand"
import { AppMark } from "@/components/app-mark"
import { ActivityPanel, activityKey } from "@/components/activity-panel"
import { AppInspector } from "@/components/app-inspector"
import { ProjectObservability } from "@/pages/project-observability"
import { RememberFilters } from "@/components/remember-filters"
import { dropInstance, traceKeys, viewKeys } from "@/lib/observability-filters"
import { ChangesBar, ChangesDialog, countChanges, useChanges, useGateProgress } from "@/components/changes"
import { CreateAppDialog, type CreateStep } from "@/components/create-app-dialog"
import { DeployTemplateDialog, TemplatePicker } from "@/components/deploy-template-dialog"
import { TemplateUpgradeDialog, importanceStyle } from "@/components/template-upgrade-dialog"
import { DeleteAppDialog, DeleteAppsDialog, restoreApp, restoreApps } from "@/components/delete-app-dialog"
import { AlertFlag, alertName, useAlertToasts } from "@/components/alerts"
import { SecurityFlag } from "@/components/security"
import { InstanceDot } from "@/components/instance-dot"
import { AddDestinationDialog } from "@/components/destination-dialog"
import { destinationPorts, LinkAppsDialog, removeConnection } from "@/components/link-apps-dialog"
import { VolumeDialog } from "@/components/volume-dialog"
import { AppConfigFileDialog, ConfigFileRows, type ConfigFileAt } from "@/components/config-file-dialog"
import { dotOrder, dotState, slotDot, slotName, type DotState } from "@/lib/instances"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuSeparator, DropdownMenuSub, DropdownMenuSubContent, DropdownMenuSubTrigger, DropdownMenuTrigger, DropdownMenuGroup } from "@/components/ui/dropdown-menu"
import { ConfirmDialog } from "@/components/name-dialog"
import { EmptyState, ErrorNotice } from "@/components/page"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { CommandGroup, CommandItem } from "@/components/ui/command"
import { Spotlight, SpotlightButton } from "@/components/spotlight"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { Switch } from "@/components/ui/switch"
import { Combobox } from "@/components/ui/combobox"
import { Select, SelectContent, SelectGroup, SelectItem, SelectSeparator, SelectTrigger, SelectValue } from "@/components/ui/select"
import { SidebarTrigger } from "@/components/ui/sidebar"
import { Skeleton } from "@/components/ui/skeleton"
import { api, type App, type AutoDeployStatus, type EndpointNotice, type Route, type Cluster, type LatestBuild, type RepoSource, type LiveRun, type ExternalLink, type Instance, type Peer, type ExternalNode as ExternalNodeInfo, type Link as PolicyLink, type NetworkDestination, type DeployRequest, type Environment, type Me, type Positions, type Project, type ScanSummary, type AlertFlag as AlertFlagData, type TemplateInstance, type VersionImportance, newerVersion, routeURL, defaultPreviewHeader, defaultPreviewSuffix, defaultPreviewValue, previewHost } from "@/lib/api"
import { can } from "@/lib/auth"
import { ProjectSettings } from "@/components/project-settings"
import { ManifestsDialog } from "@/components/manifests-dialog"
import { toYaml } from "@/lib/yaml"
import { autoLayout, borderPoint, intersects, placeNear, rectOf, spreadAlong, type Direction, type Rect, type Side, type Size } from "@/lib/canvas-layout"
import { cn } from "@/lib/utils"

type AppNodeData = { app: App; changeCount?: number; scanning?: boolean } // scanning: its new image is scanned before it can deploy
// uses are the apps that call a destination, each with the ports its rules allow (none: all).
type ExternalNodeData = { node: ExternalNodeInfo; blocked: ExternalLink[]; uses?: { app: string; ports: string }[] }
type ObservedPolicy = { namespace: string; name: string; spec: unknown }
type External = { nodes: ExternalNodeInfo[]; links: ExternalLink[]; policies?: ObservedPolicy[] }

// What a node outside the environment is, for people who only see it on the canvas.
const outsideText: Record<ExternalNodeInfo["kind"], string> = {
  namespace: "This namespace is outside this environment. Its policies are managed by whoever owns it, so they can only be read here.",
  destination: "",
  cidr: "An address range from an older rule. Rules can't name addresses any more: remove it, and let the app call a named destination instead.",
  selector: "Namespaces an older rule picks by their labels. Rules can't do that any more: once removed, it can't be added again.",
}

// ForeignPolicyDialog shows what another namespace configured about this environment, or what
// an older rule of an app names outside it. The apps' own side can be removed.
function ForeignPolicyDialog({ node, external, appName, onRemove, onClose }: {
  node: ExternalNodeInfo | null; external: External; appName: (id: string) => string
  onRemove?: (link: ExternalLink) => void // Missing for people who can't change rules
  onClose: () => void
}) {
  const links = node ? external.links.filter((l) => l.node === node.id) : []
  const names = new Set(links.flatMap((l) => l.theirs ?? []))
  const policies = (external.policies ?? []).filter((p) => names.has(`${p.namespace}/${p.name}`))
  return (
    <Dialog open={!!node} onOpenChange={(v) => !v && onClose()}>
      <DialogContent className="max-h-[85svh] overflow-y-auto sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle className="font-mono">{node?.label}</DialogTitle>
          <DialogDescription>{node && outsideText[node.kind]}</DialogDescription>
        </DialogHeader>
        <section className="grid gap-2">
          <h3 className="text-sm font-medium">Traffic with this environment</h3>
          {links.length === 0 && <p className="text-muted-foreground text-sm">None.</p>}
          {links.map((l) => (
            <div key={`${l.app}:${l.direction}`} className="flex items-center gap-2 rounded-md border px-3 py-2 text-sm">
              <span className={cn("size-2 shrink-0 rounded-full", !l.state ? "bg-destructive" : l.state === "blocked" ? "bg-warning" : "bg-success")} />
              <span className="min-w-0 flex-1">
                {l.direction === "in" ? <>{node?.label} → <b>{appName(l.app)}</b></> : <><b>{appName(l.app)}</b> → {node?.label}</>}
                <span className="text-muted-foreground"> · {!l.state ? "closing on the next deploy" : l.state === "blocked"
                  ? `blocked by ${appName(l.app)}'s rules`
                  : l.ours && l.theirs?.length ? "allowed by both sides" : l.ours ? `allowed by ${appName(l.app)}'s rules` : "allowed by their policy"}</span>
              </span>
              {l.ours && onRemove && <Button size="sm" variant="ghost" onClick={() => onRemove(l)}>Remove</Button>}
            </div>
          ))}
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

// portsText reads a rule's ports: "all ports", or "TCP 443, UDP 53-60".
const portsText = (ports: Peer["ports"]) =>
  !ports?.length ? "all ports" : ports.map((p) => `${p.protocol} ${p.port}${p.endPort ? `-${p.endPort}` : ""}`).join(", ")

// DestinationDialog explains a network destination an admin keeps: what addresses it
// stands for, and which apps here may reach it, on which ports, and why.
function DestinationDialog({ node, external, apps, onEdit, onClose }: {
  node: ExternalNodeInfo | null; external: External; apps: App[]; onClose: () => void
  onEdit?: (link: ExternalLink) => void // Missing for people who can't change rules
}) {
  const id = node?.id.replace(/^dest:/, "") ?? ""
  const destinations = useQuery({
    queryKey: ["network-destinations"],
    queryFn: () => api.get<{ destinations: NetworkDestination[] }>("/network-destinations").then((r) => r.destinations),
    enabled: !!node,
  })
  const d = destinations.data?.find((x) => x.id === id)
  const links = node ? external.links.filter((l) => l.node === node.id) : []
  // The app's own rules that name the destination, if any; otherwise it comes from the defaults.
  const rulesOf = (appId: string) => (apps.find((a) => a.id === appId)?.spec.network?.egress ?? [])
    .flatMap((r) => r.peers).filter((p) => p.kind === "destination" && p.destination === id)
  const appName = (appId: string) => apps.find((a) => a.id === appId)?.name ?? "a deleted app"
  return (
    <Dialog open={!!node} onOpenChange={(v) => !v && onClose()}>
      <DialogContent className="max-h-[85svh] overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2 font-mono"><Server className="text-muted-foreground size-4" />{node?.label}</DialogTitle>
          <DialogDescription>
            {d?.description || "A network destination kept by your platform team. Drag an app's arrow to an empty spot on the canvas to let it call one."}
          </DialogDescription>
        </DialogHeader>
        {destinations.isPending ? <p className="text-muted-foreground text-sm">Loading…</p> : !d ? (
          <p className="text-destructive text-sm">This destination no longer exists. Rules that name it fail to deploy until they're removed.</p>
        ) : (
          <section className="grid gap-2 text-sm">
            <h3 className="font-medium">Addresses</h3>
            <div className="flex flex-wrap gap-1.5">
              {d.cidrs.map((c) => <span key={c} className="bg-muted rounded px-1.5 py-0.5 font-mono text-xs">{c}</span>)}
            </div>
            {d.exceptCidrs.length > 0 && (
              <p className="text-muted-foreground text-xs">Except {d.exceptCidrs.map((c, i) => <span key={c}>{i > 0 && ", "}<span className="font-mono">{c}</span></span>)}, which stay closed.</p>
            )}
            {d.defaultEgress && (
              <p className="rounded-md border border-success/30 bg-success/5 px-3 py-2 text-xs">
                A default destination: every app may reach it on all ports, added on each deploy.
              </p>
            )}
          </section>
        )}
        <section className="grid gap-2">
          <h3 className="text-sm font-medium">Apps that reach it</h3>
          {links.length === 0 && <p className="text-muted-foreground text-sm">No app in this environment calls it.</p>}
          {links.map((l) => {
            const own = rulesOf(l.app)
            const state = l.state || l.liveState
            return (
              <div key={`${l.app}:${l.direction}`} className="flex items-center gap-2 rounded-md border px-3 py-2 text-sm">
                <span className={cn("size-2 shrink-0 rounded-full", state === "blocked" ? "bg-warning" : !l.state ? "bg-destructive" : "bg-success")} />
                <span className="min-w-0 flex-1">
                  <b>{appName(l.app)}</b> → {node?.label}
                  <span className="text-muted-foreground"> · {!l.state ? "closing on the next deploy"
                    : own.length ? `its connection, ${own.map((p) => portsText(p.ports)).join("; ")}`
                    : "the platform default, all ports"}{l.state && l.state !== l.liveState ? " · after the next deploy" : ""}</span>
                  {l.addresses?.length ? <span className="text-muted-foreground block font-mono text-xs">{l.addresses.join(", ")}</span> : null}
                </span>
                {own.length > 0 && onEdit && <Button size="sm" variant="ghost" onClick={() => onEdit(l)}>Edit</Button>}
              </div>
            )
          })}
        </section>
      </DialogContent>
    </Dialog>
  )
}

const buildActive = (app: App) => !!app.build && ["waiting", "queued", "dispatched", "running"].includes(app.build.status)
// A repo app that never ran, whose latest build failed or was skipped by CI: it waits for a
// new commit or Build now.
// firstDeployFailed: an app that never ran, whose build failed, or whose deploy of what it
// built failed, such as when the security gate refused the image.
const firstDeployFailed = (app: App) => app.deployedRevision === null && (app.build?.status === "failed" || app.build?.status === "skipped" || runFailed(app.build))
const runFailed = (b?: App["build"]) => b?.status === "succeeded" && (b.runStatus === "failed" || b.runStatus === "timed_out")

// edgeColor is the colour of an app's block, which says how the app is doing.
const edgeColor = (app: App) => {
  if (firstDeployFailed(app)) return "var(--destructive)"
  if (app.deployedRevision === null || app.stoppedAt) return "var(--ctp-overlay0)"
  if (app.deployStatus === "failed" || app.status?.phase === "degraded") return "var(--destructive)"
  if (app.status?.phase === "healthy") return "var(--success)"
  return "var(--info)"
}

// useCleared counts the deploys of an app that went live while you watched. Each one gets the
// clearance stamp. The backend says when a deploy succeeded, since an app's own health can still
// be the previous revision's. A blue/green candidate succeeds before it serves, so it waits for
// the promotion, and one that was aborted isn't what's deployed any more.
function useCleared(app: App) {
  const [cleared, setCleared] = useState(0)
  const { liveRun, deployedRevision } = app
  const waiting = rolloutActive(app) && app.rollout?.phase !== "promoted"
  // What was live already when the canvas opened isn't news. A candidate still waiting for its
  // promotion is, once it's promoted.
  const seen = useRef(waiting && liveRun?.revision === app.rollout?.candidateRevision ? undefined : liveRun?.id)
  useEffect(() => {
    if (waiting || liveRun?.id === seen.current) return
    seen.current = liveRun?.id
    if (liveRun && liveRun.revision === deployedRevision) setCleared((n) => n + 1)
  }, [waiting, liveRun, deployedRevision])
  return cleared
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
        <div key={row.key} className="flex items-center gap-2 text-xs" aria-label={`${row.label}: ${row.note}`}>
          <span className="flex w-14 shrink-0 items-center gap-1.5 font-medium">
            <span className={cn("size-2 shrink-0 rounded-full", row.slot ? slotDot[row.slot] : "bg-muted-foreground/50")} />
            {row.label}
          </span>
          <span className="flex min-w-0 flex-1 items-center gap-1">
            {row.instances.length
              ? sortedDots(row.instances).map((d) => <InstanceDot key={d.key} state={d.state} className="size-2.5" />)
              : <InstanceDot state="idle" className="size-2.5" />}
          </span>
          <span className={cn("shrink-0 truncate", row.tone === "bad" ? "text-destructive" : row.tone === "busy" ? "text-warning" : "text-muted-foreground")}>
            {row.note}
          </span>
        </div>
      ))}
    </div>
  )
}



type StatusTone = "ok" | "progress" | "warn" | "bad" | "muted"
// AppState is what an app is doing, as a short badge, with the details beside it.
type AppState = { badge: string; tone: StatusTone; detail?: string }

const toneStyle: Record<StatusTone, string> = {
  ok: "border-success/40 bg-success/10 text-success",
  progress: "border-info/40 bg-info/10 text-info",
  warn: "border-warning/40 bg-warning/10 text-warning",
  bad: "border-destructive/40 bg-destructive/10 text-destructive",
  muted: "border-border bg-muted text-muted-foreground",
}

function buildState(app: App): AppState | null {
  const b = app.build
  if (!b) return null
  const sha = b.commitSha.slice(0, 7)
  if (b.status === "waiting") return { badge: "Waiting for CI", tone: "progress", detail: sha }
  if (b.status === "queued") return { badge: "Queued", tone: "muted", detail: b.kind === "rebase" ? "to update its base image" : `to ${b.kind === "rebuild" ? "rebuild" : "build"} ${sha}` }
  if (b.status === "dispatched" || b.status === "running") return { badge: b.kind === "rebase" ? "Updating base image" : b.kind === "rebuild" ? "Rebuilding" : "Building", tone: "progress", detail: sha }
  if (app.deployedRevision !== null) return null
  if (b.status === "failed") return { badge: "Build failed", tone: "bad", detail: b.message }
  if (b.status === "skipped") return { badge: "Skipped", tone: "muted", detail: b.message || sha }
  // The build succeeded; what's left is how its deploy went.
  if (runFailed(b)) return { badge: b.runStatus === "timed_out" ? "Timed out" : "Deploy failed", tone: "bad", detail: b.runError || `built ${sha}` }
  if (b.runStatus === "awaiting_approval") return { badge: "Waiting for approval", tone: "warn", detail: `built ${sha}` }
  if (b.runStatus === "superseded") return { badge: "Not deployed", tone: "muted", detail: "a newer build replaced it" }
  return { badge: "Deploying", tone: "progress", detail: `built ${sha}` }
}

function appState(app: App): AppState {
  if (app.stoppedAt && app.deployStatus !== "pending") return { badge: "Shut down", tone: "muted" }
  if (rolloutActive(app) && app.deployStatus !== "failed") {
    const r = app.rollout!
    const other = slotName(r.activeSlot === "blue" ? "green" : "blue").toLowerCase()
    switch (r.phase) {
      case "entering": return { badge: "Switching", tone: "progress", detail: "onto blue/green" }
      case "leaving": return { badge: "Switching", tone: "progress", detail: "off blue/green" }
      case "deploying": return { badge: "Deploying", tone: "progress", detail: `revision ${r.candidateRevision} in ${other}` }
      case "ready": return { badge: "Ready to promote", tone: "warn", detail: `revision ${r.candidateRevision}` }
      case "failed": return { badge: "Failed", tone: "bad", detail: r.message || `revision ${r.candidateRevision} isn't healthy` }
      case "promoted": return { badge: "Promoted", tone: "ok", detail: "rolling back is instant" }
    }
  }
  if (app.deployedRevision === null) {
    return buildState(app) ?? { badge: "Not deployed", tone: "muted", detail: app.fromRepo ? "deploy to start its first build" : undefined }
  }
  if (app.deployStatus === "failed") return { badge: "Deploy failed", tone: "bad" }
  if (app.deployStatus === "pending") return { badge: "Deploying", tone: "progress" }
  const building = buildState(app)
  if (building) return building
  if (app.status?.phase === "degraded") return { badge: "Unhealthy", tone: "bad", detail: app.status.message }
  if (app.status?.message) return { badge: "Starting", tone: "warn", detail: app.status.message }
  const scan = app.security?.status
  const scanning = scan === "queued" || scan === "scanning" || scan === "pending" || scan === "matching"
  if (app.status?.phase === "healthy") return scanning ? { badge: "Scanning", tone: "progress", detail: "running" } : { badge: "Running", tone: "ok" }
  return { badge: "Starting", tone: "progress" }
}

// The environment's health is its worst app's: failing, then needing attention, then
// changing. Apps shut down or not deployed yet don't count.
const healthOrder: StatusTone[] = ["bad", "warn", "progress", "ok"]
const healthDot: Record<StatusTone, string> = {
  ok: "bg-success", progress: "bg-info", warn: "bg-warning", bad: "bg-destructive", muted: "bg-muted-foreground/40",
}

function environmentHealth(apps: App[]): { tone: StatusTone; label: string } {
  // An open alert says more than any instance count: requests are failing, slow or gone.
  const alerting = apps.filter((a) => a.alerts?.length)
  if (alerting.length > 0) {
    const names = alerting.slice(0, 3).map((a) => `${a.name} (${a.alerts!.map((f) => alertName(f).toLowerCase()).join(", ")})`).join(", ")
    const more = alerting.length > 3 ? ` and ${alerting.length - 3} more` : ""
    return { tone: "bad", label: `Open alerts: ${names}${more}` }
  }
  const states = apps.map((a) => ({ name: a.name, state: appState(a) })).filter((x) => x.state.tone !== "muted")
  if (states.length === 0) return { tone: "muted", label: apps.length === 0 ? "No apps yet" : "No app is running" }
  const tone = healthOrder.find((t) => states.some((x) => x.state.tone === t)) ?? "ok"
  if (tone === "ok") return { tone, label: `All ${states.length} running app${states.length === 1 ? "" : "s"} healthy` }
  const these = states.filter((x) => x.state.tone === tone)
  const names = these.slice(0, 3).map((x) => `${x.name} (${x.state.badge.toLowerCase()})`).join(", ")
  const more = these.length > 3 ? ` and ${these.length - 3} more` : ""
  return { tone, label: `${tone === "bad" ? "Failing" : tone === "warn" ? "Needs attention" : "Changing"}: ${names}${more}` }
}

// StateBadge shows what an app is doing, with a spinner while it's under way.
function StateBadge({ state }: { state: AppState }) {
  return (
    <span className="flex min-w-0 items-center gap-1.5 text-xs" title={state.detail ? `${state.badge}: ${state.detail}` : state.badge}>
      <span className={cn("inline-flex shrink-0 items-center gap-1 rounded-md border px-1.5 py-0.5 text-xs font-medium", toneStyle[state.tone])}>
        {state.tone === "progress" && <Spinner className="size-3" />}
        {state.badge}
      </span>
      {state.detail && <span className="text-muted-foreground truncate">{state.detail}</span>}
    </span>
  )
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
      <div className="flex items-baseline justify-between gap-1 text-xs">
        <span className="text-muted-foreground uppercase tracking-wide">{label}</span>
        <span className="tabular-nums whitespace-nowrap">{format(used)}</span>
      </div>
      <div className="bg-muted h-1 overflow-hidden rounded-full">
        <div className={cn("h-full rounded-full transition-[width] duration-500", share >= warnAt ? "bg-destructive" : share >= warnAt * 0.8 ? "bg-warning" : "bg-success")}
          style={{ width: `${Math.min(share, 1) * 100}%` }} />
      </div>
    </div>
  )
}

// ConnectContext is set when people may drag from one app to another to let it call it.
const ConnectContext = createContext(false)
// VolumeContext opens the volume window of an app.
const VolumeContext = createContext<(appId: string) => void>(() => {})
// MenuHint says why a menu item is unavailable, since a disabled item can't carry a tooltip.
// ConnectionLabel names both ends of a connection, at the top of its menu.
function ConnectionLabel({ from, to }: { from?: string; to?: string }) {
  return (
    <DropdownMenuLabel className="text-muted-foreground flex min-w-0 items-center gap-1 text-xs font-normal">
      <span className="truncate">{from}</span><ArrowRight className="size-3 shrink-0" /><span className="truncate">{to}</span>
    </DropdownMenuLabel>
  )
}

function MenuHint({ children }: { children: ReactNode }) {
  return <span className="text-muted-foreground ml-auto pl-2 text-xs">{children}</span>
}

// AppMenuContext opens an app's action menu below the element that asked for it, so the menu
// has a button and a keyboard route as well as the right click.
const AppMenuContext = createContext<(appId: string, from: HTMLElement) => void>(() => {})
// ConfigFileContext opens one of an app's config files.
const ConfigFileContext = createContext<(appId: string, at: ConfigFileAt) => void>(() => {})

function AppNode({ id, data, selected }: NodeProps<Node<AppNodeData>>) {
  const { app, changeCount = 0, scanning = false } = data
  const connectable = useContext(ConnectContext)
  const openVolume = useContext(VolumeContext)
  const openConfigFile = useContext(ConfigFileContext)
  const openMenu = useContext(AppMenuContext)
  const configFiles = app.spec.configFiles ?? []
  // While a link is dragged: whether this app is where it started, or the app it would land on.
  const linking = useConnection((c) => !c.inProgress ? null : c.fromNode.id === id ? "from" : c.toNode?.id === id && c.isValid ? "over" : "idle")
  const desired = app.status?.desired ?? app.spec.instances.min
  const ready = app.status?.ready ?? 0
  const usage = app.deployedRevision !== null && ready > 0 ? app.status?.usage : null
  const changed = changeCount > 0
  const phase = app.rollout?.phase
  const rolling = app.deployedRevision !== null && (app.deployStatus === "pending" || app.status?.phase === "progressing"
    || phase === "deploying" || phase === "entering" || phase === "leaving")
  // A build animates the card like a rollout, from waiting for CI until it's built: the app
  // deploys itself when it ends.
  const busy = rolling || buildActive(app)
  const cleared = useCleared(app)
  // An app that never landed is an outline on the ground. One that runs stands on it, and it's
  // lifted while it deploys.
  const grounded = app.deployedRevision === null
  const edge = busy ? "color-mix(in oklab, var(--info) 45%, var(--ctp-surface1))" : changed ? "var(--primary)"
    : phase === "failed" ? "var(--destructive)" : phase === "ready" ? "var(--warning)" : edgeColor(app)
  return (
    // The padding is the room the block's side takes, so links end at its foot and not under it.
    <div className="group w-72 pb-1.5">
    <div data-selected={selected} data-target={linking === "over"}
      className={cn("block3d text-card-foreground p-3",
        busy ? "[--depth:12px]" : grounded ? "[--depth:0px]" : app.stoppedAt ? "[--depth:2px]" : "[--depth:6px] group-hover:[--depth:9px]")}
      style={{ "--edge": edge, "--edge-style": grounded && !busy ? "dashed" : "solid" } as CSSProperties}>
      {cleared > 0 && <BrandMark key={cleared} className="stamp-down pointer-events-none absolute top-1/2 right-3 z-30 -mt-9 size-18 rounded-full bg-(--face)" />}
      {changed && (
        <span className="bg-primary text-primary-foreground absolute -top-3 right-3 rounded-md px-1.5 py-px text-xs font-semibold">
          {app.deployedRevision === null ? "New" : "Edited"}
        </span>
      )}
      {busy && <span aria-hidden className="deploy-border" />}
      {/* Links come from network policies, so handles only anchor them. */}
      <Handle type="source" position={Position.Right} className="!opacity-0" isConnectable={false} />
      <Handle type="target" position={Position.Left} className="!opacity-0" isConnectable={false} />
      {/* Dragging from this dot to another app opens the dialog that lets this app call it.
          The drop target covers the whole card, and only takes the pointer while a link is dragged. */}
      {connectable && (
        <>
          <Handle type="source" id="connect" position={Position.Right} isConnectableEnd={false}
            title="Drag to another app to let this one call it" aria-label={`Link ${app.name} to another app`}
            className={cn("!size-3.5 !border-2 !border-card !bg-primary transition-opacity hover:!scale-125",
              linking === "from" ? "!opacity-100" : linking ? "!opacity-0" : "!opacity-0 group-hover:!opacity-100")} />
          <Handle type="target" id="drop" position={Position.Left} isConnectableStart={false}
            style={{ inset: 0, zIndex: 10, width: "auto", height: "auto", transform: "none", borderRadius: 12, border: 0, background: "transparent" }} />
        </>
      )}
      <div className="flex items-center gap-2">
        <AppMark app={{ image: app.spec.image, fromRepo: app.fromRepo || !!app.source, tech: app.tech }} outline={grounded} className="size-7 [&>svg]:size-4" />
        <span className="truncate text-base font-semibold">{app.name}</span>
        {app.rollout && (
          <span className="text-muted-foreground ml-auto flex shrink-0 items-center gap-1 rounded border px-1.5 py-px text-xs" title="Deployed blue/green">
            <span className={cn("size-1.5 rounded-full", slotDot.blue, app.rollout.activeSlot !== "blue" && !rolloutActive(app) && "opacity-30")} />
            <span className={cn("size-1.5 rounded-full", slotDot.green, app.rollout.activeSlot !== "green" && !rolloutActive(app) && "opacity-30")} />
            Blue/Green
          </span>
        )}
        <button type="button" aria-label={`Actions for ${app.name}`} aria-haspopup="menu" title="Actions"
          onClick={(e) => { e.stopPropagation(); openMenu(id, e.currentTarget) }}
          className={cn("nodrag text-muted-foreground hover:bg-muted hover:text-foreground focus-visible:ring-ring/60 flex size-6 shrink-0 items-center justify-center rounded-md opacity-0 outline-none transition-opacity focus-visible:opacity-100 focus-visible:ring-2 group-focus-within:opacity-100 group-hover:opacity-100 [@media(hover:none)]:opacity-100",
            !app.rollout && "ml-auto", selected && "opacity-100")}>
          <Ellipsis className="size-4" aria-hidden="true" />
        </button>
      </div>
      <p className="text-muted-foreground mt-1 truncate font-mono text-xs" title={app.source ? `${app.source.url} @ ${app.source.branch}` : app.spec.image}>
        {app.source ? <>{app.source.url.replace(/^https?:\/\//, "")} <span className="text-foreground/70">@ {app.source.branch}</span></> : app.fromRepo ? "Built from a repo" : app.spec.image}
      </p>
      {app.stoppedAt ? (
        <p className="text-muted-foreground mt-2 flex items-center gap-1.5 text-xs"><Power className="size-3.5" /> Shut down · no instances running</p>
      ) : rolloutActive(app) ? <SlotRows app={app} /> : (
        <div className="mt-2 flex items-center gap-1.5" role="img" aria-label={`${ready} of ${desired} instances ready`}>
          {replicaDots(app, rolling).map((d) => <InstanceDot key={d.key} state={d.state} className="size-2.5" />)}
        </div>
      )}
      {usage && (
        <div className="mt-2 grid grid-cols-2 gap-3">
          <UsageMeter label="CPU" used={usage.cpuMillicores} of={usage.cpuRequestedMillicores} format={formatCPU} warnAt={1.5} />
          <UsageMeter label="Memory" used={usage.memoryBytes} of={usage.memoryLimitBytes} format={formatBytes} warnAt={0.9} />
        </div>
      )}
      {/* The footer carries the security flag, so the name above keeps the whole width. */}
      <div className="mt-2 flex items-end gap-2">
        {changed && scanning ? (
          <StateBadge state={{ badge: "Scanning", tone: "progress", detail: "not deployed yet" }} />
        ) : changed ? (
          <p className="flex min-w-0 items-center gap-1.5 text-xs text-primary">
            <CircleAlert className="size-3.5 shrink-0" /> {changeCount} {changeCount === 1 ? "change" : "changes"} to apply
          </p>
        ) : (
          <StateBadge state={appState(app)} />
        )}
        {(app.alerts?.length || app.security) && (
          <span className="ml-auto flex shrink-0 items-center gap-1">
            {app.alerts && <AlertFlag alerts={app.alerts} />}
            {app.security && <SecurityFlag scan={app.security} compact />}
          </span>
        )}
      </div>
      {(app.spec.volume || configFiles.length > 0) && (
        <div className="relative z-20 -mx-3 -mb-3 mt-3 divide-y overflow-hidden rounded-b-[10px] border-t">
          {app.spec.volume && (
            <button type="button" onClick={(e) => { e.stopPropagation(); openVolume(app.id) }}
              title={`${app.spec.volume.sizeGi} Gi per instance. Open the volume`}
              className="nodrag text-muted-foreground hover:bg-muted/60 hover:text-foreground flex w-full items-center gap-2 px-3 py-2 text-left font-mono text-xs transition-colors">
              <HardDrive className="size-3.5 shrink-0" />
              <span className="truncate">{app.spec.volume.mountPath}</span>
            </button>
          )}
          <ConfigFileRows files={configFiles} onOpen={(at) => openConfigFile(app.id, at)} />
        </div>
      )}
    </div>
    </div>
  )
}

// WorldNode is the internet: its edges are the public domains that reach each app.
function WorldNode() {
  return (
    <div className="pb-1.5" title="Public traffic from the internet">
      <div className="block3d text-card-foreground flex items-center gap-2 px-3 py-1.5 text-sm font-semibold [--depth:6px] [--edge:var(--ctp-overlay0)]">
        <Handle type="source" position={Position.Right} className="!opacity-0" isConnectable={false} />
        <Globe className="text-muted-foreground size-4 shrink-0" />
        World
      </div>
    </div>
  )
}

const externalIcons = { namespace: Boxes, destination: Server, cidr: Network, selector: Tags }
const externalKinds = { namespace: "Namespace", destination: "Destination", cidr: "IP block", selector: "Selector" }

// ExternalNode stands for something outside the environment: another namespace, a named
// destination, an IP block, or a namespace selector.
function ExternalNode({ data }: NodeProps<Node<ExternalNodeData>>) {
  const Icon = externalIcons[data.node.kind]
  const destinations = useContext(DestinationsContext)
  const dest = data.node.kind === "destination" ? destinations.get(data.node.id.replace(/^dest:/, "")) : undefined
  return (
    <div className="bg-muted/60 text-card-foreground flex w-56 cursor-pointer items-start gap-2 rounded-lg border border-dashed px-3 py-2 text-xs shadow-sm"
      title={data.node.detail ? `${data.node.label} (${data.node.detail})` : data.node.label}>
      <Handle type="target" position={Position.Left} className="!opacity-0" isConnectable={false} />
      <Handle type="source" position={Position.Right} className="!opacity-0" isConnectable={false} />
      <Icon className="text-muted-foreground mt-0.5 size-4 shrink-0" />
      <div className="grid min-w-0 flex-1">
        <span className="text-muted-foreground text-xs uppercase tracking-wide">{externalKinds[data.node.kind]}</span>
        <span className="truncate font-mono">{data.node.label}</span>
        {data.node.detail && <span className="text-muted-foreground truncate">{data.node.detail}</span>}
        {dest && (
          <span className="text-muted-foreground truncate font-mono text-xs" title={dest.cidrs.join("\n")}>
            {dest.cidrs.slice(0, 2).join(", ")}{dest.cidrs.length > 2 ? ` +${dest.cidrs.length - 2}` : ""}
          </span>
        )}
        {!!data.uses?.length && (
          <div className="mt-1 grid gap-0.5 border-t pt-1">
            {data.uses.map((u) => (
              <span key={u.app} className="flex min-w-0 items-center justify-between gap-2">
                <span className="truncate">{u.app}</span>
                <span className="text-muted-foreground shrink-0 font-mono text-xs">{u.ports}</span>
              </span>
            ))}
          </div>
        )}
      </div>
    </div>
  )
}

// DestinationsContext holds the admin-kept destinations, so their boxes can show addresses.
const DestinationsContext = createContext<Map<string, NetworkDestination>>(new Map())

type GroupNodeData = { label: string; instanceId: string; width: number; height: number; newer: number; importance: VersionImportance }

// UpgradeContext opens the upgrade of a template deploy.
const UpgradeContext = createContext<(instanceId: string) => void>(() => {})

// TemplateGroupNode is the box around the apps one deploy of a template made. Dragging it
// moves them together.
function TemplateGroupNode({ data }: NodeProps<Node<GroupNodeData>>) {
  const upgrade = useContext(UpgradeContext)
  return (
    <div className="pointer-events-none rounded-2xl border-2 border-dashed border-primary/40 bg-primary/[0.03]" style={{ width: data.width, height: data.height }}>
      <span className="text-muted-foreground pointer-events-auto absolute top-2 left-3 flex cursor-grab items-center gap-1.5 text-xs font-medium">
        <LayoutTemplate className="size-3.5 text-primary" /> {data.label}
        {data.newer > 0 && (
          <button type="button" onClick={(e) => { e.stopPropagation(); upgrade(data.instanceId) }}
            className={cn("nodrag focus-visible:ring-ring/60 min-h-6 cursor-pointer rounded-md border px-2 py-0.5 text-xs font-medium outline-none focus-visible:ring-2", importanceStyle[data.importance])}>
            v{data.newer} available{data.importance === "urgent" ? " · urgent" : ""}
          </button>
        )}
      </span>
    </div>
  )
}

const nodeTypes = { app: AppNode, world: WorldNode, external: ExternalNode, templateGroup: TemplateGroupNode }

// LabelLine is one line of an edge's label: a domain, an address, or the traffic's state.
// A line's mark says whether a public route serves: "ok" serves, "waiting" waits for a
// domain approval, "rejected" was refused. Lines without one are plain text. A line with
// an href is a link: a domain that serves opens in a new tab.
type RouteMark = "ok" | "waiting" | "rejected"
type LabelLine = { text: string; color?: string; mono?: boolean; title?: string; mark?: RouteMark; href?: string }

const markStyle: Record<RouteMark, { dot: string; text?: string }> = {
  ok: { dot: "bg-success" },
  waiting: { dot: "bg-warning", text: "text-warning" },
  rejected: { dot: "bg-destructive", text: "text-destructive line-through" },
}
type LabeledData = { lines?: LabelLine[] }

// Edges float: each end sits on the side of its node that faces the other node, so
// dragging a node keeps arrows short instead of looping back to a fixed handle. Edges that
// leave the same side of a node spread out along it, so they never sit on top of each other.
const sidePosition: Record<Side, Position> = { left: Position.Left, right: Position.Right, top: Position.Top, bottom: Position.Bottom }

function boxOf(n: InternalNode | undefined): Rect | null {
  if (!n?.measured.width || !n.measured.height) return null
  return { ...n.internals.positionAbsolute, width: n.measured.width, height: n.measured.height }
}

type Ends = { sx: number; sy: number; ss: Side; tx: number; ty: number; ts: Side }

// endAt is where an edge meets one of its nodes, spread among the node's other edges on that side.
function endAt(st: ReactFlowState, edgeId: string, node: string, other: string) {
  const box = boxOf(st.nodeLookup.get(node)), far = boxOf(st.nodeLookup.get(other))
  if (!box || !far) return null
  const p = borderPoint(box, far)
  const along = p.side === "left" || p.side === "right" ? "y" : "x"
  const siblings: { id: string; at: number }[] = []
  for (const e of st.edges) {
    if (e.hidden || (e.source !== node && e.target !== node)) continue
    const o = boxOf(st.nodeLookup.get(e.source === node ? e.target : e.source))
    if (!o || borderPoint(box, o).side !== p.side) continue
    siblings.push({ id: e.id, at: along === "y" ? o.y + o.height / 2 : o.x + o.width / 2 })
  }
  siblings.sort((a, b) => a.at - b.at || a.id.localeCompare(b.id))
  return spreadAlong(p, box, siblings.findIndex((x) => x.id === edgeId), siblings.length)
}

const sameEnds = (a: Ends | null, b: Ends | null) =>
  a === b || (!!a && !!b && a.sx === b.sx && a.sy === b.sy && a.ss === b.ss && a.tx === b.tx && a.ty === b.ty && a.ts === b.ts)

// HoverContext holds the node under the pointer, or the one keyboard focus is on. Its ingress and egress edges stand out
// and the rest fade, so you can see at a glance what talks to it and what it calls.
const HoverContext = createContext<string | null>(null)

// LabeledEdge draws a curve with a label of several lines, so an edge can carry the
// domains or addresses that reach an app along with whether traffic gets through.
function LabeledEdge({ id, source, target, sourceX, sourceY, targetX, targetY, sourcePosition, targetPosition, style, markerEnd, interactionWidth, data }: EdgeProps<Edge<LabeledData>>) {
  const floating = useStore(useCallback((st: ReactFlowState): Ends | null => {
    const a = endAt(st, id, source, target), b = endAt(st, id, target, source)
    return a && b ? { sx: a.x, sy: a.y, ss: a.side, tx: b.x, ty: b.y, ts: b.side } : null
  }, [id, source, target]), sameEnds)
  const ends = floating
    ? { sourceX: floating.sx, sourceY: floating.sy, sourcePosition: sidePosition[floating.ss], targetX: floating.tx, targetY: floating.ty, targetPosition: sidePosition[floating.ts] }
    : { sourceX, sourceY, sourcePosition, targetX, targetY, targetPosition }
  const [path, x, y] = getBezierPath({ ...ends, curvature: 0.15 })
  const hovered = useContext(HoverContext)
  // Relative to the hovered node: traffic into it is ingress, traffic out of it egress.
  const role = !hovered ? null : hovered === target ? "ingress" : hovered === source ? "egress" : "other"
  const lit = role === "ingress" || role === "egress"
  const width = Number(style?.strokeWidth ?? 1.5)
  const edgeStyle = {
    ...style, transition: "opacity 150ms, stroke-width 150ms",
    // A solid line needs dashes for its movement to show.
    ...(lit ? { strokeWidth: width + 1.5, strokeDasharray: style?.strokeDasharray ?? "8 4" } : role === "other" ? { opacity: 0.15 } : {}),
  }
  const lines = data?.lines ?? []
  return (
    <>
      <BaseEdge id={id} path={path} className={lit ? "edge-run" : undefined} style={edgeStyle} markerEnd={markerEnd} interactionWidth={interactionWidth} />
      {(lines.length > 0 || lit) && (
        <EdgeLabelRenderer>
          <div data-edge-label={id} className={cn("bg-card pointer-events-none absolute grid max-w-72 rounded border px-1.5 py-0.5 text-xs leading-snug shadow-sm transition-opacity",
            lit && "ring-foreground/40 z-10 ring-1", role === "other" && "opacity-20")}
            style={{ transform: `translate(-50%, -50%) translate(${x}px, ${y}px)` }}>
            {lit && (
              <span className="text-muted-foreground flex items-center gap-1 text-xs font-medium uppercase tracking-wide">
                {role === "ingress" ? <ArrowDownToLine className="size-2.5" /> : <ArrowUpFromLine className="size-2.5" />}{role}
              </span>
            )}
            {lines.map((l, i) => (
              <span key={i} className={cn("flex min-w-0 items-center gap-1", l.mark && markStyle[l.mark].text)} title={l.title ?? l.text}>
                {l.mark && <span aria-hidden className={cn("size-1.5 shrink-0 rounded-full", markStyle[l.mark].dot)} />}
                {l.href ? (
                  // The label ignores the pointer so the edge underneath gets it; links take it back.
                  <a href={l.href} target="_blank" rel="noopener noreferrer" onClick={(e) => e.stopPropagation()}
                    className={cn("nodrag nopan pointer-events-auto truncate underline-offset-2 hover:underline", l.mono && "font-mono")}
                    style={l.color ? { color: l.color } : undefined}>{l.text}</a>
                ) : (
                  <span className={cn("truncate", l.mono && "font-mono")} style={l.color && l.mark !== "waiting" && l.mark !== "rejected" ? { color: l.color } : undefined}>{l.text}</span>
                )}
              </span>
            ))}
          </div>
        </EdgeLabelRenderer>
      )}
    </>
  )
}

const edgeTypes = { labeled: LabeledEdge }

// addressLines lists where to call, a few at most, so a label stays small.
function addressLines(addrs: string[] | undefined): LabelLine[] {
  const list = addrs ?? []
  const shown: LabelLine[] = list.slice(0, 3).map((text) => ({ text, mono: true }))
  if (list.length > 3) shown.push({ text: `+${list.length - 3} more`, title: list.slice(3).join("\n") })
  return shown
}

// stateLine says whether a network policy lets the traffic through.
function stateLine(state: { removing: boolean; blocked: boolean; pending: boolean }, note = ""): LabelLine {
  if (state.removing) return { text: "closing on deploy", color: "var(--destructive)" }
  if (state.blocked) return { text: "blocked", color: "var(--warning)" }
  return { text: `reachable${state.pending ? " after deploy" : ""}${note}`, color: state.pending ? "var(--primary)" : "var(--success)" }
}

const slotStroke: Record<string, string> = { blue: "var(--ctp-blue)", green: "var(--ctp-green)" }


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

function layoutFor(apps: App[], links: PolicyLink[], external: External, positions: Positions, changeCounts: Record<string, number> = {}, scanning: { id: string }[] = []) {
  const nodes: Node[] = []
  const edges: Edge[] = []
  let world = false
  apps.forEach((app, i) => {
    const saved = positions[app.id]
    const pos = saved ?? { x: 360 + (i % 3) * 300, y: 80 + Math.floor(i / 3) * 200 }
    nodes.push({ id: app.id, type: "app", position: pos, data: { app, changeCount: changeCounts[app.id] ?? 0, scanning: scanning.some((s) => s.id === app.id) } })
    // Public domains reach the app from the World node: a green edge for the routes that
    // serve, and dashed amber and red edges for routes waiting for a domain approval or
    // rejected, so the lines themselves say whether traffic gets through.
    const traffic = slotTraffic(app)
    if (!app.spec.routes.length) return
    const liveColor = traffic?.live.slot ? slotStroke[traffic.live.slot] : undefined
    const markOf = (route: Route): RouteMark => {
      const n = app.endpointNotices?.find((x) => x.host === route.host && x.path === route.path)
      return n?.status === "rejected" ? "rejected" : n?.status === "pending" ? "waiting" : "ok"
    }
    const groups: Record<RouteMark, Route[]> = { ok: [], waiting: [], rejected: [] }
    for (const route of app.spec.routes) groups[markOf(route)].push(route)
    world = true
    // One label lists every route with its state, so two edges never stack their labels;
    // it sits on the first edge drawn, and the others are bare lines.
    const marked = Object.values(groups).filter((g) => g.length).length > 1
    const label: LabelLine[] = (["ok", "waiting", "rejected"] as const).flatMap((mark) => groups[mark].map((route): LabelLine => ({
      text: routeURL(route), mono: true, color: liveColor, mark: marked || mark !== "ok" ? mark : undefined,
      href: mark === "ok" ? `https://${routeURL(route)}` : undefined,
      title: mark === "waiting" ? `${routeURL(route)}: waiting for a domain approval, so it doesn't serve yet`
        : mark === "rejected" ? `${routeURL(route)}: rejected by whoever manages domains, so it doesn't serve` : `Open ${routeURL(route)}`,
    })))
    if (traffic) label.push({ text: traffic.live.label, color: liveColor })
    traffic?.preview?.forEach((p) => label.push({
      text: p.header ? `${p.url} + ${p.header}` : p.url, mono: true, color: slotStroke[traffic.preview!.slot],
      // A header preview can't be opened as a plain link: it needs the header sent.
      href: p.header ? undefined : `https://${p.url}`,
      title: p.header ? `${traffic.preview!.label}: ${p.url} with ${p.header}` : `Open the ${traffic.preview!.label}: ${p.url}`,
    }))
    if (traffic?.preview) label.push({ text: traffic.preview.label, color: slotStroke[traffic.preview.slot] })
    if (groups.waiting.length) label.push({ text: "waiting for approval", mark: "waiting" })
    if (groups.rejected.length) label.push({ text: "rejected", mark: "rejected" })
    let labelled = false
    for (const mark of ["ok", "waiting", "rejected"] as const) {
      const routes = groups[mark]
      if (!routes.length) continue
      const lines = labelled ? [] : label
      labelled = true
      const stroke = mark === "waiting" ? "var(--warning)" : mark === "rejected" ? "var(--destructive)" : liveColor ?? "var(--success)"
      edges.push({
        id: mark === "ok" ? `world->${app.id}` : `world->${app.id}:${mark}`, type: "labeled", source: "world", target: app.id,
        data: { lines, appId: app.id }, interactionWidth: 16,
        animated: mark === "ok" && (app.deployStatus === "pending" || !!traffic?.preview), selectable: false, deletable: false, focusable: false,
        markerEnd: { type: MarkerType.ArrowClosed, color: stroke },
        style: mark === "ok" ? { stroke, strokeWidth: 1.5 } : { stroke, strokeWidth: 1.5, strokeDasharray: "5 4" },
        ariaLabel: mark === "ok"
          ? `Public traffic reaches ${app.name} at ${routes.map(routeURL).join(", ")}`
          : `${routes.map(routeURL).join(", ")} ${mark === "waiting" ? "waits for a domain approval" : "was rejected"}, so it doesn't reach ${app.name}`,
      })
    }
  })
  if (world) {
    const appNodes = nodes.filter((n) => n.type === "app")
    const minX = appNodes.length ? Math.min(...appNodes.map((n) => n.position.x)) : 0
    const top = appNodes.length ? Math.min(...appNodes.map((n) => n.position.y)) : 80
    nodes.push({ id: "world", type: "world", position: positions.world ?? { x: minX - 420, y: top }, data: {}, selectable: false })
  }
  const names = new Map(apps.map((a) => [a.id, a.name]))
  links.forEach((l) => {
    const from = names.get(l.from) ?? "?", to = names.get(l.to) ?? "?"
    const state = l.state || l.liveState
    const pending = l.state !== l.liveState
    const removing = l.state === "" && l.liveState !== ""
    const partial = state !== "open"
    const color = removing ? "var(--destructive)" : partial ? "var(--warning)" : pending ? "var(--primary)" : "var(--success)"
    const why = state === "ingress-only" ? `${from}'s egress rules block it` : state === "egress-only" ? `${to}'s ingress rules don't allow it` : ""
    edges.push({
      id: `link:${l.from}->${l.to}`, type: "labeled", data: { link: l, lines: [...addressLines(l.addresses), stateLine({ removing, blocked: partial, pending })] }, interactionWidth: 16, source: l.from, target: l.to, animated: pending && !removing,
      selectable: false, deletable: false, focusable: false,
      markerEnd: { type: MarkerType.ArrowClosed, color },
      style: policyEdge(color, 2),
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
  const xs = nodes.map((n) => n.position.x), ys = nodes.map((n) => n.position.y)
  const minX = xs.length ? Math.min(...xs) : 0, maxX = xs.length ? Math.max(...xs) : 0, top = ys.length ? Math.min(...ys) : 80
  let left = 0
  // Who calls each destination, and on which ports, as their egress rules say.
  const usesOf = (n: ExternalNodeInfo) => {
    if (n.kind !== "destination") return undefined
    const destId = n.id.replace(/^dest:/, "")
    return apps.flatMap((a) => {
      const peers = (a.spec.network?.egress ?? []).flatMap((r) => r.peers).filter((p) => p.kind === "destination" && p.destination === destId)
      if (!peers.length) return []
      const all = peers.some((p) => !p.ports?.length)
      const ports = all ? "all ports" : [...new Set(peers.flatMap((p) => p.ports ?? []).map((p) => `${p.port}${p.endPort ? `-${p.endPort}` : ""}${p.protocol !== "TCP" ? `/${p.protocol}` : ""}`))].join(", ")
      return [{ app: a.name, ports }]
    })
  }
  let rightY = top
  external.nodes.forEach((n) => {
    const id = `ext:${n.id}`
    const uses = usesOf(n)
    // A destination's box grows with the apps it lists.
    const h = 70 + (uses?.length ?? 0) * 16
    const fallback = inboundOnly.has(n.id) ? { x: minX - 320, y: top + left++ * 90 } : { x: maxX + 400, y: (rightY += h + 20) - h - 20 }
    nodes.push({ id, type: "external", position: positions[id] ?? fallback, data: { node: n, blocked: external.links.filter((l) => l.node === n.id && l.state === "blocked"), uses }, selectable: false })
  })
  const labels = new Map(external.nodes.map((n) => [n.id, n.label]))
  const kinds = new Map(external.nodes.map((n) => [n.id, n.kind]))
  external.links.forEach((l) => {
    const app = names.get(l.app) ?? "?", other = labels.get(l.node) ?? "?"
    const ext = `ext:${l.node}`
    const state = l.state || l.liveState
    const pending = l.state !== l.liveState
    const removing = l.state === "" && l.liveState !== ""
    const blocked = state === "blocked"
    const color = removing ? "var(--destructive)" : blocked ? "var(--warning)" : pending ? "var(--primary)" : "var(--success)"
    const [from, to] = l.direction === "in" ? [other, app] : [app, other]
    const theirs = l.theirs?.length ? ` Allowed on their side by ${l.theirs.join(", ")}.` : ""
    edges.push({
      id: `ext:${l.node}:${l.app}:${l.direction}`, type: "labeled", interactionWidth: 16,
      // A destination's addresses and ports are in its box, so its edge only says the state.
      data: { ext: l, lines: [...(kinds.get(l.node) === "destination" ? [] : addressLines(l.addresses)), stateLine({ removing, blocked, pending }, !l.ours && l.theirs?.length ? " · their policy" : "")] },
      source: l.direction === "in" ? ext : l.app, target: l.direction === "in" ? l.app : ext,
      animated: pending && !removing, selectable: false, deletable: false, focusable: false,
      markerEnd: { type: MarkerType.ArrowClosed, color },
      style: policyEdge(color, 1.5),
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
// that are references themselves) and secret names, and every app's system variables.
function referencesFor(apps: App[], secretNames: Record<string, string[]>, self: string): string[] {
  const out: string[] = []
  for (const a of apps) {
    for (const v of a.systemVariables ?? []) out.push(`${a.name}.${v.name}`)
    if (a.id === self) continue
    for (const [k, v] of Object.entries(a.spec.variables)) if (!refPattern.test(v)) out.push(`${a.name}.${k}`)
    for (const k of secretNames[a.id] ?? []) out.push(`${a.name}.${k}`)
  }
  return out.sort()
}

function fetchApps(projectId: string, envId: string) {
  return api.get<{ apps: App[]; repoApps: string[]; repoSources?: Record<string, RepoSource>; builds?: Record<string, LatestBuild>; liveRuns?: Record<string, LiveRun>; secretNames?: Record<string, string[]>; links: PolicyLink[]; external?: External; autoDeploy?: Record<string, AutoDeployStatus>; security?: Record<string, ScanSummary>; alerts?: Record<string, AlertFlagData[]>; positions: Positions; templateInstances?: TemplateInstance[]; endpoints?: EndpointNotice[] }>(`/projects/${projectId}/environments/${envId}/apps`)
      .then((r) => ({ ...r, apps: r.apps.map((a) => ({ ...a, fromRepo: r.repoApps.includes(a.id), source: r.repoSources?.[a.id], build: r.builds?.[a.id], liveRun: r.liveRuns?.[a.id], autoDeploy: r.autoDeploy?.[a.id], security: r.security?.[a.id], alerts: r.alerts?.[a.id], endpointNotices: r.endpoints?.filter((n) => n.appId === a.id) })) }))
}

function useApps(projectId: string, envId: string | undefined) {
  return useQuery({
    queryKey: ["apps", envId],
    enabled: !!envId,
    queryFn: () => fetchApps(projectId, envId!),
    refetchInterval: 15_000, // A safety net; live events do the real work.
  })
}

// useEnvironmentHealth is each environment's health, for the dots in the environment
// picker. The current environment's apps are read anyway; the others' once a minute.
function useEnvironmentHealth(projectId: string, envs: Environment[] | undefined) {
  const results = useQueries({
    queries: (envs ?? []).map((e) => ({
      queryKey: ["apps", e.id],
      queryFn: () => fetchApps(projectId, e.id),
      refetchInterval: 60_000,
      staleTime: 30_000,
    })),
  })
  const out = new Map<string, { tone: StatusTone; label: string }>()
  ;(envs ?? []).forEach((e, i) => {
    const apps = results[i]?.data?.apps
    if (apps) out.set(e.id, environmentHealth(apps))
  })
  return out
}

// HealthDot is an environment's health as a dot, named for screen readers and on hover.
function HealthDot({ health }: { health?: { tone: StatusTone; label: string } }) {
  if (!health) return <span aria-hidden className="bg-muted-foreground/30 size-2 shrink-0 rounded-full" />
  return <span role="img" aria-label={health.label} title={health.label} className={cn("size-2 shrink-0 rounded-full", healthDot[health.tone], health.tone === "progress" && "animate-pulse")} />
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

type Requests = { requests: DeployRequest[]; requested: boolean; requireApproval: boolean; allowSelfApproval: boolean; approveBaseUpdates: boolean }

// useRequests also follows the app list, since an edit changes whether the changes are
// already waiting for approval.
function useRequests(base: string | undefined, appsUpdatedAt: number) {
  return useQuery({
    queryKey: ["requests", base, appsUpdatedAt], enabled: !!base, refetchInterval: 5000,
    queryFn: () => api.get<Requests>(`${base}/requests`),
    placeholderData: (prev) => prev,
  })
}

function Canvas({ me, projectId, env, onCreate, onTemplate, onUpgrade, freeSpot, selectedId, setSelectedId }: {
  onUpgrade: (instanceId: string) => void // Reviews a newer version of a template deploy
  freeSpot: { current: (() => { x: number; y: number }) | null } // Set to where a new group fits, below the apps
  onTemplate: (at?: { x: number; y: number }) => void // Deploys a template, its group placed at a canvas point
  me: Me; projectId: string; env: Environment; onCreate: (step?: CreateStep) => void
  selectedId: string | null; setSelectedId: (id: string | null) => void
}) {
  const queryClient = useQueryClient()
  const base = `/projects/${projectId}/environments/${env.id}`
  const { fitView, getNodes, getViewport, screenToFlowPosition } = useReactFlow()
  const [hoveredNode, setHoveredNode] = useState<string | null>(null)
  const [focusedNode, setFocusedNode] = useState<string | null>(null)
  const data = useApps(projectId, env.id)
  // Apps deleted in the last days, which can still be restored.
  const deleted = useQuery({
    queryKey: ["deleted-apps", env.id],
    queryFn: () => api.get<{ apps: { appId: string; name: string; deletedAt: string; deletedByEmail: string | null }[] }>(`${base}/deleted-apps`).then((r) => r.apps),
  })
  const [inspectorTab, setInspectorTab] = useState<string | undefined>(undefined)
  const [searchParams] = useSearchParams()
  const openTab = useRef<string | undefined>(undefined) // The tab a click asked for, kept across the switch
  // A link can open an app at a tab with ?app=&tab=. It holds until another app is picked,
  // so running this effect twice, as development mode does, still lands on it.
  const linkTab = useRef({ app: searchParams.get("app"), tab: searchParams.get("tab") ?? undefined })
  useEffect(() => {
    if (selectedId !== linkTab.current.app) linkTab.current.tab = undefined
    setInspectorTab(openTab.current ?? linkTab.current.tab)
    openTab.current = undefined
  }, [selectedId])
  // Boxes for things outside the environment open what's known about them.
  const [foreignNode, setForeignNode] = useState<ExternalNodeInfo | null>(null)
  const [destinationNode, setDestinationNode] = useState<ExternalNodeInfo | null>(null)
  const openNode = (nodeId: string) => {
    const node = data.data?.external?.nodes.find((n) => n.id === nodeId)
    if (node?.kind === "destination") setDestinationNode(node)
    else setForeignNode(node ?? null)
  }
  useLiveEvents(projectId, env.id)
  const canWrite = can(me, "app:write", projectId, env?.name)
  const [nodes, setNodes, onNodesChange] = useNodesState<Node>([])
  const [edges, setEdges, onEdgesChange] = useEdgesState<Edge>([])
  const selectedRef = useRef(selectedId)
  useEffect(() => { selectedRef.current = selectedId }, [selectedId])
  const inspectorTabRef = useRef(inspectorTab)
  useEffect(() => { inspectorTabRef.current = inspectorTab }, [inspectorTab])
  const pane = useRef<HTMLDivElement>(null)
  const dragged = useRef<Positions>({})
  const fitted = useRef(false)
  const shown = useRef<Set<string> | null>(null) // The apps on the canvas, once it has loaded
  const dark = document.documentElement.classList.contains("dark")
  const [settings, setSettings] = useState<CanvasSettings>(readSettings)
  const updateSettings = useCallback((change: Partial<CanvasSettings>) => setSettings((cur) => {
    const next = { ...cur, ...change }
    saveSettings(next)
    return next
  }), [])
  const directionRef = useRef(settings.direction)
  useEffect(() => { directionRef.current = settings.direction }, [settings.direction])

  const changes = useChanges(base, data.dataUpdatedAt)
  const { scanning } = useGateProgress(base, changes.data, data.data?.apps)
  const layout = useMemo(
    () => layoutFor(data.data?.apps ?? [], data.data?.links ?? [], data.data?.external ?? noExternal, data.data?.positions ?? {}, countChanges(changes.data).byApp, scanning),
    [data.data, changes.data, scanning],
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
      const panel = Math.max(window.innerWidth * (inspectorTabRef.current === "observability" ? 0.8 : 0.6), 576) // As wide as the app inspector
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

  // With network policies hidden, only apps and the World node (public traffic) show.
  // Hidden nodes keep their place, so they come back where they were.
  // The flag is set both ways, since nodes read back from React Flow carry it.
  // A template deployed without a point on the canvas goes below everything already there.
  useEffect(() => {
    freeSpot.current = () => {
      const apps = getNodes().filter((n) => n.type === "app")
      if (apps.length === 0) return { x: 0, y: 0 }
      return { x: Math.min(...apps.map((n) => n.position.x)), y: Math.max(...apps.map((n) => n.position.y + (n.measured?.height ?? 130))) + 120 }
    }
    return () => { freeSpot.current = null }
  }, [freeSpot, getNodes])
  const instances = data.data?.templateInstances
  const destinationList = useQuery({
    queryKey: ["network-destinations"],
    queryFn: () => api.get<{ destinations: NetworkDestination[] }>("/network-destinations").then((r) => r.destinations),
    staleTime: 60_000,
  })
  const destinationMap = useMemo(() => new Map((destinationList.data ?? []).map((d) => [d.id, d])), [destinationList.data])
  const shownNodes = useMemo(() => {
    const shown = nodes.map((n) => n.type === "external" && !!n.hidden !== !settings.policies ? { ...n, hidden: !settings.policies } : n)
    return [...groupFrames(shown, instances ?? [], canWrite), ...shown]
  }, [nodes, settings.policies, instances, canWrite])
  const shownEdges = useMemo(() => edges.map((e) => isPolicyEdge(e) && !!e.hidden !== !settings.policies ? { ...e, hidden: !settings.policies } : e), [edges, settings.policies])

  useEffect(() => {
    if (!fitted.current && layout.nodes.length > 0) {
      fitted.current = true
      requestAnimationFrame(() => fitView({ padding: 0.2, maxZoom: 1 }))
    }
  }, [layout, fitView])

  // Moves on the canvas (drags, auto layout, turning the layout) can be undone and redone.
  // Each entry is where every node was, and which way the layout ran, before or after one move.
  const history = useRef<{ past: Snapshot[]; future: Snapshot[] }>({ past: [], future: [] })
  const [canTravel, setCanTravel] = useState({ undo: false, redo: false })
  const setHistory = useCallback((h: { past: Snapshot[]; future: Snapshot[] }) => {
    history.current = h
    setCanTravel({ undo: h.past.length > 0, redo: h.future.length > 0 })
  }, [])
  const snapshot = useCallback((): Snapshot => ({ positions: positionsOf(getNodes()), direction: directionRef.current }), [getNodes])
  const remember = useCallback((before: Snapshot) => setHistory({ past: [...history.current.past.slice(-49), before], future: [] }), [setHistory])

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
    const now = snapshot()
    setHistory(to === "undo"
      ? { past: past.slice(0, -1), future: [...future, now] }
      : { past: [...past, now], future: future.slice(0, -1) })
    if (target.direction !== now.direction) updateSettings({ direction: target.direction })
    moveTo(target.positions)
  }, [moveTo, setHistory, snapshot, updateSettings])

  // arrange lays out what's on screen: with network policies hidden, apps are placed only
  // by their public traffic, and hidden nodes stay where they were.
  const arrange = (direction: Direction = settings.direction) => {
    const current = getNodes().filter((n) => !n.hidden)
    if (!current.length) return
    // Labels as drawn, in canvas units, so the layout leaves them room.
    const zoom = getViewport().zoom || 1
    const labels: Record<string, Size> = {}
    pane.current?.querySelectorAll<HTMLElement>("[data-edge-label]").forEach((el) => {
      const r = el.getBoundingClientRect()
      if (r.width) labels[el.dataset.edgeLabel!] = { width: r.width / zoom, height: r.height / zoom }
    })
    const target = autoLayout(current, shownEdges.filter((e) => !e.hidden), labels, direction)
    const show = () => requestAnimationFrame(() => fitView({ padding: 0.2, maxZoom: 1, duration: 400 }))
    const before = snapshot()
    if (direction !== settings.direction) updateSettings({ direction })
    else if (current.every((n) => !target[n.id] || (Math.abs(target[n.id].x - n.position.x) < 1 && Math.abs(target[n.id].y - n.position.y) < 1))) {
      show() // Already tidy
      return
    }
    remember(before)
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

  // Several apps can be selected, to move or delete them together.
  const selectedCount = nodes.filter((n) => n.type === "app" && n.selected).length
  const clearSelection = useCallback(() => setNodes((ns) => ns.map((n) => n.selected ? { ...n, selected: false } : n)), [setNodes])
  useEffect(() => {
    if (selectedCount < 2) return
    function onKey(e: KeyboardEvent) {
      // Fields, dialogs and menus use Escape to close themselves.
      if (e.key !== "Escape" || e.defaultPrevented || (e.target as HTMLElement).closest("input, textarea, select, [contenteditable=true], [role=dialog], [role=menu], [role=listbox]")) return
      // A focused card would otherwise take the key first and only unselect itself.
      e.stopPropagation()
      clearSelection()
    }
    window.addEventListener("keydown", onKey, true)
    return () => window.removeEventListener("keydown", onKey, true)
  }, [selectedCount, clearSelection])

  const dragStart = useRef<Snapshot | null>(null)
  // Dragging a template's box moves its apps by as much as the box moved.
  const groupDrag = useRef<{ from: { x: number; y: number }; members: Map<string, { x: number; y: number }> } | null>(null)
  const onNodeDragStart = useCallback((_: unknown, node: Node) => {
    dragStart.current = snapshot()
    groupDrag.current = null
    if (node.type !== "templateGroup") return
    const id = (node.data as GroupNodeData).instanceId
    const members = new Map(getNodes().filter((n) => n.type === "app" && (n.data as AppNodeData).app.templateInstance === id).map((n) => [n.id, n.position]))
    groupDrag.current = { from: node.position, members }
  }, [snapshot, getNodes])
  const onNodeDrag = useCallback((_: unknown, node: Node) => {
    const g = groupDrag.current
    if (!g || node.type !== "templateGroup") return
    const dx = node.position.x - g.from.x, dy = node.position.y - g.from.y
    setNodes((ns) => ns.map((n) => {
      const start = g.members.get(n.id)
      return start ? { ...n, position: { x: start.x + dx, y: start.y + dy } } : n
    }))
  }, [setNodes])
  const onNodeDragStop = useCallback(() => {
    const before = dragStart.current
    dragStart.current = null
    const was = before?.positions ?? {}
    const moved = before && getNodes().some((n) => was[n.id] && (was[n.id].x !== n.position.x || was[n.id].y !== n.position.y))
    if (moved) remember(before)
    window.clearTimeout(saveTimer.current)
    saveTimer.current = window.setTimeout(() => persist(positionsOf(getNodes())), 800)
  }, [getNodes, persist, remember])

  const canPolicies = can(me, "app:write", projectId, env?.name)
  // Dropping a link from one app onto another lets the first call the second. A connection's
  // menu opens the same dialog to edit it.
  // The pair stays after closing, so the dialog keeps its text while it fades out.
  const [destinationFor, setDestinationFor] = useState<string | null>(null) // An app whose link was dropped on empty canvas, or that asked to call a destination
  const [destinationPick, setDestinationPick] = useState<string | null>(null) // The destination to start with ticked
  const [linking, setLinking] = useState<{ from: string; to?: string; destination?: string; open: boolean } | null>(null)
  const [edgeMenu, setEdgeMenu] = useState<{ x: number; y: number; link?: PolicyLink; ext?: ExternalLink } | null>(null)
  const isValidConnection = useCallback((c: Connection | Edge) =>
    c.source !== c.target && getNodes().find((n) => n.id === c.target)?.type === "app", [getNodes])
  const appName = (id: string) => data.data?.apps.find((a) => a.id === id)?.name ?? "the app"

  const disconnect = async (from: string, to: Parameters<typeof removeConnection>[2], what: string) => {
    try {
      await removeConnection(base, from, to)
      toast.success(`${what}. Deploy to apply it.`)
    } catch (e) {
      toast.error((e as Error).message)
    }
    await queryClient.invalidateQueries({ queryKey: ["apps", env.id] })
  }
  const removeExternal = (l: ExternalLink) => {
    const other = data.data?.external?.nodes.find((n) => n.id === l.node)?.label ?? "it"
    return disconnect(l.app, { node: l.node, direction: l.direction }, l.direction === "in" ? `${other} can't call ${appName(l.app)} any more` : `${appName(l.app)} can't call ${other} any more`)
  }
  // A click, or a right click, on a connection opens its menu where the pointer is.
  const openEdgeMenu = (e: React.MouseEvent, edge: Edge) => {
    const d = edge.data as { link?: PolicyLink; ext?: ExternalLink } | undefined
    if (!d?.link && !d?.ext) return false
    const box = pane.current?.getBoundingClientRect()
    setMenuAt(null)
    setAppMenu(null)
    setEdgeMenu({ x: e.clientX - (box?.left ?? 0), y: e.clientY - (box?.top ?? 0), link: d.link, ext: d.ext })
    return true
  }

  const [menuAt, setMenuAt] = useState<{ x: number; y: number; flow?: { x: number; y: number } } | null>(null)
  // The menu a right click on an app opens, and what its items lead to.
  const [appMenu, setAppMenu] = useState<{ x: number; y: number; appId: string } | null>(null)
  // Where focus goes when a menu opened from the keyboard or a button closes.
  const menuReturn = useRef<HTMLElement | null>(null)
  const openAppMenuAt = useCallback((appId: string, from: HTMLElement) => {
    const box = pane.current?.getBoundingClientRect()
    const r = from.getBoundingClientRect()
    menuReturn.current = from
    setMenuAt(null)
    setAppMenu({ x: r.left - (box?.left ?? 0), y: r.bottom - (box?.top ?? 0), appId })
  }, [])
  // The menu key, or Shift+F10, on a focused app opens its menu like a right click does.
  const failed = data.isError
  useEffect(() => {
    const el = pane.current
    if (!el) return
    function onKey(e: KeyboardEvent) {
      if (e.key !== "ContextMenu" && !(e.shiftKey && e.key === "F10")) return
      const node = (e.target as HTMLElement).closest<HTMLElement>(".react-flow__node-app")
      if (!node?.dataset.id) return
      e.preventDefault()
      openAppMenuAt(node.dataset.id, node)
    }
    el.addEventListener("keydown", onKey)
    return () => el.removeEventListener("keydown", onKey)
  }, [openAppMenuAt, failed])
  // Keyboard focus on a node highlights its links like hovering it does. A click focuses a
  // node too, but that isn't :focus-visible, so a clicked node doesn't stay lit.
  useEffect(() => {
    const el = pane.current
    if (!el) return
    const idOf = (t: EventTarget | null) => (t as HTMLElement | null)?.closest<HTMLElement>(".react-flow__node")?.dataset.id ?? null
    const onIn = (e: FocusEvent) => setFocusedNode((e.target as HTMLElement).matches(":focus-visible") ? idOf(e.target) : null)
    const onOut = () => setFocusedNode(null)
    el.addEventListener("focusin", onIn)
    el.addEventListener("focusout", onOut)
    return () => { el.removeEventListener("focusin", onIn); el.removeEventListener("focusout", onOut) }
  }, [failed])
  const [logsFor, setLogsFor] = useState<string | null>(null) // An app whose logs open once its panel is up
  const [duplicating, setDuplicating] = useState<App | null>(null)
  const [volumeFor, setVolumeFor] = useState<string | null>(null)
  const [manifestsFor, setManifestsFor] = useState<string | null>(null)
  const [configFileFor, setConfigFileFor] = useState<{ appId: string; at: ConfigFileAt } | null>(null)
  const openConfigFile = useCallback((appId: string, at: ConfigFileAt) => setConfigFileFor({ appId, at }), [])
  const [groupMenu, setGroupMenu] = useState<{ x: number; y: number; instance: string; label: string } | null>(null)
  const dismiss = async (instance: string, version: number) => {
    try {
      await api.post(`${base}/template-instances/${instance}/dismiss`, { version })
      await refresh()
    } catch (e) {
      toast.error((e as Error).message)
    }
  }
  const ungroup = async (instance: string) => {
    try {
      await api.post(`${base}/template-instances/${instance}/ungroup`)
      await refresh()
    } catch (e) {
      toast.error((e as Error).message)
    }
  }
  // The volume drawer and the app panel take the same place, so one closes the other.
  const openVolume = useCallback((appId: string) => { setSelectedId(null); setVolumeFor(appId) }, [setSelectedId])
  const [deleting, setDeleting] = useState<App | null>(null)
  const [deletingSeveral, setDeletingSeveral] = useState<App[] | null>(null)
  const [stopping, setStopping] = useState<App | null>(null)
  const [redeploying, setRedeploying] = useState<App | null>(null)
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
  const canLogs = can(me, "app:observability", projectId, env?.name)
  const canDelete = can(me, "app:delete", projectId, env?.name)
  const canDeploy = can(me, "app:deploy", projectId, env?.name)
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
  const selectedApps = nodes.filter((n) => n.type === "app" && n.selected).map((n) => (n.data as AppNodeData).app)
  // The menu of one of several selected apps acts on all of them.
  const menuSeveral = selectedApps.length > 1 && selectedApps.some((a) => a.id === menuApp?.id)
  // What the open menu's app may be allowed to call: the other apps, and the named destinations.
  const otherApps = menuApp ? apps.filter((a) => a.id !== menuApp.id) : []
  const callable = destinationList.data ?? []
  // What it's connected to already, so a connection can be edited without a pointer too.
  const menuLinks = menuApp ? (data.data?.links ?? []).filter((l) => l.state && (l.from === menuApp.id || l.to === menuApp.id)) : []
  const menuDestinations = menuApp ? callable.filter((d) => destinationPorts(menuApp, d.id)) : []
  const reachedDestinations = new Set((menuApp?.spec.network?.egress ?? []).flatMap((r) => r.peers)
    .filter((p) => p.kind === "destination" && !p.ports?.length).map((p) => p.destination))
  const refresh = () => queryClient.invalidateQueries({ queryKey: ["apps", env.id] })

  return (
    <div ref={pane} className="relative min-h-0 flex-1">
      <DropdownMenu open={menuAt !== null} onOpenChange={(v) => !v && setMenuAt(null)} modal={false}>
        <DropdownMenuTrigger asChild>
          <span aria-hidden className="pointer-events-none absolute size-0" style={{ left: menuAt?.x ?? 0, top: menuAt?.y ?? 0 }} />
        </DropdownMenuTrigger>
        <DropdownMenuContent align="start" className="w-52">
          <DropdownMenuGroup>
            <DropdownMenuLabel className="text-muted-foreground text-xs font-normal">New app</DropdownMenuLabel>
            <DropdownMenuItem onSelect={() => onCreate("repo")}><GitBranch /> From a repo</DropdownMenuItem>
            <DropdownMenuItem onSelect={() => onCreate("image")}><Package /> From an image</DropdownMenuItem>
            <DropdownMenuItem onSelect={() => onTemplate(menuAt?.flow)}><LayoutTemplate /> From a template</DropdownMenuItem>
          </DropdownMenuGroup>
          {canDelete && (deleted.data?.length ?? 0) > 0 && (
            <>
              <DropdownMenuSeparator />
              <DropdownMenuSub>
                <DropdownMenuSubTrigger><Undo2 /> Recently deleted</DropdownMenuSubTrigger>
                <DropdownMenuSubContent className="max-h-80 w-60 overflow-y-auto">
                  <DropdownMenuGroup>
                    {deletedTogether(deleted.data!).map((group) => (
                      <DropdownMenuItem key={group[0].deletedAt} title={group.map((d) => d.name).join(", ")}
                        onSelect={() => void restoreApps(base, group.map((d) => d.appId), () => { void refresh(); void deleted.refetch() })}>
                        <Undo2 /> <span className="truncate">Restore {group.length} deleted together</span>
                      </DropdownMenuItem>
                    ))}
                    {deleted.data!.map((d) => (
                      <DropdownMenuItem key={d.appId} title={`Deleted ${new Date(d.deletedAt).toLocaleString()}${d.deletedByEmail ? ` by ${d.deletedByEmail}` : ""}`}
                        onSelect={() => void restoreApp(base, { id: d.appId, name: d.name }, () => { void refresh(); void deleted.refetch() })}>
                        <Undo2 /> <span className="truncate">Restore {d.name}</span>
                      </DropdownMenuItem>
                    ))}
                  </DropdownMenuGroup>
                </DropdownMenuSubContent>
              </DropdownMenuSub>
            </>
          )}
        </DropdownMenuContent>
      </DropdownMenu>
      <DropdownMenu open={menuApp !== null} onOpenChange={(v) => !v && setAppMenu(null)} modal={false}>
        <DropdownMenuTrigger asChild>
          <span aria-hidden className="pointer-events-none absolute size-0" style={{ left: appMenu?.x ?? 0, top: appMenu?.y ?? 0 }} />
        </DropdownMenuTrigger>
        {menuApp && menuSeveral && (
          <DropdownMenuContent align="start" className="w-60">
            <DropdownMenuGroup>
              <DropdownMenuLabel className="text-muted-foreground text-xs font-normal">{selectedApps.length} apps selected</DropdownMenuLabel>
              {canDelete && <DropdownMenuItem variant="destructive" onSelect={() => setDeletingSeveral(selectedApps)}><Trash2 /> Delete {selectedApps.length} apps</DropdownMenuItem>}
              <DropdownMenuItem onSelect={clearSelection}>Clear selection</DropdownMenuItem>
            </DropdownMenuGroup>
          </DropdownMenuContent>
        )}
        {menuApp && !menuSeveral && (
          <DropdownMenuContent align="start" className="w-60"
            onCloseAutoFocus={(e) => { if (menuReturn.current?.isConnected) { e.preventDefault(); menuReturn.current.focus() } }}>
            <DropdownMenuLabel className="text-muted-foreground truncate text-xs font-normal">{menuApp.name}</DropdownMenuLabel>
            {/* Items someone can never use are left out; ones that wait on the app's state say why. */}
            {canLogs && (
              <DropdownMenuItem disabled={menuApp.deployedRevision === null}
                onSelect={() => { openApp(menuApp.id, "deploys"); setLogsFor(menuApp.id) }}>
                <ScrollText /> Logs
                {menuApp.deployedRevision === null && <MenuHint>Not deployed yet</MenuHint>}
              </DropdownMenuItem>
            )}
            {menuApp.fromRepo && <DropdownMenuItem onSelect={() => openApp(menuApp.id, "builds")}><Hammer /> Builds</DropdownMenuItem>}
            <DropdownMenuItem onSelect={() => openApp(menuApp.id, "settings")}><Settings2 /> Settings</DropdownMenuItem>
            <DropdownMenuItem onSelect={() => openApp(menuApp.id, "variables")}><Braces /> Variables</DropdownMenuItem>
            {can(me, "manifest:read") && <DropdownMenuItem onSelect={() => setManifestsFor(menuApp.id)}><FileCode /> Manifests</DropdownMenuItem>}
            <DropdownMenuSeparator />
            <DropdownMenuSub>
              <DropdownMenuSubTrigger><Network /> Network</DropdownMenuSubTrigger>
              <DropdownMenuSubContent className="w-60">
                <DropdownMenuItem onSelect={() => { openApp(menuApp.id, "settings"); setNetworkingFocus({ id: "networking", nonce: Date.now() }) }}>
                  <Globe /> Endpoints
                </DropdownMenuItem>
                {menuLinks.length + menuDestinations.length > 0 && (
                  <DropdownMenuSub>
                    <DropdownMenuSubTrigger><Waypoints /> Connections</DropdownMenuSubTrigger>
                    <DropdownMenuSubContent className="max-h-80 w-60 overflow-y-auto">
                      {menuLinks.map((l) => (
                        <DropdownMenuItem key={`${l.from}>${l.to}`} onSelect={() => setLinking({ from: l.from, to: l.to, open: true })}>
                          {l.from === menuApp.id ? <ArrowUpFromLine /> : <ArrowDownToLine />}
                          <span className="truncate">{l.from === menuApp.id ? `Calls ${appName(l.to)}` : `Called by ${appName(l.from)}`}</span>
                          {l.state !== "open" && <MenuHint>Blocked</MenuHint>}
                        </DropdownMenuItem>
                      ))}
                      {menuDestinations.map((d) => (
                        <DropdownMenuItem key={d.id} onSelect={() => setLinking({ from: menuApp.id, destination: d.id, open: true })}>
                          <ArrowUpFromLine /> <span className="truncate">Calls {d.name}</span>
                        </DropdownMenuItem>
                      ))}
                    </DropdownMenuSubContent>
                  </DropdownMenuSub>
                )}
                {canPolicies && (otherApps.length > 0 || callable.length > 0) && (
                  <DropdownMenuSub>
                    <DropdownMenuSubTrigger><ArrowRight /> Allow this app to call</DropdownMenuSubTrigger>
                    <DropdownMenuSubContent className="max-h-80 w-60 overflow-y-auto">
                      {otherApps.length > 0 && <DropdownMenuLabel className="text-muted-foreground text-xs font-normal">Apps</DropdownMenuLabel>}
                      {otherApps.map((a) => (
                        <DropdownMenuItem key={a.id} onSelect={() => setLinking({ from: menuApp.id, to: a.id, open: true })}>
                          <span className="truncate">{a.name}</span>
                        </DropdownMenuItem>
                      ))}
                      {otherApps.length > 0 && callable.length > 0 && <DropdownMenuSeparator />}
                      {callable.length > 0 && <DropdownMenuLabel className="text-muted-foreground text-xs font-normal">Destinations</DropdownMenuLabel>}
                      {callable.map((d) => {
                        const done = d.defaultEgress || reachedDestinations.has(d.id)
                        return (
                          <DropdownMenuItem key={d.id} disabled={done} onSelect={() => { setDestinationPick(d.id); setDestinationFor(menuApp.id) }}>
                            <span className="truncate">{d.name}</span>
                            {done && <MenuHint>{d.defaultEgress ? "Always allowed" : "Allowed"}</MenuHint>}
                          </DropdownMenuItem>
                        )
                      })}
                    </DropdownMenuSubContent>
                  </DropdownMenuSub>
                )}
              </DropdownMenuSubContent>
            </DropdownMenuSub>
            {(menuApp.spec.volume || canWrite) && (
              <>
                <DropdownMenuSeparator />
                {menuApp.spec.volume
                  ? <DropdownMenuItem onSelect={() => openVolume(menuApp.id)}><HardDrive /> Volume</DropdownMenuItem>
                  : canWrite && <DropdownMenuItem onSelect={() => setVolumeFor(menuApp.id)}><HardDrive /> Attach volume</DropdownMenuItem>}
                {canWrite && <DropdownMenuItem onSelect={() => openConfigFile(menuApp.id, "new")}><FileText /> Add config file</DropdownMenuItem>}
              </>
            )}
            {(canWrite || canDeploy) && (
              <>
                <DropdownMenuSeparator />
                {canWrite && <DropdownMenuItem onSelect={() => setDuplicating(menuApp)}><Copy /> Duplicate</DropdownMenuItem>}
                {canDeploy && (
                  <DropdownMenuItem disabled={menuApp.deployedRevision === null || !!menuApp.stoppedAt} onSelect={() => setRedeploying(menuApp)}>
                    <RefreshCw /> Redeploy
                    {menuApp.deployedRevision === null ? <MenuHint>Not deployed yet</MenuHint> : menuApp.stoppedAt ? <MenuHint>Shut down</MenuHint> : null}
                  </DropdownMenuItem>
                )}
                {canDeploy && (menuApp.stoppedAt ? (
                  <DropdownMenuItem onSelect={() => void start(menuApp)}><Power /> Start</DropdownMenuItem>
                ) : (
                  <DropdownMenuItem disabled={menuApp.deployedRevision === null} onSelect={() => setStopping(menuApp)}>
                    <Power /> Shut down
                    {menuApp.deployedRevision === null && <MenuHint>Not deployed yet</MenuHint>}
                  </DropdownMenuItem>
                ))}
              </>
            )}
            {canDelete && (
              <>
                <DropdownMenuSeparator />
                <DropdownMenuItem variant="destructive" onSelect={() => setDeleting(menuApp)}><Trash2 /> Delete app</DropdownMenuItem>
              </>
            )}
          </DropdownMenuContent>
        )}
      </DropdownMenu>
      <DropdownMenu open={groupMenu !== null} onOpenChange={(v) => !v && setGroupMenu(null)} modal={false}>
        <DropdownMenuTrigger asChild>
          <span aria-hidden className="pointer-events-none absolute size-0" style={{ left: groupMenu?.x ?? 0, top: groupMenu?.y ?? 0 }} />
        </DropdownMenuTrigger>
        {groupMenu && (
          <DropdownMenuContent align="start" className="w-56">
            <DropdownMenuGroup>
              <DropdownMenuLabel className="text-muted-foreground truncate text-xs font-normal">{groupMenu.label}</DropdownMenuLabel>
              {(() => {
                const inst = data.data?.templateInstances?.find((i) => i.id === groupMenu.instance)
                const newer = newerVersion(inst)
                return newer > 0 && (
                  <>
                    <DropdownMenuItem onSelect={() => onUpgrade(groupMenu.instance)}><ArrowUpFromLine /> Upgrade to v{newer}</DropdownMenuItem>
                    <DropdownMenuItem onSelect={() => void dismiss(groupMenu.instance, newer)}><BellOff /> Dismiss v{newer}</DropdownMenuItem>
                    <DropdownMenuSeparator />
                  </>
                )
              })()}
              <DropdownMenuItem onSelect={() => void ungroup(groupMenu.instance)}><Ungroup /> Ungroup</DropdownMenuItem>
            </DropdownMenuGroup>
          </DropdownMenuContent>
        )}
      </DropdownMenu>
      <DropdownMenu open={edgeMenu !== null} onOpenChange={(v) => !v && setEdgeMenu(null)} modal={false}>
        <DropdownMenuTrigger asChild>
          <span aria-hidden className="pointer-events-none absolute size-0" style={{ left: edgeMenu?.x ?? 0, top: edgeMenu?.y ?? 0 }} />
        </DropdownMenuTrigger>
        {edgeMenu && (
          <DropdownMenuContent align="start" className="w-56">
            <DropdownMenuGroup>
              {edgeMenu.link ? (() => {
                const l = edgeMenu.link
                const edit = () => setLinking({ from: l.from, to: l.to, open: true })
                return (
                  <>
                    <ConnectionLabel from={appName(l.from)} to={appName(l.to)} />
                    {!canPolicies ? <DropdownMenuItem onSelect={edit}><Eye /> View</DropdownMenuItem>
                      : !l.state ? <DropdownMenuItem onSelect={edit}><Undo2 /> Allow again</DropdownMenuItem> : (
                        <>
                          <DropdownMenuItem onSelect={edit}><Pencil /> Edit</DropdownMenuItem>
                          <DropdownMenuItem variant="destructive" onSelect={() => void disconnect(l.from, { app: l.to }, `${appName(l.from)} can't call ${appName(l.to)} any more`)}><Trash2 /> Remove</DropdownMenuItem>
                        </>
                      )}
                  </>
                )
              })() : edgeMenu.ext && (() => {
                const l = edgeMenu.ext
                const node = data.data?.external?.nodes.find((n) => n.id === l.node)
                const caller = apps.find((a) => a.id === l.app)
                const destination = node?.kind === "destination" ? l.node.replace(/^dest:/, "") : undefined
                // An admin's default destinations are open to every app: there's no rule of its own to change.
                const own = destination ? !!caller && !!destinationPorts(caller, destination) : l.ours && !!l.state
                const edit = () => setLinking({ from: l.app, destination, open: true })
                return (
                  <>
                    <ConnectionLabel from={l.direction === "in" ? node?.label : appName(l.app)} to={l.direction === "in" ? appName(l.app) : node?.label} />
                    {canPolicies && destination && own && <DropdownMenuItem onSelect={edit}><Pencil /> Edit</DropdownMenuItem>}
                    {canPolicies && destination && !own && !l.state && <DropdownMenuItem onSelect={edit}><Undo2 /> Allow again</DropdownMenuItem>}
                    <DropdownMenuItem onSelect={() => openNode(l.node)}><Eye /> Details</DropdownMenuItem>
                    {canPolicies && own && <DropdownMenuItem variant="destructive" onSelect={() => void removeExternal(l)}><Trash2 /> Remove</DropdownMenuItem>}
                    {destination && !own && l.state && <p className="text-muted-foreground px-2 py-1 text-xs">Your platform team allows this for every app.</p>}
                  </>
                )
              })()}
            </DropdownMenuGroup>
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
      <ConfirmDialog open={redeploying !== null} onOpenChange={(v) => !v && setRedeploying(null)}
        title={`Redeploy ${redeploying?.name ?? "app"}?`}
        description="The running instances are replaced with fresh ones, one by one, keeping the current revision."
        confirmLabel="Redeploy"
        onConfirm={async () => {
          if (!redeploying) return
          await api.post(`${base}/apps/${redeploying.id}/restart`)
          toast.success(`Restarting ${redeploying.name}: new instances replace the old ones one by one`)
          await Promise.all([refresh(), queryClient.invalidateQueries({ queryKey: ["deployments"] })])
        }} />
      <DeleteAppDialog app={deleting} envBase={base} open={deleting !== null} onOpenChange={(v) => !v && setDeleting(null)}
        onDeleted={() => { if (deleting && selectedId === deleting.id) setSelectedId(null); void refresh(); void deleted.refetch() }}
        onRestored={() => { void refresh(); void deleted.refetch() }} />
      <DeleteAppsDialog apps={deletingSeveral} envBase={base} onClose={() => setDeletingSeveral(null)}
        onDeleted={() => { if (deletingSeveral?.some((a) => a.id === selectedId)) setSelectedId(null); void refresh(); void deleted.refetch() }}
        onRestored={() => { void refresh(); void deleted.refetch() }} />
      <ManifestsDialog app={apps.find((a) => a.id === manifestsFor) ?? null} base={base} onClose={() => setManifestsFor(null)} />
      <VolumeDialog app={apps.find((a) => a.id === volumeFor) ?? null} base={base} canWrite={canWrite}
        onClose={() => setVolumeFor(null)} onSaved={() => void refresh()} />
      <AppConfigFileDialog app={apps.find((a) => a.id === configFileFor?.appId) ?? null} at={configFileFor?.at ?? null} base={base} canWrite={canWrite}
        onSwitch={(at) => setConfigFileFor((c) => c && { ...c, at })} onClose={() => setConfigFileFor(null)} onSaved={() => void refresh()} />
      <DestinationsContext.Provider value={destinationMap}>
      <UpgradeContext.Provider value={onUpgrade}>
      <VolumeContext.Provider value={openVolume}>
      <ConfigFileContext.Provider value={openConfigFile}>
      <ConnectContext.Provider value={canPolicies}>
      <HoverContext.Provider value={hoveredNode ?? focusedNode}>
      <AppMenuContext.Provider value={openAppMenuAt}>
      <ReactFlow
        nodes={shownNodes} edges={shownEdges} nodeTypes={nodeTypes} edgeTypes={edgeTypes} onNodesChange={onNodesChange} onEdgesChange={onEdgesChange}
        onNodeDragStart={onNodeDragStart} onNodeDrag={onNodeDrag} onNodeDragStop={onNodeDragStop} onNodeClick={(e, n) => {
          // With a modifier the click only adds or removes the app from the selection.
          if (e.metaKey || e.ctrlKey || e.shiftKey) { setSelectedId(null); return }
          if (n.type === "app") { setVolumeFor(null); setSelectedId(n.id) }
          else if (n.type === "external") openNode((n.data as ExternalNodeData).node.id)
        }}
        onEdgeClick={(event, e) => {
          const d = e.data as { appId?: string } | undefined
          if (openEdgeMenu(event, e)) return
          if (d?.appId) {
            // A public edge opens its app's Networking settings, where domains are edited.
            openApp(d.appId, "settings")
            setNetworkingFocus({ id: "networking", nonce: Date.now() })
          }
        }}
        onEdgeContextMenu={(event, e) => { if (openEdgeMenu(event, e)) event.preventDefault() }}
        onNodeMouseEnter={(_, n) => setHoveredNode(n.id)}
        onNodeMouseLeave={() => setHoveredNode(null)}
        onNodeContextMenu={(e, n) => {
          if (n.type === "templateGroup" && canWrite) {
            e.preventDefault()
            const box = (e.currentTarget as HTMLElement).closest(".react-flow")?.getBoundingClientRect()
            setMenuAt(null)
            setGroupMenu({ x: e.clientX - (box?.left ?? 0), y: e.clientY - (box?.top ?? 0), instance: (n.data as GroupNodeData).instanceId, label: (n.data as GroupNodeData).label })
            return
          }
          if (n.type !== "app") return
          e.preventDefault()
          const box = (e.currentTarget as HTMLElement).closest(".react-flow")?.getBoundingClientRect()
          setMenuAt(null)
          menuReturn.current = null
          setAppMenu({ x: e.clientX - (box?.left ?? 0), y: e.clientY - (box?.top ?? 0), appId: n.id })
        }}
        onPaneContextMenu={(e) => {
          if (!canWrite) return
          e.preventDefault()
          const box = (e.currentTarget as HTMLElement).closest(".react-flow")?.getBoundingClientRect()
          setMenuAt({ x: e.clientX - (box?.left ?? 0), y: e.clientY - (box?.top ?? 0), flow: screenToFlowPosition({ x: e.clientX, y: e.clientY }) })
        }}
        onPaneClick={() => setSelectedId(null)} nodesConnectable={canPolicies} edgesFocusable={false}
        isValidConnection={isValidConnection} onConnect={(c) => setLinking({ from: c.source, to: c.target, open: true })}
        onConnectEnd={(e, c) => {
          // Dropped on empty canvas: offer the named destinations instead of another app.
          if (c.isValid || c.toNode || !c.fromNode || c.fromNode.type !== "app") return
          if ((e.target as HTMLElement | null)?.classList.contains("react-flow__pane")) { setDestinationPick(null); setDestinationFor(c.fromNode.id) }
        }}
        connectionLineStyle={policyEdge("var(--primary)", 2)} connectionRadius={30} zoomOnDoubleClick={false}
        // Shift+drag on the canvas draws a box; touching a card is enough to select it.
        selectionKeyCode="Shift" selectionMode={SelectionMode.Partial} multiSelectionKeyCode={multiSelectKeys}
        deleteKeyCode={canDelete ? ["Backspace", "Delete"] : null}
        // React Flow would only drop the card from the screen. Deleting an app asks first, like the menu does.
        onBeforeDelete={async ({ nodes }) => {
          const targets = nodes.filter((n) => n.type === "app").map((n) => (n.data as AppNodeData).app)
          if (targets.length > 1) setDeletingSeveral(targets)
          else if (targets.length) setDeleting(targets[0])
          return false
        }}
        onDoubleClick={(e) => { if (canWrite && (e.target as HTMLElement).classList.contains("react-flow__pane")) onCreate() }}
        colorMode={dark ? "dark" : "light"} proOptions={{ hideAttribution: true }} minZoom={0.3} maxZoom={1.5}
        aria-label="Apps in this environment"
      >
        <Background gap={28} size={2} />
        <Controls showInteractive={false}>
          {apps.length > 0 && (
            <>
              <ControlButton onClick={() => travel("undo")} disabled={!canTravel.undo} title={`Undo (${modKey}Z)`} aria-label="Undo"><Undo2 style={controlIcon} /></ControlButton>
              <ControlButton onClick={() => travel("redo")} disabled={!canTravel.redo} title={`Redo (${modKey}⇧Z)`} aria-label="Redo"><Redo2 style={controlIcon} /></ControlButton>
              <ControlButton onClick={() => arrange()} aria-label="Auto layout"
                title={`Auto layout: arrange apps and links so traffic reads ${settings.direction === "vertical" ? "top to bottom" : "left to right"}`}>
                <WandSparkles style={controlIcon} />
              </ControlButton>
            </>
          )}
          <CanvasSettingsButton settings={settings} onPolicies={(policies) => updateSettings({ policies })}
            onDirection={(direction) => { if (direction !== settings.direction) arrange(direction) }} />
        </Controls>
        {apps.length > 6 && <MiniMap pannable zoomable />}
      </ReactFlow>
      </AppMenuContext.Provider>
      </HoverContext.Provider>
      </ConnectContext.Provider>
      </ConfigFileContext.Provider>
      </VolumeContext.Provider>
      </UpgradeContext.Provider>
      </DestinationsContext.Provider>
      <AddDestinationDialog app={apps.find((a) => a.id === destinationFor) ?? null} base={base} preselect={destinationPick}
        onClose={() => setDestinationFor(null)} onDone={() => void refresh()} />
      <LinkAppsDialog open={!!linking?.open} from={apps.find((a) => a.id === linking?.from) ?? null} to={apps.find((a) => a.id === linking?.to) ?? null}
        destination={linking?.destination ? destinationMap.get(linking.destination) : null} canEdit={canPolicies}
        link={data.data?.links.find((l) => l.from === linking?.from && l.to === linking?.to)} base={base}
        onClose={() => setLinking((l) => l && { ...l, open: false })} onDone={() => void refresh()} />
      <DestinationDialog node={destinationNode} external={data.data?.external ?? noExternal} apps={apps} onClose={() => setDestinationNode(null)}
        onEdit={canPolicies ? (l) => { setDestinationNode(null); setLinking({ from: l.app, destination: l.node.replace(/^dest:/, ""), open: true }) } : undefined} />
      <ForeignPolicyDialog node={foreignNode} external={data.data?.external ?? noExternal} appName={appName} onClose={() => setForeignNode(null)}
        onRemove={canPolicies ? (l) => { setForeignNode(null); void removeExternal(l) } : undefined} />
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
      {selectedCount > 1 && (
        <div role="status" className="bg-card/95 absolute bottom-3 left-1/2 z-10 flex -translate-x-1/2 items-center gap-2 rounded-lg border py-1 pr-1 pl-3 text-sm whitespace-nowrap shadow-sm">
          {selectedCount} apps selected
          {canDelete && <Button size="sm" variant="ghost" className="text-destructive hover:text-destructive" onClick={() => setDeletingSeveral(selectedApps)}><Trash2 /> Delete</Button>}
          <Button size="sm" variant="ghost" title="Clear selection (Esc)" onClick={clearSelection}>Clear</Button>
        </div>
      )}
      {selected && (
        <AppInspector
          key={selected.id}
          me={me} projectId={projectId} env={env} app={selected}
          template={data.data?.templateInstances?.find((i) => i.id === selected.templateInstance)} onUpgrade={onUpgrade}
          held={changes.data?.held.find((h) => h.apps.some((a) => a.id === selected.id))}
          references={referencesFor(data.data?.apps ?? [], data.data?.secretNames ?? {}, selected.id)}
          tab={inspectorTab} onTabChange={setInspectorTab}
          openLogs={logsFor === selected.id} onLogsOpened={clearLogsFor} focusSection={networkingFocus}
          observability={<ProjectObservability projectId={projectId} env={env} apps={apps} appId={selected.id} metricsOnly canAlert={can(me, "app:alerts-write", projectId, env.name)} />}
          onClose={() => setSelectedId(null)}
          onChanged={() => queryClient.invalidateQueries({ queryKey: ["apps", env.id] })}
        />
      )}
    </div>
  )
}

const positionsOf = (nodes: Node[]): Positions => Object.fromEntries(nodes.filter((n) => n.type !== "templateGroup").map((n) => [n.id, n.position]))

// groupFrames are the boxes around each template deploy's apps, sized to fit them.
function groupFrames(nodes: Node[], instances: TemplateInstance[], draggable: boolean): Node<GroupNodeData>[] {
  const pad = 24, top = 36
  return instances.flatMap((inst) => {
    const members = nodes.filter((n) => n.type === "app" && !n.hidden && (n.data as AppNodeData).app.templateInstance === inst.id)
    if (members.length === 0) return []
    const minX = Math.min(...members.map((n) => n.position.x)), minY = Math.min(...members.map((n) => n.position.y))
    const maxX = Math.max(...members.map((n) => n.position.x + (n.measured?.width ?? 288)))
    const maxY = Math.max(...members.map((n) => n.position.y + (n.measured?.height ?? 130)))
    const width = maxX - minX + pad * 2, height = maxY - minY + pad + top
    return [{
      id: `group:${inst.id}`, type: "templateGroup", position: { x: minX - pad, y: minY - top }, zIndex: -1, selectable: false, draggable,
      // The box isn't kept in the node state, so it carries its own size: React Flow hides
      // nodes it hasn't measured.
      data: { label: `${inst.templateName} v${inst.version}`, instanceId: inst.id, width, height, newer: newerVersion(inst), importance: inst.latestImportance },
      style: { width, height },
      width, height, measured: { width, height },
    }]
  })
}

// Apps deleted in one go carry the same time.
function deletedTogether<T extends { deletedAt: string }>(apps: T[]): T[][] {
  const groups = new Map<string, T[]>()
  for (const a of apps) groups.set(a.deletedAt, [...(groups.get(a.deletedAt) ?? []), a])
  return [...groups.values()].filter((g) => g.length > 1)
}

// Held while clicking, these add an app to the selection or take it out.
const multiSelectKeys = ["Meta", "Control", "Shift"]

const modKey = typeof navigator !== "undefined" && /Mac|iPhone|iPad/.test(navigator.platform) ? "⌘" : "Ctrl+"

// Lucide icons are drawn with strokes, which React Flow's control buttons would fill in.
const controlIcon = { fill: "none", maxWidth: 14, maxHeight: 14 }

// Canvas settings are a matter of taste, so they're remembered on this browser.
type CanvasSettings = { policies: boolean; direction: Direction }
type Snapshot = { positions: Positions; direction: Direction }
const defaultSettings: CanvasSettings = { policies: true, direction: "horizontal" }

function readSettings(): CanvasSettings {
  try {
    const v = JSON.parse(localStorage.getItem("aduana.canvasSettings") ?? "{}") as Partial<CanvasSettings>
    return {
      policies: typeof v.policies === "boolean" ? v.policies : defaultSettings.policies,
      direction: v.direction === "vertical" ? "vertical" : "horizontal",
    }
  } catch {
    return defaultSettings
  }
}
function saveSettings(s: CanvasSettings) {
  try { localStorage.setItem("aduana.canvasSettings", JSON.stringify(s)) } catch { /* Storage blocked: settings just aren't remembered */ }
}

// isPolicyEdge tells edges that come from network policies (between apps, or with
// something outside the environment) from public traffic, which always shows.
const isPolicyEdge = (e: Edge) => {
  const d = e.data as { link?: unknown; ext?: unknown } | undefined
  return !!d?.link || !!d?.ext
}

function CanvasSettingsButton({ settings, onPolicies, onDirection }: {
  settings: CanvasSettings; onPolicies: (v: boolean) => void; onDirection: (d: Direction) => void
}) {
  const directions: { value: Direction; label: string; Icon: typeof ArrowRight }[] = [
    { value: "horizontal", label: "Horizontal", Icon: ArrowRight },
    { value: "vertical", label: "Vertical", Icon: ArrowDown },
  ]
  return (
    <Popover>
      <PopoverTrigger asChild>
        <ControlButton title="Canvas settings" aria-label="Canvas settings"><SlidersHorizontal style={controlIcon} /></ControlButton>
      </PopoverTrigger>
      <PopoverContent side="right" align="end" className="grid w-72 gap-4 p-3">
        <div className="flex items-start justify-between gap-3">
          <Label htmlFor="canvas-policies" className="grid gap-1 font-normal">
            <span className="font-medium">Network policies</span>
            <span className="text-muted-foreground text-xs">Links between apps and to things outside the environment. Public traffic always shows.</span>
          </Label>
          <Switch id="canvas-policies" checked={settings.policies} onCheckedChange={onPolicies} />
        </div>
        <div className="grid gap-1.5">
          <span id="canvas-direction" className="text-sm font-medium">Layout</span>
          <div role="radiogroup" aria-labelledby="canvas-direction" className="bg-muted grid grid-cols-2 gap-1 rounded-lg p-0.5">
            {directions.map(({ value, label, Icon }) => (
              <Button key={value} type="button" role="radio" aria-checked={settings.direction === value} size="sm"
                variant={settings.direction === value ? "outline" : "ghost"}
                className={cn(settings.direction === value ? "bg-background dark:bg-background shadow-sm" : "text-muted-foreground")}
                onClick={() => onDirection(value)}>
                <Icon /> {label}
              </Button>
            ))}
          </div>
          <span className="text-muted-foreground text-xs">Changing it arranges the canvas again. Undo brings back the previous layout.</span>
        </div>
      </PopoverContent>
    </Popover>
  )
}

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

// PullRequestBanner says which pull request a PR environment shows, and that it's temporary.
function PullRequestBanner({ env }: { env: Environment }) {
  const pr = env.pullRequest
  if (!pr) return null
  return (
    <div className="bg-background absolute top-3 left-3 z-10 grid max-w-md gap-1 rounded-lg border px-3 py-2 text-sm shadow-sm">
      <a href={pr.url} target="_blank" rel="noreferrer" className="flex items-center gap-2 font-medium hover:underline">
        <GitPullRequest className="size-4 shrink-0 text-primary" />
        <span className="truncate">#{pr.number} {pr.title}</span>
      </a>
      <span className="text-muted-foreground text-xs">
        A copy of {pr.baseName} running <code>{pr.headBranch}</code> at <code>{pr.headSha.slice(0, 7)}</code>, into {pr.targetBranch}.
        Removed when the pull request is merged or closed.
      </span>
      {pr.notes.map((n) => <span key={n} className="text-xs text-warning">{n}</span>)}
      {pr.commentError && <span className="text-destructive text-xs">{pr.commentError}</span>}
    </div>
  )
}

const NO_COPY = "__start_empty__"

const PROD = "prod" // Runs only on destinations that name it

// The names offered first; any other valid name can still be typed.
const SUGGESTED_NAMES = ["dev", "qa", "ppd", PROD]
const OTHER_NAME = "__other__"

// runsLabel says which environments a destination runs, for one that doesn't suit the name.
function runsLabel(c: Pick<Cluster, "allEnvironments" | "environments">) {
  if (c.allEnvironments) return `Doesn't run ${PROD}`
  return `Only runs ${c.environments.join(", ")}`
}

function NewEnvironmentDialog({ projectId, onCreated, open: controlled, onOpenChange }: {
  projectId: string; onCreated: (env: Environment) => void; open?: boolean; onOpenChange?: (v: boolean) => void
}) {
  const queryClient = useQueryClient()
  const [own, setOwn] = useState(false)
  const open = controlled ?? own
  const setOpen = onOpenChange ?? setOwn
  const [choice, setChoice] = useState("")
  const [typed, setTyped] = useState("")
  const typedInput = useRef<HTMLInputElement>(null)
  const typeNext = useRef(false) // Other… was just chosen, so the typed name takes focus when the list closes
  const [clusterId, setClusterId] = useState("")
  const [copyFrom, setCopyFrom] = useState(NO_COPY)
  const clusters = useQuery({
    queryKey: ["environment-clusters", projectId], enabled: open,
    queryFn: () => api.get<{ clusters: Pick<Cluster, "id" | "name" | "allEnvironments" | "environments">[] }>(`/projects/${projectId}/clusters`).then((r) => r.clusters),
  })
  const envs = useQuery({
    queryKey: ["environments", projectId], enabled: open,
    queryFn: () => api.get<{ environments: Environment[] }>(`/projects/${projectId}/environments`).then((r) => r.environments),
  })
  const nameOf = (c: string, t: string) => (c === OTHER_NAME ? t.trim() : c)
  const name = nameOf(choice, typed)
  const taken = new Set((envs.data ?? []).map((e) => e.name))
  // The list only has destinations that run this project. Each runs the environments it
  // names, or every one but prod.
  const fits = (c: Pick<Cluster, "allEnvironments" | "environments">, n: string) =>
    c.environments.includes(n) || (c.allEnvironments && n !== PROD)
  const noDestination = !!name && clusters.isSuccess && !(clusters.data ?? []).some((c) => fits(c, name))
  function nameChanged(next: string) {
    if (!next) return
    // When only one destination suits the name, choose it; drop a choice that no longer suits it.
    const suitable = (clusters.data ?? []).filter((c) => fits(c, next))
    if (suitable.length === 1) setClusterId(suitable[0].id)
    else if (!suitable.some((c) => c.id === clusterId)) setClusterId("")
  }
  function chooseName(c: string) {
    setChoice(c)
    typeNext.current = c === OTHER_NAME
    nameChanged(nameOf(c, typed))
  }
  function typeName(t: string) {
    setTyped(t)
    nameChanged(nameOf(choice, t))
  }
  function chooseBase(id: string) {
    setCopyFrom(id)
    // Start on the base environment's destination when it suits the name; it can still be changed.
    const base = envs.data?.find((e) => e.id === id)
    const cluster = base && clusters.data?.find((c) => c.id === base.clusterId)
    if (cluster && !clusterId && fits(cluster, name)) setClusterId(cluster.id)
  }
  const save = useMutation({
    mutationFn: () => api.post<Environment>(`/projects/${projectId}/environments`,
      { name, clusterId, ...(copyFrom !== NO_COPY && { copyFrom }) }),
    onSuccess: async (e) => {
      setOpen(false)
      setChoice("")
      setTyped("")
      setClusterId("")
      setCopyFrom(NO_COPY)
      await queryClient.invalidateQueries({ queryKey: ["environments", projectId] })
      onCreated(e)
    },
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    save.mutate()
  }
  const cluster = clusters.data?.find((c) => c.id === clusterId)
  const ready = !!name && !!cluster && fits(cluster, name)
  const destinations = clusters.data ?? []
  return (
    <Dialog open={open} onOpenChange={(v) => { setOpen(v); save.reset() }}>
      {controlled === undefined && <DialogTrigger asChild><Button variant="outline" size="sm"><Plus /> New environment</Button></DialogTrigger>}
      <DialogContent>
        <form onSubmit={submit} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>New environment</DialogTitle>
            <DialogDescription>A place for this project's apps to run, such as dev or qa.</DialogDescription>
          </DialogHeader>
          {save.error && <Alert variant="destructive"><AlertDescription>{save.error.message}</AlertDescription></Alert>}
          <div className="grid gap-2">
            <Label htmlFor="env-name-choice">Name</Label>
            <Select value={choice} onValueChange={chooseName}>
              <SelectTrigger id="env-name-choice" className="w-full"><SelectValue placeholder="Choose a name" /></SelectTrigger>
              <SelectContent onCloseAutoFocus={(e) => {
                if (!typeNext.current) return
                typeNext.current = false
                e.preventDefault()
                typedInput.current?.focus()
              }}>
                <SelectGroup>
                  {SUGGESTED_NAMES.map((n) => (
                    <SelectItem key={n} value={n} disabled={taken.has(n)}>
                      {n}{taken.has(n) && <span className="text-muted-foreground text-xs">already exists</span>}
                    </SelectItem>
                  ))}
                </SelectGroup>
                <SelectSeparator />
                <SelectGroup>
                  <SelectItem value={OTHER_NAME}>Other…</SelectItem>
                </SelectGroup>
              </SelectContent>
            </Select>
            {choice === OTHER_NAME && (
              <Input ref={typedInput} id="env-name" aria-label="Environment name" required maxLength={22} value={typed} placeholder="e.g. staging"
                onChange={(e) => typeName(e.target.value)} />
            )}
            {name === PROD && <p className="text-muted-foreground text-xs">{PROD} runs only on a destination set aside for it.</p>}
          </div>
          <div className="grid gap-2">
            <Label>Destination</Label>
            <Combobox value={clusterId} onValueChange={setClusterId} aria-label="Destination" placeholder={name ? "Choose a destination" : "Choose a name first"}
              className="w-full" disabled={!name} searchPlaceholder="Search destinations" emptyText="No destination matches."
              options={destinations.map((c) => ({
                value: c.id, text: c.name, disabled: !fits(c, name),
                label: <>
                  {c.name}{c.environments.includes(PROD) && <Badge variant="destructive" className="ml-1 px-1.5 py-0 text-xs">Production</Badge>}
                  {!fits(c, name) && <span className="text-muted-foreground ml-auto text-xs">{runsLabel(c)}</span>}
                </>,
              }))} />
            {noDestination && (
              <p className="text-destructive text-xs">No destination runs {name} for this project. Ask an operator to set one up.</p>
            )}
          </div>
          {(envs.data?.length ?? 0) > 0 && (
            <div className="grid gap-2">
              <Label>Copy from</Label>
              <Combobox value={copyFrom} onValueChange={chooseBase} aria-label="Copy from" className="w-full"
                searchPlaceholder="Search environments" emptyText="No environment matches."
                options={[{ value: NO_COPY, label: "Nothing, start empty" }, ...(envs.data ?? []).filter((e) => !e.pullRequest).map((e) => ({ value: e.id, label: e.name }))]} />
              {copyFrom !== NO_COPY && (
                <p className="text-xs text-muted-foreground">
                  Copies its apps with their settings, variables and network rules, plus approval settings and the canvas layout.
                  Secrets and routes aren't copied. Nothing deploys until you apply the changes.
                </p>
              )}
            </div>
          )}
          <DialogFooter><Button type="submit" disabled={save.isPending || !ready}>Create environment</Button></DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

const NEW_ENV = "__new_environment__"

// The side panel beside the canvas, remembered across visits on this browser.
type SidePanel = "activity" | null
function readPanel(): SidePanel {
  try {
    const v = localStorage.getItem("aduana.canvasPanel")
    return v === "activity" ? v : null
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
  const [searchParams, setSearchParams] = useSearchParams()
  // The environment lives in the URL by name, so a refresh keeps it. Links from other pages
  // may use its ID; it's swapped for the name once the environments load.
  const envParam = searchParams.get("env")
  const chooseEnv = useCallback((name: string | null) => setSearchParams((p) => {
    if (name) p.set("env", name)
    else p.delete("env")
    return p
  }, { replace: true }), [setSearchParams])
  // Instances belong to one environment, so picking another clears a filter by one.
  const switchEnv = useCallback((name: string | null) => setSearchParams((p) => {
    dropInstance(p)
    if (name) p.set("env", name)
    else p.delete("env")
    return p
  }, { replace: true }), [setSearchParams])
  // The project page has three views: the canvas, what was observed of an environment, and the
  // project's settings. Only people who may see an environment's telemetry get the second view.
  const canObserve = (envName?: string) => can(me, "app:observability", projectId, envName)
  const viewParam = searchParams.get("view")
  const wantsObserving = viewParam === "observability"
  const settingsView = viewParam === "settings"
  const setView = useCallback((view: "canvas" | "observability" | "settings") => setSearchParams((p) => {
    for (const k of [...viewKeys, ...traceKeys]) p.delete(k)
    if (view === "canvas") p.delete("view")
    else p.set("view", view)
    return p
  }), [setSearchParams])
  const [creating, setCreating] = useState(false)
  const [creatingEnv, setCreatingEnv] = useState(false)
  const [createStep, setCreateStep] = useState<CreateStep>("source")
  const [reviewing, setReviewing] = useState(false)
  const [palette, setPalette] = useState(false)
  const [selectedId, setSelectedId] = useState<string | null>(() => searchParams.get("app")) // Set by the spotlight
  const [panel, setPanel] = useState<SidePanel>(readPanel)
  const togglePanel = (p: Exclude<SidePanel, null>) => setPanel((cur) => { const next = cur === p ? null : p; savePanel(next); return next })
  const projects = useQuery({
    queryKey: ["projects"],
    queryFn: () => api.get<{ projects: Project[] }>("/projects").then((r) => r.projects),
  })
  // Same page instance serves every project, so drop per-project state when jumping
  const leaveProject = useCallback(() => setSelectedId(null), [])
  const envs = useQuery({
    queryKey: ["environments", projectId],
    queryFn: () => api.get<{ environments: Environment[] }>(`/projects/${projectId}/environments`).then((r) => r.environments),
    refetchInterval: 15_000,
  })
  const project = projects.data?.find((p) => p.id === projectId)
  const env = envs.data?.find((e) => e.name === envParam || e.id === envParam) ?? envs.data?.[0]
  useEffect(() => {
    if (env && envParam !== env.name) chooseEnv(env.name)
  }, [env, envParam, chooseEnv])
  const observing = wantsObserving && !!env && canObserve(env.name)
  const onCanvas = !observing && !settingsView
  const canEnv = can(me, "environment:manage", projectId)
  const canWrite = can(me, "app:write", projectId, env?.name)
  const apps = useApps(projectId, env?.id)
  const health = useEnvironmentHealth(projectId, envs.data)
  useAlertToasts(env?.id, apps.data?.apps)
  const openAlerts = (apps.data?.apps ?? []).reduce((n, a) => n + (a.alerts?.length ?? 0), 0)
  const appCount = apps.data?.apps.length
  const changes = useChanges(env ? `/projects/${projectId}/environments/${env.id}` : undefined, apps.dataUpdatedAt)
  const gate = useGateProgress(env ? `/projects/${projectId}/environments/${env.id}` : undefined, changes.data, apps.data?.apps)
  const changeTotal = countChanges(changes.data).total
  const canDeploy = can(me, "app:deploy", projectId, env?.name)
  const envBase = env ? `/projects/${projectId}/environments/${env.id}` : undefined
  const requests = useRequests(envBase, apps.dataUpdatedAt)
  const waiting = requests.data?.requests.length ?? 0
  const startCreate = useCallback((step: CreateStep = "source") => { setCreateStep(step); setCreating(true) }, [])
  const [picking, setPicking] = useState(false)
  const [upgrading, setUpgrading] = useState<string | null>(null)
  const freeSpot = useRef<(() => { x: number; y: number }) | null>(null)
  const [templateAt, setTemplateAt] = useState<{ x: number; y: number } | undefined>()
  const [deployingTemplate, setDeployingTemplate] = useState<string | null>(null)
  // The template page sends people here to deploy into an environment they picked.
  const envReady = !!env
  useEffect(() => {
    const t = searchParams.get("deployTemplate")
    if (!t || !envReady) return
    setDeployingTemplate(t)
    setSearchParams((p) => { p.delete("deployTemplate"); return p }, { replace: true })
  }, [searchParams, envReady, setSearchParams])

  useEffect(() => {
    if (!project) return
    const prev = document.title
    document.title = `${env?.production ? "PRODUCTION · " : ""}${project.name}${env ? ` (${env.name})` : ""} | Aduana`
    return () => { document.title = prev }
  }, [project, env])

  async function deleteEnvironment() {
    await api.delete(`/projects/${projectId}/environments/${env?.id}`)
    chooseEnv(null)
    await queryClient.invalidateQueries({ queryKey: ["environments", projectId] })
  }

  useEffect(() => {
    function onKey(e: KeyboardEvent) {
      const target = e.target as HTMLElement
      // Keys typed into a field, a menu or the open environment list belong to it (type-ahead).
      const typing = target.closest("input, textarea, select, [contenteditable], [role=dialog], [role=alertdialog], [role=listbox], [role=menu], [role=combobox]")
      if (e.key.toLowerCase() === "n" && !e.metaKey && !e.ctrlKey && !e.altKey && !e.repeat && !e.defaultPrevented && !typing && env && canWrite && onCanvas) {
        e.preventDefault()
        startCreate()
      }
    }
    window.addEventListener("keydown", onKey)
    return () => window.removeEventListener("keydown", onKey)
  }, [env, canWrite, startCreate, onCanvas])

  return (
    <div className="bg-sidebar flex h-svh flex-col">
      <header className="grid grid-cols-[minmax(0,1fr)_auto_minmax(0,1fr)] items-center gap-2 px-3 py-2 md:pl-4">
        <div className="flex min-w-0 items-center gap-1.5">
        <SidebarTrigger className="md:hidden" />
        <span aria-hidden className="bg-border mx-1 h-4 w-px md:hidden" />
        <nav aria-label="Breadcrumb" className="flex min-w-0 items-center gap-1 text-sm">
          <Link to="/projects" className="text-muted-foreground hover:text-foreground hidden transition-colors sm:inline">Projects</Link>
          <ChevronRight aria-hidden className="text-muted-foreground hidden size-3.5 sm:inline" />
          <h1 className="truncate font-semibold tracking-tight">{project?.name ?? "Project"}</h1>
        </nav>
        {env && !env.connected && <Badge variant="destructive" title="The cluster's agent isn't connected. Deploys wait until it is.">Unreachable</Badge>}
        </div>
        {/* The environment and the views of the project, centred together so what the
            page shows reads at a glance: which environment, and which view of it. */}
        <div className="flex justify-center">
          <div className="bg-muted flex items-center gap-0.5 rounded-lg p-0.5">
          {envs.data && envs.data.length > 0 && (
            <>
              <Combobox value={env?.id ?? ""} onValueChange={(v) => (v === NEW_ENV ? setCreatingEnv(true) : switchEnv(envs.data?.find((e) => e.id === v)?.name ?? null))}
                size="sm" aria-label="Environment" searchPlaceholder="Search environments" emptyText="No environment matches."
                className={cn("bg-background dark:bg-background h-7 w-auto min-w-28 font-medium shadow-xs", env?.production && "border-destructive/60")}
                groups={[
                  { heading: "Environments", options: envs.data.filter((e) => !e.pullRequest).map((e) => ({
                    value: e.id, text: e.name, label: <><HealthDot health={health.get(e.id)} />{e.name}</>,
                  })) },
                  ...(envs.data.some((e) => e.pullRequest) ? [{ heading: "Pull requests", options: envs.data.filter((e) => e.pullRequest).map((e) => ({
                    value: e.id, text: `${e.name} #${e.pullRequest?.number} ${e.pullRequest?.title}`,
                    label: <span title={`#${e.pullRequest?.number} ${e.pullRequest?.title}`} className="flex items-center gap-2"><HealthDot health={health.get(e.id)} /><GitPullRequest className="text-muted-foreground" />{e.name}</span>,
                  })) }] : []),
                  ...(canEnv ? [{ options: [{ value: NEW_ENV, text: "New environment", className: "text-muted-foreground", label: <><Plus className="text-primary" /> New environment</> }] }] : []),
                ]} />
              {env?.production && (
                <Badge variant="destructive" className="shrink-0 uppercase" title="This is the production environment">Production</Badge>
              )}
            </>
          )}
          {envs.data && envs.data.length > 0 && <span aria-hidden className="bg-border mx-1 h-4 w-px" />}
          <div role="group" aria-label="View" className="flex items-center">
            <Button aria-pressed={onCanvas} aria-label="Canvas" variant={onCanvas ? "outline" : "ghost"} size="sm" className="h-7" onClick={() => setView("canvas")}>
              <Workflow /> <span className="hidden md:inline">Canvas</span>
            </Button>
            {env && canObserve(env.name) && (
              <Button aria-pressed={observing} aria-label={openAlerts > 0 ? `Observability, ${openAlerts} open ${openAlerts === 1 ? "alert" : "alerts"}` : "Observability"}
                variant={observing ? "outline" : "ghost"} size="sm" className="h-7" onClick={() => setView("observability")}>
                <ChartLine /> <span className="hidden md:inline">Observability</span>
                {openAlerts > 0 && (
                  <span className="bg-destructive text-destructive-foreground rounded-full px-1.5 text-xs leading-4 font-medium tabular-nums"
                    title={`${openAlerts} open ${openAlerts === 1 ? "alert" : "alerts"}`} aria-hidden>{openAlerts}</span>
                )}
              </Button>
            )}
            <Button aria-pressed={settingsView} aria-label="Settings" variant={settingsView ? "outline" : "ghost"} size="sm" className="h-7" onClick={() => setView("settings")}>
              <Settings /> <span className="hidden md:inline">Settings</span>
            </Button>
          </div>
          </div>
        </div>

        <div className="flex min-w-0 flex-wrap items-center justify-end gap-1">
          {canEnv && <NewEnvironmentDialog projectId={projectId} onCreated={(e) => chooseEnv(e.name)} open={creatingEnv} onOpenChange={setCreatingEnv} />}
          {/* Waiting approvals come first, as they need someone. */}
          {env && waiting > 0 && (
            <Button size="sm" variant="secondary" onClick={() => setReviewing(true)}>
              <Rocket /> {waiting} to approve
            </Button>
          )}
          <SpotlightButton onClick={() => setPalette(true)} />
          {/* The activity panel opens on the right, so its toggle sits at the edge, next to it. */}
          <span aria-hidden className="bg-border mx-1 h-4 w-px" />
          <Button variant={panel === "activity" ? "secondary" : "ghost"} size="icon" className="size-8" aria-pressed={panel === "activity"} aria-label="Activity" title="Activity"
            onClick={() => togglePanel("activity")}>
            <Activity />
          </Button>
        </div>
      </header>
      <div className="flex min-h-0 flex-1 gap-2 px-2 pb-2">
      <main className="bg-background relative flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden rounded-xl border-2 border-ctp-surface0">
      {!settingsView && envs.isPending && <div className="p-6"><Skeleton className="h-64" /></div>}
      {!settingsView && envs.isError && <div className="p-6"><ErrorNotice error={envs.error} /></div>}
      {!settingsView && envs.data?.length === 0 && (
        <div className="p-6">
          <EmptyState
            title="No environments yet"
            body={canEnv ? "Create an environment to start adding apps." : "Ask your Platform team to create an environment for this project."}
            action={canEnv ? <NewEnvironmentDialog projectId={projectId} onCreated={(e) => chooseEnv(e.name)} /> : undefined}
          />
        </div>
      )}
      {settingsView && (
        <ProjectSettings me={me} projectId={projectId} env={env} approval={requests.data} appCount={appCount} onDeleteEnvironment={deleteEnvironment} />
      )}
      {env && observing && (
        <RememberFilters scope={projectId} place={env.id} keys={viewKeys}>
          <ProjectObservability key={env.id} projectId={projectId} env={env} apps={apps.data?.apps ?? []} appsLoaded={apps.isSuccess} canAlert={can(me, "app:alerts-write", projectId, env.name)} />
        </RememberFilters>
      )}
      {env && onCanvas && (
        <div className="relative flex min-h-0 flex-1 flex-col">
          {env.pullRequest && <PullRequestBanner env={env} />}
          {(apps.data?.templateInstances ?? []).filter((i) => newerVersion(i) > 0 && i.latestImportance === "urgent").slice(0, 1).map((i) => (
            <button key={i.id} type="button" onClick={() => setUpgrading(i.id)}
              className={cn("bg-background absolute top-3 right-3 z-10 flex max-w-sm items-start gap-2 rounded-lg border px-3 py-2 text-left text-sm shadow-sm", importanceStyle.urgent)}>
              <TriangleAlert className="mt-0.5 size-4 shrink-0" />
              <span className="grid min-w-0">
                <span className="font-medium">Urgent: {i.templateName} v{i.latestVersion}</span>
                {i.latestNotes && <span className="line-clamp-2 text-xs opacity-80">{i.latestNotes}</span>}
                <span className="text-xs underline underline-offset-2">Review the upgrade</span>
              </span>
            </button>
          ))}
          <ReactFlowProvider key={env.id}>
            <Canvas me={me} projectId={projectId} env={env} onCreate={startCreate} onTemplate={(at) => { setTemplateAt(at); setPicking(true) }} freeSpot={freeSpot} onUpgrade={setUpgrading}
              selectedId={selectedId} setSelectedId={setSelectedId} />
          </ReactFlowProvider>
          <ChangesBar base={`/projects/${projectId}/environments/${env.id}`} changes={changes.data} gate={gate} canDeploy={canDeploy} canWrite={canWrite} production={env.production}
            requireApproval={!!requests.data?.requireApproval} requested={!!requests.data?.requested} onDetails={() => setReviewing(true)}
            hidden={reviewing || creating || palette} onAction={() => setSelectedId(null)} onGated={setSelectedId}
            onChanged={() => Promise.all([
              queryClient.invalidateQueries({ queryKey: ["apps", env.id] }),
              queryClient.invalidateQueries({ queryKey: ["requests", envBase] }),
            ])} />
        </div>
      )}
      </main>
      {panel && (
        <div className="max-md:bg-sidebar flex w-80 shrink-0 flex-col max-md:fixed max-md:inset-0 max-md:z-40 max-md:w-auto max-md:p-2 xl:w-96">
          <ActivityPanel projectId={projectId} environmentId={env?.id} appIds={new Set(apps.data?.apps.map((a) => a.id) ?? [])}
            onOpenApp={setSelectedId} onClose={() => togglePanel("activity")} />
        </div>
      )}
      </div>
      {env && (
        <CreateAppDialog
          open={creating} onOpenChange={setCreating} projectId={projectId} env={env} initialStep={createStep} canDeploy={canDeploy}
          onTemplate={() => { setTemplateAt(undefined); setPicking(true) }}
          onCreated={async () => {
            await queryClient.invalidateQueries({ queryKey: ["apps", env.id] })
          }}
        />
      )}
      {env && (
        <TemplateUpgradeDialog instanceId={upgrading} envBase={`/projects/${projectId}/environments/${env.id}`} onClose={() => setUpgrading(null)}
          onDone={() => queryClient.invalidateQueries({ queryKey: ["apps", env.id] })} />
      )}
      <TemplatePicker open={picking} onOpenChange={setPicking} onPick={(t) => { setPicking(false); setDeployingTemplate(t.id) }} />
      {env && (
        <DeployTemplateDialog templateId={deployingTemplate} envBase={`/projects/${projectId}/environments/${env.id}`} envLabel={`${project?.name ?? "this project"} (${env.name})`}
          position={templateAt ?? freeSpot.current?.()} onClose={() => setDeployingTemplate(null)}
          onDeployed={() => queryClient.invalidateQueries({ queryKey: ["apps", env.id] })} />
      )}
      {env && (
        <ChangesDialog
          open={reviewing} onOpenChange={setReviewing} changes={changes.data} gate={gate} base={`/projects/${projectId}/environments/${env.id}`}
          me={me} canDeploy={canDeploy} canWrite={canWrite} canApprove={can(me, "app:approve", projectId, env?.name)} requests={requests.data} production={env.production}
          onChanged={() => queryClient.invalidateQueries({ queryKey: ["apps", env.id] })}
          onAction={() => setSelectedId(null)} onGated={setSelectedId}
        />
      )}
      <Spotlight open={palette} onOpenChange={setPalette} placeholder="Find an app, project or action…" currentProjectId={projectId} showApps={false} onOpenProject={leaveProject}>
        <CommandGroup heading="Actions">
          {env && canWrite && <CommandItem onSelect={() => { setPalette(false); startCreate() }}>New app</CommandItem>}
          {changeTotal > 0 && <CommandItem onSelect={() => { setPalette(false); setReviewing(true) }}>Review changes</CommandItem>}
        </CommandGroup>
        <CommandGroup heading="Apps">
          {apps.data?.apps.map((a) => (
            <CommandItem key={a.id} value={a.name} onSelect={() => { setPalette(false); setSelectedId(a.id) }}>{a.name}</CommandItem>
          ))}
        </CommandGroup>
      </Spotlight>
    </div>
  )
}
