import {
  Background, Controls, Handle, MarkerType, Position, ReactFlow, useEdgesState, useNodesState, useReactFlow,
  type Connection, type Edge, type Node, type NodeProps,
} from "@xyflow/react"
import "@xyflow/react/dist/style.css"
import { FileText, GitBranch, HardDrive, Package, Pencil, Trash2, TriangleAlert } from "lucide-react"
import { createContext, useContext, useEffect, useMemo, useState } from "react"

import { AppMark } from "@/components/app-mark"
import { ConfigFileRows, type ConfigFileAt } from "@/components/config-file-dialog"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuSeparator, DropdownMenuTrigger, DropdownMenuGroup } from "@/components/ui/dropdown-menu"
import type { NetworkSpec, TemplateDoc, TemplateService } from "@/lib/api"
import { appKind } from "@/lib/app-kind"
import { cn } from "@/lib/utils"

type ServiceNodeData = { service: TemplateService; problems: number }

// VolumeOpener lets a service card open its volume; Editable shows the connect handle.
const VolumeOpener = createContext<((key: string) => void) | null>(null)
const Editable = createContext(false)
// FileOpener lets a service card open one of its config files.
const FileOpener = createContext<((key: string, at: ConfigFileAt) => void) | null>(null)

function sourceLine(s: TemplateService) {
  if (s.source === "repo") return s.repo?.url ? `${s.repo.url.replace(/^https?:\/\//, "")}${s.repo.branch ? ` @ ${s.repo.branch}` : ""}` : "No repository yet"
  return s.image || "No image yet"
}

function ServiceNode({ data, selected }: NodeProps<Node<ServiceNodeData>>) {
  const { service: s, problems } = data
  const openVolume = useContext(VolumeOpener)
  const openFile = useContext(FileOpener)
  const files = s.spec.configFiles ?? []
  const editable = useContext(Editable)
  const required = s.variables.filter((v) => !v.value.trim() && !v.optional).length + (s.tagInput ? 1 : 0) + (s.source === "repo" && !s.repo?.branch ? 1 : 0)
  return (
    <div className="group w-60 pb-1.5">
    <div data-selected={selected} className={cn("block3d text-card-foreground p-3 [--depth:6px] group-hover:[--depth:9px]",
      problems > 0 ? "[--edge:var(--warning)]" : "[--edge:var(--ctp-overlay0)]")}>
      <Handle type="target" position={Position.Left} className="!opacity-0" isConnectableStart={false}
        style={{ inset: 0, zIndex: 10, width: "auto", height: "auto", transform: "none", borderRadius: 12, border: 0, background: "transparent" }} />
      <Handle type="source" position={Position.Right} title="Drag to another service to let this one call it" isConnectable={editable}
        className={cn("!size-3.5 !border-2 !border-card !bg-primary transition-opacity hover:!scale-125", !editable && "!opacity-0")} />
      <div className="flex items-center gap-2">
        <AppMark kind={appKind({ image: s.image, fromRepo: s.source === "repo" })} />
        <span className="truncate text-base font-semibold">{s.name || "unnamed"}</span>
        {problems > 0 && <TriangleAlert className="ml-auto size-4 shrink-0 text-warning" aria-label={`${problems} problems`} />}
      </div>
      <p className="text-muted-foreground mt-1 flex items-center gap-1.5 truncate font-mono text-xs" title={sourceLine(s)}>
        {s.source === "repo" ? <GitBranch className="size-3.5 shrink-0" /> : <Package className="size-3.5 shrink-0" />}
        <span className="truncate">{sourceLine(s)}</span>
      </p>
      <p className="text-muted-foreground mt-2 text-xs">
        {s.variables.length} {s.variables.length === 1 ? "variable" : "variables"}
        {required > 0 && <> · <span className="text-primary">{required} asked at deploy</span></>}
      </p>
      {(s.spec.volume || files.length > 0) && (
        <div className="relative z-20 -mx-3 -mb-3 mt-3 divide-y overflow-hidden rounded-b-[10px] border-t">
          {s.spec.volume && (
            <button type="button" disabled={!openVolume} onClick={(e) => { e.stopPropagation(); openVolume?.(s.key) }}
              className="nodrag text-muted-foreground enabled:hover:bg-muted/60 enabled:hover:text-foreground flex w-full items-center gap-2 px-3 py-2 text-left font-mono text-xs transition-colors">
              <HardDrive className="size-3.5 shrink-0" />
              <span className="truncate">{s.spec.volume.mountPath}</span>
              <span className="ml-auto shrink-0">{s.spec.volume.sizeGi} Gi</span>
            </button>
          )}
          <ConfigFileRows files={files} disabled={!openFile} onOpen={(at) => openFile?.(s.key, at)} />
        </div>
      )}
    </div>
    </div>
  )
}

const nodeTypes = { service: ServiceNode }

