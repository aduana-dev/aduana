import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { ArrowDownToLine, Bot, Check, ChevronDown, ChevronRight, CircleCheck, CircleDashed, CircleX, Cpu, EllipsisVertical, GitBranch, GitCommitHorizontal, Globe, Hammer, LoaderCircle, Package, Plus, RefreshCw, RotateCcw, ScrollText, Search, Server, Trash2, X } from "lucide-react"
import { useEffect, useRef, useState, type FormEvent, type ReactNode } from "react"

import { NetworkPolicies, type PolicyFocus } from "@/components/network-policies"
import { SecurityTab } from "@/components/security-tab"
import { VariablesTab } from "@/components/variables-tab"
import { toast } from "@yusufceng1z/ding-react"

import { ConfirmDialog } from "@/components/name-dialog"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Avatar, AvatarFallback } from "@/components/ui/avatar"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Sheet, SheetClose, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { Switch } from "@/components/ui/switch"
import { api, type App, type AppPort, type AppSpec, type Build, type CustomDomain, type Deployment, type Environment, type Me, type Route, routeURL } from "@/lib/api"
import { can } from "@/lib/auth"
import { cn } from "@/lib/utils"

interface Props {
  me: Me
  projectId: string
  env: Environment
  app: App
  onClose: () => void
  onChanged: () => void
  references?: string[] // app.NAME pairs this app may reference
  appNames?: string[] // Every app in the environment, for network rules
  policyFocus?: PolicyFocus // Rules to scroll to and highlight, from a canvas click
  tab?: string // Kept by the parent, so a new revision doesn't jump back to Settings
  onTabChange?: (tab: string) => void
}

// splitCommand reads a command line the way a shell would split words, honouring single
// and double quotes and backslashes. It runs no shell: the result is passed in exec form.
function splitCommand(line: string): string[] {
  const out: string[] = []
  let cur = "", has = false, quote: "'" | '"' | null = null
  for (let i = 0; i < line.length; i++) {
    const ch = line[i]
    if (quote) {
      if (ch === quote) quote = null
      else if (ch === "\\" && quote === '"' && i + 1 < line.length) cur += line[++i]
      else cur += ch
    } else if (ch === "'" || ch === '"') { quote = ch; has = true }
    else if (ch === "\\" && i + 1 < line.length) { cur += line[++i]; has = true }
    else if (/\s/.test(ch)) { if (has) { out.push(cur); cur = ""; has = false } }
    else { cur += ch; has = true }
  }
  if (has) out.push(cur)
  return out
}

