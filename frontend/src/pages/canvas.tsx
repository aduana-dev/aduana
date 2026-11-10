import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import {
  Background, Controls, Handle, MarkerType, MiniMap, Position, ReactFlow, ReactFlowProvider, useEdgesState, useNodesState,
  useReactFlow, type Connection as FlowConnection, type Edge, type FinalConnectionState, type Node, type NodeProps,
} from "@xyflow/react"
import "@xyflow/react/dist/style.css"
import { ArrowLeft, Box, CircleAlert, GitBranch, Globe, LayoutTemplate, Package, Plus, Rocket, Search, Settings2, Trash2 } from "lucide-react"
import { useCallback, useEffect, useMemo, useRef, useState, type FormEvent } from "react"
import { Link, useParams, useSearchParams } from "react-router-dom"
import { toast } from "sonner"

import { AppInspector } from "@/components/app-inspector"
import { ChangesBar, ChangesDialog, countChanges, useChanges } from "@/components/changes"
import { CreateAppDialog, type CreateStep } from "@/components/create-app-dialog"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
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
import { api, type App, type Cluster, type Connection, type DeployRequest, type Environment, type Me, type Positions, type Project, routeURL } from "@/lib/api"
import { can } from "@/lib/auth"
import { cn } from "@/lib/utils"

type AppNodeData = { app: App; changeCount?: number }
type URLNodeData = { url: string }

const ringColor = (app: App) => {
  if (app.deployedRevision === null) return "border-dashed border-muted-foreground/50"
  if (app.deployStatus === "failed" || app.status?.phase === "degraded") return "border-destructive"
  if (app.status?.phase === "healthy") return "border-emerald-500"
  return "border-amber-500"
}

function statusLine(app: App) {
  if (app.deployedRevision === null) return app.fromRepo ? "Waiting for its first build" : "Not deployed yet"
  if (app.deployStatus === "failed") return "Deploy failed"
  if (app.deployStatus === "pending") return "Deploying…"
  if (app.status?.message) return app.status.message
  if (app.status?.phase === "healthy") return "Running"
  return "Starting…"
}