// connections reads the links between services from their network rules: a service that
// lets another in is called by it.
export function connections(doc: TemplateDoc): { from: string; to: string }[] {
  const byName = new Map(doc.services.map((s) => [s.name, s.key]))
  const out: { from: string; to: string }[] = []
  for (const s of doc.services) {
    for (const rule of s.spec.network?.ingress ?? []) {
      for (const p of rule.peers) {
        const from = p.kind === "app" && p.app ? byName.get(p.app) : undefined
        if (from && from !== s.key && !out.some((c) => c.from === from && c.to === s.key)) out.push({ from, to: s.key })
      }
    }
  }
  return out
}

const emptyNetwork: NetworkSpec = { ingress: [], egressRestricted: true, egress: [] }

// link lets service from call service to: to accepts from, and from may reach to.
export function link(doc: TemplateDoc, fromKey: string, toKey: string): TemplateDoc {
  const from = doc.services.find((s) => s.key === fromKey)
  const to = doc.services.find((s) => s.key === toKey)
  if (!from || !to || from.key === to.key) return doc
  return {
    services: doc.services.map((s) => {
      const net = { ...emptyNetwork, ...s.spec.network }
      if (s.key === to.key) return { ...s, spec: { ...s.spec, network: { ...net, ingress: [...net.ingress, { peers: [{ kind: "app", app: from.name, ports: [] }] }] } } }
      if (s.key === from.key) return { ...s, spec: { ...s.spec, network: { ...net, egress: [...net.egress, { peers: [{ kind: "app", app: to.name, ports: [] }] }] } } }
      return s
    }),
  }
}

// unlink removes what link added, in both directions of the rules.
export function unlink(doc: TemplateDoc, fromKey: string, toKey: string): TemplateDoc {
  const from = doc.services.find((s) => s.key === fromKey)
  const to = doc.services.find((s) => s.key === toKey)
  if (!from || !to) return doc
  const drop = (rules: NetworkSpec["ingress"], name: string) =>
    rules.map((r) => ({ ...r, peers: r.peers.filter((p) => !(p.kind === "app" && p.app === name)) })).filter((r) => r.peers.length > 0)
  return {
    services: doc.services.map((s) => {
      const net = { ...emptyNetwork, ...s.spec.network }
      if (s.key === to.key) return { ...s, spec: { ...s.spec, network: { ...net, ingress: drop(net.ingress, from.name) } } }
      if (s.key === from.key) return { ...s, spec: { ...s.spec, network: { ...net, egress: drop(net.egress, to.name) } } }
      return s
    }),
  }
}

function layout(doc: TemplateDoc, problems: Map<string, number>): { nodes: Node<ServiceNodeData>[]; edges: Edge[] } {
  return {
    nodes: doc.services.map((s) => ({ id: s.key, type: "service", position: s.position, data: { service: s, problems: problems.get(s.key) ?? 0 } })),
    edges: connections(doc).map((c) => ({
      id: `${c.from}->${c.to}`, source: c.from, target: c.to, animated: false,
      style: { strokeDasharray: "5 5", stroke: "var(--muted-foreground)" }, markerEnd: { type: MarkerType.ArrowClosed },
    })),
  }
}

export type NewServiceKind = "image" | "repo"

// TemplateCanvas draws a template's services and the connections between them. Without
// onChange it's read-only.
const noProblems: { service?: string }[] = []

