import { useQuery } from "@tanstack/react-query"
import { ArrowDownToLine, ArrowUpFromLine, Plus, Trash2 } from "lucide-react"
import { useEffect, useId, useRef, useState, type ReactNode } from "react"

import { Section, useAutosave, useDraft } from "@/components/settings-section"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue, SelectGroup } from "@/components/ui/select"
import { Combobox } from "@/components/ui/combobox"
import {
  api, type AppSpec, type LabelSelector, type NetworkDestination, type NetworkSpec, type Peer,
  type PeerKind, type PolicyPort, type PolicyRule,
} from "@/lib/api"
import { cn } from "@/lib/utils"

const emptyNetwork: NetworkSpec = { ingress: [], egressRestricted: true, egress: [] }

const peerKinds: { value: PeerKind; label: string }[] = [
  { value: "workload", label: "App in this environment" },
  { value: "destination", label: "Named destination" },
]

const ALL_APPS = "*"

// --- Text forms for ports and selectors, so people can type what they'd write in YAML ---

// formatPorts writes ports as "8080, 9000-9100, 53/UDP". TCP is the default.
// Ports without a /PROTOCOL suffix use the line's protocol, which defaults to TCP.
export function formatPorts(ports: PolicyPort[], protocol: PolicyPort["protocol"] = "TCP"): string {
  return ports.map((p) => `${p.port}${p.endPort && p.endPort > p.port ? `-${p.endPort}` : ""}${p.protocol !== protocol ? `/${p.protocol}` : ""}`).join(", ")
}

export function parsePorts(text: string, protocol: PolicyPort["protocol"] = "TCP"): PolicyPort[] | string {
  const out: PolicyPort[] = []
  for (const part of text.split(",").map((p) => p.trim()).filter(Boolean)) {
    const m = /^(\d+)(?:\s*-\s*(\d+))?(?:\s*\/\s*(tcp|udp|sctp))?$/i.exec(part)
    if (!m) return `"${part}" isn't a port. Use 8080, 9000-9100, or 53/UDP`
    const port = Number(m[1]), end = m[2] ? Number(m[2]) : undefined
    if (port < 1 || port > 65535 || (end !== undefined && (end < port || end > 65535))) return `"${part}" is out of range`
    out.push({ protocol: (m[3]?.toUpperCase() ?? protocol) as PolicyPort["protocol"], port, ...(end && end > port ? { endPort: end } : {}) })
  }
  return out
}

// formatSelector writes a selector the way kubectl -l reads it: "tier=web, env in (a,b), !legacy".
export function formatSelector(s: LabelSelector | undefined): string {
  if (!s) return ""
  const parts = Object.entries(s.matchLabels ?? {}).map(([k, v]) => `${k}=${v}`)
  for (const e of s.matchExpressions ?? []) {
    if (e.operator === "Exists") parts.push(e.key)
    else if (e.operator === "DoesNotExist") parts.push(`!${e.key}`)
    else parts.push(`${e.key} ${e.operator === "In" ? "in" : "notin"} (${(e.values ?? []).join(",")})`)
  }
  return parts.join(", ")
}

