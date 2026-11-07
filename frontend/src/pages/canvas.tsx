import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import {
  Background, Controls, Handle, MarkerType, MiniMap, Position, ReactFlow, ReactFlowProvider, useEdgesState, useNodesState,
  useReactFlow, type Connection as FlowConnection, type Edge, type FinalConnectionState, type Node, type NodeProps,
} from "@xyflow/react"
import "@xyflow/react/dist/style.css"
import { ArrowLeft, Box, Globe, Plus, Rocket, Search, Trash2 } from "lucide-react"
import { useCallback, useEffect, useMemo, useRef, useState, type FormEvent } from "react"
import { Link, useParams } from "react-router-dom"
import { toast } from "sonner"

import { AppInspector } from "@/components/app-inspector"
import { CreateAppDialog } from "@/components/create-app-dialog"
import { ConfirmDialog } from "@/components/name-dialog"
import { EmptyState, ErrorNotice } from "@/components/page"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Command, CommandDialog, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList } from "@/components/ui/command"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { SidebarTrigger } from "@/components/ui/sidebar"
import { Skeleton } from "@/components/ui/skeleton"
import { api, type App, type Cluster, type Connection, type Environment, type Me, type Positions, type Project } from "@/lib/api"
import { can } from "@/lib/auth"
import { cn } from "@/lib/utils"

