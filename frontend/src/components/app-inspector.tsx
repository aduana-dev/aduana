import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { LayoutTemplate, ArrowDownToLine, ArrowRight, Bot, Check, ChevronDown, ChevronRight, CircleCheck, CircleDashed, CircleX, Code, Copy, Cpu, EllipsisVertical, ExternalLink, GitBranch, GitCommitHorizontal, Globe, Hammer, HeartPulse, Layers, Lock, Network, Package, Plus, Power, RefreshCw, Rocket, RotateCcw, RotateCw, ScrollText, Search, Server, Shield, ShieldBan, ShieldCheck, ShieldX, Square, Trash2, TriangleAlert, X } from "lucide-react"
import { AppMark } from "@/components/app-mark"
import { Empty, EmptyDescription, EmptyHeader } from "@/components/ui/empty"
import { Spinner } from "@/components/ui/spinner"
import { useEffect, useLayoutEffect, useMemo, useRef, useState, type FormEvent, type ReactNode } from "react"

import { NetworkPolicies, type PolicyFocus } from "@/components/network-policies"
import { AutoDeploySettings } from "@/components/auto-deploy-settings"
import { BaseImageNotice } from "@/components/base-image"
import { BaseUpdateSettings } from "@/components/base-update-settings"
import { BuildMethodFields, buildSettingsOf, sameBuildSettings, type BuildSettings } from "@/components/build-method"
import { RegistryMatch } from "@/components/registry-match"
import { AvailabilitySettings } from "@/components/availability-settings"
import { DeployStrategySettings } from "@/components/deploy-strategy-settings"
import { DeleteAppDialog } from "@/components/delete-app-dialog"
import { VariablesTab } from "@/components/variables-tab"
import { BuildScan, SecurityFlag, VulnerabilitiesTab } from "@/components/security"
import { AdvisoryFlag, AppAdvisory, useAdvisory } from "@/components/advisory"
import { LineProperties, LogSearchBar, addFilter, pickKeys, lineFields, matchesFields, searchText, splitFilters, toggleLevel, type FieldFilter, type Suggestion } from "@/components/log-filters"
import { useFollowScroll } from "@/hooks/use-follow-scroll"
import { clearGateNotice, useGateNotice, type GateCheck } from "@/components/changes"
import { DeploySteps, type HeaderTone } from "@/components/deploy-steps"
import { Link } from "react-router-dom"
import { toast } from "@yusufceng1z/ding-react"