export function TemplateCanvas({ doc, problems = noProblems, selected, onSelect, onChange, onAdd, onDelete, onOpenVolume, onOpenConfigFile, className }: {
  doc: TemplateDoc
  problems?: { service?: string }[]
  selected?: string | null
  onSelect?: (key: string | null) => void
  onChange?: (doc: TemplateDoc) => void
  onAdd?: (kind: NewServiceKind, at: { x: number; y: number }) => void
  onDelete?: (key: string) => void
  onOpenVolume?: (key: string) => void
  onOpenConfigFile?: (key: string, at: ConfigFileAt) => void
  className?: string
}) {
  const editable = !!onChange
  const counts = useMemo(() => {
    const m = new Map<string, number>()
    problems.forEach((p) => p.service && m.set(p.service, (m.get(p.service) ?? 0) + 1))
    return m
  }, [problems])
  const shaped = useMemo(() => layout(doc, counts), [doc, counts])
  const [nodes, setNodes, onNodesChange] = useNodesState(shaped.nodes)
  const [edges, setEdges, onEdgesChange] = useEdgesState(shaped.edges)
  useEffect(() => {
    setNodes(shaped.nodes.map((n) => ({ ...n, selected: n.id === selected })))
    setEdges(shaped.edges)
  }, [shaped, selected, setNodes, setEdges])
  const { screenToFlowPosition, fitView } = useReactFlow()
  const count = doc.services.length
  useEffect(() => { if (count > 0) void fitView({ padding: 0.3, maxZoom: 1 }) }, [count, fitView])

  const [paneMenu, setPaneMenu] = useState<{ x: number; y: number; at: { x: number; y: number } } | null>(null)
  const [nodeMenu, setNodeMenu] = useState<{ x: number; y: number; key: string } | null>(null)
  const menuService = doc.services.find((s) => s.key === nodeMenu?.key)

  const onConnect = (c: Connection) => {
    if (onChange && c.source && c.target && c.source !== c.target) onChange(link(doc, c.source, c.target))
  }

  return (
    <div className={cn("relative h-full w-full", className)}
      onContextMenu={(e) => e.preventDefault()}>
      <Editable.Provider value={editable}>
      <VolumeOpener.Provider value={onOpenVolume ?? null}>
      <FileOpener.Provider value={onOpenConfigFile ?? null}>
        <ReactFlow
          nodes={nodes} edges={edges} nodeTypes={nodeTypes}
          onNodesChange={onNodesChange} onEdgesChange={onEdgesChange}
          nodesDraggable={editable} nodesConnectable={editable} elementsSelectable={editable || !!onSelect}
          onConnect={onConnect}
          onNodeClick={(_, n) => onSelect?.(n.id)}
          onPaneClick={() => onSelect?.(null)}
          onNodeDragStop={(_, n) => {
            if (!onChange) return
            onChange({ services: doc.services.map((s) => (s.key === n.id ? { ...s, position: { x: Math.round(n.position.x), y: Math.round(n.position.y) } } : s)) })
          }}
          onEdgesDelete={(gone) => {
            if (!onChange) return
            let next = doc
            gone.forEach((e) => { next = unlink(next, e.source, e.target) })
            onChange(next)
          }}
          onNodesDelete={(gone) => gone.forEach((n) => onDelete?.(n.id))}
          deleteKeyCode={editable ? ["Backspace", "Delete"] : null}
          onPaneContextMenu={(e) => {
            if (!onAdd) return
            e.preventDefault()
            const box = (e.currentTarget as HTMLElement).closest(".react-flow")?.getBoundingClientRect()
            setPaneMenu({ x: e.clientX - (box?.left ?? 0), y: e.clientY - (box?.top ?? 0), at: screenToFlowPosition({ x: e.clientX, y: e.clientY }) })
          }}
          onNodeContextMenu={(e, n) => {
            if (!editable) return
            e.preventDefault()
            const box = (e.currentTarget as HTMLElement).closest(".react-flow")?.getBoundingClientRect()
            setNodeMenu({ x: e.clientX - (box?.left ?? 0), y: e.clientY - (box?.top ?? 0), key: n.id })
          }}
          fitView fitViewOptions={{ padding: 0.3, maxZoom: 1 }} proOptions={{ hideAttribution: true }} minZoom={0.3} maxZoom={1.5}
          colorMode={document.documentElement.classList.contains("dark") ? "dark" : "light"}
        >
          <Background gap={24} />
          {editable && <Controls showInteractive={false} />}
        </ReactFlow>
      </FileOpener.Provider>
      </VolumeOpener.Provider>
      </Editable.Provider>
      <DropdownMenu open={paneMenu !== null} onOpenChange={(v) => !v && setPaneMenu(null)} modal={false}>
        <DropdownMenuTrigger asChild>
          <span aria-hidden className="pointer-events-none absolute size-0" style={{ left: paneMenu?.x ?? 0, top: paneMenu?.y ?? 0 }} />
        </DropdownMenuTrigger>
        <DropdownMenuContent align="start" className="w-52">
          <DropdownMenuGroup>
            <DropdownMenuLabel className="text-muted-foreground text-xs font-normal">New service</DropdownMenuLabel>
            <DropdownMenuItem onSelect={() => paneMenu && onAdd?.("image", paneMenu.at)}><Package /> From an image</DropdownMenuItem>
            <DropdownMenuItem onSelect={() => paneMenu && onAdd?.("repo", paneMenu.at)}><GitBranch /> From a repo</DropdownMenuItem>
          </DropdownMenuGroup>
        </DropdownMenuContent>
      </DropdownMenu>
      <DropdownMenu open={!!menuService} onOpenChange={(v) => !v && setNodeMenu(null)} modal={false}>
        <DropdownMenuTrigger asChild>
          <span aria-hidden className="pointer-events-none absolute size-0" style={{ left: nodeMenu?.x ?? 0, top: nodeMenu?.y ?? 0 }} />
        </DropdownMenuTrigger>
        {menuService && (
          <DropdownMenuContent align="start" className="w-52">
            <DropdownMenuGroup>
              <DropdownMenuLabel className="text-muted-foreground truncate text-xs font-normal">{menuService.name}</DropdownMenuLabel>
              <DropdownMenuItem onSelect={() => onSelect?.(menuService.key)}><Pencil /> Edit</DropdownMenuItem>
              <DropdownMenuItem onSelect={() => onOpenVolume?.(menuService.key)}>
                <HardDrive /> {menuService.spec.volume ? "Edit volume" : "Attach volume"}
              </DropdownMenuItem>
              <DropdownMenuItem onSelect={() => onOpenConfigFile?.(menuService.key, "new")}><FileText /> Add config file</DropdownMenuItem>
            </DropdownMenuGroup>
            <DropdownMenuSeparator />
            <DropdownMenuGroup>
              <DropdownMenuItem variant="destructive" onSelect={() => onDelete?.(menuService.key)}><Trash2 /> Delete service</DropdownMenuItem>
            </DropdownMenuGroup>
          </DropdownMenuContent>
        )}
      </DropdownMenu>
    </div>
  )
}