type AppNodeData = { app: App }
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
  const { app } = data
  const desired = app.status?.desired ?? app.spec.instances.min
  const ready = app.status?.ready ?? 0
  const changed = app.deployedRevision !== null && app.latestRevision !== app.deployedRevision
  const rolling = app.deployedRevision !== null && (app.deployStatus === "pending" || app.status?.phase === "progressing")
  return (
    <div className={cn(
      "group bg-card text-card-foreground relative w-60 rounded-xl border-2 p-3 shadow-sm transition-[box-shadow,border-color] duration-200",
      ringColor(app), selected && "ring-ring ring-2 ring-offset-2 ring-offset-background",
    )}>
      {rolling && <span aria-hidden className="pointer-events-none absolute -inset-1 animate-pulse rounded-2xl border-2 border-amber-500/60 motion-reduce:animate-none" />}
      <Handle type="source" position={Position.Right} className="!bg-primary !size-3 opacity-0 transition-opacity duration-150 group-hover:opacity-100" />
      <Handle type="target" position={Position.Left} className="!bg-primary !size-3 opacity-0 transition-opacity duration-150 group-hover:opacity-100" />
      <div className="flex items-center gap-2">
        <Box className="text-muted-foreground size-4 shrink-0" />
        <span className="truncate font-medium">{app.name}</span>
        {changed && <span title="Has changes to deploy" className="ml-auto size-2 shrink-0 rounded-full bg-amber-500" />}
      </div>
      <p className="text-muted-foreground mt-1 truncate font-mono text-xs">{app.fromRepo ? "Built from a repo" : app.spec.image}</p>
      <div className="mt-2 flex items-center gap-1" aria-label={`${ready} of ${desired} instances ready`}>
        {Array.from({ length: Math.min(desired, 12) }, (_, i) => (
          <span key={i} className={cn("size-2 rounded-full transition-colors duration-300", i < ready ? "bg-emerald-500" : "bg-muted-foreground/30")} />
        ))}
      </div>
      <p className="text-muted-foreground mt-2 line-clamp-2 text-xs">{statusLine(app)}</p>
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

function layoutFor(apps: App[], connections: Connection[], positions: Positions) {
  const nodes: Node[] = []
  const edges: Edge[] = []
  apps.forEach((app, i) => {
    const saved = positions[app.id]
    const pos = saved ?? { x: 360 + (i % 3) * 300, y: 80 + Math.floor(i / 3) * 200 }
    nodes.push({ id: app.id, type: "app", position: pos, data: { app } })
    app.spec.publicUrls.forEach((url, j) => {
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

function useApps(projectId: string, envId: string | undefined) {
  return useQuery({
    queryKey: ["apps", envId],
    enabled: !!envId,
    queryFn: () => api.get<{ apps: App[]; repoApps: string[]; connections: Connection[]; positions: Positions }>(`/projects/${projectId}/environments/${envId}/apps`)
      .then((r) => ({ ...r, apps: r.apps.map((a) => ({ ...a, fromRepo: r.repoApps.includes(a.id) })) })),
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

function pendingChanges(apps: App[], connections: Connection[]) {
  const out: string[] = []
  for (const a of apps) {
    if (a.deployedRevision === null && a.fromRepo) continue // Deploys itself after its first build
    if (a.deployedRevision === null) out.push(`${a.name} will start`)
    else if (a.latestRevision !== a.deployedRevision) out.push(`${a.name} has new settings`)
  }
  for (const c of connections) {
    if (c.state === "added") out.push(`${c.fromName} can now call ${c.toName}`)
    if (c.state === "removing") out.push(`${c.fromName} can no longer call ${c.toName}`)
  }
  return out
}

function ReviewDialog({ open, onOpenChange, changes, base, onDeployed }: {
  open: boolean; onOpenChange: (v: boolean) => void; changes: string[]; base: string; onDeployed: () => void
}) {
  const deploy = useMutation({
    mutationFn: () => api.post(`${base}/deploy`),
    onSuccess: () => { onOpenChange(false); onDeployed() },
  })
  return (
    <Dialog open={open} onOpenChange={(v) => { onOpenChange(v); deploy.reset() }}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Review changes</DialogTitle>
          <DialogDescription>These go live together when you deploy.</DialogDescription>
        </DialogHeader>
        {deploy.error && <Alert variant="destructive"><AlertDescription>{deploy.error.message}</AlertDescription></Alert>}
        <ul className="grid gap-2 text-sm">
          {changes.map((c) => <li key={c} className="rounded-md border px-3 py-2">{c}</li>)}
        </ul>
        <DialogFooter>
          <Button disabled={deploy.isPending || changes.length === 0} onClick={() => deploy.mutate()}><Rocket /> Deploy</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function Canvas({ me, projectId, env, onCreate, selectedId, setSelectedId }: {
  me: Me; projectId: string; env: Environment; onCreate: (connectFrom?: string) => void
  selectedId: string | null; setSelectedId: (id: string | null) => void
}) {
  const queryClient = useQueryClient()
  const base = `/projects/${projectId}/environments/${env.id}`
  const { fitView } = useReactFlow()
  const data = useApps(projectId, env.id)
  useLiveEvents(projectId, env.id)
  const [nodes, setNodes, onNodesChange] = useNodesState<Node>([])
  const [edges, setEdges, onEdgesChange] = useEdgesState<Edge>([])
  const dragged = useRef<Positions>({})
  const fitted = useRef(false)
  const dark = document.documentElement.classList.contains("dark")

  const layout = useMemo(
    () => layoutFor(data.data?.apps ?? [], data.data?.connections ?? [], data.data?.positions ?? {}), [data.data],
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

  return (
    <div className="relative min-h-0 flex-1">
      <ReactFlow
        nodes={nodes} edges={edges} nodeTypes={nodeTypes} onNodesChange={onNodesChange} onEdgesChange={onEdgesChange}
        onConnect={connect} onConnectEnd={onConnectEnd} onEdgesDelete={removeEdges}
        isValidConnection={(c) => c.source !== c.target && !c.source.startsWith("url:")}
        onNodeDragStop={onNodeDragStop} onNodeClick={(_, n) => n.type === "app" && setSelectedId(n.id)}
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
          key={`${selected.id}:${selected.latestRevision}`}
          me={me} projectId={projectId} env={env} app={selected}
          onClose={() => setSelectedId(null)}
          onChanged={() => queryClient.invalidateQueries({ queryKey: ["apps", env.id] })}
        />
      )}
    </div>
  )
}

function NewEnvironmentDialog({ projectId, onCreated }: { projectId: string; onCreated: (id: string) => void }) {
  const queryClient = useQueryClient()
  const [open, setOpen] = useState(false)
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
      <DialogTrigger asChild><Button variant="outline" size="sm"><Plus /> Environment</Button></DialogTrigger>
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

export function CanvasPage({ me }: { me: Me }) {
  const { projectId = "" } = useParams()
  const queryClient = useQueryClient()
  const [chosen, setChosen] = useState<string | null>(null)
  const [creating, setCreating] = useState(false)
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
  const changes = useMemo(() => pendingChanges(apps.data?.apps ?? [], apps.data?.connections ?? []), [apps.data])
  const canDeploy = can(me, "app:deploy", projectId)
  const startCreate = useCallback((from?: string) => { setConnectFrom(from); setCreating(true) }, [])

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
          <Select value={env?.id ?? ""} onValueChange={setChosen}>
            <SelectTrigger size="sm" className="w-40" aria-label="Environment"><SelectValue /></SelectTrigger>
            <SelectContent>
              {envs.data.map((e) => <SelectItem key={e.id} value={e.id}>{e.name}</SelectItem>)}
            </SelectContent>
          </Select>
        )}
        {env && can(me, "environment:manage", projectId) && (
          appCount === 0 ? (
            <ConfirmDialog
              trigger={<Button variant="ghost" size="icon" aria-label={`Delete ${env.name}`}><Trash2 /></Button>}
              title={`Delete ${env.name}?`}
              description="Everything ek8s created for this environment is removed from the cluster. This can't be undone."
              confirmLabel="Delete environment"
              onConfirm={deleteEnvironment}
            />
          ) : (
            <span title="Delete this environment's apps first">
              <Button variant="ghost" size="icon" disabled aria-label={`Delete ${env.name}, unavailable while it has apps`}><Trash2 /></Button>
            </span>
          )
        )}
        {env && !env.connected && <Badge variant="destructive">Unreachable, deploys will wait</Badge>}
        <div className="ml-auto flex gap-2">
          {canEnv && <NewEnvironmentDialog projectId={projectId} onCreated={setChosen} />}
          <Button variant="ghost" size="sm" onClick={() => setPalette(true)} aria-label="Search">
            <Search /> <kbd className="text-muted-foreground text-xs">⌘K</kbd>
          </Button>
          {env && canWrite && <Button variant="outline" size="sm" onClick={() => startCreate()}><Plus /> New app</Button>}
          {env && canDeploy && changes.length > 0 && (
            <Button size="sm" onClick={() => setReviewing(true)}>
              <Rocket /> {changes.length} {changes.length === 1 ? "change" : "changes"}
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
        <ReactFlowProvider key={env.id}>
          <Canvas me={me} projectId={projectId} env={env} onCreate={startCreate} selectedId={selectedId} setSelectedId={setSelectedId} />
        </ReactFlowProvider>
      )}
      {env && (
        <CreateAppDialog
          open={creating} onOpenChange={setCreating} projectId={projectId} env={env}
          onCreated={async (appId) => {
            if (connectFrom) await api.post(`/projects/${projectId}/environments/${env.id}/connections`, { from: connectFrom, to: appId })
            setConnectFrom(undefined)
            await queryClient.invalidateQueries({ queryKey: ["apps", env.id] })
          }}
        />
      )}
      {env && (
        <ReviewDialog
          open={reviewing} onOpenChange={setReviewing} changes={changes}
          base={`/projects/${projectId}/environments/${env.id}`}
          onDeployed={() => queryClient.invalidateQueries({ queryKey: ["apps", env.id] })}
        />
      )}
      <CommandDialog open={palette} onOpenChange={setPalette}>
        <Command>
        <CommandInput placeholder="Find an app or action…" />
        <CommandList>
          <CommandEmpty>Nothing matches.</CommandEmpty>
          <CommandGroup heading="Actions">
            {env && canWrite && <CommandItem onSelect={() => { setPalette(false); startCreate() }}>New app</CommandItem>}
            {canDeploy && changes.length > 0 && <CommandItem onSelect={() => { setPalette(false); setReviewing(true) }}>Review changes</CommandItem>}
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