function AppNode({ data, selected }: NodeProps<Node<AppNodeData>>) {
  const { app, changeCount = 0 } = data
  const desired = app.status?.desired ?? app.spec.instances.min
  const ready = app.status?.ready ?? 0
  const changed = changeCount > 0
  const rolling = app.deployedRevision !== null && (app.deployStatus === "pending" || app.status?.phase === "progressing")
  return (
    <div className={cn(
      "group bg-card text-card-foreground relative w-60 rounded-xl border-2 p-3 shadow-sm transition-[box-shadow,border-color] duration-200",
      changed ? "border-violet-500/70" : ringColor(app), selected && "ring-ring ring-2 ring-offset-2 ring-offset-background",
    )}>
      {changed && (
        <span className="absolute -top-2.5 right-3 rounded border border-violet-500/40 bg-violet-100 px-1.5 py-px text-[10px] font-medium text-violet-700 dark:bg-violet-950 dark:text-violet-300">
          {app.deployedRevision === null ? "New" : "Edited"}
        </span>
      )}
      {rolling && <span aria-hidden className="pointer-events-none absolute -inset-1 animate-pulse rounded-2xl border-2 border-amber-500/60 motion-reduce:animate-none" />}
      <Handle type="source" position={Position.Right} className="!bg-primary !size-3 opacity-0 transition-opacity duration-150 group-hover:opacity-100" />
      <Handle type="target" position={Position.Left} className="!bg-primary !size-3 opacity-0 transition-opacity duration-150 group-hover:opacity-100" />
      <div className="flex items-center gap-2">
        <Box className="text-muted-foreground size-4 shrink-0" />
        <span className="truncate font-medium">{app.name}</span>
      </div>
      <p className="text-muted-foreground mt-1 truncate font-mono text-xs" title={app.source ? `${app.source.url} @ ${app.source.branch}` : app.spec.image}>
        {app.source ? <>{app.source.url.replace(/^https?:\/\//, "")} <span className="text-foreground/70">@ {app.source.branch}</span></> : app.fromRepo ? "Built from a repo" : app.spec.image}
      </p>
      <div className="mt-2 flex items-center gap-1" aria-label={`${ready} of ${desired} instances ready`}>
        {Array.from({ length: Math.min(desired, 12) }, (_, i) => (
          <span key={i} className={cn("size-2 rounded-full transition-colors duration-300", i < ready ? "bg-emerald-500" : "bg-muted-foreground/30")} />
        ))}
      </div>
      {changed ? (
        <p className="mt-2 flex items-center gap-1.5 text-xs text-violet-600 dark:text-violet-400">
          <CircleAlert className="size-3.5" /> {changeCount} {changeCount === 1 ? "change" : "changes"} to apply
        </p>
      ) : (
        <p className="text-muted-foreground mt-2 line-clamp-2 text-xs">{statusLine(app)}</p>
      )}
    </div>
  )
}

function URLNode({ data }: NodeProps<Node<URLNodeData>>) {
  return (
    <div className="bg-card text-card-foreground flex max-w-64 items-center gap-2 rounded-full border px-3 py-1.5 text-xs shadow-sm">
      <Handle type="source" position={Position.Right} className="!opacity-0" isConnectable={false} />
      <Globe className="text-muted-foreground size-3.5 shrink-0" />
      <span className="truncate">{data.url}</span>
    </div>
  )
}

const nodeTypes = { app: AppNode, url: URLNode }

function layoutFor(apps: App[], connections: Connection[], positions: Positions, changeCounts: Record<string, number> = {}) {
  const nodes: Node[] = []
  const edges: Edge[] = []
  apps.forEach((app, i) => {
    const saved = positions[app.id]
    const pos = saved ?? { x: 360 + (i % 3) * 300, y: 80 + Math.floor(i / 3) * 200 }
    nodes.push({ id: app.id, type: "app", position: pos, data: { app, changeCount: changeCounts[app.id] ?? 0 } })
    app.spec.routes.forEach((route, j) => {
      const url = routeURL(route)
      const id = `url:${url}`
      nodes.push({ id, type: "url", position: positions[id] ?? { x: pos.x - 300, y: pos.y + j * 44 }, data: { url }, selectable: false })
      edges.push({ id: `${id}->${app.id}`, source: id, target: app.id, animated: app.deployStatus === "pending", selectable: false, deletable: false })
    })
  })
  connections.forEach((c) => {
    const color = c.state === "removing" ? "var(--destructive)" : c.state === "added" ? "#f59e0b" : "#10b981"
    edges.push({
      id: c.id, source: c.fromAppId, target: c.toAppId, animated: c.state === "added",
      markerEnd: { type: MarkerType.ArrowClosed, color },
      style: { stroke: color, strokeWidth: 2, strokeDasharray: c.state === "live" ? undefined : "6 4" },
      ariaLabel: `${c.fromName} calls ${c.toName}`,
    })
  })
  return { nodes, edges }
}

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
    queryFn: () => api.get<{ apps: App[]; repoApps: string[]; repoSources?: Record<string, { url: string; branch: string; dockerfile: string }>; secretNames?: Record<string, string[]>; connections: Connection[]; positions: Positions }>(`/projects/${projectId}/environments/${envId}/apps`)
      .then((r) => ({ ...r, apps: r.apps.map((a) => ({ ...a, fromRepo: r.repoApps.includes(a.id), source: r.repoSources?.[a.id] })) })),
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
      timer = window.setTimeout(() => queryClient.invalidateQueries({ queryKey: ["apps", envId] }), 150)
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
  me: Me; projectId: string; env: Environment; onCreate: (connectFrom?: string, step?: CreateStep) => void
  selectedId: string | null; setSelectedId: (id: string | null) => void
}) {
  const queryClient = useQueryClient()
  const base = `/projects/${projectId}/environments/${env.id}`
  const { fitView } = useReactFlow()
  const data = useApps(projectId, env.id)
  const [inspectorTab, setInspectorTab] = useState<string | undefined>(undefined)
  useEffect(() => setInspectorTab(undefined), [selectedId])
  useLiveEvents(projectId, env.id)
  const [nodes, setNodes, onNodesChange] = useNodesState<Node>([])
  const [edges, setEdges, onEdgesChange] = useEdgesState<Edge>([])
  const dragged = useRef<Positions>({})
  const fitted = useRef(false)
  const dark = document.documentElement.classList.contains("dark")

  const changes = useChanges(base, data.dataUpdatedAt)
  const layout = useMemo(
    () => layoutFor(data.data?.apps ?? [], data.data?.connections ?? [], data.data?.positions ?? {}, countChanges(changes.data).byApp),
    [data.data, changes.data],
  )

  // Refresh node contents from the server without moving anything someone just dragged.
  useEffect(() => {
    setNodes((current) => {
      const byId = new Map(current.map((n) => [n.id, n]))
      return layout.nodes.map((n) => {
        const old = byId.get(n.id)
        return old ? { ...old, data: n.data } : { ...n, position: dragged.current[n.id] ?? n.position }
      })
    })
  }, [layout, setNodes])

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

  const save = useMutation({ mutationFn: (positions: Positions) => api.put(`${base}/layout`, { positions }) })
  const saveTimer = useRef<number | undefined>(undefined)
  const onNodeDragStop = useCallback(() => {
    window.clearTimeout(saveTimer.current)
    saveTimer.current = window.setTimeout(() => {
      setNodes((current) => {
        const positions: Positions = {}
        current.forEach((n) => { positions[n.id] = n.position })
        dragged.current = positions
        save.mutate(positions)
        return current
      })
    }, 800)
  }, [save, setNodes])

  const refresh = () => queryClient.invalidateQueries({ queryKey: ["apps", env.id] })
  const connect = (c: FlowConnection) => {
    api.post(`${base}/connections`, { from: c.source, to: c.target }).then(refresh, (e: Error) => toast.error(e.message))
  }
  // Dropping a connection on empty space offers a new app, already connected.
  const onConnectEnd = (_: MouseEvent | TouchEvent, state: FinalConnectionState) => {
    if (!state.isValid && !state.toNode && state.fromNode?.type === "app") onCreate(state.fromNode.id)
  }
  const removeEdges = (removed: Edge[]) => {
    Promise.all(removed.map((e) => api.delete(`${base}/connections/${e.id}`))).then(refresh, (e: Error) => toast.error(e.message))
  }

  if (data.isError) return <div className="p-6"><ErrorNotice error={data.error} /></div>
  const apps = data.data?.apps ?? []
  const selected = apps.find((a) => a.id === selectedId) ?? null
  const canWrite = can(me, "app:write", projectId)
  const [menuAt, setMenuAt] = useState<{ x: number; y: number } | null>(null)

  return (
    <div className="relative min-h-0 flex-1">
      <DropdownMenu open={menuAt !== null} onOpenChange={(v) => !v && setMenuAt(null)} modal={false}>
        <DropdownMenuTrigger asChild>
          <span aria-hidden className="pointer-events-none absolute size-0" style={{ left: menuAt?.x ?? 0, top: menuAt?.y ?? 0 }} />
        </DropdownMenuTrigger>
        <DropdownMenuContent align="start" className="w-52">
          <DropdownMenuLabel className="text-muted-foreground text-xs font-normal">New app</DropdownMenuLabel>
          <DropdownMenuItem onSelect={() => onCreate(undefined, "repo")}><GitBranch /> From a repo</DropdownMenuItem>
          <DropdownMenuItem onSelect={() => onCreate(undefined, "image")}><Package /> From an image</DropdownMenuItem>
          <DropdownMenuItem disabled><LayoutTemplate /> From a template <span className="ml-auto text-[10px]">Soon</span></DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu>
      <ReactFlow
        nodes={nodes} edges={edges} nodeTypes={nodeTypes} onNodesChange={onNodesChange} onEdgesChange={onEdgesChange}
        onConnect={connect} onConnectEnd={onConnectEnd} onEdgesDelete={removeEdges}
        isValidConnection={(c) => c.source !== c.target && !c.source.startsWith("url:")}
        onNodeDragStop={onNodeDragStop} onNodeClick={(_, n) => n.type === "app" && setSelectedId(n.id)}
        onPaneContextMenu={(e) => {
          if (!canWrite) return
          e.preventDefault()
          const box = (e.currentTarget as HTMLElement).closest(".react-flow")?.getBoundingClientRect()
          setMenuAt({ x: e.clientX - (box?.left ?? 0), y: e.clientY - (box?.top ?? 0) })
        }}
        onPaneClick={() => setSelectedId(null)} nodesConnectable={canWrite} edgesFocusable={canWrite} zoomOnDoubleClick={false}
        deleteKeyCode={canWrite ? ["Backspace", "Delete"] : null}
        onDoubleClick={(e) => { if (canWrite && (e.target as HTMLElement).classList.contains("react-flow__pane")) onCreate() }}
        colorMode={dark ? "dark" : "light"} proOptions={{ hideAttribution: true }} minZoom={0.3} maxZoom={1.5}
        aria-label="Apps in this environment"
      >
        <Background gap={24} />
        <Controls showInteractive={false} />
        {apps.length > 6 && <MiniMap pannable zoomable />}
      </ReactFlow>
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
          references={referencesFor(data.data?.apps ?? [], data.data?.secretNames ?? {}, selected.id)}
          tab={inspectorTab} onTabChange={setInspectorTab}
          onClose={() => setSelectedId(null)}
          onChanged={() => queryClient.invalidateQueries({ queryKey: ["apps", env.id] })}
        />
      )}
    </div>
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

export function CanvasPage({ me }: { me: Me }) {
  const { projectId = "" } = useParams()
  const queryClient = useQueryClient()
  const [searchParams] = useSearchParams()
  const [chosen, setChosen] = useState<string | null>(() => searchParams.get("env")) // Set by the projects page
  const [creating, setCreating] = useState(false)
  const [creatingEnv, setCreatingEnv] = useState(false)
  const [createStep, setCreateStep] = useState<CreateStep>("source")
  const [connectFrom, setConnectFrom] = useState<string | undefined>()
  const [reviewing, setReviewing] = useState(false)
  const [palette, setPalette] = useState(false)
  const [selectedId, setSelectedId] = useState<string | null>(null)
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
  const startCreate = useCallback((from?: string, step: CreateStep = "source") => { setConnectFrom(from); setCreateStep(step); setCreating(true) }, [])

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
    <div className="flex h-svh flex-col">
      <header className="flex flex-wrap items-center gap-2 border-b px-3 py-2">
        <SidebarTrigger className="md:hidden" />
        <Button variant="ghost" size="icon" asChild aria-label="All projects"><Link to="/projects"><ArrowLeft /></Link></Button>
        <h1 className="font-semibold tracking-tight">{project?.name ?? "Project"}</h1>
        {envs.data && envs.data.length > 0 && (
          <Select value={env?.id ?? ""} onValueChange={(v) => (v === NEW_ENV ? setCreatingEnv(true) : setChosen(v))}>
            <SelectTrigger size="sm" className="w-40" aria-label="Environment"><SelectValue /></SelectTrigger>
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
        )}
        {env && can(me, "environment:manage", projectId) && (
          appCount === 0 ? (
            <ConfirmDialog
              trigger={<Button variant="ghost" size="icon" aria-label={`Delete ${env.name}`}><Trash2 /></Button>}
              title={`Delete ${env.name}?`}
              description="Everything aduana created for this environment is removed from the cluster. This can't be undone."
              confirmLabel="Delete environment"
              onConfirm={deleteEnvironment}
            />
          ) : (
            <span title="Delete this environment's apps first">
              <Button variant="ghost" size="icon" disabled aria-label={`Delete ${env.name}, unavailable while it has apps`}><Trash2 /></Button>
            </span>
          )
        )}
        {envBase && requests.data && can(me, "environment:manage", projectId) && <ApprovalSettings base={envBase} requests={requests.data} />}
        {env && !env.connected && <Badge variant="destructive">Unreachable, deploys will wait</Badge>}
        <div className="ml-auto flex gap-2">
          {canEnv && <NewEnvironmentDialog projectId={projectId} onCreated={setChosen} open={creatingEnv} onOpenChange={setCreatingEnv} />}
          <Button variant="ghost" size="sm" onClick={() => setPalette(true)} aria-label="Search">
            <Search /> <kbd className="text-muted-foreground text-xs">⌘K</kbd>
          </Button>
          {env && waiting > 0 && (
            <Button size="sm" onClick={() => setReviewing(true)}>
              <Rocket /> {waiting} to approve
            </Button>
          )}
        </div>
      </header>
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
            onChanged={() => Promise.all([
              queryClient.invalidateQueries({ queryKey: ["apps", env.id] }),
              queryClient.invalidateQueries({ queryKey: ["requests", envBase] }),
            ])} />
        </div>
      )}
      {env && (
        <CreateAppDialog
          open={creating} onOpenChange={setCreating} projectId={projectId} env={env} initialStep={createStep}
          onCreated={async (appId) => {
            if (connectFrom) await api.post(`/projects/${projectId}/environments/${env.id}/connections`, { from: connectFrom, to: appId })
            setConnectFrom(undefined)
            await queryClient.invalidateQueries({ queryKey: ["apps", env.id] })
          }}
        />
      )}
      {env && (
        <ChangesDialog
          open={reviewing} onOpenChange={setReviewing} changes={changes.data} base={`/projects/${projectId}/environments/${env.id}`}
          me={me} canDeploy={canDeploy} canWrite={canWrite} canApprove={can(me, "app:approve", projectId)} requests={requests.data}
          onChanged={() => queryClient.invalidateQueries({ queryKey: ["apps", env.id] })}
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