// ParsedInput keeps what's typed and only passes it on when it parses. Problems are
// reported up, so the section can't be saved with text that would be lost.
function ParsedInput<T>({ value, format, parse, onChange, onProblem, ...props }: {
  value: T; format: (v: T) => string; parse: (t: string) => T | string; onChange: (v: T) => void
  onProblem: (id: string, problem: string | null) => void
} & Omit<React.ComponentProps<typeof Input>, "value" | "onChange">) {
  const id = useId()
  const [text, setText] = useState(() => format(value))
  const [problem, setProblem] = useState<string | null>(null)
  // Follow outside changes, such as a reset, unless they're what this input just sent.
  const formatted = format(value)
  useEffect(() => {
    const parsed = parse(text)
    if (typeof parsed === "string" || format(parsed) !== formatted) { setText(formatted); setProblem(null); onProblem(id, null) }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [formatted])
  useEffect(() => () => onProblem(id, null), [id, onProblem])

  const update = (next: string) => {
    setText(next)
    const parsed = parse(next)
    if (typeof parsed === "string") { setProblem(parsed); onProblem(id, parsed) } else { setProblem(null); onProblem(id, null); onChange(parsed) }
  }
  return (
    <div className="relative grid min-w-0 flex-1 gap-1">
      <Input {...props} value={text} aria-invalid={!!problem} autoComplete="off" onChange={(e) => update(e.target.value)} />
      {problem && <span className="text-destructive text-xs">{problem}</span>}
    </div>
  )
}

// PolicyFocus points at the rules behind a canvas link or node, so the drawer can scroll
// to them and highlight them.
export type FocusTarget =
  | { kind: "app"; name: string; envId?: string }
  | { kind: "namespace"; name: string }
  | { kind: "destination"; id: string }
  | { kind: "selector"; label: string }
  | { kind: "cidr"; cidr: string }
export type PolicyFocus = { direction: "ingress" | "egress"; target: FocusTarget; nonce: number } // nonce: Date.now() when asked

// focusFresh is how long a request to scroll somewhere holds, in ms.
const focusFresh = 3000

function selectorMatches(sel: LabelSelector, labels: Record<string, string>): boolean {
  for (const [k, v] of Object.entries(sel.matchLabels ?? {})) if (labels[k] !== v) return false
  for (const e of sel.matchExpressions ?? []) {
    const has = e.key in labels, inValues = (e.values ?? []).includes(labels[e.key])
    if (e.operator === "In" && !(has && inValues)) return false
    if (e.operator === "NotIn" && has && inValues) return false
    if (e.operator === "Exists" && !has) return false
    if (e.operator === "DoesNotExist" && has) return false
  }
  return true
}

function peerMatchesFocus(p: Peer, t: FocusTarget): boolean {
  switch (t.kind) {
    case "app": return (p.kind === "app" && p.app === t.name) || (p.kind === "workload" && p.environment === t.envId && (p.app === t.name || p.app === "*"))
    case "destination": return p.kind === "destination" && p.destination === t.id
    case "cidr": return p.kind === "cidr" && p.cidr === t.cidr
    case "namespace": return p.kind === "selector" && !!p.namespaceSelector && selectorMatches(p.namespaceSelector, { "kubernetes.io/metadata.name": t.name })
    case "selector": {
      if (p.kind !== "selector" || !p.namespaceSelector) return false
      const text = formatSelector(p.namespaceSelector)
      return t.label === (text ? `namespaces ${text}` : "all namespaces")
    }
  }
}

interface Ctx {
  focus?: PolicyFocus
  envId: string // This environment
  self: string // This app
  apps: string[]
  destinations: NetworkDestination[]
  onProblem: (id: string, problem: string | null) => void
}

// WorkloadPicker names an app in this environment, or all of them. The backend turns that
// into pod selectors, so nobody types labels for aduana's own apps. Older rules that name
// an app by name alone show here too, and become workload rules when changed.
function WorkloadPicker({ peer, onChange, ctx, ports }: { peer: Peer; onChange: (p: Peer) => void; ctx: Ctx; ports: ReactNode }) {
  const app = peer.app
  return (
    <div className="grid grid-cols-[1fr_15rem] items-start gap-2">
      <Combobox value={app ?? ""} onValueChange={(a) => onChange({ kind: "workload", environment: ctx.envId, app: a, ports: peer.ports })}
        aria-label="App" placeholder="App" searchPlaceholder="Search apps" emptyText="No app matches." className="w-full min-w-0"
        options={[
          { value: ALL_APPS, label: "All apps" },
          ...ctx.apps.map((a) => ({ value: a, label: a })),
          ...(app && app !== ALL_APPS && !ctx.apps.includes(app) ? [{ value: app, label: `${app} (deleted)` }] : []),
        ]} />
      {ports}
    </div>
  )
}

// elsewhere tells whether a peer names another environment, which older rules could.
const elsewhere = (p: Peer, envId: string) => p.kind === "workload" && !!p.environment && p.environment !== envId

const protocols: PolicyPort["protocol"][] = ["TCP", "UDP", "SCTP"]

// PortsField takes ports as text with a protocol beside them, TCP unless chosen otherwise.
// Changing the protocol moves every port typed without its own /PROTOCOL to it.
function PortsField({ ports, onChange, onProblem }: {
  ports: PolicyPort[]; onChange: (p: PolicyPort[]) => void; onProblem: (id: string, problem: string | null) => void
}) {
  const [protocol, setProtocol] = useState<PolicyPort["protocol"]>(() => ports[0]?.protocol ?? "TCP")
  return (
    <div className="flex min-w-0 gap-1">
      <ParsedInput aria-label="Ports" className="font-mono text-xs" placeholder="All ports"
        title="One port, several, or a range: 8080, 9000-9100. Add /UDP to one port to override the protocol."
        value={ports} format={(p) => formatPorts(p, protocol)} parse={(t) => parsePorts(t, protocol)} onProblem={onProblem}
        onChange={onChange} />
      <Select value={protocol} onValueChange={(v) => {
        const next = v as PolicyPort["protocol"]
        onChange(ports.map((p) => (p.protocol === protocol ? { ...p, protocol: next } : p)))
        setProtocol(next)
      }}>
        <SelectTrigger aria-label="Protocol" className="w-20 shrink-0 font-mono text-xs"><SelectValue /></SelectTrigger>
        <SelectContent><SelectGroup>{protocols.map((p) => <SelectItem key={p} value={p} className="font-mono text-xs">{p}</SelectItem>)}</SelectGroup></SelectContent>
      </Select>
    </div>
  )
}

function PeerEditor({ peer, onChange, onRemove, ctx }: { peer: Peer; onChange: (p: Peer) => void; onRemove: () => void; ctx: Ctx }) {
  const workload = peer.kind === "workload" || peer.kind === "app"
  const ports = <PortsField ports={peer.ports ?? []} onChange={(p) => onChange({ ...peer, ports: p })} onProblem={ctx.onProblem} />
  // Apps in other environments, from older settings. Rules stay inside the environment now.
  if (elsewhere(peer, ctx.envId)) {
    return (
      <div className="border-destructive/40 flex items-center gap-2 rounded-md border bg-muted/30 p-3 text-xs">
        <span className="min-w-0 flex-1">
          <span className="font-mono">{peer.app === ALL_APPS ? "All apps" : peer.app} in another environment</span>
          <span className="text-destructive block">Rules can't name apps in other environments or projects any more, and this one lets nothing through. Remove it, and call the app through its external endpoint instead.</span>
        </span>
        <Button variant="ghost" size="icon" className="size-8 shrink-0" aria-label="Remove peer" onClick={onRemove}><Trash2 /></Button>
      </div>
    )
  }
  // Label selectors from older settings. Rules name apps and destinations now.
  if (peer.kind === "selector") {
    const ns = peer.namespaceSelector ? formatSelector(peer.namespaceSelector) || "all namespaces" : "this environment"
    return (
      <div className="border-destructive/40 flex items-center gap-2 rounded-md border bg-muted/30 p-3 text-xs">
        <span className="min-w-0 flex-1">
          <span className="font-mono">{ns}{peer.podSelector ? `, pods ${formatSelector(peer.podSelector) || "all"}` : ""}</span>
          <span className="text-destructive block">Label selectors can't be set on apps any more. Remove it, and name an app in this environment or pick a named destination.</span>
        </span>
        <Button variant="ghost" size="icon" className="size-8 shrink-0" aria-label="Remove label selector" onClick={onRemove}><Trash2 /></Button>
      </div>
    )
  }
  // IP blocks from older settings. Apps can't set them any more; addresses come from named destinations.
  if (peer.kind === "cidr") {
    return (
      <div className="border-destructive/40 flex items-center gap-2 rounded-md border bg-muted/30 p-3 text-xs">
        <span className="min-w-0 flex-1">
          <span className="font-mono">{peer.cidr}{peer.except?.length ? ` except ${peer.except.join(", ")}` : ""}</span>
          <span className="text-destructive block">IP blocks can't be set on apps any more. Remove it and pick a named destination, or ask an admin to add one.</span>
        </span>
        <Button variant="ghost" size="icon" className="size-8 shrink-0" aria-label="Remove IP block" onClick={onRemove}><Trash2 /></Button>
      </div>
    )
  }
  return (
    <div className="grid gap-2 rounded-md border bg-muted/30 p-3">
      <div className="flex items-center gap-2">
        <Select value={peer.kind === "app" ? "workload" : peer.kind} onValueChange={(kind) => onChange({
          kind: kind as PeerKind, ports: peer.ports,
          ...(kind === "workload" ? { environment: ctx.envId } : {}),
        })}>
          <SelectTrigger aria-label="Kind" className="w-64"><SelectValue /></SelectTrigger>
          <SelectContent><SelectGroup>{peerKinds.map((k) => <SelectItem key={k.value} value={k.value}>{k.label}</SelectItem>)}</SelectGroup></SelectContent>
        </Select>
        {workload && <span className="flex-1" />}
        {peer.kind === "destination" && (
          <Combobox value={peer.destination ?? ""} onValueChange={(destination) => onChange({ ...peer, destination })}
            aria-label="Destination" placeholder="Choose a destination" searchPlaceholder="Search destinations" emptyText="No destination matches." className="min-w-0 flex-1"
            options={ctx.destinations.map((d) => ({
              value: d.id, text: `${d.name} ${d.cidrs.join(" ")}`, display: d.name,
              label: <>{d.name} <span className="text-muted-foreground font-mono text-xs">{d.cidrs.join(", ")}</span></>,
            }))} />
        )}
        {!workload && <div className="w-60 shrink-0">{ports}</div>}
        <Button variant="ghost" size="icon" className="size-8 shrink-0" aria-label="Remove peer" onClick={onRemove}><Trash2 /></Button>
      </div>
      {workload && <WorkloadPicker peer={peer} onChange={onChange} ctx={ctx} ports={ports} />}
    </div>
  )
}

function RuleEditor({ rule, index, direction, onChange, onRemove, ctx }: {
  rule: PolicyRule; index: number; direction: "ingress" | "egress"; onChange: (r: PolicyRule) => void; onRemove: () => void; ctx: Ctx
}) {
  const word = direction === "ingress" ? "From" : "To"
  return (
    <div className="grid gap-3 border-b px-4 py-3 last:border-b-0">
      <div className="flex items-center justify-between">
        <span className="text-sm font-medium">Rule {index + 1}</span>
        <Button variant="ghost" size="sm" onClick={onRemove}><Trash2 />Remove rule</Button>
      </div>
      <div className="grid gap-2">
        <div className="text-muted-foreground flex justify-between text-xs">
          <span>{word} any of</span>
          <span className="mr-12 w-60">Ports and protocol, e.g. 8080, 9000-9100</span>
        </div>
        {rule.peers.map((p, i) => {
          const focused = ctx.focus?.direction === direction && peerMatchesFocus(p, ctx.focus.target)
          return (
            <div key={i} data-policy-focus={focused ? ctx.focus!.nonce : undefined}
              className={cn("rounded-md transition-shadow duration-700", focused && "ring-2 ring-primary ring-offset-2 ring-offset-background")}>
              <PeerEditor peer={p} ctx={ctx}
                onChange={(np) => onChange({ ...rule, peers: rule.peers.map((x, j) => (j === i ? np : x)) })}
                onRemove={() => onChange({ ...rule, peers: rule.peers.filter((_, j) => j !== i) })} />
            </div>
          )
        })}
        <Button variant="outline" size="sm" className="justify-self-start"
          onClick={() => onChange({ ...rule, peers: [...rule.peers, { kind: "workload", environment: ctx.envId, ports: [] }] })}><Plus />Add {word.toLowerCase()}</Button>
      </div>
    </div>
  )
}

function RuleList({ rules, direction, onChange, ctx }: { rules: PolicyRule[]; direction: "ingress" | "egress"; onChange: (r: PolicyRule[]) => void; ctx: Ctx }) {
  return (
    <>
      {rules.map((r, i) => (
        <RuleEditor key={i} rule={r} index={i} direction={direction} ctx={ctx}
          onChange={(nr) => onChange(rules.map((x, j) => (j === i ? nr : x)))}
          onRemove={() => onChange(rules.filter((_, j) => j !== i))} />
      ))}
      <div className="px-4 py-3">
        <Button variant="outline" size="sm" onClick={() => onChange([...rules, { peers: [{ kind: "workload", environment: ctx.envId, ports: [] }] }])}>
          <Plus />Add {direction} rule
        </Button>
      </div>
    </>
  )
}

// incompleteRule names what still needs filling in, so half-made rules aren't sent.
function incompleteRule(n: NetworkSpec, envId: string): string | null {
  for (const [dir, rules] of [["ingress", n.ingress], ["egress", n.egress]] as const) {
    for (const [i, r] of rules.entries()) {
      if (r.peers.length === 0) return `${dir} rule ${i + 1} needs a source or destination`
      for (const p of r.peers) {
        if (p.kind === "app" && !p.app) return `choose an app in ${dir} rule ${i + 1}`
        if (elsewhere(p, envId)) return `remove the app in another environment from ${dir} rule ${i + 1}`
        if (p.kind === "workload" && !p.app) return `choose an app in ${dir} rule ${i + 1}`
        if (p.kind === "destination" && !p.destination) return `choose a destination in ${dir} rule ${i + 1}`
        if (p.kind === "selector") return `replace the label selector in ${dir} rule ${i + 1} with an app or a named destination`
        if (p.kind === "cidr") return `replace the IP block in ${dir} rule ${i + 1} with a named destination`
      }
    }
  }
  return null
}

// NetworkPolicies edits an app's ingress and egress rules. They decide which apps are
// linked on the canvas.
// embedded leaves out the section's own heading, for a place that already has one.
export function NetworkPolicies({ base, spec, appName, apps, canEdit, onChanged, focus, embedded }: {
  base: string; spec: AppSpec; appName: string; apps: string[]; canEdit: boolean; onChanged: () => void; focus?: PolicyFocus; embedded?: boolean
}) {
  // Scroll to what a canvas click pointed at, highlight it for a moment, and fall back to
  // the whole section when no rule matches, such as traffic only the other side allows.
  const box = useRef<HTMLDivElement>(null)
  const [shown, setShown] = useState<PolicyFocus | undefined>(undefined)
  const [flashSection, setFlashSection] = useState(false)
  useEffect(() => {
    // A click asks for this once. The section mounts again each time Settings opens, so an
    // older focus is ignored rather than scrolled to again.
    if (!focus || Date.now() - focus.nonce > focusFresh) return
    setShown(focus)
    const t1 = requestAnimationFrame(() => {
      const hit = box.current?.querySelector(`[data-policy-focus="${focus.nonce}"]`)
      ;(hit ?? box.current)?.scrollIntoView({ behavior: "smooth", block: "center" })
      setFlashSection(!hit)
    })
    const t2 = setTimeout(() => { setShown(undefined); setFlashSection(false) }, 2500)
    return () => { cancelAnimationFrame(t1); clearTimeout(t2) }
  }, [focus])
  const saved: NetworkSpec = { ...emptyNetwork, ...spec.network }
  const { draft: n, setDraft, dirty } = useDraft(saved)
  const destinations = useQuery({
    queryKey: ["network-destinations"],
    queryFn: () => api.get<{ destinations: NetworkDestination[] }>("/network-destinations").then((r) => r.destinations),
    staleTime: 60_000,
  })
  const [problems, setProblems] = useState<Record<string, string>>({})
  const onProblem = useState(() => (id: string, problem: string | null) => setProblems((cur) => {
    if ((cur[id] ?? null) === problem) return cur
    const next = { ...cur }
    if (problem) next[id] = problem
    else delete next[id]
    return next
  }))[0]
  const envBase = base.replace(/\/apps\/[^/]+$/, "")
  const envId = envBase.split("/").pop() ?? ""
  const ctx: Ctx = { focus: shown, envId, self: appName, apps: apps.filter((a) => a !== appName), destinations: destinations.data ?? [], onProblem }
  const defaults = (destinations.data ?? []).filter((d) => d.defaultEgress)
  const incomplete = incompleteRule(n, envId)
  const problem = Object.values(problems)[0] ?? incomplete
  const status = useAutosave(base + "/network", n, dirty && canEdit, problem, onChanged)

  return (
    <div ref={box} className={cn("rounded-lg transition-shadow duration-700", flashSection && "ring-2 ring-primary ring-offset-4 ring-offset-background")}>
    <Section title="Network policies" hideTitle={embedded} canEdit={canEdit} permission="Edit app network policies"
      description="Apps are linked on the canvas when these rules let traffic through. Rules only reach apps in this environment: apps in other environments or projects call this one through its external endpoints, which always reach it."
      status={status}>
      <div className="flex items-center gap-2 border-b px-4 py-3">
        <ArrowDownToLine className="text-muted-foreground size-4" />
        <div className="grid gap-0.5">
          <span className="text-sm font-medium">Ingress</span>
          <span className="text-muted-foreground text-xs">
            {n.ingress.length ? "Only these sources can reach the app." : "No other app in this environment can reach it. Add a rule to let traffic in."}
          </span>
        </div>
      </div>
      <RuleList rules={n.ingress} direction="ingress" ctx={ctx} onChange={(ingress) => setDraft({ ...n, ingress })} />
      <div className="flex items-center gap-2 border-y px-4 py-3">
        <ArrowUpFromLine className="text-muted-foreground size-4" />
        <div className="grid gap-0.5">
          <span className="text-sm font-medium">Egress</span>
          <span className="text-muted-foreground text-xs">
            {n.egress.length || defaults.length ? "Only DNS and these destinations can be reached." : "Only DNS can be reached. Add a rule to let the app call out."}
          </span>
        </div>
      </div>
      {defaults.length > 0 && (
        <div className="text-muted-foreground border-b px-4 py-2 text-xs">
          Always allowed by your platform team, on every deploy:{" "}
          {defaults.map((d, i) => <span key={d.id}>{i > 0 && ", "}<span className="text-foreground font-mono">{d.name}</span></span>)}
        </div>
      )}
      <RuleList rules={n.egress} direction="egress" ctx={ctx} onChange={(egress) => setDraft({ ...n, egress, egressRestricted: true })} />
    </Section>
    </div>
  )
}