function joinCommand(parts: string[] | undefined): string {
  return (parts ?? []).map((p) => (p !== "" && /^[\w@%+=:,./-]+$/.test(p) ? p : `'${p.replace(/'/g, `'\\''`)}'`)).join(" ")
}

function StartCommand({ spec, setSpec }: { spec: AppSpec; setSpec: (s: AppSpec) => void }) {
  const [text, setText] = useState(() => joinCommand(spec.command))
  // Follow the command when it changes from outside, such as a discard from the canvas.
  const command = JSON.stringify(spec.command ?? [])
  useEffect(() => {
    if (JSON.stringify(splitCommand(text)) !== command) setText(joinCommand(spec.command))
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [command])
  return (
    <div className="grid gap-2">
      <Label htmlFor="start-command">Start command</Label>
      <Input id="start-command" className="font-mono" placeholder="Use the image's default" value={text}
        onChange={(e) => {
          setText(e.target.value)
          const parts = splitCommand(e.target.value)
          setSpec({ ...spec, command: parts.length ? parts : undefined })
        }} />
      <p className="text-muted-foreground text-xs">
        Replaces the image's entrypoint and command. It runs without a shell; for pipes or <code>&amp;&amp;</code>, use <code>sh -c '…'</code>.
      </p>
    </div>
  )
}

// ExtraPorts edits the ports beside the main HTTP port, such as gRPC or metrics.
function ExtraPorts({ spec, setSpec, canWrite }: { spec: AppSpec; setSpec: (s: AppSpec) => void; canWrite: boolean }) {
  const ports = spec.ports ?? []
  const update = (i: number, p: AppPort) => setSpec({ ...spec, ports: ports.map((x, j) => (j === i ? p : x)) })
  return (
    <div className="grid gap-2">
      <Label>Extra ports</Label>
      <p className="text-muted-foreground text-xs">
        Other apps reach these on the same number. Public routes and the health check use the HTTP port.
      </p>
      {ports.map((p, i) => (
        <div key={i} className="flex items-center gap-2">
          <Input aria-label="Port name" className="font-mono text-xs" placeholder="grpc" value={p.name}
            onChange={(e) => update(i, { ...p, name: e.target.value })} />
          <Input aria-label="Port number" type="number" className="w-28" placeholder="9090" value={p.port || ""}
            onChange={(e) => update(i, { ...p, port: Number(e.target.value) })} />
          <Select value={p.protocol} onValueChange={(v) => update(i, { ...p, protocol: v as AppPort["protocol"] })} disabled={!canWrite}>
            <SelectTrigger aria-label="Protocol" className="w-24"><SelectValue /></SelectTrigger>
            <SelectContent>
              <SelectItem value="TCP">TCP</SelectItem>
              <SelectItem value="UDP">UDP</SelectItem>
            </SelectContent>
          </Select>
          <Button variant="ghost" size="icon" aria-label={`Remove port ${p.name}`}
            onClick={() => setSpec({ ...spec, ports: ports.filter((_, j) => j !== i) })}><Trash2 /></Button>
        </div>
      ))}
      {canWrite && (
        <Button variant="outline" size="sm" className="justify-self-start"
          onClick={() => setSpec({ ...spec, ports: [...ports, { name: "", port: 0, protocol: "TCP" }] })}>
          <Plus />Add port
        </Button>
      )}
    </div>
  )
}

function SettingsTab({ spec, setSpec, canWrite, source }: { spec: AppSpec; setSpec: (s: AppSpec) => void; canWrite: boolean; source?: App["source"] }) {
  const autoscale = spec.instances.min !== spec.instances.max
  return (
    <fieldset disabled={!canWrite} className="grid gap-6">
      {source ? (
        <div className="grid gap-2">
          <Label>Repository</Label>
          <p className="bg-muted/50 rounded-md border px-3 py-2 font-mono text-xs break-all">{source.url}</p>
        </div>
      ) : (
        <div className="grid gap-2">
          <Label htmlFor="image">Image</Label>
          <Input id="image" value={spec.image} onChange={(e) => setSpec({ ...spec, image: e.target.value })} />
        </div>
      )}
      <StartCommand spec={spec} setSpec={setSpec} />
      <div className="grid grid-cols-2 gap-4">
        <div className="grid gap-2">
          <Label htmlFor="port">HTTP port</Label>
          <Input id="port" type="number" value={spec.port} onChange={(e) => setSpec({ ...spec, port: Number(e.target.value) })} />
        </div>
        <div className="grid gap-2">
          <Label>Size</Label>
          <Select value={spec.size} onValueChange={(v) => setSpec({ ...spec, size: v as AppSpec["size"] })} disabled={!canWrite}>
            <SelectTrigger aria-label="Size"><SelectValue /></SelectTrigger>
            <SelectContent>
              <SelectItem value="small">Small</SelectItem>
              <SelectItem value="medium">Medium</SelectItem>
              <SelectItem value="large">Large</SelectItem>
            </SelectContent>
          </Select>
        </div>
      </div>
      <ExtraPorts spec={spec} setSpec={setSpec} canWrite={canWrite} />
      <div className="grid gap-2">
      <div className="grid grid-cols-2 gap-4">
        <div className="grid gap-2">
          <Label htmlFor="min">Instances, at least</Label>
          <Input id="min" type="number" min={1} max={50} value={spec.instances.min}
            onChange={(e) => setSpec({ ...spec, instances: { ...spec.instances, min: Number(e.target.value) } })} />
        </div>
        <div className="grid gap-2">
          <Label htmlFor="max">At most</Label>
          <Input id="max" type="number" min={1} max={50} value={spec.instances.max}
            onChange={(e) => setSpec({ ...spec, instances: { ...spec.instances, max: Number(e.target.value) } })} />
        </div>
      </div>
      <p className="text-muted-foreground text-xs">
        {autoscale ? "Scales automatically with load." : "Keeps a fixed number of instances running."}
      </p>
      </div>
      <div className="grid gap-2">
        <Label htmlFor="health">Health check path</Label>
        <Input id="health" placeholder="/healthz" value={spec.healthCheck} onChange={(e) => setSpec({ ...spec, healthCheck: e.target.value })} />
      </div>
    </fieldset>
  )
}

function normalizePath(p: string) {
  return "/" + p.split("/").filter(Boolean).join("/")
}

// PortPicker chooses which port serves a route. It only shows when the app has extra TCP ports.
function PortPicker({ spec, ports, value, onChange, disabled }: {
  spec: AppSpec; ports: AppPort[]; value: string; onChange: (v: string) => void; disabled?: boolean
}) {
  const missing = value !== "" && !ports.some((p) => p.name === value)
  if (ports.length === 0 && !missing) return null
  return (
    <label className="flex items-center gap-2 text-xs">
      <span className="text-muted-foreground">Sends to port</span>
      <Select value={value || "http"} onValueChange={(v) => onChange(v === "http" ? "" : v)} disabled={disabled}>
        <SelectTrigger aria-label="Port" size="sm" className="h-7 w-auto font-mono text-xs"><SelectValue /></SelectTrigger>
        <SelectContent>
          <SelectItem value="http">http ({spec.port})</SelectItem>
          {ports.map((p) => <SelectItem key={p.name} value={p.name}>{p.name} ({p.port})</SelectItem>)}
          {missing && <SelectItem value={value}>{value} (removed)</SelectItem>}
        </SelectContent>
      </Select>
      {missing && <span className="text-destructive">This port no longer exists. Choose another.</span>}
    </label>
  )
}

function RoutesTab({ spec, setSpec, env, app, canWrite }: {
  spec: AppSpec; setSpec: (s: AppSpec) => void; env: Environment; app: App; canWrite: boolean
}) {
  const [label, setLabel] = useState(`${app.name}-${env.name}`)
  const [domain, setDomain] = useState(env.defaultDomain)
  const [path, setPath] = useState("/")
  const [strip, setStrip] = useState(false)
  const [port, setPort] = useState("")
  const clean = normalizePath(path)
  const tcpPorts = (spec.ports ?? []).filter((p) => p.protocol === "TCP" && p.name.trim())
  const host = `${label.trim().toLowerCase()}.${domain}`
  const sample = clean === "/" ? "/cart" : `${clean}/cart`
  function add(e: FormEvent) {
    e.preventDefault()
    const route: Route = { host, path: clean, stripPrefix: clean !== "/" && strip, ...(port ? { port } : {}) }
    if (spec.routes.some((r) => r.host === route.host && r.path === route.path)) {
      toast.error(`${routeURL(route)} is already listed`)
      return
    }
    setSpec({ ...spec, routes: [...spec.routes, route] })
    setPath("/")
    setStrip(false)
    setPort("")
  }
  function update(i: number, r: Route) {
    setSpec({ ...spec, routes: spec.routes.map((x, j) => (j === i ? r : x)) })
  }
  return (
    <div className="grid gap-4">
      <p className="text-muted-foreground text-xs leading-relaxed">
        Requests for a host and path reach this app. Other apps, even in other projects, can use other paths on the same host. The longest matching path wins.
      </p>
      {spec.routes.length === 0 && <p className="text-muted-foreground text-sm">This app has no routes.</p>}
      {spec.routes.map((r, i) => (
        <div key={`${r.host}${r.path}`} className="grid gap-3 rounded-md border px-4 py-3 text-sm">
          <div className="flex items-center justify-between gap-2">
            <span className="min-w-0 truncate font-mono text-xs" title={routeURL(r)}>
              {r.host}<span className="text-violet-600 dark:text-violet-400">{r.path === "/" ? "/" : r.path + "/*"}</span>
            </span>
            {canWrite && (
              <Button variant="ghost" size="icon" className="size-7" aria-label={`Remove ${routeURL(r)}`}
                onClick={() => setSpec({ ...spec, routes: spec.routes.filter((_, j) => j !== i) })}><X /></Button>
            )}
          </div>
          <PortPicker spec={spec} ports={tcpPorts} value={r.port ?? ""} disabled={!canWrite}
            onChange={(v) => update(i, { ...r, port: v || undefined })} />
          {r.path !== "/" && (
            <label className="flex items-center gap-2 text-xs">
              <Switch checked={!!r.stripPrefix} disabled={!canWrite} onCheckedChange={(v) => update(i, { ...r, stripPrefix: v })} aria-label={`Remove ${r.path} before it reaches the app`} />
              <span className="text-muted-foreground">
                Remove <code>{r.path}</code>: the app receives <code>{r.stripPrefix ? "/cart" : `${r.path}/cart`}</code>
              </span>
            </label>
          )}
        </div>
      ))}
      {canWrite && (
        <form onSubmit={add} className="grid gap-3 rounded-md border border-dashed p-4">
          <Label htmlFor="route-label">Add a route</Label>
          <div className="flex items-center gap-1.5">
            <Input id="route-label" aria-label="Host name" required className="min-w-0" value={label} onChange={(e) => setLabel(e.target.value)} />
            <span className="text-muted-foreground">.</span>
            <Select value={domain} onValueChange={setDomain}>
              <SelectTrigger aria-label="Base domain" className="min-w-0"><SelectValue /></SelectTrigger>
              <SelectContent>{env.domains.map((d) => <SelectItem key={d} value={d}>{d}</SelectItem>)}</SelectContent>
            </Select>
          </div>
          <Input aria-label="Path" className="font-mono text-xs" placeholder="/ or /api" value={path} onChange={(e) => setPath(e.target.value)} />
          {clean !== "/" && (
            <label className="flex items-center gap-2 text-xs">
              <Switch checked={strip} onCheckedChange={setStrip} aria-label="Remove the path before it reaches the app" />
              <span className="text-muted-foreground">
                Remove <code>{clean}</code>: <code>{host}{sample}</code> arrives as <code>{strip ? "/cart" : sample}</code>
              </span>
            </label>
          )}
          <PortPicker spec={spec} ports={tcpPorts} value={port} onChange={setPort} />
          <div className="pt-1"><Button type="submit" variant="outline" size="sm">Add route</Button></div>
        </form>
      )}
    </div>
  )
}

// LogView is the terminal-style pane shared by runtime and build logs. It follows the
// tail while the reader is at the bottom and stops following once they scroll up.
function LogView({ children, className, empty, deps }: { children?: ReactNode; className?: string; empty: string; deps: unknown }) {
  const box = useRef<HTMLDivElement>(null)
  const follow = useRef(true)
  useEffect(() => {
    const el = box.current
    if (el && follow.current) el.scrollTop = el.scrollHeight
  }, [deps])
  return (
    <div ref={box}
      onScroll={(e) => { const el = e.currentTarget; follow.current = el.scrollHeight - el.scrollTop - el.clientHeight < 24 }}
      className={cn("min-w-0 overflow-auto rounded-lg border border-zinc-800 bg-zinc-950 px-4 py-3 font-mono text-[13px] leading-6 text-zinc-100 shadow-inner", className)}>
      {children ?? <span className="text-zinc-500">{empty}</span>}
    </div>
  )
}

type Level = "trace" | "debug" | "info" | "warn" | "error" | "fatal"
const levels: Level[] = ["trace", "debug", "info", "warn", "error", "fatal"]

const levelStyle: Record<Level, string> = {
  trace: "bg-zinc-800 text-zinc-400",
  debug: "bg-zinc-800 text-zinc-300",
  info: "bg-sky-500/15 text-sky-300",
  warn: "bg-amber-500/15 text-amber-300",
  error: "bg-red-500/20 text-red-300",
  fatal: "bg-red-600 text-white",
}

const replicaColors = ["text-sky-400", "text-violet-400", "text-emerald-400", "text-amber-400", "text-pink-400", "text-teal-400", "text-orange-400", "text-lime-400"]

interface LogLine {
  id: number
  instance: string
  time: Date
  raw: string
  json: Record<string, unknown> | null
  message: string
  level: Level | null
}

function toLevel(v: unknown): Level | null {
  if (typeof v === "number") return v >= 60 ? "fatal" : v >= 50 ? "error" : v >= 40 ? "warn" : v >= 30 ? "info" : v >= 20 ? "debug" : "trace"
  if (typeof v !== "string") return null
  const l = v.toLowerCase()
  if (l.startsWith("warn")) return "warn"
  if (l === "err" || l === "error") return "error"
  if (l === "fatal" || l === "panic" || l === "critical" || l === "crit" || l === "emerg" || l === "alert") return "fatal"
  if (l === "notice") return "info"
  return (levels as string[]).includes(l) ? (l as Level) : null
}

// textLevel finds the level of a plain text line: logfmt's level=warn, or a bare word such
// as [ERROR] or "INFO " near the start of the line.
function textLevel(raw: string): Level | null {
  const kv = /\b(?:level|lvl|severity)=["']?(\w+)/i.exec(raw)
  if (kv) return toLevel(kv[1])
  const word = /\b(TRACE|DEBUG|INFO|NOTICE|WARN|WARNING|ERROR|ERR|FATAL|PANIC|CRITICAL|CRIT)\b/.exec(raw.slice(0, 80))
  return word ? toLevel(word[1]) : null
}

function toTime(v: unknown): Date | null {
  if (typeof v === "number") return new Date(v > 1e12 ? v : v * 1000) // Milliseconds or seconds.
  if (typeof v !== "string" || !v) return null
  const d = new Date(v)
  return isNaN(d.getTime()) ? null : d
}

// parseLine reads one line of output. JSON lines give their message, level and time;
// anything else is shown as it is.
function parseLine(id: number, instance: string, time: string, text: string): LogLine {
  const raw = text.replace(/\r?\n$/, "")
  let json: Record<string, unknown> | null = null
  const trimmed = raw.trim()
  if (trimmed.startsWith("{")) {
    try {
      const v = JSON.parse(trimmed)
      if (v && typeof v === "object" && !Array.isArray(v)) json = v as Record<string, unknown>
    } catch { /* Not JSON after all. */ }
  }
  const field = (...keys: string[]) => json && keys.map((k) => json[k]).find((v) => v !== undefined && v !== null && v !== "")
  const msg = field("msg", "message", "log", "text", "event")
  return {
    id, instance, raw, json,
    message: msg === undefined || msg === null ? raw : typeof msg === "string" ? msg : JSON.stringify(msg),
    level: json ? toLevel(field("level", "lvl", "severity", "levelname", "log.level")) : textLevel(raw),
    time: toTime(time) ?? toTime(field("time", "ts", "timestamp", "@timestamp")) ?? new Date(),
  }
}

function formatTime(d: Date) {
  return d.toLocaleTimeString(undefined, { hour12: false, hour: "2-digit", minute: "2-digit", second: "2-digit" }) + "." + String(d.getMilliseconds()).padStart(3, "0")
}

function Highlight({ text, query }: { text: string; query: string }) {
  if (!query) return <>{text}</>
  const parts: ReactNode[] = []
  const lower = text.toLowerCase()
  let from = 0
  for (let i = lower.indexOf(query, from); i !== -1; i = lower.indexOf(query, from)) {
    parts.push(text.slice(from, i), <mark key={i} className="rounded-sm bg-amber-400/30 text-inherit">{text.slice(i, i + query.length)}</mark>)
    from = i + query.length
  }
  parts.push(text.slice(from))
  return <>{parts}</>
}

// PrettyJSON colours keys, strings, numbers and literals of an indented JSON value.
function PrettyJSON({ value }: { value: unknown }) {
  const text = JSON.stringify(value, null, 2)
  const out: ReactNode[] = []
  const token = /("(?:\\.|[^"\\])*")(\s*:)?|\b(true|false|null)\b|-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?/g
  let last = 0
  for (let m = token.exec(text); m; m = token.exec(text)) {
    out.push(text.slice(last, m.index))
    const cls = m[1] ? (m[2] ? "text-sky-300" : "text-emerald-300") : m[3] ? "text-violet-300" : "text-amber-300"
    out.push(<span key={m.index} className={cls}>{m[1] ?? m[0]}</span>)
    if (m[2]) out.push(m[2])
    last = m.index + m[0].length
  }
  out.push(text.slice(last))
  return <>{out}</>
}

function copy(text: string, what: string) {
  navigator.clipboard.writeText(text).then(() => toast.success(`${what} copied`), () => toast.error("Couldn't copy"))
}

function LogRow({ line, open, onToggle, query, color }: { line: LogLine; open: boolean; onToggle: () => void; query: string; color: string }) {
  return (
    <div className={cn("border-b border-zinc-800/70", open && "bg-zinc-900")}>
      <button type="button" onClick={onToggle} aria-expanded={open}
        className="grid w-full grid-cols-[1rem_6.5rem_3.5rem_3.75rem_minmax(0,1fr)] items-center gap-3 px-3 py-1.5 text-left hover:bg-white/5">
        <ChevronRight className={cn("size-3.5 text-zinc-500 transition-transform", open && "rotate-90")} />
        <span className="text-zinc-500 tabular-nums" title={line.time.toISOString()}>{formatTime(line.time)}</span>
        <span className={cn("truncate", color)} title={line.instance}>{line.instance.slice(-5)}</span>
        <span>{line.level && <span className={cn("rounded px-1.5 py-0.5 text-[10px] font-semibold uppercase", levelStyle[line.level])}>{line.level}</span>}</span>
        <span className={cn("truncate", line.level === "error" || line.level === "fatal" ? "text-red-300" : "text-zinc-100")}>
          <Highlight text={line.message} query={query} />
        </span>
      </button>
      {open && (
        <div className="relative px-3 pt-1 pb-3 pl-[8.5rem]">
          <div className="absolute top-1 right-3 flex gap-1.5">
            {line.json && <Button variant="outline" size="xs" className="h-6 border-zinc-700 bg-zinc-900 px-2 text-[11px] text-zinc-300 hover:bg-zinc-800 hover:text-white" onClick={() => copy(JSON.stringify(line.json, null, 2), "JSON")}>Copy JSON</Button>}
            <Button variant="outline" size="xs" className="h-6 border-zinc-700 bg-zinc-900 px-2 text-[11px] text-zinc-300 hover:bg-zinc-800 hover:text-white" onClick={() => copy(line.raw, "Line")}>Copy raw</Button>
          </div>
          <div className="mb-2 flex flex-wrap gap-x-4 text-[11px] text-zinc-500">
            <span>{line.time.toISOString()}</span>
            <span>{line.instance}</span>
          </div>
          <pre className="pr-44 break-words whitespace-pre-wrap text-zinc-200">
            {line.json ? <PrettyJSON value={line.json} /> : line.raw}
          </pre>
        </div>
      )}
    </div>
  )
}

function LogsTab({ base }: { base: string }) {
  const [lines, setLines] = useState<LogLine[]>([])
  const [state, setState] = useState<"connecting" | "live" | "unavailable">("connecting")
  const [query, setQuery] = useState("")
  const [replica, setReplica] = useState("all")
  const [hidden, setHidden] = useState<Set<Level | "other">>(new Set())
  const [expanded, setExpanded] = useState<Set<number>>(new Set())
  const [follow, setFollow] = useState(true)
  const [unseen, setUnseen] = useState(0)
  const seq = useRef(0)
  const box = useRef<HTMLDivElement>(null)
  const followRef = useRef(true)
  followRef.current = follow

  useEffect(() => {
    const source = new EventSource(`/api/v1${base}/logs`)
    source.onopen = () => setState("live")
    source.onerror = () => { setState("unavailable"); source.close() }
    source.onmessage = (e) => {
      const m = JSON.parse(e.data) as { instance: string; text: string; time?: string }
      const line = parseLine(seq.current++, m.instance, m.time ?? "", m.text)
      setLines((l) => [...l, line].slice(-2000))
      if (!followRef.current) setUnseen((n) => n + 1)
    }
    return () => source.close()
  }, [base])

  const q = query.trim().toLowerCase()
  const replicas = [...new Set(lines.map((l) => l.instance))].sort()
  const colorOf = (instance: string) => replicaColors[Math.max(0, replicas.indexOf(instance)) % replicaColors.length]
  const byReplica = replica === "all" ? lines : lines.filter((l) => l.instance === replica)
  const chips = [...levels, "other"] as const
  const counts = Object.fromEntries(chips.map((c) => [c, byReplica.filter((x) => (x.level ?? "other") === c).length])) as Record<(typeof chips)[number], number>
  const shown = byReplica.filter((l) => !hidden.has(l.level ?? "other") && (!q || l.raw.toLowerCase().includes(q)))
  const allOpen = shown.length > 0 && shown.every((l) => expanded.has(l.id))

  useEffect(() => {
    const el = box.current
    if (el && follow) el.scrollTop = el.scrollHeight
  }, [shown.length, follow, lines])

  // Scrolling up pauses following; reaching the bottom again resumes it.
  function onScroll() {
    const el = box.current
    if (!el) return
    const atBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 16
    if (atBottom !== followRef.current) {
      followRef.current = atBottom
      setFollow(atBottom)
      if (atBottom) setUnseen(0)
    }
  }

  function toggleFollow() {
    const next = !follow
    followRef.current = next
    setFollow(next)
    if (next) {
      setUnseen(0)
      const el = box.current
      if (el) el.scrollTop = el.scrollHeight
    }
  }

  // Opening a line pauses following, so new output doesn't push it out of view.
  function toggle(id: number) {
    if (!expanded.has(id)) { followRef.current = false; setFollow(false) }
    setExpanded((s) => { const n = new Set(s); if (n.has(id)) n.delete(id); else n.add(id); return n })
  }

  return (
    <div className="grid min-w-0 gap-3">
      <div className="flex flex-wrap items-center gap-2">
        <div className="relative min-w-48 flex-1">
          <Search className="text-muted-foreground pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2" />
          <Input aria-label="Search logs" placeholder="Search messages and fields" className="pl-8" value={query} onChange={(e) => setQuery(e.target.value)} />
        </div>
        <Select value={replica} onValueChange={setReplica}>
          <SelectTrigger aria-label="Instance" className="w-48"><SelectValue /></SelectTrigger>
          <SelectContent>
            <SelectItem value="all">All instances ({replicas.length})</SelectItem>
            {replicas.map((r) => (
              <SelectItem key={r} value={r}><span className={cn("font-mono text-xs", colorOf(r))}>{r}</span></SelectItem>
            ))}
            {replica !== "all" && !replicas.includes(replica) && <SelectItem value={replica}>{replica}</SelectItem>}
          </SelectContent>
        </Select>
      </div>
      <div className="flex flex-wrap items-center gap-2">
        {chips.map((l) => (
          <button key={l} type="button" aria-pressed={!hidden.has(l)}
            onClick={() => setHidden((h) => { const n = new Set(h); if (n.has(l)) n.delete(l); else n.add(l); return n })}
            className={cn("rounded-md border px-2 py-0.5 text-[11px] font-medium uppercase transition-opacity", hidden.has(l) ? "opacity-40 line-through" : counts[l] ? "bg-muted" : "text-muted-foreground")}>
            {l} <span className="tabular-nums">{counts[l]}</span>
          </button>
        ))}
        <span className="text-muted-foreground ml-auto flex items-center gap-2 text-xs">
          <span className={cn("size-2 rounded-full", state === "live" ? "bg-emerald-500" : state === "unavailable" ? "bg-destructive" : "animate-pulse bg-amber-500")} />
          {state === "unavailable" ? "Unavailable" : state === "live" ? "Live" : "Connecting…"}
          <span className="tabular-nums">· {shown.length}/{lines.length} lines</span>
        </span>
        <Button variant="ghost" size="sm" disabled={!shown.length}
          onClick={() => setExpanded(allOpen ? new Set() : new Set(shown.map((l) => l.id)))}>
          {allOpen ? "Collapse all" : "Expand all"}
        </Button>
        <Button variant="ghost" size="sm" disabled={!lines.length} onClick={() => { setLines([]); setExpanded(new Set()); setUnseen(0) }}>Clear</Button>
        <Button variant={follow ? "default" : "outline"} size="sm" aria-pressed={follow} onClick={toggleFollow}>
          <ArrowDownToLine />{follow ? "Following" : unseen ? `Follow (${unseen} new)` : "Follow logs"}
        </Button>
      </div>
      {state === "unavailable" && (
        <p className="text-muted-foreground text-xs">Logs aren't available right now. The cluster may be unreachable.</p>
      )}
      <div ref={box} onScroll={onScroll}
        className="h-[calc(100dvh-21rem)] min-h-80 min-w-0 overflow-y-auto rounded-lg border border-zinc-800 bg-zinc-950 font-mono text-[12.5px] leading-5 shadow-inner">
        {shown.length ? shown.map((l) => (
          <LogRow key={l.id} line={l} open={expanded.has(l.id)} onToggle={() => toggle(l.id)} query={q} color={colorOf(l.instance)} />
        )) : (
          <p className="px-4 py-6 text-center text-zinc-500">{lines.length ? "No lines match these filters." : "No output yet."}</p>
        )}
      </div>
    </div>
  )
}

function DomainsSection({ base, canEdit }: { base: string; canEdit: boolean }) {
  const queryClient = useQueryClient()
  const [host, setHost] = useState("")
  const domains = useQuery({
    queryKey: ["domains", base],
    queryFn: () => api.get<{ domains: CustomDomain[] }>(`${base}/domains`).then((r) => r.domains),
  })
  const refresh = () => queryClient.invalidateQueries({ queryKey: ["domains", base] })
  const add = useMutation({
    mutationFn: () => api.post(`${base}/domains`, { host }),
    onSuccess: () => { setHost(""); return refresh() },
    onError: (e) => toast.error(e.message),
  })
  const verify = useMutation({
    mutationFn: (id: string) => api.post(`${base}/domains/${id}/verify`),
    onSuccess: () => { toast.success("Domain verified"); return refresh() },
    onError: (e) => toast.error(e.message),
  })
  const remove = useMutation({
    mutationFn: (id: string) => api.delete(`${base}/domains/${id}`),
    onSuccess: refresh,
    onError: (e) => toast.error(e.message),
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    add.mutate()
  }
  return (
    <div className="grid gap-3 border-t pt-6">
      <h3 className="text-sm font-medium">Custom domains</h3>
      {domains.data?.map((d) => (
        <div key={d.id} className="grid gap-2 rounded-md border px-4 py-3 text-sm">
          <div className="flex items-center justify-between gap-2">
            <span className="truncate">{d.host}</span>
            <Badge variant={d.verified ? "secondary" : "outline"}>{d.verified ? "Live" : "Waiting for DNS"}</Badge>
          </div>
          {!d.verified && <p className="text-muted-foreground text-xs break-all">Add a CNAME record pointing at {d.target}</p>}
          {canEdit && (
            <div className="flex gap-2">
              {!d.verified && <Button variant="outline" size="sm" disabled={verify.isPending} onClick={() => verify.mutate(d.id)}>Check DNS</Button>}
              <Button variant="ghost" size="sm" onClick={() => remove.mutate(d.id)}>Remove</Button>
            </div>
          )}
        </div>
      ))}
      {canEdit && (
        <form onSubmit={submit} className="flex gap-2">
          <Input aria-label="Custom domain" placeholder="shop.example.com" required value={host} onChange={(e) => setHost(e.target.value)} />
          <Button type="submit" variant="outline" disabled={add.isPending}>Add</Button>
        </form>
      )}
    </div>
  )
}

const rtf = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" })
const units: [number, Intl.RelativeTimeFormatUnit][] = [[60, "second"], [60, "minute"], [24, "hour"], [7, "day"], [4.345, "week"], [12, "month"], [Infinity, "year"]]

function timeAgo(iso: string) {
  let v = (new Date(iso).getTime() - Date.now()) / 1000
  for (const [n, unit] of units) {
    if (Math.abs(v) < n) return rtf.format(Math.round(v), unit)
    v /= n
  }
  return ""
}

type Tone = "success" | "danger" | "progress" | "muted"

const toneBadge: Record<Tone, string> = {
  success: "border-emerald-500/30 bg-emerald-500/10 text-emerald-700 dark:text-emerald-400",
  danger: "border-destructive/30 bg-destructive/10 text-destructive",
  progress: "border-amber-500/30 bg-amber-500/10 text-amber-700 dark:text-amber-400",
  muted: "text-muted-foreground",
}

function StatusBadge({ tone, children }: { tone: Tone; children: ReactNode }) {
  return (
    <Badge variant="outline" className={cn("h-6 rounded-md px-2 text-[11px] font-medium tracking-wide uppercase", toneBadge[tone])}>
      {children}
    </Badge>
  )
}

function Who({ email, icon }: { email: string | null; icon: ReactNode }) {
  return (
    <Avatar className="relative size-8" title={email ?? "Automatic"}>
      <AvatarFallback className="text-[11px] font-medium uppercase">{email ? email.slice(0, 2) : <Bot className="size-4" />}</AvatarFallback>
      <span className="bg-background ring-background absolute -right-1 -bottom-1 z-10 flex size-4 items-center justify-center rounded-full ring-2 [&_svg]:size-3">
        {icon}
      </span>
    </Avatar>
  )
}

// Row is one deployment or build: status, who, what and when, then actions. Children
// render under it as an expandable detail area, like the active deployment's steps.
function Row({ status, who, title, meta, actions, highlight, children }: {
  status: ReactNode; who: ReactNode; title: ReactNode; meta: ReactNode; actions?: ReactNode; highlight?: boolean; children?: ReactNode
}) {
  return (
    <div className={cn("bg-card overflow-hidden rounded-lg border", highlight && "border-emerald-500/40 bg-emerald-500/[0.03]")}>
      <div className="grid grid-cols-[6.5rem_auto_minmax(0,1fr)_auto] items-center gap-4 px-4 py-4">
        <div>{status}</div>
        {who}
        <div className="grid min-w-0 gap-1">
          <span className="truncate text-sm font-medium">{title}</span>
          <span className="text-muted-foreground truncate text-xs">{meta}</span>
        </div>
        <div className="flex items-center gap-1">{actions}</div>
      </div>
      {children}
    </div>
  )
}

function Step({ state, label, detail }: { state: "done" | "running" | "failed" | "waiting"; label: string; detail?: ReactNode }) {
  return (
    <li className="flex items-center gap-4 py-2.5">
      <span className="flex w-8 justify-center">
        {state === "done" && <Check className="size-4 text-emerald-600 dark:text-emerald-400" />}
        {state === "running" && <LoaderCircle className="size-4 animate-spin text-amber-500" />}
        {state === "failed" && <X className="text-destructive size-4" />}
        {state === "waiting" && <CircleDashed className="text-muted-foreground size-4" />}
      </span>
      <span className="text-sm">{label}</span>
      {detail && <span className="text-muted-foreground ml-auto text-xs tabular-nums">{detail}</span>}
    </li>
  )
}

function deployTone(d: Deployment, active: boolean): [Tone, string] {
  if (active) return ["success", "Active"]
  if (d.status === "pending") return ["progress", "Deploying"]
  if (d.status === "failed") return ["danger", "Failed"]
  return ["muted", "Removed"]
}

function DeployMenu({ items }: { items: { label: string; icon: ReactNode; onSelect: () => void; disabled?: boolean }[] }) {
  if (!items.length) return null
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button variant="ghost" size="icon" className="size-8" aria-label="Deployment actions"><EllipsisVertical /></Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-52">
        {items.map((i) => <DropdownMenuItem key={i.label} disabled={i.disabled} onSelect={i.onSelect}>{i.icon}{i.label}</DropdownMenuItem>)}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

function DeploysTab({ base, app, canDeploy, onChanged, onViewLogs, onViewRoutes, canLogs }: {
  base: string; app: App; canDeploy: boolean; onChanged: () => void; onViewLogs: () => void; onViewRoutes: () => void; canLogs: boolean
}) {
  const [stepsOpen, setStepsOpen] = useState(true)
  const [historyOpen, setHistoryOpen] = useState(true)
  const deployments = useQuery({
    queryKey: ["deployments", base],
    queryFn: () => api.get<{ deployments: Deployment[] }>(`${base}/deployments`).then((r) => r.deployments),
    refetchInterval: 3000,
  })
  const rollback = useMutation({
    mutationFn: (revision: number) => api.post<{ status: string }>(`${base}/rollback`, { revision }),
    onSuccess: (r) => { toast.success(r.status === "requested" ? "Rollback sent for approval" : "Rolling back"); onChanged() },
    onError: (e) => toast.error(e.message),
  })

  const restart = useMutation({
    mutationFn: () => api.post<{ status: string }>(`${base}/restart`),
    onSuccess: () => { toast.success("Restarting: new instances replace the old ones one by one"); onChanged(); void deployments.refetch() },
    onError: (e) => toast.error(e.message),
  })

  const all = deployments.data ?? []
  const active = all.find((d) => d.status === "applied" && d.appRevision === app.deployedRevision)
  const inFlight = all.filter((d) => d.status === "pending" && (!active || d.createdAt > active.createdAt))
  const history = all.filter((d) => d !== active && !inFlight.includes(d))
  const routes = app.spec.routes
  const instances = app.spec.instances.min === app.spec.instances.max ? `${app.spec.instances.min}` : `${app.spec.instances.min}–${app.spec.instances.max}`
  const phase = app.status?.phase

  const card = (d: Deployment, isActive: boolean, body?: ReactNode) => {
    const [tone, label] = deployTone(d, isActive)
    const menu = [
      ...(canDeploy && d.status === "applied" && !isActive
        ? [{ label: "Roll back to this", icon: <RotateCcw />, disabled: rollback.isPending, onSelect: () => rollback.mutate(d.appRevision) }]
        : []),
      ...(canLogs && isActive ? [{ label: "View logs", icon: <ScrollText />, onSelect: onViewLogs }] : []),
    ]
    return (
      <Row key={d.id} highlight={isActive}
        status={<StatusBadge tone={tone}>{label}</StatusBadge>}
        who={<Who email={d.triggeredByEmail} icon={app.fromRepo ? <GitBranch /> : <Package />} />}
        title={<span title={d.message}>{d.message || `Revision ${d.appRevision}`}</span>}
        meta={<>{timeAgo(d.createdAt)}{d.triggeredByEmail ? ` by ${d.triggeredByEmail}` : ""} · revision {d.appRevision}</>}
        actions={<>
          {isActive && canLogs && <Button variant="outline" size="sm" onClick={onViewLogs}>View logs</Button>}
          {isActive && canDeploy && (
            <Button variant="outline" size="sm" disabled={restart.isPending} onClick={() => restart.mutate()}
              title="Replace the running instances with fresh ones, keeping this revision">
              <RefreshCw className={cn(restart.isPending && "animate-spin")} />Redeploy
            </Button>
          )}
          <DeployMenu items={menu} />
        </>}>
        {d.error && <p className="text-destructive border-t px-4 py-3 text-xs break-words">{d.error}</p>}
        {body}
      </Row>
    )
  }

  return (
    <div className="grid min-w-0 gap-6">
      <div className="text-muted-foreground flex flex-wrap items-center justify-between gap-x-6 gap-y-2 text-sm">
        {routes.length ? (
          <button type="button" className="hover:text-foreground flex min-w-0 items-center gap-2 text-left" onClick={onViewRoutes}>
            <Globe className="size-4 shrink-0 text-emerald-600 dark:text-emerald-400" />
            <span className="text-foreground truncate font-mono text-xs">{routeURL(routes[0])}</span>
            {routes.length > 1 && <span className="text-xs">+{routes.length - 1} more</span>}
          </button>
        ) : (
          <button type="button" className="hover:text-foreground flex items-center gap-2" onClick={onViewRoutes}>
            <Globe className="size-4" /> <span className="text-xs">No public route</span>
          </button>
        )}
        <div className="flex items-center gap-5 text-xs">
          <span className="flex items-center gap-1.5 capitalize"><Cpu className="size-4" />{app.spec.size}</span>
          <span className="flex items-center gap-1.5">
            <Server className="size-4" />
            {app.status ? `${app.status.ready}/${app.status.desired}` : instances} {(app.status?.desired ?? app.spec.instances.max) === 1 ? "instance" : "instances"}
          </span>
        </div>
      </div>

      {deployments.isSuccess && all.length === 0 && (
        <div className="text-muted-foreground rounded-lg border border-dashed px-6 py-10 text-center text-sm">
          No deploys yet. Apply this app's changes from the canvas to deploy it.
        </div>
      )}

      {(inFlight.length > 0 || active) && (
        <div className="grid gap-3">
          {inFlight.map((d) => card(d, false))}
          {active && card(active, true, (
            <div className="border-t border-emerald-500/20">
              <button type="button" onClick={() => setStepsOpen((v) => !v)}
                className="flex w-full items-center gap-4 bg-emerald-500/[0.06] px-4 py-3 text-left text-sm">
                <span className="w-[6.5rem]" />
                <span className="flex w-8 justify-center">
                  {phase === "degraded" ? <CircleX className="text-destructive size-4" /> : phase === "progressing" ? <LoaderCircle className="size-4 animate-spin text-amber-500" /> : <CircleCheck className="size-4 text-emerald-600 dark:text-emerald-400" />}
                </span>
                <span className={cn(phase === "degraded" ? "text-destructive" : phase === "progressing" ? "text-amber-600 dark:text-amber-400" : "text-emerald-700 dark:text-emerald-400")}>
                  {phase === "degraded" ? "Deployed, but not healthy" : phase === "progressing" ? "Rolling out" : "Deployment successful"}
                </span>
                <ChevronDown className={cn("text-muted-foreground ml-auto size-4 transition-transform", stepsOpen && "rotate-180")} />
              </button>
              {stepsOpen && (
                <ul className="py-1 pr-4 pl-[8.5rem]">
                  {app.fromRepo && <Step state="done" label="Build" detail={app.source?.branch} />}
                  <Step state="done" label="Deploy" detail={`revision ${active.appRevision}`} />
                  <Step state={phase === "degraded" ? "failed" : phase === "progressing" ? "running" : app.status ? "done" : "waiting"}
                    label="Instances healthy" detail={app.status ? `${app.status.ready}/${app.status.desired}` : undefined} />
                  <Step state={routes.length ? "done" : "waiting"} label="Network" detail={routes.length ? `${routes.length} ${routes.length === 1 ? "route" : "routes"}` : "No routes"} />
                </ul>
              )}
            </div>
          ))}
        </div>
      )}

      {history.length > 0 && (
        <div className="grid gap-3">
          <div className="flex items-center justify-between">
            <button type="button" onClick={() => setHistoryOpen((v) => !v)} className="flex items-center gap-2 text-xs font-medium tracking-wide uppercase">
              <ChevronDown className={cn("size-4 transition-transform", !historyOpen && "-rotate-90")} />History
            </button>
            <span className="text-muted-foreground text-xs">{history.length} {history.length === 1 ? "deploy" : "deploys"}</span>
          </div>
          {historyOpen && history.map((d) => card(d, false))}
        </div>
      )}
    </div>
  )
}

// RepoSettings saves when a field loses focus or on Enter, not while typing: saving checks
// the Dockerfile exists in the repo.
function RepoSettings({ base, repo, canEdit, onSaved }: { base: string; repo: { branch: string; dockerfile: string }; canEdit: boolean; onSaved: () => void }) {
  const [branch, setBranch] = useState(repo.branch)
  const [dockerfile, setDockerfile] = useState(repo.dockerfile)
  const dirty = branch !== repo.branch || dockerfile !== repo.dockerfile
  const save = useMutation({
    mutationFn: () => api.put(`${base}/repo`, { branch, dockerfile }),
    onSuccess: () => { toast.success("Saved. The next build uses these settings."); onSaved() },
    onError: (e) => toast.error(e.message),
  })
  const commit = () => { if (canEdit && dirty && !save.isPending) save.mutate() }
  const onKeyDown = (e: React.KeyboardEvent) => { if (e.key === "Enter") commit() }
  return (
    <fieldset disabled={!canEdit} className="grid gap-4 rounded-md border p-4">
      <div className="grid grid-cols-2 gap-4">
        <div className="grid gap-2">
          <Label htmlFor="repo-branch">Branch</Label>
          <Input id="repo-branch" value={branch} onChange={(e) => setBranch(e.target.value)} onBlur={commit} onKeyDown={onKeyDown} />
        </div>
        <div className="grid gap-2">
          <Label htmlFor="repo-dockerfile">Dockerfile path</Label>
          <Input id="repo-dockerfile" placeholder="Dockerfile" value={dockerfile} onChange={(e) => setDockerfile(e.target.value)} onBlur={commit} onKeyDown={onKeyDown} />
        </div>
      </div>
      <p className="text-muted-foreground -mt-1 text-xs leading-relaxed">
        Relative to the repo root, such as docker/api.Dockerfile. The build context stays the repo root.
        {save.isPending && " Saving…"}
      </p>
    </fieldset>
  )
}

function buildTone(b: Build): [Tone, string] {
  if (b.status === "succeeded") return ["success", "Built"]
  if (b.status === "failed") return ["danger", "Failed"]
  if (b.status === "running") return ["progress", "Building"]
  return ["muted", "Queued"]
}

function BuildRow({ b, defaultOpen }: { b: Build; defaultOpen: boolean }) {
  const [open, setOpen] = useState(defaultOpen)
  const [tone, label] = buildTone(b)
  return (
    <Row status={<StatusBadge tone={tone}>{label}</StatusBadge>}
      who={<Who email={b.triggeredByEmail} icon={<GitCommitHorizontal />} />}
      title={<code className="font-mono text-[13px]">{b.commitSha.slice(0, 12)}</code>}
      meta={<>{timeAgo(b.createdAt)}{b.triggeredByEmail ? ` by ${b.triggeredByEmail}` : " on a new commit"}</>}
      actions={b.log ? (
        <Button variant="ghost" size="sm" onClick={() => setOpen((v) => !v)} aria-expanded={open}>
          {open ? "Hide log" : "View log"}<ChevronDown className={cn("transition-transform", open && "rotate-180")} />
        </Button>
      ) : undefined}>
      {b.message && <p className="text-destructive border-t px-4 py-3 text-xs leading-relaxed break-words">{b.message}</p>}
      {open && b.log && (
        <div className="border-t p-3">
          <LogView className="max-h-[calc(100dvh-22rem)] min-h-48 break-words whitespace-pre-wrap" empty="" deps={b.log}>
            {b.log.slice(-20000)}
          </LogView>
        </div>
      )}
    </Row>
  )
}

function BuildsTab({ base, canBuild }: { base: string; canBuild: boolean }) {
  const queryClient = useQueryClient()
  const builds = useQuery({
    queryKey: ["builds", base],
    queryFn: () => api.get<{ builds: Build[]; repo: { repo: string; branch: string; dockerfile: string } | null }>(`${base}/builds`),
    refetchInterval: 2000,
  })
  const rebuild = useMutation({
    mutationFn: () => api.post(`${base}/builds`),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["builds", base] }),
    onError: (e) => toast.error(e.message),
  })
  const repo = builds.data?.repo
  return (
    <div className="grid min-w-0 grid-cols-1 gap-6">
      <div className="text-muted-foreground flex items-center justify-between gap-4 text-sm">
        <span className="flex min-w-0 items-center gap-2">
          <GitBranch className="size-4 shrink-0" />
          {repo ? <span className="truncate font-mono text-xs"><span className="text-foreground">{repo.branch}</span> · {repo.dockerfile || "Dockerfile"}</span> : <span className="text-xs">Repository</span>}
        </span>
        {canBuild && <Button variant="outline" size="sm" disabled={rebuild.isPending} onClick={() => rebuild.mutate()}><Hammer />Build now</Button>}
      </div>
      {builds.data?.builds.length === 0 && (
        <div className="text-muted-foreground rounded-lg border border-dashed px-6 py-10 text-center text-sm">Waiting for the first commit check.</div>
      )}
      <div className="grid gap-3">
        {builds.data?.builds.map((b, i) => <BuildRow key={b.id} b={b} defaultOpen={i === 0} />)}
      </div>
    </div>
  )
}

// specKey compares specs the way the server stores them, leaving out variables, which the
// Variables tab saves on its own.
function specKey(s: AppSpec) {
  return JSON.stringify({ ...s, image: s.image.trim(), command: s.command?.length ? s.command : undefined, variables: null })
}

// specProblem catches values that are only half typed, so they aren't sent to the server.
function specProblem(s: AppSpec): string | null {
  if (!s.image.trim()) return "enter an image"
  if (!Number.isInteger(s.port) || s.port < 1 || s.port > 65535) return "the port must be between 1 and 65535"
  for (const p of s.ports ?? []) {
    if (!p.name.trim()) return "name every extra port"
    if (!Number.isInteger(p.port) || p.port < 1 || p.port > 65535) return `port ${p.name} must be between 1 and 65535`
  }
  const { min, max } = s.instances
  if (!Number.isInteger(min) || !Number.isInteger(max) || min < 1 || max > 50 || min > max)
    return "instances must be between 1 and 50, with the minimum no higher than the maximum"
  if (s.healthCheck && !s.healthCheck.startsWith("/")) return "the health check must be a path such as /healthz"
  return null
}

type SaveStatus = { state: "saved" | "pending" | "saving" } | { state: "error"; message: string }

// useAutosave keeps an editable copy of the app's settings and saves it shortly after each
// edit, and right away when the panel closes. Saving makes a new revision; nothing goes
// live until the changes are applied from the canvas.
function useAutosave(base: string, app: App, onChanged: () => void) {
  const [spec, setSpec] = useState(app.spec)
  const [saving, setSaving] = useState(false)
  const [failure, setFailure] = useState<{ key: string; message: string } | null>(null)
  const saved = useRef(specKey(app.spec)) // What the server has
  const inFlight = useRef(false)
  const latest = useRef({ spec, app, base, onChanged })
  latest.current = { spec, app, base, onChanged }

  const key = specKey(spec)
  const problem = specProblem(spec)
  const pending = key !== saved.current

  const flush = useRef(async () => {
    const { spec: s, app: a, base: b, onChanged: changed } = latest.current
    const k = specKey(s)
    if (inFlight.current || k === saved.current || specProblem(s)) return
    inFlight.current = true
    setSaving(true)
    try {
      await api.put(b, { spec: { ...s, image: s.image.trim(), variables: a.spec.variables } })
      saved.current = k
      setFailure(null)
      changed()
    } catch (e) {
      setFailure({ key: k, message: e instanceof Error ? e.message : String(e) })
    } finally {
      inFlight.current = false
      setSaving(false)
    }
  }).current

  // Save a moment after the last edit. A spec the server refused isn't sent again until it changes.
  useEffect(() => {
    if (!pending || saving || problem || failure?.key === key) return
    const t = setTimeout(flush, 700)
    return () => clearTimeout(t)
  }, [key, pending, saving, problem, failure, flush])

  // Save what's left when the panel closes.
  useEffect(() => () => { void flush() }, [flush])

  // Take changes made elsewhere, such as a discard from the canvas, unless there are edits still to save.
  const serverKey = specKey(app.spec)
  useEffect(() => {
    if (serverKey === saved.current || inFlight.current || specKey(latest.current.spec) !== saved.current) return
    saved.current = serverKey
    setFailure(null)
    setSpec(app.spec)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [serverKey])

  const status: SaveStatus = saving ? { state: "saving" }
    : problem && pending ? { state: "error", message: problem }
    : failure?.key === key ? { state: "error", message: failure.message }
    : pending ? { state: "pending" }
    : { state: "saved" }
  return { spec, setSpec, status }
}

export function AppInspector({ me, projectId, env, app, onClose, onChanged, references = [], appNames = [], policyFocus, tab, onTabChange }: Props) {
  const base = `/projects/${projectId}/environments/${env.id}/apps/${app.id}`
  const canWrite = can(me, "app:write", projectId)
  const canSecrets = can(me, "secret:write", projectId)
  const canLogs = can(me, "app:logs", projectId)
  const { spec, setSpec, status } = useAutosave(base, app, onChanged)
  const undeployed = app.deployedRevision !== app.latestRevision

  const currentTab = tab ?? (app.fromRepo && app.deployedRevision === null ? "builds" : "deploys")
  const setTab = (t: string) => onTabChange?.(t)
  const editsSpec = currentTab === "settings" || currentTab === "urls"

  const state = app.deployedRevision === null ? { text: "Not deployed yet", dot: "bg-muted-foreground" }
    : undeployed ? { text: "Has changes that aren't live", dot: "bg-amber-500" }
    : app.status?.phase === "degraded" ? { text: "Deployed, but not healthy", dot: "bg-destructive" }
    : { text: "Live", dot: "bg-emerald-500" }

  return (
    <Sheet open modal={false} onOpenChange={(v) => !v && onClose()}>
      <SheetContent showCloseButton={false}
        className="flex flex-col gap-0 overflow-hidden data-[side=right]:w-full data-[side=right]:max-w-none data-[side=right]:sm:max-w-none data-[side=right]:md:w-[60vw] data-[side=right]:md:min-w-[36rem]"
        onInteractOutside={(e) => e.preventDefault()}>
        <Tabs value={currentTab} onValueChange={setTab} className="min-h-0 flex-1 gap-0">
          <div className="px-6 pt-16 sm:px-8">{/* Room for the floating Apply bar */}
            <SheetHeader className="flex-row items-center gap-4 p-0">
              <span className="bg-muted flex size-11 shrink-0 items-center justify-center rounded-xl border">
                {app.fromRepo ? <GitBranch className="size-5" /> : <Package className="size-5" />}
              </span>
              <div className="grid min-w-0 gap-1">
                <SheetTitle className="truncate text-xl font-semibold">{app.name}</SheetTitle>
                <SheetDescription className="flex items-center gap-2 text-xs">
                  <span className={cn("size-2 rounded-full", state.dot)} />{state.text}
                </SheetDescription>
              </div>
              <SheetClose asChild>
                <Button variant="ghost" size="icon" className="ml-auto self-start" aria-label="Close"><X /></Button>
              </SheetClose>
            </SheetHeader>
            <TabsList variant="line" className="-mb-px mt-6 w-full group-data-horizontal/tabs:h-auto justify-start gap-6 overflow-x-auto p-0">
              {[
                ["deploys", "Deployments", true],
                ["builds", "Builds", !!app.fromRepo],
                ["variables", "Variables", true],
                ["urls", "Networking", true],
                ["logs", "Logs", canLogs],
                ["security", "Security", true],
                ["settings", "Settings", true],
              ].filter(([, , show]) => show).map(([value, label]) => (
                <TabsTrigger key={value as string} value={value as string}
                  className="flex-none rounded-none border-0 px-0 pt-0 pb-3 text-sm group-data-horizontal/tabs:after:bottom-0">
                  {label}
                </TabsTrigger>
              ))}
            </TabsList>
          </div>
          <div className="min-h-0 flex-1 overflow-y-auto border-t px-6 py-6 sm:px-8">
            {app.deployError && (
              <Alert variant="destructive" className="mb-6"><AlertDescription className="break-words">{app.deployError}</AlertDescription></Alert>
            )}
            {app.status?.message && (
              <Alert variant="destructive" className="mb-6"><AlertDescription>{app.status.message}</AlertDescription></Alert>
            )}
            <TabsContent value="deploys">
              <DeploysTab base={base} app={app} canDeploy={can(me, "app:deploy", projectId)} onChanged={onChanged}
                canLogs={canLogs} onViewLogs={() => setTab("logs")} onViewRoutes={() => setTab("urls")} />
            </TabsContent>
            {app.fromRepo && <TabsContent value="builds"><BuildsTab base={base} canBuild={can(me, "app:deploy", projectId)} /></TabsContent>}
            <TabsContent value="variables"><VariablesTab base={base} spec={app.spec} canWrite={canWrite} canSecrets={canSecrets} references={references} onChanged={onChanged} /></TabsContent>
            <TabsContent value="urls">
              <div className="grid gap-6">
                <RoutesTab spec={spec} setSpec={setSpec} env={env} app={app} canWrite={canWrite} />
                <DomainsSection base={base} canEdit={can(me, "domain:custom", projectId)} />
                <NetworkPolicies base={base} spec={app.spec} appName={app.name} apps={appNames} onChanged={onChanged}
                  canEdit={can(me, "app:network_policies", projectId)} focus={policyFocus} />
              </div>
            </TabsContent>
            <TabsContent value="logs"><LogsTab base={base} /></TabsContent>
            <TabsContent value="security">
              <SecurityTab base={base} spec={app.spec} onChanged={onChanged} canSecurity={can(me, "app:security", projectId)} />
            </TabsContent>
            <TabsContent value="settings" className="grid gap-6">
              {app.source && <RepoSettings key={`${app.source.branch}|${app.source.dockerfile}`} base={base} repo={app.source} canEdit={canWrite} onSaved={onChanged} />}
              <SettingsTab spec={spec} setSpec={setSpec} canWrite={canWrite} source={app.source} />
              {can(me, "app:delete", projectId) && (
                <div className="border-destructive/30 mt-4 flex items-center justify-between gap-4 rounded-lg border p-4">
                  <div className="grid gap-1">
                    <span className="text-sm font-medium">Delete app</span>
                    <span className="text-muted-foreground text-xs">It stops running and its secrets are removed. This can't be undone.</span>
                  </div>
                  <ConfirmDialog
                    trigger={<Button variant="destructive" size="sm"><Trash2 />Delete</Button>}
                    title={`Delete ${app.name}?`}
                    description="It stops running and its secrets are removed. This can't be undone."
                    confirmLabel="Delete app"
                    onConfirm={() => api.delete(base).then(() => { onClose(); onChanged() })}
                  />
                </div>
              )}
            </TabsContent>
          </div>
        </Tabs>
        {canWrite && editsSpec && (
          <div className="bg-background flex items-center gap-2 border-t px-6 py-3 text-xs sm:px-8" aria-live="polite">
            {status.state === "saving" ? <><LoaderCircle className="text-muted-foreground size-3.5 animate-spin" /><span className="text-muted-foreground">Saving…</span></>
              : status.state === "error" ? <><CircleX className="text-destructive size-3.5 shrink-0" /><span className="text-destructive">Not saved: {status.message}</span></>
              : status.state === "pending" ? <span className="text-muted-foreground">Saving…</span>
              : <><Check className="text-muted-foreground size-3.5" /><span className="text-muted-foreground">Changes save automatically. Apply them with the other changes from the canvas.</span></>}
          </div>
        )}
      </SheetContent>
    </Sheet>
  )
}