import { InstanceDot } from "@/components/instance-dot"
import { dotLabel, dotOrder, dotState, slotDot, slotName, type DotState } from "@/lib/instances"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Avatar, AvatarFallback } from "@/components/ui/avatar"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger, DropdownMenuGroup } from "@/components/ui/dropdown-menu"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue, SelectGroup } from "@/components/ui/select"
import { Combobox } from "@/components/ui/combobox"
import { Sheet, SheetClose, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { Switch } from "@/components/ui/switch"
import { Slider } from "@/components/ui/slider"
import { newerVersion, type TemplateInstance, api, type App, type AppPort, type AppSpec, type Build, type Deployment, type DeploymentsResponse, type DeployRun, type PendingBuild, type RunStatus, type Environment, type HealthSpec, type Instance, type Me, type CICheck, type RepoSource, type Route, routeURL, cpuLabel, cpuSteps, defaultPreviewHeader, defaultPreviewSuffix, defaultPreviewValue, defaultResources, defaultScaleDownDelay, defaultSurge, defaultTargetCpu, defaultUnavailable, maxInstances, memoryLabel, memorySteps, previewHost } from "@/lib/api"
import { can } from "@/lib/auth"
import { cn, timeAgo } from "@/lib/utils"

interface Props {
  me: Me
  projectId: string
  env: Environment
  app: App
  template?: TemplateInstance // The template deploy the app came from
  onUpgrade?: (instanceId: string) => void
  onClose: () => void
  onChanged: () => void
  references?: string[] // app.NAME pairs this app may reference
  appNames?: string[] // Every app in the environment, for network rules
  policyFocus?: PolicyFocus // Rules to scroll to and highlight, from a canvas click
  tab?: string // Kept by the parent, so a new revision doesn't jump back to Settings
  onTabChange?: (tab: string) => void
  openLogs?: boolean // The parent asks to open the logs, such as from the canvas menu
  onLogsOpened?: () => void // The request was handled, so it isn't repeated
  focusSection?: { id: string; nonce: number } // A Settings section to scroll to, such as Networking from a domain on the canvas
  observability?: ReactNode // The app's Observability tab. The parent supplies it, since that view imports from this file.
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

// ExtraPorts edits the ports beside the main application port, such as gRPC or metrics.
function ExtraPorts({ spec, setSpec, canWrite }: { spec: AppSpec; setSpec: (s: AppSpec) => void; canWrite: boolean }) {
  const ports = spec.ports ?? []
  const update = (i: number, p: AppPort) => setSpec({ ...spec, ports: ports.map((x, j) => (j === i ? p : x)) })
  return (
    <div className="grid gap-2">
      <Label>Extra ports</Label>
      <p className="text-muted-foreground text-xs">
        Other apps reach these on the same number. An external endpoint can send to any TCP port here; the health check uses the application port unless you choose another.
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
              <SelectGroup>
                <SelectItem value="TCP">TCP</SelectItem>
                <SelectItem value="UDP">UDP</SelectItem>
              </SelectGroup>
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

// switchHealth changes the check type, keeping only what applies to it and filling the
// defaults the server would, so the editor and the server agree on what is saved.
function switchHealth(h: HealthSpec, type: NonNullable<HealthSpec["type"]>): HealthSpec {
  return {
    type,
    path: type === "http" ? h.path : undefined,
    port: type === "exec" ? undefined : h.port,
    command: type === "exec" ? h.command : undefined,
    initialDelaySeconds: h.initialDelaySeconds ?? 30,
    periodSeconds: h.periodSeconds ?? 60,
    timeoutSeconds: h.timeoutSeconds ?? 1,
    failureThreshold: h.failureThreshold ?? 2,
  }
}

// HealthTab edits the readiness check. It only decides whether an instance receives
// traffic; failing it never restarts the instance.
function HealthTab({ spec, setSpec, canWrite }: { spec: AppSpec; setSpec: (s: AppSpec) => void; canWrite: boolean }) {
  const h = spec.health ?? {}
  const type = h.type ?? "none"
  const set = (patch: Partial<HealthSpec>) => setSpec({ ...spec, health: { ...h, ...patch } })
  const num = (v: string) => (v === "" || v === "0" ? undefined : Number(v))
  const [text, setText] = useState(() => joinCommand(h.command))
  const command = JSON.stringify(h.command ?? [])
  useEffect(() => {
    if (JSON.stringify(splitCommand(text)) !== command) setText(joinCommand(h.command))
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [command])
  const timing: [keyof HealthSpec, string, string][] = [
    ["initialDelaySeconds", "Initial delay (s)", "30"],
    ["periodSeconds", "Interval (s)", "60"],
    ["timeoutSeconds", "Timeout (s)", "1"],
    ["failureThreshold", "Failures before unready", "2"],
  ]
  return (
    <fieldset disabled={!canWrite} className="grid gap-6">
      <div className="grid gap-2">
        <Label htmlFor="health-type">Readiness check</Label>
        <Select value={type} onValueChange={(v) => setSpec({ ...spec, health: v === "none" ? undefined : switchHealth(h, v as NonNullable<HealthSpec["type"]>) })}>
          <SelectTrigger id="health-type" className="w-full"><SelectValue /></SelectTrigger>
          <SelectContent>
            <SelectGroup>
              <SelectItem value="none">None</SelectItem>
              <SelectItem value="http">HTTP request</SelectItem>
              <SelectItem value="tcp">TCP connection</SelectItem>
              <SelectItem value="exec">Command</SelectItem>
            </SelectGroup>
          </SelectContent>
        </Select>
        <p className="text-muted-foreground text-xs">
          An instance gets traffic only while the check passes. It is a readiness check only: a failing instance is taken out of rotation, never restarted.
        </p>
      </div>
      {type === "http" && (
        <div className="grid gap-2">
          <Label htmlFor="health-path">Path</Label>
          <Input id="health-path" className="font-mono" placeholder="/healthz" value={h.path ?? ""} onChange={(e) => set({ path: e.target.value })} />
          <p className="text-muted-foreground text-xs">Ready when the response status is 200 to 399.</p>
        </div>
      )}
      {type === "exec" && (
        <div className="grid gap-2">
          <Label htmlFor="health-command">Command</Label>
          <Input id="health-command" className="font-mono" placeholder="cat /tmp/ready" value={text}
            onChange={(e) => {
              setText(e.target.value)
              const parts = splitCommand(e.target.value)
              set({ command: parts.length ? parts : undefined })
            }} />
          <p className="text-muted-foreground text-xs">
            Runs inside the container without a shell, and is ready when it exits with 0. For pipes or <code>&amp;&amp;</code>, use <code>sh -c '…'</code>.
          </p>
        </div>
      )}
      {(type === "http" || type === "tcp") && (
        <div className="grid gap-2">
          <Label htmlFor="health-port">Port</Label>
          <Input id="health-port" type="number" min={1} max={65535} placeholder={spec.port ? `${spec.port} (main port)` : "Required: networking is off"}
            value={h.port || ""} onChange={(e) => set({ port: num(e.target.value) })} />
        </div>
      )}
      {type !== "none" && (
        <div className="grid grid-cols-2 gap-4">
          {timing.map(([key, label, placeholder]) => (
            <div key={key} className="grid gap-2">
              <Label htmlFor={`health-${key}`}>{label}</Label>
              <Input id={`health-${key}`} type="number" min={0} placeholder={placeholder}
                value={(h[key] as number | undefined) ?? ""} onChange={(e) => set({ [key]: key === "initialDelaySeconds" && e.target.value !== "" ? Number(e.target.value) : num(e.target.value) })} />
            </div>
          ))}
        </div>
      )}
    </fieldset>
  )
}

// StepSlider picks one of a fixed list of quantities. Unknown values snap to the first step.
function StepSlider({ id, label, steps, value, format, onChange, disabled }: {
  id: string; label: string; steps: string[]; value: string; format: (q: string) => string; onChange: (q: string) => void; disabled?: boolean
}) {
  const index = Math.max(0, steps.indexOf(value))
  return (
    <div className="grid gap-3">
      <div className="flex items-baseline justify-between">
        <Label id={id}>{label}</Label>
        <span className="font-mono text-sm tabular-nums">{format(steps[index])}</span>
      </div>
      <Slider aria-labelledby={id} min={0} max={steps.length - 1} step={1} value={[index]} disabled={disabled}
        onValueChange={([i]) => onChange(steps[i])} />
      <div className="text-muted-foreground flex justify-between text-xs">
        <span>{format(steps[0])}</span>
        <span>{format(steps[steps.length - 1])}</span>
      </div>
    </div>
  )
}

// ResourcesField sets the CPU and memory each instance gets.
function ResourcesField({ spec, setSpec, canWrite }: { spec: AppSpec; setSpec: (s: AppSpec) => void; canWrite: boolean }) {
  const res = spec.resources ?? defaultResources
  return (
    <div className="grid gap-5 rounded-md border px-4 py-4">
      <StepSlider id="cpu-label" label="CPU" steps={cpuSteps} value={res.cpu} format={cpuLabel} disabled={!canWrite}
        onChange={(cpu) => setSpec({ ...spec, resources: { ...res, cpu } })} />
      <StepSlider id="memory-label" label="Memory" steps={memorySteps} value={res.memory} format={memoryLabel} disabled={!canWrite}
        onChange={(memory) => setSpec({ ...spec, resources: { ...res, memory } })} />
      <p className="text-muted-foreground text-xs">
        Per instance. CPU is reserved but not capped, so the app can use spare CPU when there is some. Memory is a hard limit: going over it restarts the instance.
      </p>
    </div>
  )
}

interface SettingsSection {
  id: string
  title: string
  icon: typeof Cpu
  keywords: string // Extra words the filter matches besides the title
  danger?: boolean
  action?: ReactNode // Shown beside the title, such as an on/off switch
  content: ReactNode
}

const defaultPort = 8080

// PortInput edits the main port. It keeps what is typed while it isn't a valid port yet,
// so clearing the field to type a new number never turns networking off.
function PortInput({ spec, setSpec }: { spec: AppSpec; setSpec: (s: AppSpec) => void }) {
  const [text, setText] = useState(String(spec.port))
  useEffect(() => { if (Number(text) !== spec.port) setText(String(spec.port)) }, // Follow outside changes
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [spec.port])
  return (
    <Input id="port" type="number" min={1} max={65535} className="max-w-40" value={text}
      onChange={(e) => {
        setText(e.target.value)
        const n = Number(e.target.value)
        if (Number.isInteger(n) && n >= 1 && n <= 65535) setSpec({ ...spec, port: n })
      }} />
  )
}

// NetworkingSwitch turns networking on with the default port, or off, dropping the ports,
// routes, and a health check that needs the main port. It asks first when that removes something.
function NetworkingSwitch({ spec, setSpec, disabled }: { spec: AppSpec; setSpec: (s: AppSpec) => void; disabled?: boolean }) {
  const [confirming, setConfirming] = useState(false)
  const h = spec.health
  const dropsHealth = !!h && (h.type === "http" || h.type === "tcp") && !h.port
  const off = () => setSpec({ ...spec, port: 0, ports: [], routes: [], health: dropsHealth ? undefined : h })
  const lost = [
    spec.routes.length && `${spec.routes.length} ${spec.routes.length === 1 ? "route" : "routes"}`,
    spec.ports?.length && `${spec.ports.length} extra ${spec.ports.length === 1 ? "port" : "ports"}`,
    dropsHealth && "the health check",
  ].filter(Boolean)
  return (
    <>
      <Switch checked={!!spec.port} disabled={disabled} aria-label="Networking" title={spec.port ? "Turn networking off" : "Turn networking on"}
        onCheckedChange={(on) => {
          if (on) setSpec({ ...spec, port: defaultPort })
          else if (lost.length) setConfirming(true)
          else off()
        }} />
      <Dialog open={confirming} onOpenChange={setConfirming}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Turn networking off?</DialogTitle>
            <DialogDescription>
              This removes {lost.join(", ")}. Nothing will be able to connect to the app. The change applies with the others from the canvas.
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="outline" onClick={() => setConfirming(false)}>Cancel</Button>
            <Button variant="destructive" onClick={() => { off(); setConfirming(false) }}>Turn off</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}

// AppSecurityFields overrides the default user and group IDs and the root filesystem.
function AppSecurityFields({ spec, setSpec }: { spec: AppSpec; setSpec: (s: AppSpec) => void }) {
  const sec = spec.appSecurity ?? {}
  const fields = [
    ["user", "User ID", "The user the container runs as."],
    ["group", "Group ID", "The container's primary group."],
    ["fsGroup", "Filesystem group", "The group that owns mounted volumes."],
  ] as const
  return (
    <div className="grid gap-6">
      <div className="grid gap-6 @md:grid-cols-3">
        {fields.map(([key, title, hint]) => {
          const v = sec[key]
          const invalid = v !== undefined && v < 100
          return (
            <SettingItem key={key} title={title} htmlFor={`sec-${key}`} description={invalid ? <span className="text-destructive">Must be at least 100.</span> : hint}>
              <Input id={`sec-${key}`} className="font-mono text-xs" inputMode="numeric" placeholder="Image default"
                aria-invalid={invalid} value={v === undefined ? "" : String(v)}
                onChange={(e) => {
                  const t = e.target.value.trim()
                  if (t !== "" && !/^\d+$/.test(t)) return
                  setSpec({ ...spec, appSecurity: { ...sec, [key]: t === "" ? undefined : Number(t) } })
                }} />
            </SettingItem>
          )
        })}
      </div>
      <div className="flex items-start gap-3 rounded-lg border p-3">
        <Switch id="sec-readonly" className="mt-0.5" checked={!!sec.readOnlyRootFilesystem}
          onCheckedChange={(v) => setSpec({ ...spec, appSecurity: { ...sec, readOnlyRootFilesystem: v } })} />
        <Label htmlFor="sec-readonly" className="grid gap-1 font-normal">
          <span>Read-only root filesystem</span>
          <span className="text-muted-foreground text-xs">The app can only write to /tmp, which is emptied on restart.</span>
        </Label>
      </div>
    </div>
  )
}

// SettingItem is one titled setting inside a section.
function SettingItem({ title, description, htmlFor, children }: { title: string; description?: ReactNode; htmlFor?: string; children: ReactNode }) {
  return (
    <div className="grid gap-2">
      <div className="grid gap-1">
        <Label htmlFor={htmlFor} className="text-sm font-medium">{title}</Label>
        {description && <p className="text-muted-foreground text-xs leading-relaxed">{description}</p>}
      </div>
      {children}
    </div>
  )
}

// SettingsTab lays the settings out as a timeline of sections, with a filter and a
// side navigation that follows the section being read.
export function SettingsTab({ spec, setSpec, canWrite, source, repoSettings, autoDeploy, baseUpdates, routes, internal, availability, deployment, networkPolicies, danger, focus, revealPolicies }: {
  spec: AppSpec; setSpec: (s: AppSpec) => void; canWrite: boolean; source?: App["source"]
  repoSettings?: ReactNode; autoDeploy?: ReactNode; baseUpdates?: ReactNode; routes?: ReactNode; internal?: ReactNode; availability?: ReactNode; deployment?: ReactNode
  networkPolicies?: ReactNode; danger?: ReactNode
  focus?: { id: string; nonce: number } // A section to scroll to, such as Networking from "View routes"
  // Changes when the canvas points at a network rule. The rules scroll to it themselves;
  // the filter is cleared so they're shown.
  revealPolicies?: number
}) {
  const [filter, setFilter] = useState("")
  useEffect(() => { if (revealPolicies) setFilter("") }, [revealPolicies])
  const [active, setActive] = useState("source")
  const refs = useRef(new Map<string, HTMLElement>())

  const sections: SettingsSection[] = [
    {
      id: "source", title: "Source", icon: Code, keywords: "repository repo branch dockerfile buildpacks static site context target build args advanced image auto deploy update upgrade version tag semver",
      content: (
        <>
          {source ? (!repoSettings &&
            <SettingItem title="Repository">
              <div className="bg-muted/50 flex items-center gap-3 rounded-md border px-3 py-2.5">
                <GitBranch className="text-muted-foreground size-4 shrink-0" />
                <span className="min-w-0 truncate font-mono text-xs" title={source.url}>{source.url}</span>
              </div>
            </SettingItem>
          ) : (
            <>
              <fieldset disabled={!canWrite}>
                <SettingItem title="Image" htmlFor="image" description="The container image every instance runs.">
                  <Input id="image" value={spec.image} onChange={(e) => setSpec({ ...spec, image: e.target.value })} />
                  <RegistryMatch image={spec.image} />
                </SettingItem>
              </fieldset>
              {autoDeploy && <SettingItem title="Auto-deploy">{autoDeploy}</SettingItem>}
            </>
          )}
          {repoSettings}
        </>
      ),
    },
    {
      id: "deployment", title: "Deployment", icon: Rocket,
      keywords: "start command entrypoint strategy rolling update recreate blue green bluegreen preview promote rollout surge unavailable",
      content: (
        <>
          <fieldset disabled={!canWrite}><StartCommand spec={spec} setSpec={setSpec} /></fieldset>
          {deployment}
        </>
      ),
    },
    {
      id: "networking", title: "Networking", icon: Network,
      action: <NetworkingSwitch spec={spec} setSpec={setSpec} disabled={!canWrite} />, keywords: "application port http port ports grpc tcp udp metrics routes url urls host path public external endpoints private internal endpoint dns service",
      content: spec.port ? (
        <>
          <fieldset disabled={!canWrite} className="grid gap-6">
            <SettingItem title="Application port" htmlFor="port" description="The main port the app listens on (HTTP, gRPC, a database protocol, anything TCP). Routes and the health check use it by default.">
              <PortInput spec={spec} setSpec={setSpec} />
            </SettingItem>
            <ExtraPorts spec={spec} setSpec={setSpec} canWrite={canWrite} />
          </fieldset>
          {routes}
          {internal}
        </>
      ) : (
        <p className="text-muted-foreground rounded-md border border-dashed px-4 py-3 text-xs leading-relaxed">
          Networking is off, so nothing can connect to this app: it has no ports, routes, or internal endpoint. That suits workers that only make outbound connections. Turn it on with the switch above.
        </p>
      ),
    },
    {
      id: "health", title: "Healthcheck", icon: HeartPulse, keywords: "health readiness check probe http tcp command",
      content: <HealthTab spec={spec} setSpec={setSpec} canWrite={canWrite} />,
    },
    {
      id: "resources", title: "Resources", icon: Cpu, keywords: "cpu memory ram size limits",
      content: <fieldset disabled={!canWrite}><ResourcesField spec={spec} setSpec={setSpec} canWrite={canWrite} /></fieldset>,
    },
    {
      id: "availability", title: "Scale", icon: ShieldCheck,
      keywords: "instances replicas scale scaling autoscale autoscaling hpa cpu memory usage",
      content: availability,
    },
    {
      id: "security", title: "Container Security", icon: Shield, keywords: "user group fsgroup uid gid run as id identity read-only readonly root filesystem",
      content: <fieldset disabled={!canWrite}><AppSecurityFields spec={spec} setSpec={setSpec} /></fieldset>,
    },
  ]
  if (baseUpdates) {
    sections.splice(1, 0, {
      id: "base-image", title: "Security updates", icon: Layers,
      keywords: "base image operating system os packages patch security vulnerabilities automatic update rebase rebuild runtime buildpacks",
      content: baseUpdates,
    })
  }
  if (networkPolicies) {
    sections.push({
      id: "network-policies", title: "Network Policies", icon: ShieldBan,
      keywords: "network policy policies rules ingress egress inbound outbound traffic allow firewall connect destinations",
      content: networkPolicies,
    })
  }
  if (danger) sections.push({ id: "danger", title: "Danger", icon: TriangleAlert, keywords: "delete remove", danger: true, content: danger })

  const q = filter.trim().toLowerCase()
  const shown = q ? sections.filter((x) => `${x.title} ${x.keywords}`.toLowerCase().includes(q)) : sections
  const ids = shown.map((x) => x.id).join(",")

  // Follow the last section whose heading has reached the top of the scrolling pane, or
  // the last one once the pane is scrolled to the end.
  const root = useRef<HTMLDivElement>(null)
  const lockedUntil = useRef(0) // A jump picks its section; ignore scrolling until it lands
  useEffect(() => {
    let pane = root.current?.parentElement ?? null
    while (pane && !/(auto|scroll)/.test(getComputedStyle(pane).overflowY)) pane = pane.parentElement
    if (!pane) return
    const order = ids.split(",").filter(Boolean)
    const onScroll = () => {
      if (Date.now() < lockedUntil.current) return
      const top = pane.getBoundingClientRect().top + 96
      let current = order[0]
      if (pane.scrollTop + pane.clientHeight >= pane.scrollHeight - 4) current = order[order.length - 1]
      else for (const id of order) if ((refs.current.get(id)?.getBoundingClientRect().top ?? Infinity) <= top) current = id
      if (current) setActive(current)
    }
    onScroll()
    pane.addEventListener("scroll", onScroll, { passive: true })
    return () => pane.removeEventListener("scroll", onScroll)
  }, [ids])

  const jump = (id: string) => {
    setActive(id)
    lockedUntil.current = Date.now() + 800
    refs.current.get(id)?.scrollIntoView({ behavior: "smooth", block: "start" })
  }
  useEffect(() => {
    // A jump is asked for once (nonce = when). The tab mounts again each time it opens, so
    // an older request is ignored rather than scrolled to again.
    if (!focus || Date.now() - focus.nonce > 3000) return
    setFilter("")
    const frame = requestAnimationFrame(() => jump(focus.id))
    return () => cancelAnimationFrame(frame)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [focus?.nonce])

  return (
    <div ref={root} className="@container">
      <div className="flex gap-10">
        <div className="grid min-w-0 flex-1 content-start gap-8">
          <div className="relative">
            <Search className="text-muted-foreground pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2" />
            <Input aria-label="Filter settings" placeholder="Filter settings…" className="pl-9" value={filter} onChange={(e) => setFilter(e.target.value)} />
          </div>
          {shown.length === 0 && <p className="text-muted-foreground text-sm">No settings match “{filter}”.</p>}
          <div>
            {shown.map((x, i) => {
              const Icon = x.icon
              return (
                <section key={x.id} data-section={x.id} aria-labelledby={`settings-${x.id}`}
                  ref={(el) => { if (el) refs.current.set(x.id, el); else refs.current.delete(x.id) }}
                  className="relative grid scroll-mt-2 grid-cols-[2.5rem_minmax(0,1fr)] gap-x-5 pb-12 last:pb-2">
                  {i < shown.length - 1 && <span aria-hidden className="bg-border absolute top-10 bottom-0 left-5 w-px" />}
                  <span className={cn("bg-background text-muted-foreground relative flex size-10 items-center justify-center rounded-full border",
                    x.danger && "border-destructive/40 text-destructive")}>
                    <Icon className="size-4" />
                  </span>
                  <div className="grid min-w-0 content-start gap-6">
                    <div className="flex h-10 items-center gap-3">
                      <h3 id={`settings-${x.id}`} className={cn("text-lg font-medium", x.danger && "text-destructive")}>{x.title}</h3>
                      {x.action}
                    </div>
                    {x.content}
                  </div>
                </section>
              )
            })}
          </div>
        </div>
        <nav aria-label="Settings sections" className="hidden w-36 shrink-0 @3xl:block">
          <ul className="sticky top-0 grid gap-0.5 pt-16">
            {shown.map((x) => (
              <li key={x.id}>
                <button type="button" onClick={() => jump(x.id)} aria-current={active === x.id ? "true" : undefined}
                  className={cn("hover:text-foreground w-full rounded-md px-2 py-1.5 text-left text-sm transition-colors",
                    active === x.id ? "bg-muted text-foreground font-medium" : "text-muted-foreground",
                    x.danger && active !== x.id && "hover:text-destructive")}>
                  {x.title}
                </button>
              </li>
            ))}
          </ul>
        </nav>
      </div>
    </div>
  )
}

function normalizePath(p: string) {
  return "/" + p.split("/").filter(Boolean).join("/")
}

// PortSelect chooses which port serves a route: the application port or one of the extra ports.
function PortSelect({ spec, ports, value, onChange, disabled, className }: {
  spec: AppSpec; ports: AppPort[]; value: string; onChange: (v: string) => void; disabled?: boolean; className?: string
}) {
  const missing = value !== "" && !ports.some((p) => p.name === value)
  return (
    <Select value={value || "http"} onValueChange={(v) => onChange(v === "http" ? "" : v)} disabled={disabled}>
      <SelectTrigger aria-label="Port" className={cn("font-mono text-xs", missing && "border-destructive text-destructive", className)}><SelectValue /></SelectTrigger>
      <SelectContent>
        <SelectGroup>
          <SelectItem value="http">{spec.port} · application</SelectItem>
          {ports.map((p) => <SelectItem key={p.name} value={p.name}>{p.port} · {p.name}</SelectItem>)}
          {missing && <SelectItem value={value}>{value} (removed)</SelectItem>}
        </SelectGroup>
      </SelectContent>
    </Select>
  )
}

// CopyButton copies text and says so.
function CopyButton({ text, label }: { text: string; label: string }) {
  return (
    <Button type="button" variant="ghost" size="icon" className="size-7" aria-label={label} title={label}
      onClick={() => navigator.clipboard.writeText(text).then(() => toast.success("Copied"), () => toast.error("Couldn't copy"))}>
      <Copy className="size-3.5" />
    </Button>
  )
}

// RoutesTab lists the external endpoints, each with the port that serves it, and adds new ones
// from a single row: host label, base domain, path and port.
function RoutesTab({ spec, setSpec, env, app, canWrite }: {
  spec: AppSpec; setSpec: (s: AppSpec) => void; env: Environment; app: App; canWrite: boolean
}) {
  const [label, setLabel] = useState(`${app.name}-${env.name}`)
  const [domain, setDomain] = useState(env.defaultDomain)
  const [path, setPath] = useState("/")
  const [strip, setStrip] = useState(false)
  const [port, setPort] = useState("")
  const [adding, setAdding] = useState(false) // The new-route row shows only after "Add route"
  const clean = normalizePath(path)
  const tcpPorts = (spec.ports ?? []).filter((p) => p.protocol === "TCP" && p.name.trim())
  const host = `${label.trim().toLowerCase()}.${domain}`
  const sample = clean === "/" ? "/cart" : `${clean}/cart`
  const portOf = (name?: string) => (name ? tcpPorts.find((p) => p.name === name)?.port : spec.port)
  function add(e: FormEvent) {
    e.preventDefault()
    const route: Route = { host, path: clean, stripPrefix: clean !== "/" && strip, ...(port ? { port } : {}) }
    if (spec.routes.some((r) => r.host === route.host && r.path === route.path)) {
      toast.error(`${routeURL(route)} is already listed`)
      return
    }
    setSpec({ ...spec, routes: [...spec.routes, route] })
    close()
  }
  function close() {
    setAdding(false)
    setPath("/")
    setStrip(false)
    setPort("")
  }
  function update(i: number, r: Route) {
    setSpec({ ...spec, routes: spec.routes.map((x, j) => (j === i ? r : x)) })
  }
  // An endpoint under a domain that needs approval doesn't serve until someone who
  // manages domains approves it. Until its row arrives from the server, a route just
  // added under such a domain reads as waiting.
  const needsApproval = (h: string) => (env.approvalDomains ?? []).includes(h.slice(h.indexOf(".") + 1))
  const noticeOf = (r: Route) => app.endpointNotices?.find((n) => n.host === r.host && n.path === r.path)
  const saved = (r: Route) => app.spec.routes.some((x) => x.host === r.host && x.path === r.path)
  const waiting = (r: Route) => noticeOf(r)?.status === "pending" || (needsApproval(r.host) && !saved(r))
  // A blue/green app previewed on a subdomain has a second address per route, for the new version.
  const bgPreview = spec.deploy?.strategy === "blueGreen" && spec.deploy.blueGreen?.preview?.mode === "subdomain" ? spec.deploy.blueGreen.preview : null
  const previewOf = (r: Route) => routeURL({ ...r, host: previewHost(r.host, bgPreview?.suffix || defaultPreviewSuffix) })
  return (
    <SettingItem title="External endpoints"
      description="Reach the app over HTTPS on these routes from outside its environment. Apps in other environments or projects connect to it here too. Other apps can use other paths on the same host; the longest matching path wins.">
      <div className="grid gap-3">
        {spec.routes.length > 0 && (
          <div className="divide-y rounded-md border">
            {spec.routes.map((r, i) => {
              const missing = !!r.port && portOf(r.port) === undefined
              const rejected = noticeOf(r)?.status === "rejected"
              const held = rejected || waiting(r)
              return (
                <div key={`${r.host}${r.path}`} className="flex items-start gap-3 px-4 py-3">
                  <Globe className={cn("mt-0.5 size-4 shrink-0", rejected ? "text-destructive" : held ? "text-warning" : "text-success")} />
                  <div className="grid min-w-0 flex-1 gap-2">
                    <div className="flex min-w-0 flex-wrap items-center gap-2">
                      <a href={`https://${routeURL(r)}`} target="_blank" rel="noopener noreferrer" title={`Open ${routeURL(r)}`}
                        className="min-w-0 truncate font-mono text-sm underline-offset-4 hover:underline">
                        {r.host}<span className="text-primary">{r.path === "/" ? "" : r.path}</span>
                      </a>
                      {rejected && <Badge variant="destructive">Rejected</Badge>}
                      {!rejected && held && <Badge variant="outline" className="border-warning/50 text-warning">Waiting for approval</Badge>}
                    </div>
                    {bgPreview && !held && (
                      <span className="text-muted-foreground flex min-w-0 items-center gap-1.5 text-xs">
                        Preview:
                        <a href={`https://${previewOf(r)}`} target="_blank" rel="noopener noreferrer" title={`Open ${previewOf(r)}`}
                          className="text-foreground min-w-0 truncate font-mono underline-offset-4 hover:underline">{previewOf(r)}</a>
                      </span>
                    )}
                    {rejected && (
                      <span className="text-destructive text-xs">
                        This endpoint was refused, so it doesn't serve.{noticeOf(r)?.reason ? ` Reason: “${noticeOf(r)?.reason}”.` : ""} Remove it, or ask whoever manages domains.
                      </span>
                    )}
                    {!rejected && held && (
                      <span className="text-muted-foreground text-xs">
                        Endpoints under {r.host.slice(r.host.indexOf(".") + 1)} need approval from someone who manages domains. The rest of the app deploys as usual, and this endpoint starts serving once it's approved.
                      </span>
                    )}
                    <div className="text-muted-foreground flex flex-wrap items-center gap-x-4 gap-y-2 text-xs">
                      <span className="flex items-center gap-1.5">
                        <ArrowRight className="size-3" />Port
                        <PortSelect spec={spec} ports={tcpPorts} value={r.port ?? ""} disabled={!canWrite} className="h-7 w-auto"
                          onChange={(v) => update(i, { ...r, port: v || undefined })} />
                      </span>
                      {r.path !== "/" && (
                        <label className="flex items-center gap-2">
                          <Switch size="sm" checked={!!r.stripPrefix} disabled={!canWrite} onCheckedChange={(v) => update(i, { ...r, stripPrefix: v })}
                            aria-label={`Remove ${r.path} before it reaches the app`} />
                          <span>Remove <code>{r.path}</code>: the app receives <code>{r.stripPrefix ? "/cart" : `${r.path}/cart`}</code></span>
                        </label>
                      )}
                    </div>
                    {missing && <span className="text-destructive text-xs">Port {r.port} no longer exists. Choose another.</span>}
                  </div>
                  <div className="flex shrink-0 items-center">
                    <CopyButton text={`https://${routeURL(r)}`} label={`Copy ${routeURL(r)}`} />
                    {canWrite && (
                      <Button variant="ghost" size="icon" className="size-7" aria-label={`Remove ${routeURL(r)}`} title="Remove"
                        onClick={() => setSpec({ ...spec, routes: spec.routes.filter((_, j) => j !== i) })}><Trash2 className="size-3.5" /></Button>
                    )}
                  </div>
                </div>
              )
            })}
          </div>
        )}
        {bgPreview && spec.routes.length > 0 && (
          <p className="text-muted-foreground text-xs leading-relaxed">
            Each route serves the live version. Its preview address reaches the new version of a blue/green deploy only while it waits to be promoted; the rest of the time it serves nothing.
          </p>
        )}
        {spec.routes.length === 0 && <p className="text-muted-foreground rounded-md border border-dashed px-4 py-3 text-sm">No external endpoints. Only apps in this environment can reach this one.</p>}
        {canWrite && !adding && (
          <Button variant="outline" size="sm" className="justify-self-start" onClick={() => setAdding(true)}><Plus />Add route</Button>
        )}
        {canWrite && adding && (
          <form onSubmit={add} onKeyDown={(e) => { if (e.key === "Escape") close() }} className="grid gap-2 rounded-md border border-dashed p-3">
            <div className="flex flex-wrap items-center gap-2 @xl:flex-nowrap">
              <div className="flex min-w-0 flex-[3] basis-64 items-center gap-1">
                <Input aria-label="Host name" required autoFocus className="min-w-24 flex-1" value={label} onChange={(e) => setLabel(e.target.value)} />
                <span className="text-muted-foreground">.</span>
                <Combobox value={domain} onValueChange={setDomain} aria-label="Base domain" searchPlaceholder="Search domains" emptyText="No domain matches."
                  className="max-w-48 min-w-0" options={env.domains.map((d) => ({ value: d, label: d }))} />
              </div>
              <Input aria-label="Path" className="min-w-0 flex-1 basis-20 font-mono text-xs" placeholder="/ or /api" value={path} onChange={(e) => setPath(e.target.value)} />
              <PortSelect spec={spec} ports={tcpPorts} value={port} onChange={setPort} className="w-auto shrink-0" />
              <div className="flex shrink-0 items-center gap-1">
                <Button type="submit">Add</Button>
                <Button type="button" variant="ghost" onClick={close}>Cancel</Button>
              </div>
            </div>
            {needsApproval(host) && (
              <p className="text-xs text-warning">
                Endpoints under {domain} need approval. This one will serve once someone who manages domains approves it.
              </p>
            )}
            {clean !== "/" && (
              <label className="flex items-center gap-2 text-xs">
                <Switch size="sm" checked={strip} onCheckedChange={setStrip} aria-label="Remove the path before it reaches the app" />
                <span className="text-muted-foreground">
                  Remove <code>{clean}</code>: <code>{host}{sample}</code> arrives as <code>{strip ? "/cart" : sample}</code>
                </span>
              </label>
            )}
          </form>
        )}
      </div>
    </SettingItem>
  )
}

// InternalEndpoint is the app's Kubernetes Service name: how other apps reach it inside
// the environment, without leaving it. Network policies still decide who may connect.
function InternalEndpoint({ app }: { app: App }) {
  const ports = [app.spec.port, ...(app.spec.ports ?? []).map((p) => p.port)].filter(Boolean)
  return (
    <SettingItem title="Internal endpoint" description="Reach this app from other apps in this environment, without going through the internet. Apps elsewhere use its external endpoints.">
      <div className="flex items-start gap-3 rounded-md border px-4 py-3">
        <Lock className="text-muted-foreground mt-0.5 size-4 shrink-0" />
        <div className="grid min-w-0 flex-1 gap-1.5">
          <span className="min-w-0 truncate font-mono text-sm">{app.name}{ports.length ? `:${ports[0]}` : ""}</span>
          <span className="text-muted-foreground text-xs leading-relaxed">
            Other apps in this environment call it by name, on {ports.length > 1 ? `ports ${ports.join(", ")}` : "the same port"}. Network policies decide which apps may connect.
          </span>
        </div>
        <CopyButton text={app.name} label={`Copy ${app.name}`} />
      </div>
    </SettingItem>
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
      className={cn("min-w-0 overflow-auto dark rounded-lg border border-border bg-ctp-crust px-4 py-3 font-mono text-[13px] leading-6 text-foreground shadow-inner", className)}>
      {children ?? <span className="text-ctp-overlay1">{empty}</span>}
    </div>
  )
}

export type Level = "trace" | "debug" | "info" | "warn" | "error" | "fatal"
const levels: Level[] = ["trace", "debug", "info", "warn", "error", "fatal"]

export const levelStyle: Record<Level, string> = {
  trace: "bg-ctp-surface0 text-ctp-overlay2",
  debug: "bg-ctp-surface0 text-ctp-subtext0",
  info: "bg-ctp-sky/15 text-ctp-sky",
  warn: "bg-ctp-yellow/15 text-ctp-yellow",
  error: "bg-ctp-red/20 text-ctp-red",
  fatal: "bg-ctp-red text-ctp-crust",
}

const replicaColors = ["text-ctp-sky", "text-ctp-mauve", "text-ctp-green", "text-ctp-yellow", "text-ctp-pink", "text-ctp-teal", "text-ctp-peach", "text-ctp-lavender"]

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
export function parseLine(id: number, instance: string, time: string, text: string): LogLine {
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
    parts.push(text.slice(from, i), <mark key={i} className="rounded-sm bg-ctp-yellow/30 text-inherit">{text.slice(i, i + query.length)}</mark>)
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
    const cls = m[1] ? (m[2] ? "text-ctp-sky" : "text-ctp-green") : m[3] ? "text-ctp-mauve" : "text-ctp-peach"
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

// LogRow is one line. label names where it came from when the instance's last characters
// aren't enough, as when lines of several apps are listed together.
export function LogRow({ line, open, onToggle, query, color, label }: { line: LogLine; open: boolean; onToggle: () => void; query: string; color: string; label?: string }) {
  return (
    <div className={cn("border-b border-ctp-surface0/70", open && "bg-ctp-mantle")}>
      <button type="button" onClick={onToggle} aria-expanded={open}
        className={cn("grid w-full items-center gap-3 px-3 py-1.5 text-left hover:bg-ctp-surface0/50",
          label ? "grid-cols-[1rem_6.5rem_8rem_3.75rem_minmax(0,1fr)]" : "grid-cols-[1rem_6.5rem_3.5rem_3.75rem_minmax(0,1fr)]")}>
        <ChevronRight className={cn("size-3.5 text-ctp-overlay1 transition-transform", open && "rotate-90")} />
        <span className="text-ctp-overlay1 tabular-nums" title={line.time.toISOString()}>{formatTime(line.time)}</span>
        <span className={cn("truncate", color)} title={line.instance}>{label ?? line.instance.slice(-5)}</span>
        <span>{line.level && <span className={cn("rounded px-1.5 py-0.5 text-[10px] font-semibold uppercase", levelStyle[line.level])}>{line.level}</span>}</span>
        <span className={cn("truncate", line.level === "error" || line.level === "fatal" ? "text-ctp-red" : "text-foreground")}>
          <Highlight text={line.message} query={query} />
        </span>
      </button>
      {open && (
        <div className="relative px-3 pt-1 pb-3 pl-[8.5rem]">
          <div className="absolute top-1 right-3 flex gap-1.5">
            {line.json && <Button variant="outline" size="xs" className="h-6 px-2 text-[11px]" onClick={() => copy(JSON.stringify(line.json, null, 2), "JSON")}>Copy JSON</Button>}
            <Button variant="outline" size="xs" className="h-6 px-2 text-[11px]" onClick={() => copy(line.raw, "Line")}>Copy raw</Button>
          </div>
          <div className="mb-2 flex flex-wrap gap-x-4 text-[11px] text-ctp-overlay1">
            <span>{line.time.toISOString()}</span>
            <span>{line.instance}</span>
          </div>
          <pre className="pr-44 break-words whitespace-pre-wrap text-ctp-subtext1">
            {line.json ? <PrettyJSON value={line.json} /> : line.raw}
          </pre>
        </div>
      )}
    </div>
  )
}

// logSlots are the blue/green slots running now, for filtering logs by slot.
function logSlots(app: App): { slot: string; label: string }[] {
  const r = app.rollout
  if (!r || r.phase === "idle") return []
  const other = r.activeSlot === "blue" ? "green" : "blue"
  switch (r.phase) {
    case "entering": return [{ slot: r.activeSlot, label: `${slotName(r.activeSlot)} (new)` }]
    case "leaving": return [{ slot: r.activeSlot, label: `${slotName(r.activeSlot)} (previous)` }]
    case "promoted": return [{ slot: r.activeSlot, label: `${slotName(r.activeSlot)} (live)` }, { slot: other, label: `${slotName(other)} (previous)` }]
  }
  return [{ slot: r.activeSlot, label: `${slotName(r.activeSlot)} (live)` }, { slot: other, label: `${slotName(other)} (new)` }]
}

// inSlot tells whether a pod belongs to a slot: the slot's Deployment, app-blue, names it.
const inSlot = (instance: string, appName: string, slot: string) => instance.startsWith(`${appName}-${slot}-`)

// maxLiveLines is how many lines the live view keeps; older ones are dropped.
const maxLiveLines = 500

function LogsTab({ base, instances, initial = "all", appName, slots = [] }: {
  base: string; instances: Instance[]; initial?: string; appName: string; slots?: { slot: string; label: string }[]
}) {
  const [lines, setLines] = useState<LogLine[]>([])
  const [state, setState] = useState<"connecting" | "live" | "unavailable">("connecting")
  const [query, setQuery] = useState("")
  // The search bar's pills, starting at the instance or slot the logs were opened for.
  const [filters, setFilters] = useState<FieldFilter[]>(() =>
    initial === "all" ? [] : initial.startsWith("slot:") ? [{ key: "slot", value: initial.slice(5), not: false }] : [{ key: "instance", value: initial, not: false }])
  const [expanded, setExpanded] = useState<Set<number>>(new Set())
  const [unseen, setUnseen] = useState(0)
  const seq = useRef(0)
  const { box, follow, followRef, setFollow, toBottom, onScroll: followScroll, paneProps } = useFollowScroll()

  // Lines that arrive while the reader isn't following wait here, so the view holds still
  // until following resumes.
  const held = useRef<LogLine[]>([])
  useEffect(() => {
    const source = new EventSource(`/api/v1${base}/logs`)
    source.onopen = () => setState("live")
    // The reason stays out of the page; it's for whoever looks into it.
    source.onerror = (e) => { console.error("Live logs stopped:", base, e); setState("unavailable"); source.close() }
    source.onmessage = (e) => {
      const m = JSON.parse(e.data) as { instance: string; text: string; time?: string }
      const line = parseLine(seq.current++, m.instance, m.time ?? "", m.text)
      if (followRef.current) {
        setLines((l) => [...l, line].slice(-maxLiveLines))
      } else {
        held.current = [...held.current, line].slice(-maxLiveLines)
        setUnseen(held.current.length)
      }
    }
    return () => source.close()
  }, [base, followRef])
  useEffect(() => {
    if (!follow || held.current.length === 0) return
    const waiting = held.current
    held.current = []
    setLines((l) => [...l, ...waiting].slice(-maxLiveLines))
    setUnseen(0)
  }, [follow])

  const q = searchText(query).toLowerCase()
  const want = splitFilters(filters)
  const replicas = [...new Set(lines.map((l) => l.instance))].sort()
  const colorOf = (instance: string) => replicaColors[Math.max(0, replicas.indexOf(instance)) % replicaColors.length]
  const byReplica = lines.filter((l) => (!want.instance || l.instance === want.instance) && (!want.slot || inSlot(l.instance, appName, want.slot)))
  const chips = [...levels, "other"] as const
  const counts = Object.fromEntries(chips.map((c) => [c, byReplica.filter((x) => (x.level ?? "other") === c).length])) as Record<(typeof chips)[number], number>
  const levelShown = (l: string) => (want.levels.length === 0 || want.levels.includes(l)) && !want.notLevels.includes(l)
  const shown = byReplica.filter((l) => levelShown(l.level ?? "other") && (!q || l.raw.toLowerCase().includes(q)) && matchesFields(l, want.fields))
  const allOpen = shown.length > 0 && shown.every((l) => expanded.has(l.id))
  // The properties seen in the newest lines, most common first, and their values, to suggest
  // when filtering.
  const seen = useMemo(() => {
    const keys = new Map<string, Map<string, number>>()
    for (const l of lines.slice(-500)) {
      for (const [k, v] of lineFields(l)) {
        const vs = keys.get(k) ?? new Map<string, number>()
        vs.set(v, (vs.get(v) ?? 0) + 1)
        keys.set(k, vs)
      }
    }
    const count = (vs: Map<string, number>) => [...vs.values()].reduce((a, b) => a + b, 0)
    return { keys: [...keys.entries()].sort((a, b) => count(b[1]) - count(a[1])).slice(0, 60).map(([k]) => k), values: keys }
  }, [lines])
  const addField = (f: FieldFilter) => setFilters((cur) => addFilter(cur, f))

  // What the search bar suggests after key=.
  const byName = new Map(instances.map((i) => [i.name, i]))
  const stateOf = (name: string): DotState => { const i = byName.get(name); return i ? dotState(i) : "gone" }
  const values = (key: string): Suggestion[] => {
    if (key === "level") return chips.map((c) => ({ value: c, hint: `${counts[c]} ${counts[c] === 1 ? "line" : "lines"}` }))
    if (key === "slot") return slots.map((x) => ({ value: x.slot, hint: x.label, icon: <span className={cn("size-2 shrink-0 rounded-full", slotDot[x.slot])} /> }))
    if (key === "instance") {
      return [...new Set([...instances.map((i) => i.name), ...replicas])]
        .sort((a, b) => dotOrder[stateOf(a)] - dotOrder[stateOf(b)] || a.localeCompare(b))
        .map((n) => {
          const inst = byName.get(n)
          const note = [dotLabel[stateOf(n)], inst?.restarts ? `${inst.restarts} ${inst.restarts === 1 ? "restart" : "restarts"}` : ""].filter(Boolean).join(" · ")
          return { value: n, hint: note, icon: <InstanceDot state={stateOf(n)} /> }
        })
    }
    return [...(seen.values.get(key)?.entries() ?? [])].sort((a, b) => b[1] - a[1]).slice(0, 40).map(([v, n]) => ({ value: v, hint: `${n}` }))
  }

  // Following keeps the newest line in view, before the browser paints.
  useLayoutEffect(() => {
    if (follow) toBottom()
  }, [shown.length, follow, lines, toBottom])

  // Scrolling up pauses following; reaching the bottom again resumes it.
  function onScroll() {
    if (followScroll()) setUnseen(0)
  }

  function toggleFollow() {
    setFollow(!follow)
    if (!follow) { setUnseen(0); toBottom() }
  }

  // Opening a line pauses following, so new output doesn't push it out of view.
  function toggle(id: number) {
    if (!expanded.has(id)) setFollow(false)
    setExpanded((s) => { const n = new Set(s); if (n.has(id)) n.delete(id); else n.add(id); return n })
  }

  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col gap-3">
      <LogSearchBar filters={filters} onFiltersChange={setFilters} text={query} onTextChange={setQuery}
        keys={seen.keys} specialKeys={slots.length ? pickKeys("level", "instance", "slot") : pickKeys("level", "instance")} values={values}
        pillLabel={(f) => (f.key === "slot" ? slots.find((x) => x.slot === f.value)?.label : undefined)} />
      <div className="flex flex-wrap items-center gap-2">
        {chips.map((l) => (
          <button key={l} type="button" aria-pressed={want.levels.includes(l)} title={`Only ${l === "other" ? "lines with no level" : `${l} lines`}`}
            onClick={() => setFilters((cur) => toggleLevel(cur, l))}
            className={cn("rounded-md border px-2 py-0.5 text-[11px] font-medium uppercase transition-opacity", !levelShown(l) ? "opacity-40" : counts[l] ? "bg-muted" : "text-muted-foreground")}>
            {l} <span className="tabular-nums">{counts[l]}</span>
          </button>
        ))}
        <span className="text-muted-foreground ml-auto flex items-center gap-2 text-xs">
          <span className={cn("size-2 rounded-full", state === "live" ? (follow ? "bg-success" : "bg-muted-foreground") : state === "unavailable" ? "bg-destructive" : "animate-pulse bg-warning")} />
          {state === "unavailable" ? "Unavailable" : state === "live" ? (follow ? "Live" : "Paused") : "Connecting…"}
          <span className="tabular-nums">· {shown.length}/{lines.length} lines</span>
        </span>
        <Button variant="ghost" size="sm" disabled={!shown.length}
          onClick={() => setExpanded(allOpen ? new Set() : new Set(shown.map((l) => l.id)))}>
          {allOpen ? "Collapse all" : "Expand all"}
        </Button>
        <Button variant="ghost" size="sm" disabled={!lines.length} onClick={() => { setLines([]); held.current = []; setExpanded(new Set()); setUnseen(0) }}>Clear</Button>
        <Button variant={follow ? "default" : "outline"} size="sm" aria-pressed={follow} onClick={toggleFollow}>
          <ArrowDownToLine />{follow ? "Following" : unseen ? `Follow (${unseen} new)` : "Follow logs"}
        </Button>
      </div>
      {state === "unavailable" && (
        <p className="text-muted-foreground text-xs">Logs can't be shown right now.</p>
      )}
      <div ref={box} onScroll={onScroll} {...paneProps}
        className="min-h-80 min-w-0 flex-1 overflow-y-auto overscroll-contain dark rounded-lg border border-border bg-ctp-crust font-mono text-foreground text-[12.5px] leading-5 shadow-inner focus-visible:outline-none">
        {shown.length ? shown.map((l) => (
          <div key={l.id}>
            <LogRow line={l} open={expanded.has(l.id)} onToggle={() => toggle(l.id)} query={q} color={colorOf(l.instance)} />
            {expanded.has(l.id) && (
              <div className="bg-ctp-mantle border-ctp-surface0/70 border-b px-3 pb-3 pl-[8.5rem] font-sans text-xs">
                <LineProperties props={lineFields(l)} onFilter={addField} />
              </div>
            )}
          </div>
        )) : (
          <p className="px-4 py-6 text-center text-ctp-overlay1">{lines.length ? "No lines match these filters." : "No output yet."}</p>
        )}
      </div>
    </div>
  )
}

type Tone = "success" | "danger" | "progress" | "muted"

const toneBadge: Record<Tone, string> = {
  success: "border-success/30 bg-success/10 text-success",
  danger: "border-destructive/30 bg-destructive/10 text-destructive",
  progress: "border-warning/30 bg-warning/10 text-warning",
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
    <div className={cn("bg-card overflow-hidden rounded-lg border", highlight && "border-success/40 bg-success/[0.03]")}>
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

function deployTone(d: Deployment, active: boolean, incoming = false): [Tone, string] {
  if (active) return ["success", "Active"]
  if (incoming && d.status === "applied") return ["progress", "Incoming"]
  if (d.status === "pending" || rollingOut(d)) return ["progress", d.inPlace ? "Applying" : "Deploying"]
  if (d.status === "failed" || d.runStatus === "failed" || d.runStatus === "timed_out") return ["danger", "Failed"]
  if (d.runStatus === "superseded") return ["muted", "Replaced"]
  return ["muted", "Removed"]
}

// rollingOut is a deploy the cluster applied whose new instances aren't ready yet: until its
// run settles, it isn't what serves. An in-place deploy starts nothing new, so it serves at once.
const rollingOut = (d: Deployment) => d.status === "applied" && d.runStatus === "deploying" && !d.inPlace

// servedBefore is the deploy that serves while d rolls out: the newest earlier one that
// became ready. Deploys from before runs were tracked count as ready.
function servedBefore(all: Deployment[], d: Deployment) {
  return all
    .filter((x) => x.status === "applied" && x.createdAt < d.createdAt && (x.runStatus === "succeeded" || x.runStatus === ""))
    .sort((a, b) => b.createdAt.localeCompare(a.createdAt))[0]
}

function runTone(status: RunStatus): [Tone, string] {
  switch (status) {
    case "building": return ["progress", "Building"]
    case "awaiting_approval": return ["progress", "Approval"]
    case "deploying": return ["progress", "Deploying"]
    case "succeeded": return ["success", "Deployed"]
    case "superseded": return ["muted", "Replaced"]
    case "timed_out": return ["danger", "Timed out"]
    default: return ["danger", "Failed"]
  }
}

function DeployMenu({ items }: { items: { label: string; icon: ReactNode; onSelect: () => void; disabled?: boolean }[] }) {
  if (!items.length) return null
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button variant="ghost" size="icon" className="size-8" aria-label="Deployment actions"><EllipsisVertical /></Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-52">
        <DropdownMenuGroup>
          {items.map((i) => <DropdownMenuItem key={i.label} disabled={i.disabled} onSelect={i.onSelect}>{i.icon}{i.label}</DropdownMenuItem>)}
        </DropdownMenuGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}


// StoppedPanel says the app is shut down and offers to start it again.
function StoppedPanel({ base, app, canDeploy, onChanged }: { base: string; app: App; canDeploy: boolean; onChanged: () => void }) {
  const start = useMutation({
    mutationFn: () => api.post(`${base}/start`),
    onSuccess: () => { toast.success(`Starting ${app.name}`); onChanged() },
    onError: (e) => toast.error(e.message),
  })
  return (
    <div className="bg-muted/40 flex flex-wrap items-center gap-3 rounded-lg border p-4">
      <Power className="text-muted-foreground size-4 shrink-0" />
      <div className="grid min-w-0 flex-1 gap-1">
        <span className="text-sm font-medium">{app.name} is shut down</span>
        <span className="text-muted-foreground text-xs">
          No instances run{app.stoppedAt ? ` since ${new Date(app.stoppedAt).toLocaleString([], { dateStyle: "medium", timeStyle: "short" })}` : ""}. Deploys still apply its settings, at zero instances.
        </span>
      </div>
      {canDeploy && <Button size="sm" disabled={start.isPending} onClick={() => start.mutate()}><Power />Start</Button>}
    </div>
  )
}

// RolloutPanel shows where a blue/green rollout is and offers to promote or abort it.
// EndpointLinks is where the app is reached from outside. A blue/green app has two
// addresses: the live one, served by the slot that has the traffic, and the preview, which
// reaches the new version only while it waits to be promoted. Both show, with a note.
function EndpointLinks({ app, onViewRoutes }: { app: App; onViewRoutes?: () => void }) {
  const routes = app.spec.routes
  const route = routes[0]
  const r = app.rollout
  const blueGreen = app.spec.deploy?.strategy === "blueGreen"
  const preview = app.spec.deploy?.blueGreen?.preview
  // Slots are known once the app runs on them; before that the addresses show without colors.
  const live = r && r.phase !== "entering" && r.phase !== "leaving" ? r.activeSlot : undefined
  const next = live && (live === "blue" ? "green" : "blue")
  const waiting = !!r && (r.phase === "deploying" || r.phase === "ready" || r.phase === "failed")
  const previewURL = preview?.mode === "subdomain" ? routeURL({ ...route, host: previewHost(route.host, preview.suffix || defaultPreviewSuffix) }) : null
  const header = preview?.mode === "header" ? `${preview.headerName || defaultPreviewHeader}: ${preview.headerValue ?? defaultPreviewValue}` : null
  const tag = (slot: string | undefined, role: string) => (
    <span className="text-muted-foreground flex shrink-0 items-center gap-1 text-xs">
      {slot && <span aria-hidden className={cn("size-1.5 rounded-full", slotDot[slot])} />}
      {slot ? `${slotName(slot)} · ${role}` : role}
    </span>
  )
  const link = (url: string, title: string) => (
    <a href={`https://${url}`} target="_blank" rel="noopener noreferrer" title={title}
      className="text-foreground group flex min-w-0 items-center gap-1 font-mono text-xs underline-offset-4 hover:underline">
      <span className="truncate">{url}</span>
      <ExternalLink className="text-muted-foreground group-hover:text-foreground size-3 shrink-0" />
    </a>
  )
  let note: string | null = null
  if (blueGreen && (previewURL || header)) {
    note = waiting
      ? `The live address serves revision ${r!.liveRevision}. The preview reaches revision ${r!.candidateRevision}, which gets no other traffic until it's promoted.`
      : "The preview only reaches a new version while it waits to be promoted. Nothing is waiting now, so it serves nothing until the next deploy."
  } else if (blueGreen) {
    note = "No preview is set, so a new version can't be reached before it's promoted. Set one under Deploy strategy in Settings."
  }
  return (
    <div className="grid min-w-0 gap-1">
      <div className="flex min-w-0 items-center gap-2">
        <Globe className="size-4 shrink-0 text-success" />
        {link(routeURL(route), `Open ${routeURL(route)}`)}
        {blueGreen && tag(live, "live")}
        {routes.length > 1 && (
          <button type="button" className="hover:text-foreground shrink-0 text-xs" onClick={onViewRoutes}>+{routes.length - 1} more</button>
        )}
      </div>
      {blueGreen && previewURL && (
        <div className="flex min-w-0 items-center gap-2 pl-6">
          {link(previewURL, waiting ? `Open the new version at ${previewURL}` : `${previewURL} serves nothing until the next deploy`)}
          {tag(next, "preview")}
        </div>
      )}
      {blueGreen && header && (
        <div className="flex min-w-0 items-center gap-2 pl-6">
          <span className="text-foreground truncate font-mono text-xs" title={`Send ${header} to ${routeURL(route)} to reach the new version`}>
            {routeURL(route)} + {header}
          </span>
          {tag(next, "preview")}
        </div>
      )}
      {note && <p className="text-muted-foreground pl-6 text-xs leading-relaxed">{note}</p>}
    </div>
  )
}

function RolloutPanel({ base, app, canDeploy, onChanged, onViewLogs }: {
  base: string; app: App; canDeploy: boolean; onChanged: () => void; onViewLogs?: (filter: string) => void
}) {
  const r = app.rollout!
  const other = r.activeSlot === "blue" ? "green" : "blue"
  const promote = useMutation({
    mutationFn: () => api.post(`${base}/rollout/promote`),
    onSuccess: () => { toast.success(`Moving traffic to ${slotName(other).toLowerCase()}`); onChanged() },
    onError: (e) => toast.error(e.message),
  })
  const abort = useMutation({
    mutationFn: () => api.post(`${base}/rollout/abort`),
    onSuccess: () => { toast.success("Stopped the new revision"); onChanged() },
    onError: (e) => toast.error(e.message),
  })
  const candidate = r.other
  const waiting = r.phase === "deploying" || r.phase === "ready" || r.phase === "failed"
  // The slot the incoming revision runs in: the new one before promotion, or the slot the
  // app is moving onto.
  const incoming = waiting ? other : r.phase === "entering" ? r.activeSlot : null
  const preview = app.spec.deploy?.blueGreen?.preview
  const route = app.spec.routes[0]

  let tone: "running" | "done" | "failed" = "running"
  let title: string
  let detail: ReactNode = null
  switch (r.phase) {
    case "entering":
      title = "Moving onto blue/green"
      detail = `The current instances keep serving until the ${slotName(r.activeSlot).toLowerCase()} slot is healthy.`
      break
    case "leaving":
      title = "Moving off blue/green"
      detail = `${slotName(r.activeSlot)} keeps serving until the new instances are healthy.`
      break
    case "deploying":
      title = `Starting revision ${r.candidateRevision} in ${slotName(other).toLowerCase()}`
      detail = `Revision ${r.liveRevision} keeps serving from ${slotName(r.activeSlot).toLowerCase()}.`
      break
    case "ready":
      tone = "done"
      title = `Revision ${r.candidateRevision} is healthy and waiting to be promoted`
      detail = `Revision ${r.liveRevision} still serves from ${slotName(r.activeSlot).toLowerCase()}. Promoting moves all traffic at once.`
      break
    case "failed":
      tone = "failed"
      title = `Revision ${r.candidateRevision} isn't healthy`
      detail = r.message || "Its instances keep failing. Check its logs, deploy a fix, or abort."
      break
    default:
      tone = "done"
      title = `Revision ${r.liveRevision} serves from ${slotName(r.activeSlot).toLowerCase()}`
      detail = r.scaleDownAt
        ? `Revision ${r.previousRevision} keeps running until ${new Date(r.scaleDownAt).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })}, so rolling back to it is instant.`
        : null
  }

  return (
    <div className={cn("grid gap-3 rounded-lg border p-4",
      tone === "failed" ? "border-destructive/40 bg-destructive/5" : tone === "done" ? "border-success/30 bg-success/[0.04]" : "border-warning/30 bg-warning/[0.04]")}>
      <div className="flex flex-wrap items-start gap-3">
        {tone === "failed" ? <CircleX className="text-destructive mt-0.5 size-4 shrink-0" />
          : tone === "done" ? <CircleCheck className="mt-0.5 size-4 shrink-0 text-success" />
          : <Spinner className="mt-0.5 size-4 shrink-0 text-warning" />}
        <div className="grid min-w-0 flex-1 gap-1">
          <span className="text-sm font-medium">{title}</span>
          {detail && <span className="text-muted-foreground text-xs leading-relaxed">{detail}</span>}
        </div>
        {((canDeploy && waiting) || (onViewLogs && incoming)) && (
          <div className="flex shrink-0 gap-2">
            {onViewLogs && incoming && (
              <Button variant="outline" size="sm" onClick={() => onViewLogs(`slot:${incoming}`)}><ScrollText />View logs</Button>
            )}
            {canDeploy && waiting && <Button variant="outline" size="sm" disabled={abort.isPending} onClick={() => abort.mutate()}>Abort</Button>}
            {canDeploy && r.phase === "ready" && <Button size="sm" disabled={promote.isPending} onClick={() => promote.mutate()}>Promote</Button>}
          </div>
        )}
      </div>
      {incoming && candidate && (
        <div className="text-muted-foreground flex flex-wrap items-center gap-x-4 gap-y-1 pl-7 text-xs">
          <span className="flex items-center gap-1.5">
            <span className={cn("size-2 rounded-full", slotDot[incoming])} />
            {slotName(incoming)}: {candidate.ready}/{candidate.desired} ready
          </span>
          <span className="flex items-center gap-1">
            {candidate.instances.map((i) => (
              <button key={i.name} type="button" title={`${i.name}${i.message ? `: ${i.message}` : ""}`} disabled={!onViewLogs}
                onClick={() => onViewLogs?.(i.name)} className="rounded-full disabled:cursor-default">
                <InstanceDot state={dotState(i)} />
              </button>
            ))}
          </span>
          {candidate.message && <span className="text-destructive">{candidate.message}</span>}
        </div>
      )}
      {waiting && route && preview?.mode === "header" && (
        <code className="bg-muted/50 ml-7 overflow-x-auto rounded px-2 py-1 font-mono text-xs">
          curl -H '{preview.headerName || defaultPreviewHeader}: {preview.headerValue ?? defaultPreviewValue}' https://{routeURL(route)}
        </code>
      )}
    </div>
  )
}

function DeploysTab({ base, app, canDeploy, onChanged, onViewLogs, onViewRoutes, onViewBuilds, canLogs }: {
  base: string; app: App; canDeploy: boolean; onChanged: () => void; onViewLogs: (filter?: string) => void; onViewRoutes: () => void
  onViewBuilds?: () => void; canLogs: boolean
}) {
  const [historyOpen, setHistoryOpen] = useState(true)
  const [confirmRedeploy, setConfirmRedeploy] = useState(false)
  const [rollbackTo, setRollbackTo] = useState<number | null>(null)
  const deployments = useQuery({
    queryKey: ["deployments", base],
    queryFn: () => api.get<DeploymentsResponse>(`${base}/deployments`),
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
  // Stopping a build ends its wait for CI, or cancels it on the cluster. A deployment
  // isn't stopped this way.
  const stopBuild = useMutation({
    mutationFn: ({ id }: { id: string; waiting: boolean }) => api.post(`${base}/builds/${id}/stop`),
    onSuccess: (_, v) => { toast.success(v.waiting ? "Stopped waiting for CI." : "Build stopped."); onChanged(); void deployments.refetch() },
    onError: (e) => toast.error(e.message),
  })
  function stopButton(id: string, status: string) {
    if (!canDeploy || !isOpenBuild(status)) return null
    const waiting = status === "waiting"
    return (
      <Button variant="outline" size="sm" disabled={stopBuild.isPending} onClick={() => stopBuild.mutate({ id, waiting })}
        title={waiting ? "Stop waiting for CI and don't build this commit" : "Stop this build. Nothing it built is deployed."}>
        <Square />Stop
      </Button>
    )
  }

  const all = deployments.data?.deployments ?? []
  const runs = deployments.data?.runs ?? []
  const pendingBuilds = deployments.data?.builds ?? []
  const openRuns = runs.filter((x) => x.status === "building" || x.status === "awaiting_approval")
  const endedRuns = runs.filter((x) => !openRuns.includes(x))
  // On blue/green, the deployed revision may still be waiting for promotion: what serves
  // is the rollout's live revision, and the newer one is incoming.
  const r = app.rollout
  const serving = r && r.phase !== "leaving" ? r.liveRevision : app.deployedRevision
  const deployed = all.find((d) => d.status === "applied" && d.appRevision === serving)
  // A deploy is active once it's ready, not when the cluster applies it: while its new
  // instances start, the deploy before it still serves.
  const rolling = deployed && rollingOut(deployed) ? deployed : undefined
  const active = rolling ? servedBefore(all, rolling) : deployed
  const incoming = r?.candidateRevision != null ? all.find((d) => d.appRevision === r.candidateRevision && d.status === "applied") : undefined
  const inFlight = [
    ...all.filter((d) => d.status === "pending" && (!active || d.createdAt > active.createdAt)),
    ...(rolling ? [rolling] : []),
    ...(incoming ? [incoming] : []),
  ]
  // Past deploys and deploys that never got as far as deploying, newest first.
  const history = [
    ...all.filter((d) => d !== active && !inFlight.includes(d)).map((d) => ({ at: d.createdAt, node: card(d, false) })),
    ...endedRuns.map((x) => ({ at: x.startedAt, node: runCard(x) })),
  ].sort((a, b) => new Date(b.at).getTime() - new Date(a.at).getTime())
  const routes = app.spec.routes
  const instances = !app.spec.instances.autoscale ? `${app.spec.instances.min}` : `${app.spec.instances.min}–${app.spec.instances.max}`
  const phase = app.status?.phase

  function card(d: Deployment, isActive: boolean, header?: [HeaderTone, string]) {
    const isIncoming = d === incoming
    const subject = commitSubject(d.commitMessage)
    const [tone, label] = deployTone(d, isActive, isIncoming)
    const menu = [
      ...(canLogs && isIncoming ? [{ label: "View logs", icon: <ScrollText />, onSelect: () => onViewLogs(`slot:${r!.activeSlot === "blue" ? "green" : "blue"}`) }] : []),
      ...(canDeploy && d.status === "applied" && !isActive && !isIncoming
        ? [{ label: "Roll back to this", icon: <RotateCcw />, disabled: rollback.isPending, onSelect: () => setRollbackTo(d.appRevision) }]
        : []),
      ...(canLogs && isActive ? [{ label: "View logs", icon: <ScrollText />, onSelect: () => onViewLogs() }] : []),
      ...(onViewBuilds && d.commitSha ? [{ label: "View build logs", icon: <Hammer />, onSelect: onViewBuilds }] : []),
      ...(canDeploy && isActive ? [{ label: "Redeploy", icon: <RefreshCw />, disabled: restart.isPending, onSelect: () => setConfirmRedeploy(true) }] : []),
    ]
    return (
      <Row key={d.id} highlight={isActive}
        status={<StatusBadge tone={tone}>{label}</StatusBadge>}
        who={<Who email={d.triggeredByEmail} icon={app.fromRepo ? <GitBranch /> : <Package />} />}
        title={<span title={d.message || d.commitMessage}>{d.message || subject || `Revision ${d.appRevision}`}</span>}
        meta={<>
          {timeAgo(d.createdAt)}{d.triggeredByEmail ? ` by ${d.triggeredByEmail}` : ""} · revision {d.appRevision}
          {d.commitSha && <> · <code className="font-mono" title={d.commitSha}>{d.commitSha.slice(0, 7)}</code></>}
          {d.message && subject && <span title={d.commitMessage}> · {subject}</span>}
        </>}
        actions={<>
          {(isActive || isIncoming || d === rolling) && canLogs && (
            <Button variant="outline" size="sm" onClick={() => isIncoming ? onViewLogs(`slot:${r!.activeSlot === "blue" ? "green" : "blue"}`) : onViewLogs()}>View logs</Button>
          )}
          <DeployMenu items={menu} />
        </>}>
        {d.error && <p className="text-destructive border-t px-4 py-3 text-xs break-words">{d.error}</p>}
        {isActive && d.commitSha && <CommitMessage sha={d.commitSha} message={d.commitMessage} />}
        <DeploySteps base={base} target={{ deployment: d.id }} defaultOpen={isActive || isIncoming || d === rolling || d.status === "pending"}
          header={header} live={isActive} fallbackStatus={d.runStatus} />
      </Row>
    )
  }

  // runCard is a deploy with no deployment: a build under way or waiting for approval, or
  // one that ended before it deployed, such as a failed build or one the gate refused.
  function runCard(x: DeployRun) {
    const [tone, label] = runTone(x.status)
    const subject = commitSubject(x.commitMessage)
    return (
      <Row key={x.id}
        status={<StatusBadge tone={tone}>{label}</StatusBadge>}
        who={<Who email={x.triggeredByEmail} icon={app.fromRepo ? <GitBranch /> : <Package />} />}
        title={<span title={x.commitMessage}>{x.baseUpdate ? "Base image update" : x.rebuild ? "Automatic rebuild" : subject || (x.commitSha ? `Commit ${x.commitSha.slice(0, 7)}` : "Deploy")}</span>}
        meta={<>
          {timeAgo(x.startedAt)}{x.triggeredByEmail ? ` by ${x.triggeredByEmail}` : ""}
          {x.commitSha && <> · <code className="font-mono" title={x.commitSha}>{x.commitSha.slice(0, 7)}</code></>}
        </>}
        actions={<>
          {x.status === "building" && x.buildId && stopButton(x.buildId, x.buildStatus)}
          {onViewBuilds && (
            <Button variant="outline" size="sm" onClick={onViewBuilds}><Hammer />{x.status === "building" && !x.baseUpdate ? "Follow build" : x.baseUpdate ? "View log" : "Build logs"}</Button>
          )}
        </>}>
        {x.error && <p className="text-destructive border-t px-4 py-3 text-xs break-words">{x.error}</p>}
        <DeploySteps base={base} target={{ run: x.id }} defaultOpen={x.status === "building" || x.status === "awaiting_approval"} fallbackStatus={x.status} />
      </Row>
    )
  }

  // buildCard is a commit that hasn't started building: its CI is still running, or it's
  // queued for a cluster.
  function buildCard(b: PendingBuild) {
    const subject = commitSubject(b.commitMessage)
    return (
      <Row key={b.id}
        status={<StatusBadge tone={b.status === "waiting" ? "progress" : "muted"}>{b.status === "waiting" ? "Waiting for CI" : "Queued"}</StatusBadge>}
        who={<Who email={b.triggeredByEmail} icon={<GitBranch />} />}
        title={<span title={b.commitMessage}>{b.baseUpdate ? "Base image update" : b.rebuild ? "Automatic rebuild" : subject || `Commit ${b.commitSha.slice(0, 7)}`}</span>}
        meta={<>
          {timeAgo(b.createdAt)}{b.triggeredByEmail ? ` by ${b.triggeredByEmail}` : ""} · <code className="font-mono" title={b.commitSha}>{b.commitSha.slice(0, 7)}</code>
        </>}
        actions={stopButton(b.id, b.status)}>
        <DeploySteps base={base} target={{ build: b.id }} defaultOpen fallbackStatus="building"
          header={b.status === "waiting" ? ["progress", "Waiting for CI"] : ["muted", b.baseUpdate ? "Queued" : "Queued for a build"]} />
      </Row>
    )
  }

  return (
    <div className="grid min-w-0 gap-6">
      <Dialog open={rollbackTo !== null} onOpenChange={(v) => !v && setRollbackTo(null)}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Roll {app.name} back to revision {rollbackTo}?</DialogTitle>
            <DialogDescription>
              Its settings, image and secret versions go back to revision {rollbackTo}, as a new revision, and are deployed right away{app.rollout ? " (through blue/green)" : ""}. Later changes stay in the history.
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="outline" onClick={() => setRollbackTo(null)}>Cancel</Button>
            <Button disabled={rollback.isPending} onClick={() => { if (rollbackTo !== null) rollback.mutate(rollbackTo); setRollbackTo(null) }}>Roll back</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
      <Dialog open={confirmRedeploy} onOpenChange={setConfirmRedeploy}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Redeploy {app.name}?</DialogTitle>
            <DialogDescription>The running instances are replaced with fresh ones, one by one, keeping the current revision.</DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="outline" onClick={() => setConfirmRedeploy(false)}>Cancel</Button>
            <Button disabled={restart.isPending} onClick={() => { restart.mutate(); setConfirmRedeploy(false) }}>Redeploy</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
      <div className="text-muted-foreground flex flex-wrap items-center justify-between gap-x-6 gap-y-2 text-sm">
        {routes.length ? (
          <EndpointLinks app={app} onViewRoutes={onViewRoutes} />
        ) : (
          <button type="button" className="hover:text-foreground flex items-center gap-2" onClick={onViewRoutes}>
            <Globe className="size-4" /> <span className="text-xs">{app.spec.port ? "No external endpoint" : "Networking off"}</span>
          </button>
        )}
        <div className="flex items-center gap-5 text-xs">
          <span className="flex items-center gap-1.5"><Cpu className="size-4" />{cpuLabel((app.spec.resources ?? defaultResources).cpu)} · {memoryLabel((app.spec.resources ?? defaultResources).memory)}</span>
          <span className="flex items-center gap-1.5">
            <Server className="size-4" />
            {app.status ? `${app.status.ready}/${app.status.desired}` : instances} {(app.status?.desired ?? app.spec.instances.max) === 1 ? "instance" : "instances"}
          </span>
        </div>
      </div>

      {app.stoppedAt && <StoppedPanel base={base} app={app} canDeploy={canDeploy} onChanged={() => { onChanged(); void deployments.refetch() }} />}

      <BaseImageNotice base={base} app={app} canDeploy={canDeploy} onChanged={() => { onChanged(); void deployments.refetch() }} />

      {app.rollout && app.rollout.phase !== "idle" && (
        <RolloutPanel base={base} app={app} canDeploy={canDeploy} onChanged={() => { onChanged(); void deployments.refetch() }}
          onViewLogs={canLogs ? onViewLogs : undefined} />
      )}

      {deployments.isSuccess && all.length === 0 && runs.length === 0 && pendingBuilds.length === 0 && (
        <Empty className="border px-6 py-10">
          <EmptyHeader>
            <EmptyDescription>No deploys yet. Apply this app's changes from the canvas to deploy it.</EmptyDescription>
          </EmptyHeader>
        </Empty>
      )}

      {(inFlight.length > 0 || active || openRuns.length > 0 || pendingBuilds.length > 0) && (
        <div className="grid gap-3">
          {pendingBuilds.map(buildCard)}
          {openRuns.map(runCard)}
          {inFlight.map((d) => card(d, false))}
          {active && card(active, true, rolling ? ["success", "Serving until the new deploy is ready"]
            : phase === "degraded" ? ["danger", "Deployed, but not healthy"]
            : phase === "progressing" ? ["progress", "Rolling out"]
            : active.runStatus === "deploying" && !active.inPlace ? ["progress", "Rolling out"]
            : ["success", active.inPlace ? "Applied, no restart needed" : "Deployment successful"])}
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
          {historyOpen && history.map((h) => h.node)}
        </div>
      )}
    </div>
  )
}

// RepoSettings saves when focus leaves its fields or on Enter, not while typing: saving
// checks the Dockerfile exists in the repo. Wait for CI saves as soon as it's switched.
function RepoSettings({ base, repo, canEdit, onSaved }: { base: string; repo: RepoSource; canEdit: boolean; onSaved: () => void }) {
  const saved = buildSettingsOf(repo)
  const [branch, setBranch] = useState(repo.branch)
  const [build, setBuild] = useState<BuildSettings>(saved)
  const [waitForCi, setWaitForCi] = useState(repo.waitForCi)
  const fields = useRef<HTMLDivElement>(null)
  const dirty = branch !== repo.branch || !sameBuildSettings(build, saved)
  const save = useMutation({
    mutationFn: (wait: boolean) => api.put(`${base}/repo`, { ...(dirty ? { branch, ...build } : { branch: repo.branch, ...saved }), waitForCi: wait }),
    onSuccess: (_, wait) => {
      if (wait !== repo.waitForCi) toast.success(wait ? "New commits now wait for CI." : "New commits build without waiting for CI.")
      else toast.success("Saved. The next build uses these settings.")
      onSaved()
    },
    onError: (e, wait) => { if (wait !== repo.waitForCi) setWaitForCi(repo.waitForCi); toast.error(e.message) },
  })
  const toggleWait = (on: boolean) => { setWaitForCi(on); save.mutate(on) }
  const commit = () => { if (canEdit && dirty && !save.isPending) save.mutate(waitForCi) }
  const onKeyDown = (e: React.KeyboardEvent) => { if (e.key === "Enter" && e.target instanceof HTMLInputElement) { e.preventDefault(); commit() } }
  // Removing a build arg saves once the row is gone, since its button's focus goes with it.
  const [removed, setRemoved] = useState(0)
  // eslint-disable-next-line react-hooks/exhaustive-deps
  useEffect(() => { if (removed) commit() }, [removed])
  // Moving between fields doesn't save; leaving them all does.
  const onBlur = (e: React.FocusEvent) => { if (!fields.current?.contains(e.relatedTarget as Node | null)) commit() }
  return (
    <fieldset disabled={!canEdit} className="grid gap-4 rounded-md border p-4">
      <div ref={fields} className="grid gap-4" onBlur={onBlur} onKeyDown={onKeyDown}>
        <div className="grid grid-cols-[1fr_10rem] gap-4">
          <div className="grid min-w-0 gap-2">
            <Label>Repository</Label>
            <div className="bg-muted/50 flex h-8 items-center gap-2 rounded-md border px-2.5">
              <GitBranch className="text-muted-foreground size-4 shrink-0" />
              <span className="min-w-0 truncate font-mono text-xs" title={repo.url}>{repo.url}</span>
            </div>
          </div>
          <div className="grid gap-2">
            <Label htmlFor="repo-branch">Branch</Label>
            <Input id="repo-branch" value={branch} onChange={(e) => setBranch(e.target.value)} />
          </div>
        </div>
        <BuildMethodFields value={build} onChange={setBuild} disabled={!canEdit} onRowRemoved={() => setRemoved((n) => n + 1)} />
        {save.isPending && <p role="status" className="text-muted-foreground text-xs">Saving…</p>}
      </div>
      <div className="flex items-start gap-3 border-t pt-4">
        <Switch id="repo-wait-for-ci" checked={waitForCi} disabled={save.isPending} onCheckedChange={toggleWait} className="mt-0.5" />
        <Label htmlFor="repo-wait-for-ci" className="grid gap-1 font-normal">
          <span>Wait for CI</span>
          <span className="text-muted-foreground text-xs leading-relaxed">
            Build a new commit only after its CI checks pass on the Git server. Commits whose checks fail, or that get no result within 2 hours, are skipped. A commit with no checks after a minute is built, as the repo likely has no CI. Build now doesn't wait.
          </span>
        </Label>
      </div>
    </fieldset>
  )
}

// CommitMessage shows the running commit in full: its SHA and whole message.
function CommitMessage({ sha, message }: { sha: string; message: string }) {
  const [open, setOpen] = useState(false)
  const text = message.trim()
  const long = text.split("\n").length > 4 || text.length > 320
  return (
    <div className="flex gap-3 border-t px-4 py-3 text-xs">
      <GitCommitHorizontal className="text-muted-foreground mt-px size-4 shrink-0" />
      <div className="grid min-w-0 gap-1">
        <code className="text-muted-foreground font-mono" title={sha}>{sha.slice(0, 12)}</code>
        {text ? (
          <>
            <p className={cn("break-words whitespace-pre-wrap", !open && long && "line-clamp-4")}>{text}</p>
            {long && <button type="button" className="text-muted-foreground hover:text-foreground w-fit" onClick={() => setOpen((v) => !v)}>{open ? "Show less" : "Show more"}</button>}
          </>
        ) : <p className="text-muted-foreground">The commit message isn't available.</p>}
      </div>
    </div>
  )
}

// commitSubject is a commit message's first line.
function commitSubject(message: string | undefined) {
  return (message ?? "").split("\n", 1)[0].trim()
}

function buildTone(b: Build): [Tone, string] {
  const update = b.kind === "rebase"
  if (b.status === "succeeded") return ["success", update ? "Updated" : "Built"]
  if (b.status === "failed") return ["danger", "Failed"]
  if (b.status === "running") return ["progress", update ? "Updating" : "Building"]
  if (b.status === "waiting") return ["progress", "Waiting for CI"]
  if (b.status === "skipped") return ["muted", "Skipped"]
  return ["muted", "Queued"]
}

const ciIcon = { success: CircleCheck, failure: CircleX, pending: CircleDashed }
const ciColor = { success: "text-success", failure: "text-destructive", pending: "text-muted-foreground" }

// CIChecks lists what CI reported on a waiting or skipped commit. Links come from the Git
// server, so only web addresses become links.
function CIChecks({ checks }: { checks: CICheck[] }) {
  return (
    <ul className="grid gap-1.5 border-t px-4 py-3 text-xs">
      {checks.map((c, i) => {
        const Icon = ciIcon[c.state] ?? CircleDashed
        const web = c.url && /^https?:\/\//i.test(c.url)
        return (
          <li key={`${c.name}-${i}`} className="flex min-w-0 items-center gap-2">
            <Icon className={cn("size-3.5 shrink-0", ciColor[c.state], c.state === "pending" && "animate-pulse")} />
            {web ? (
              <a href={c.url} target="_blank" rel="noreferrer noopener" className="truncate hover:underline">{c.name}<ExternalLink className="ml-1 inline size-3 opacity-60" /></a>
            ) : <span className="truncate">{c.name}</span>}
          </li>
        )
      })}
    </ul>
  )
}

const isOpenBuild = (status: string) => status === "waiting" || status === "queued" || status === "dispatched" || status === "running"

// BuildGate says what the environment's security gate did with a build's deploy.
function BuildGate({ gate }: { gate: Build["gate"] }) {
  if (!gate || gate.status === "passed") return null
  if (gate.status === "waiting") {
    return (
      <p className="text-muted-foreground flex items-center gap-2 border-t px-4 py-2.5 text-xs">
        <Spinner className="size-3.5 shrink-0" aria-hidden="true" />Deploy held by the security gate until the image's scan is checked.
      </p>
    )
  }
  return (
    <p className={cn("flex items-start gap-2 border-t px-4 py-2.5 text-xs leading-relaxed break-words", gate.status === "blocked" ? "text-destructive" : "text-muted-foreground")}>
      <ShieldX className="mt-px size-3.5 shrink-0" />
      <span>{gate.status === "blocked" ? "Not deployed. " : "Not deployed: "}{gate.message}</span>
    </p>
  )
}

function BuildRow({ base, b, defaultOpen, canBuild, onStop, onRestart }: { base: string; b: Build; defaultOpen: boolean; canBuild: boolean; onStop: () => void; onRestart: () => void }) {
  const [open, setOpen] = useState(defaultOpen)
  const [tone, label] = buildTone(b)
  const update = b.kind === "rebase"
  // An update that went out isn't run again: the app's panel offers the next one.
  const menu = !canBuild ? [] : [
    ...(isOpenBuild(b.status) ? [{ label: update ? "Stop update" : "Stop build", icon: <Square />, onSelect: onStop }] : []),
    ...(!update ? [{ label: "Restart build", icon: <RotateCw />, onSelect: onRestart }] : b.status === "failed" ? [{ label: "Try again", icon: <RotateCw />, onSelect: onRestart }] : []),
  ]
  return (
    <Row status={<StatusBadge tone={tone}>{label}</StatusBadge>}
      who={<Who email={b.triggeredByEmail} icon={<GitCommitHorizontal />} />}
      title={<span className="flex min-w-0 items-baseline gap-2" title={b.commitMessage || b.commitSha}>
        <code className="shrink-0 font-mono text-[13px]">{b.commitSha.slice(0, 7)}</code>
        {update ? <span className="truncate">Base image update</span> : b.kind === "rebuild" ? <span className="truncate">Automatic rebuild</span> : commitSubject(b.commitMessage) && <span className="truncate">{commitSubject(b.commitMessage)}</span>}
      </span>}
      meta={<>{timeAgo(b.createdAt)}{b.triggeredByEmail ? ` by ${b.triggeredByEmail}` : b.kind === "build" ? " on a new commit" : " by aduana"}</>}
      actions={<>
        {b.log && (
          <Button variant="ghost" size="sm" onClick={() => setOpen((v) => !v)} aria-expanded={open}>
            {open ? "Hide log" : "View log"}<ChevronDown className={cn("transition-transform", open && "rotate-180")} />
          </Button>
        )}
        <DeployMenu items={menu} />
      </>}>
      {b.message && <p className={cn("border-t px-4 py-3 text-xs leading-relaxed break-words", b.status === "waiting" || b.status === "skipped" ? "text-muted-foreground" : "text-destructive")}>{b.message}</p>}
      {(b.status === "waiting" || b.status === "skipped") && !!b.ciChecks?.length && <CIChecks checks={b.ciChecks} />}
      <BuildGate gate={b.gate} />
      <BuildScan base={base} build={b} />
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

// A repo app's first build starts when its changes are deployed, so until then there's
// nothing to build now.
function BuildsTab({ base, canBuild, deployed }: { base: string; canBuild: boolean; deployed: boolean }) {
  const queryClient = useQueryClient()
  const builds = useQuery({
    queryKey: ["builds", base],
    queryFn: () => api.get<{ builds: Build[]; repo: { repo: string; branch: string; dockerfile: string; builder?: string; waitForCi: boolean } | null }>(`${base}/builds`),
    refetchInterval: 2000,
  })
  const rebuild = useMutation({
    mutationFn: () => api.post(`${base}/builds`),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["builds", base] }),
    onError: (e) => toast.error(e.message),
  })
  const stop = useMutation({
    mutationFn: (id: string) => api.post(`${base}/builds/${id}/stop`),
    onSuccess: () => { toast.success("Build stopped."); void queryClient.invalidateQueries({ queryKey: ["builds", base] }) },
    onError: (e) => toast.error(e.message),
  })
  const restart = useMutation({
    mutationFn: (id: string) => api.post(`${base}/builds/${id}/restart`),
    onSuccess: () => { toast.success("Build restarted."); void queryClient.invalidateQueries({ queryKey: ["builds", base] }) },
    onError: (e) => toast.error(e.message),
  })
  const repo = builds.data?.repo
  const released = deployed || (builds.data?.builds.length ?? 0) > 0
  return (
    <div className="grid min-w-0 grid-cols-1 gap-6">
      <div className="text-muted-foreground flex items-center justify-between gap-4 text-sm">
        <span className="flex min-w-0 items-center gap-2">
          <GitBranch className="size-4 shrink-0" />
          {repo ? <span className="truncate font-mono text-xs"><span className="text-foreground">{repo.branch}</span> · {repo.builder === "buildpacks" ? "Buildpacks" : repo.dockerfile || "Dockerfile"}</span> : <span className="text-xs">Repository</span>}
          {repo?.waitForCi && <span className="shrink-0 text-xs" title="New commits build once their CI checks pass">· waits for CI</span>}
        </span>
        {canBuild && released && <Button variant="outline" size="sm" disabled={rebuild.isPending} onClick={() => rebuild.mutate()}><Hammer />Build now</Button>}
      </div>
      {builds.data?.builds.length === 0 && (
        <Empty className="border px-6 py-10">
          <EmptyHeader>
            <EmptyDescription>Deploy this app to start its first build. It goes live once the build succeeds.</EmptyDescription>
          </EmptyHeader>
        </Empty>
      )}
      <div className="grid gap-3">
        {builds.data?.builds.map((b, i) => <BuildRow key={b.id} base={base} b={b} defaultOpen={i === 0} canBuild={canBuild} onStop={() => stop.mutate(b.id)} onRestart={() => restart.mutate(b.id)} />)}
      </div>
    </div>
  )
}

// specKey compares specs the way the server stores them, leaving out variables, which the
// Variables tab saves on its own.
// healthKey puts a check's fields in a fixed order, so it compares equal to what the server returns.
function healthKey(h: HealthSpec | undefined) {
  if (!h?.type) return undefined
  return [h.type, h.path || "", h.port || 0, h.command ?? [], h.initialDelaySeconds ?? null, h.periodSeconds ?? null, h.timeoutSeconds ?? null, h.failureThreshold ?? null]
}

// scaleKey fills in what the server would, so a toggle compares equal to the spec that
// comes back.
function scaleKey(i: AppSpec["instances"]) {
  return i.autoscale
    ? [i.min, i.max, true, i.targetCpu || (i.targetMemory ? 0 : defaultTargetCpu), i.targetMemory || 0, i.scaleDownDelaySeconds ?? defaultScaleDownDelay]
    : [i.min, i.min, false]
}

// deployKey fills in the strategy's defaults and leaves out the parts of other strategies.
function deployKey(d: AppSpec["deploy"]) {
  // A stateful app always updates rolling, one at a time: nothing else of it applies.
  if (d?.workload === "stateful") return ["stateful"]
  const strategy = d?.strategy || "rolling"
  if (strategy === "rolling") return [strategy, d?.rolling?.maxSurge?.trim() || defaultSurge, d?.rolling?.maxUnavailable?.trim() || defaultUnavailable]
  if (strategy !== "blueGreen") return [strategy]
  const bg = d?.blueGreen
  const p = bg?.preview
  const mode = p?.mode || "none"
  const preview = mode === "header" ? [mode, p?.headerName?.trim() || defaultPreviewHeader, p?.headerValue || defaultPreviewValue]
    : mode === "subdomain" ? [mode, p?.suffix?.trim().toLowerCase() || defaultPreviewSuffix] : [mode]
  return [strategy, !!bg?.autoPromote, bg?.scaleDownDelaySeconds ?? 0, preview]
}

function specKey(s: AppSpec) {
  return JSON.stringify({ ...s, image: s.image.trim(), command: s.command?.length ? s.command : undefined, health: healthKey(s.health),
    instances: scaleKey(s.instances), deploy: deployKey(s.deploy), variables: null })
}

// specProblem catches values that are only half typed, so they aren't sent to the server.
function specProblem(s: AppSpec): string | null {
  if (!s.image.trim()) return "enter an image"
  // Port 0 turns networking off; the server checks what else that rules out.
  if (s.port !== 0 && (!Number.isInteger(s.port) || s.port < 1 || s.port > 65535)) return "the port must be between 1 and 65535"
  for (const p of s.ports ?? []) {
    if (!p.name.trim()) return "name every extra port"
    if (!Number.isInteger(p.port) || p.port < 1 || p.port > 65535) return `port ${p.name} must be between 1 and 65535`
  }
  const { min, autoscale } = s.instances
  const max = autoscale ? s.instances.max : min
  if (!Number.isInteger(min) || !Number.isInteger(max) || min < 1 || max > maxInstances || min > max)
    return `instances must be between 1 and ${maxInstances}, with the minimum no higher than the maximum`
  if (autoscale && max === min) return "set a maximum above the minimum, or turn automatic scaling off"
  if (autoscale && !s.instances.targetCpu && !s.instances.targetMemory) return "choose CPU, memory, or both to scale by"
  const d = s.deploy
  if (d?.workload !== "stateful" && (!d?.strategy || d.strategy === "rolling")) {
    const amount = /^(\d{1,3}%|\d{1,4})$/
    const surge = d?.rolling?.maxSurge?.trim() || defaultSurge, unavailable = d?.rolling?.maxUnavailable?.trim() || defaultUnavailable
    if (!amount.test(surge) || !amount.test(unavailable)) return "enter a number of instances or a share such as 25% for the rolling update"
    if (parseInt(surge) === 0 && parseInt(unavailable) === 0) return "allow at least one extra or one unavailable instance during the rolling update"
  }
  if (d?.strategy === "blueGreen") {
    const p = d.blueGreen?.preview
    if (p?.mode === "header" && !/^[A-Za-z0-9!#$%&'*+.^_`|~-]+$/.test(p.headerName?.trim() || defaultPreviewHeader)) return "the preview header can only have letters, numbers, and dashes"
    if (p?.mode === "subdomain" && !/^[a-z0-9]([a-z0-9-]*[a-z0-9])?$/.test(p.suffix?.trim().toLowerCase() || defaultPreviewSuffix)) return "the preview suffix can only have lowercase letters, numbers, and dashes"
  }
  const h = s.health
  if (h?.type === "http" && !h.path?.startsWith("/")) return "the health check must be a path such as /healthz"
  if (h?.type === "exec" && !h.command?.length) return "enter a health check command"
  if (h?.type && h.port !== undefined && (!Number.isInteger(h.port) || h.port < 0 || h.port > 65535)) return "the health check port must be between 1 and 65535"
  if (h?.type) {
    const inRange = (v: number | undefined, lo: number, hi: number) => v === undefined || (Number.isInteger(v) && v >= lo && v <= hi)
    if (!inRange(h.initialDelaySeconds, 0, 600)) return "the health check initial delay must be between 0 and 600 seconds"
    if (!inRange(h.periodSeconds, 1, 300)) return "the health check interval must be between 1 and 300 seconds"
    if (!inRange(h.timeoutSeconds, 1, 60)) return "the health check timeout must be between 1 and 60 seconds"
    if (!inRange(h.failureThreshold, 1, 20)) return "the health check failure threshold must be between 1 and 20"
  }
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
      // Variables and config files are edited elsewhere, so the server's copies are kept.
      await api.put(b, { spec: { ...s, image: s.image.trim(), variables: a.spec.variables, configFiles: a.spec.configFiles } })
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

export function AppInspector({ me, projectId, env, app, template, onUpgrade, onClose, onChanged, references = [], appNames = [], policyFocus, tab, onTabChange, openLogs, onLogsOpened, focusSection, observability }: Props) {
  const base = `/projects/${projectId}/environments/${env.id}/apps/${app.id}`
  const canWrite = can(me, "app:write", projectId, env?.name)
  const canSecrets = can(me, "secret:write", projectId, env?.name)
  const canLogs = can(me, "app:observability", projectId, env?.name)
  const { spec, setSpec, status } = useAutosave(base, app, onChanged)
  const undeployed = app.deployedRevision !== app.latestRevision
  // Read here too, so the tab can be flagged before it's opened.
  const advisory = useAdvisory(`/projects/${projectId}/environments/${env.id}`, app.id, app.deployedRevision !== null)

  const [logsOpen, setLogsOpen] = useState(false)
  const [deleteOpen, setDeleteOpen] = useState(false)
  const queryClient = useQueryClient()
  const [logsFilter, setLogsFilter] = useState("all") // An instance name, a slot as "slot:green", or all
  useEffect(() => {
    if (!openLogs) return
    if (canLogs) { setLogsFilter("all"); setLogsOpen(true) }
    onLogsOpened?.()
  }, [openLogs, canLogs, onLogsOpened])
  // Healthcheck and Networking used to be tabs, and network policies sat in Security: all
  // are sections of Settings now. Security is called Vulnerabilities.
  const defaultTab = "deploys"
  // Builds open in their own drawer, like logs. Asking for the old Builds tab opens it.
  const [buildsOpen, setBuildsOpen] = useState(false)
  useEffect(() => {
    if (tab !== "builds") return
    if (app.fromRepo) setBuildsOpen(true)
    onTabChange?.("deploys")
  }, [tab, app.fromRepo, onTabChange])
  const currentTab = tab === "health" || tab === "scalability" || tab === "urls" || tab === "policies" ? "settings"
    : tab === "security" ? "vulnerabilities" : tab ?? defaultTab
  const setTab = (t: string) => onTabChange?.(t)
  const editsSpec = currentTab === "settings"
  const [settingsFocus, setSettingsFocus] = useState<{ id: string; nonce: number } | undefined>(focusSection)
  useEffect(() => { if (focusSection) setSettingsFocus(focusSection) }, [focusSection])
  // A canvas click on a network rule scrolls to the rule; don't jump to another section too.
  useEffect(() => { if (policyFocus) setSettingsFocus(undefined) }, [policyFocus])
  // Links to the old Policies and URLs tabs land on their sections of Settings. A rule a
  // canvas click just pointed at scrolls itself into view instead.
  useEffect(() => {
    if (tab === "urls") setSettingsFocus({ id: "networking", nonce: Date.now() })
    else if (tab === "policies" && !(policyFocus && Date.now() - policyFocus.nonce < 2000)) setSettingsFocus({ id: "network-policies", nonce: Date.now() })
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [tab])

  const state = app.deployedRevision === null ? { text: "Not deployed yet", dot: "bg-muted-foreground" }
    : app.stoppedAt ? { text: "Shut down", dot: "bg-muted-foreground" }
    : undeployed ? { text: "Has changes that aren't live", dot: "bg-warning" }
    : app.status?.phase === "degraded" ? { text: "Deployed, but not healthy", dot: "bg-destructive" }
    : { text: "Live", dot: "bg-success" }

  return (
    // The drawer is not modal, so the canvas beside it stays usable. While a select or popover opened
    // from it is showing, Radix turns the drawer's pointer events off, and the canvas nodes behind it
    // set their own, so clicks on the drawer would reach them. The style keeps the drawer solid.
    <Sheet open modal={false} onOpenChange={(v) => !v && onClose()}>
      <SheetContent showCloseButton={false}
        className="flex flex-col gap-0 overflow-hidden data-[side=right]:w-full data-[side=right]:max-w-none data-[side=right]:sm:max-w-none data-[side=right]:md:w-[60vw] data-[side=right]:md:min-w-[36rem]"
        style={{ pointerEvents: "auto" }} onInteractOutside={(e) => e.preventDefault()}>
        <Tabs value={currentTab} onValueChange={setTab} className="min-h-0 flex-1 gap-0">
          <div className="px-6 pt-16 sm:px-8">{/* Room for the floating Apply bar */}
            <SheetHeader className="flex-row items-center gap-4 p-0">
              <AppMark app={{ image: app.spec.image, fromRepo: app.fromRepo, tech: app.tech }} outline={app.deployedRevision === null}
                className="size-11 rounded-xl [&>svg]:size-5" />
              <div className="grid min-w-0 gap-1">
                <SheetTitle className="truncate text-2xl leading-tight">{app.name}</SheetTitle>
                <SheetDescription className="flex items-center gap-2 text-xs">
                  <span className={cn("size-2 rounded-full", state.dot)} />{state.text}
                  {template && (
                    <>
                      <span aria-hidden>·</span>
                      <Link to={`/templates/${template.templateId}`} className="hover:text-foreground flex items-center gap-1 underline-offset-2 hover:underline">
                        <LayoutTemplate className="size-3.5" /> From {template.templateName} v{template.version}
                      </Link>
                      {newerVersion(template) > 0 && onUpgrade && (
                        <button type="button" onClick={() => onUpgrade(template.id)}
                          className={cn("rounded border px-1.5 py-px text-[10px] font-medium", template.latestImportance === "urgent" ? "border-destructive/50 text-destructive" : "border-primary/50 text-primary")}>
                          v{newerVersion(template)} available
                        </button>
                      )}
                    </>
                  )}
                </SheetDescription>
              </div>
              <SheetClose asChild>
                <Button variant="ghost" size="icon" className="ml-auto self-start" aria-label="Close"><X /></Button>
              </SheetClose>
            </SheetHeader>
            <TabsList variant="line" className="-mb-px mt-6 w-full group-data-horizontal/tabs:h-auto justify-start gap-6 overflow-x-auto p-0">
              {([
                ["deploys", "Deployments", true],
                ["variables", "Variables", true],
                ["vulnerabilities", <span key="vulnerabilities" className="flex items-center gap-1.5">Vulnerabilities{app.security && <SecurityFlag scan={app.security} />}</span>, true],
                ["advisory", <span key="advisory" className="flex items-center gap-1.5">Advisory{advisory.data?.apps[0] && <AdvisoryFlag advice={advisory.data.apps[0].advice} />}</span>, true],
                // Only the app's request metrics; logs, traces and alerts are in the Observability view.
                ["observability", "Metrics", !!observability && canLogs],
                ["settings", "Settings", true],
              ] as [string, ReactNode, boolean][]).filter(([, , show]) => show).map(([value, label]) => (
                <TabsTrigger key={value as string} value={value as string}
                  className="flex-none rounded-none border-0 px-0 pt-0 pb-3 text-sm group-data-horizontal/tabs:after:bottom-0">
                  {label}
                </TabsTrigger>
              ))}
            </TabsList>
          </div>
          <div className="min-h-0 flex-1 overflow-y-auto border-t px-6 py-6 sm:px-8">
            <GateNotice base={base} app={app} onViewFindings={() => setTab("vulnerabilities")} />
            {app.deployError && (
              <Alert variant="destructive" className="mb-6"><AlertDescription className="break-words">{app.deployError}</AlertDescription></Alert>
            )}
            {app.status?.message && (
              <Alert variant="destructive" className="mb-6"><AlertDescription>{app.status.message}</AlertDescription></Alert>
            )}
            <TabsContent value="deploys">
              <DeploysTab base={base} app={app} canDeploy={can(me, "app:deploy", projectId, env?.name)} onChanged={onChanged}
                canLogs={canLogs} onViewLogs={(filter) => { setLogsFilter(filter ?? "all"); setLogsOpen(true) }} onViewRoutes={() => { setTab("settings"); setSettingsFocus({ id: "networking", nonce: Date.now() }) }}
                onViewBuilds={app.fromRepo ? () => setBuildsOpen(true) : undefined} />
            </TabsContent>
            <TabsContent value="vulnerabilities" className="grid min-w-0 grid-cols-1 gap-8">
              <BaseImageNotice base={base} app={app} canDeploy={can(me, "app:deploy", projectId, env?.name)} onChanged={onChanged} />
              <VulnerabilitiesTab base={base} fromRepo={!!app.fromRepo} canScan={can(me, "app:deploy", projectId, env?.name)}
                canSecure={can(me, "environment:security", projectId, env?.name)} />
            </TabsContent>
            <TabsContent value="observability">{observability}</TabsContent>
            <TabsContent value="advisory"><AppAdvisory envBase={`/projects/${projectId}/environments/${env.id}`} appId={app.id} /></TabsContent>
            <TabsContent value="variables"><VariablesTab base={base} spec={app.spec} systemVariables={app.systemVariables ?? []} appName={app.name} canWrite={canWrite} canSecrets={canSecrets} references={references} onChanged={onChanged} /></TabsContent>
            <TabsContent value="settings">
              <SettingsTab spec={spec} setSpec={setSpec} canWrite={canWrite} source={app.source} focus={settingsFocus} revealPolicies={policyFocus?.nonce}
                networkPolicies={<NetworkPolicies embedded base={base} spec={app.spec} appName={app.name} apps={appNames} onChanged={onChanged}
                  canEdit={canWrite} focus={policyFocus} />}
                routes={<RoutesTab spec={spec} setSpec={setSpec} env={env} app={app} canWrite={canWrite} />}
                internal={<InternalEndpoint app={app} />}
                availability={<AvailabilitySettings spec={spec} setSpec={setSpec} canWrite={canWrite} status={app.status} deployed={app.deployedRevision !== null} />}
                deployment={<DeployStrategySettings spec={spec} setSpec={setSpec} canWrite={canWrite} base={base} savedWorkload={app.spec.deploy?.workload} savedStartOrder={app.spec.deploy?.startOrder} />}
                repoSettings={app.source && <RepoSettings key={JSON.stringify(app.source)} base={base} repo={app.source} canEdit={canWrite} onSaved={onChanged} />}
                autoDeploy={!app.fromRepo && <AutoDeploySettings key={app.id} base={base} status={app.autoDeploy} canWrite={canWrite} canDeploy={can(me, "app:deploy", projectId, env?.name)} onSaved={onChanged} />}
                baseUpdates={(app.spec.imageBuilder === "buildpacks" || app.source?.builder === "buildpacks") && !env.pullRequest && <BaseUpdateSettings key={app.id} base={base} canWrite={canWrite} fromRepo={app.source?.builder === "buildpacks"} />}
                danger={can(me, "app:delete", projectId, env?.name) && (
                  <div className="border-destructive/30 flex items-center justify-between gap-4 rounded-lg border p-4">
                    <div className="grid gap-1">
                      <span className="text-sm font-medium">Delete app</span>
                      <span className="text-muted-foreground text-xs">It stops running and is removed. You can restore it for 7 days.</span>
                    </div>
                    <Button variant="destructive" size="sm" onClick={() => setDeleteOpen(true)}><Trash2 />Delete</Button>
                    <DeleteAppDialog app={app} envBase={`/projects/${projectId}/environments/${env.id}`} open={deleteOpen} onOpenChange={setDeleteOpen}
                      onDeleted={() => { onClose(); onChanged(); void queryClient.invalidateQueries({ queryKey: ["deleted-apps", env.id] }) }}
                      onRestored={() => { onChanged(); void queryClient.invalidateQueries({ queryKey: ["deleted-apps", env.id] }) }} />
                  </div>
                )} />
            </TabsContent>
          </div>
        </Tabs>
        {canWrite && editsSpec && (
          <div className="bg-background flex items-center gap-2 border-t px-6 py-3 text-xs sm:px-8" aria-live="polite">
            {status.state === "saving" ? <><Spinner className="text-muted-foreground size-3.5" aria-hidden="true" /><span className="text-muted-foreground">Saving…</span></>
              : status.state === "error" ? <><CircleX className="text-destructive size-3.5 shrink-0" /><span className="text-destructive">Not saved: {status.message}</span></>
              : status.state === "pending" ? <span className="text-muted-foreground">Saving…</span>
              : <><Check className="text-muted-foreground size-3.5" /><span className="text-muted-foreground">Changes save automatically. Apply them with the other changes from the canvas.</span></>}
          </div>
        )}
        {app.fromRepo && (
          <BuildsDrawer open={buildsOpen} onOpenChange={setBuildsOpen} app={app}>
            <BuildsTab base={base} canBuild={can(me, "app:deploy", projectId, env?.name)} deployed={app.deployedRevision !== null} />
          </BuildsDrawer>
        )}
        {canLogs && <LogsDrawer open={logsOpen} onOpenChange={setLogsOpen} base={base} app={app} filter={logsFilter} />}
      </SheetContent>
    </Sheet>
  )
}

const holdStep: Record<NonNullable<GateCheck["scan"]>, string> = {
  queued: "Waiting for the cluster to scan the image",
  scanning: "The cluster is listing the image's packages",
  pending: "Checking the packages against the vulnerability database",
  matching: "Checking the packages against the vulnerability database",
}

// GateNotice shows what the security gate said about this app's last deploy: it checks a new
// image before it ships, holding the deploy while the image is scanned and refusing one with
// findings it blocks. It follows the image until the gate lets it through or the app ships.
function GateNotice({ base, app, onViewFindings }: { base: string; app: App; onViewFindings: () => void }) {
  const notice = useGateNotice(app.id)
  const shipped = app.deployedRevision === app.latestRevision
  const check = useQuery({
    queryKey: ["gate-check", base, app.latestRevision],
    enabled: !!notice && !shipped,
    queryFn: () => api.get<GateCheck>(`${base}/security/gate`),
    refetchInterval: (q) => (q.state.data?.state === "waiting" || !q.state.data ? 4000 : false),
  })
  const held = !!notice
  // Until the first check is back, the deploy's own answer stands in for it.
  const state = check.data?.state ?? (notice?.reason === "scanning" ? "waiting" : "blocked")
  const message = check.data?.message ?? notice?.message
  // Deployed since, or nothing left for the gate to check: the notice has done its job.
  useEffect(() => {
    if (held && (shipped || state === "off" || state === "unchanged")) clearGateNotice(app.id)
  }, [held, shipped, state, app.id])
  if (!held || shipped || state === "off" || state === "unchanged") return null
  const dismiss = (
    <Button variant="ghost" size="icon" className="-my-1 -mr-2 ml-auto size-6 shrink-0" aria-label="Dismiss" onClick={() => clearGateNotice(app.id)}><X /></Button>
  )
  if (state === "blocked") {
    return (
      <Alert variant="destructive" className="mb-6">
        <AlertDescription className="flex items-start gap-2 break-words"><ShieldX className="mt-0.5 size-4 shrink-0" /><span className="grid gap-1"><span className="font-medium">The security gate blocks this image</span><span>{message}</span><button type="button" className="justify-self-start font-medium underline underline-offset-2" onClick={onViewFindings}>View the findings</button></span>{dismiss}</AlertDescription>
      </Alert>
    )
  }
  if (state === "passed") {
    return (
      <Alert className="mb-6 border-success/40" role="status">
        <AlertDescription className="text-foreground flex items-start gap-2">
          <ShieldCheck className="mt-0.5 size-4 shrink-0 text-success" />
          <span>The new image passed the security scan. Deploy again to ship these changes.</span>{dismiss}
        </AlertDescription>
      </Alert>
    )
  }
  return (
    <Alert className="mb-6 border-primary/40" role="status" aria-live="polite">
      <AlertDescription className="text-foreground flex items-start gap-2">
        <Spinner className="mt-0.5 size-4 shrink-0 text-primary" aria-hidden="true" />
        <span className="grid gap-1">
          <span className="font-medium">Scanning the new image before it can deploy</span>
          <span className="text-muted-foreground text-xs">
            {holdStep[check.data?.scan ?? "queued"]}… This environment's security gate checks new images before they ship.
            Deploy again once the scan finishes, usually within a few minutes.
          </span>
        </span>
      </AlertDescription>
    </Alert>
  )
}

// BuildsDrawer opens over the app's drawer, like the logs: the app's builds, each with
// its log. Closing it leaves the app's drawer where it was.
function BuildsDrawer({ open, onOpenChange, app, children }: { open: boolean; onOpenChange: (v: boolean) => void; app: App; children: ReactNode }) {
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent showCloseButton={false}
        className="flex flex-col gap-0 overflow-hidden data-[side=right]:w-full data-[side=right]:max-w-none data-[side=right]:sm:max-w-none data-[side=right]:md:w-[80vw] data-[side=right]:md:min-w-160">
        <div className="px-6 pt-16 pb-4 sm:px-8">{/* Room for the floating Apply bar */}
          <SheetHeader className="flex-row items-center gap-4 p-0">
            <span className="bg-muted flex size-11 shrink-0 items-center justify-center rounded-xl border"><Hammer className="size-5" /></span>
            <div className="grid min-w-0 gap-1">
              <SheetTitle className="truncate text-2xl leading-tight">Builds</SheetTitle>
              <SheetDescription className="truncate text-xs">{app.name}</SheetDescription>
            </div>
            <SheetClose asChild>
              <Button variant="ghost" size="icon" className="ml-auto self-start" aria-label="Close builds"><X /></Button>
            </SheetClose>
          </SheetHeader>
        </div>
        <div className="min-h-0 flex-1 overflow-y-auto border-t px-6 py-6 sm:px-8">{children}</div>
      </SheetContent>
    </Sheet>
  )
}

// LogsDrawer opens over the app's drawer, wider, so logs get room to read. Closing it
// (the X, Escape or a click on the dimmed area) leaves the app's drawer where it was.
function LogsDrawer({ open, onOpenChange, base, app, filter }: { open: boolean; onOpenChange: (v: boolean) => void; base: string; app: App; filter: string }) {
  // A blue/green app runs instances in both slots; the logs cover them all.
  const instances = [...(app.status?.instances ?? []), ...(app.rollout?.other?.instances ?? [])]
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent showCloseButton={false}
        className="flex flex-col gap-0 overflow-hidden data-[side=right]:w-full data-[side=right]:max-w-none data-[side=right]:sm:max-w-none data-[side=right]:md:w-[80vw] data-[side=right]:md:min-w-160">
        <div className="px-6 pt-16 pb-4 sm:px-8">{/* Room for the floating Apply bar */}
          <SheetHeader className="flex-row items-center gap-4 p-0">
            <span className="flex size-11 shrink-0 items-center justify-center dark rounded-xl border border-border bg-ctp-crust text-foreground">
              <ScrollText className="size-5" />
            </span>
            <div className="grid min-w-0 gap-1">
              <SheetTitle className="truncate text-2xl leading-tight">Logs</SheetTitle>
              <SheetDescription className="truncate text-xs">
                {app.name} · {instances.length || app.status?.desired || 0} {(instances.length || app.status?.desired) === 1 ? "instance" : "instances"}
              </SheetDescription>
            </div>
            <SheetClose asChild>
              <Button variant="ghost" size="icon" className="ml-auto self-start" aria-label="Close logs"><X /></Button>
            </SheetClose>
          </SheetHeader>
        </div>
        <div className="flex min-h-0 flex-1 flex-col border-t px-6 py-4 sm:px-8">
          <LogsTab key={filter} base={base} instances={instances} initial={filter} appName={app.name} slots={logSlots(app)} />
        </div>
      </SheetContent>
    </Sheet>
  )
}
