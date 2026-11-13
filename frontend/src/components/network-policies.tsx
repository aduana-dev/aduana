import { useQuery } from "@tanstack/react-query"
import { ArrowDownToLine, ArrowUpFromLine, Plus, Trash2 } from "lucide-react"
import { useEffect, useId, useMemo, useRef, useState, type ReactNode } from "react"

import { Section, useAutosave, useDraft } from "@/components/settings-section"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Switch } from "@/components/ui/switch"
import {
  api, type AppSpec, type LabelExpression, type LabelSelector, type NetworkDestination, type NetworkSpec, type NetworkTarget, type Peer,
  type PeerKind, type PolicyPort, type PolicyRule,
} from "@/lib/api"
import { cn } from "@/lib/utils"

const emptyNetwork: NetworkSpec = { ingress: [], egressRestricted: false, egress: [] }

const peerKinds: { value: PeerKind; label: string }[] = [
  { value: "workload", label: "Project, environment & app" },
  { value: "destination", label: "Named destination" },
  { value: "selector", label: "Label selector (advanced)" },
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

export function parseSelector(text: string): LabelSelector | string {
  const matchLabels: Record<string, string> = {}
  const matchExpressions: LabelExpression[] = []
  // Split on commas outside parentheses.
  const parts: string[] = []
  let depth = 0, cur = ""
  for (const ch of text) {
    if (ch === "(") depth++
    if (ch === ")") depth--
    if (ch === "," && depth === 0) { parts.push(cur); cur = "" } else cur += ch
  }
  parts.push(cur)
  for (const raw of parts.map((p) => p.trim()).filter(Boolean)) {
    let m
    if ((m = /^([\w./-]+)\s+(in|notin)\s*\(([^)]*)\)$/i.exec(raw))) {
      const values = m[3].split(",").map((v) => v.trim()).filter(Boolean)
      if (!values.length) return `"${raw}" needs at least one value`
      matchExpressions.push({ key: m[1], operator: m[2].toLowerCase() === "in" ? "In" : "NotIn", values })
    } else if ((m = /^([\w./-]+)\s*!=\s*([\w.-]*)$/.exec(raw))) {
      matchExpressions.push({ key: m[1], operator: "NotIn", values: [m[2]] })
    } else if ((m = /^([\w./-]+)\s*==?\s*([\w.-]*)$/.exec(raw))) {
      matchLabels[m[1]] = m[2]
    } else if ((m = /^!([\w./-]+)$/.exec(raw))) {
      matchExpressions.push({ key: m[1], operator: "DoesNotExist" })
    } else if ((m = /^([\w./-]+)$/.exec(raw))) {
      matchExpressions.push({ key: m[1], operator: "Exists" })
    } else {
      return `"${raw}" isn't a selector. Use key=value, key in (a,b), key, or !key`
    }
  }
  const out: LabelSelector = {}
  if (Object.keys(matchLabels).length) out.matchLabels = matchLabels
  if (matchExpressions.length) out.matchExpressions = matchExpressions
  return out
}

// Catalog maps each label key to the values in use for it.
export type Catalog = Map<string, string[]>

type Suggestion = { label: string; insert: string; hint?: string; done: boolean }

// suggestSelector looks at the selector term being typed before the caret and offers
// label keys, then values for the chosen key.
export function suggestSelector(text: string, caret: number, catalog: Catalog): { start: number; end: number; items: Suggestion[] } | null {
  const before = text.slice(0, caret)
  // The term starts after the last comma outside parentheses.
  let depth = 0, start = 0
  for (let i = 0; i < before.length; i++) {
    if (before[i] === "(") depth++
    else if (before[i] === ")") depth = Math.max(0, depth - 1)
    else if (before[i] === "," && depth === 0) start = i + 1
  }
  while (before[start] === " ") start++
  let end = caret
  while (end < text.length && text[end] !== "," && text[end] !== ")") end++
  const term = before.slice(start)
  const rank = (options: string[], typed: string) => {
    const t = typed.toLowerCase()
    return options
      .map((o) => [o.toLowerCase().startsWith(t) ? 0 : o.toLowerCase().includes(t) ? 1 : -1, o] as const)
      .filter(([score]) => score >= 0)
      .sort((x, y) => x[0] - y[0] || x[1].localeCompare(y[1]))
      .slice(0, 8)
      .map(([, o]) => o)
  }
  let m
  // key in (a, b, partial  or  key notin (partial
  if ((m = /^([\w./-]+)\s+(in|notin)\s*\(([^)]*)$/i.exec(term))) {
    const parts = m[3].split(",")
    const typed = parts[parts.length - 1].trim()
    const chosen = new Set(parts.slice(0, -1).map((p) => p.trim()))
    const valueStart = start + term.length - parts[parts.length - 1].length
    const items = rank((catalog.get(m[1]) ?? []).filter((v) => !chosen.has(v)), typed)
      .map((v) => ({ label: v, insert: v, done: false }))
    return items.length ? { start: valueStart, end: caret, items } : null
  }
  // key=partial  or  key!=partial
  if ((m = /^([\w./-]+)\s*(!=|==|=)\s*([\w.-]*)$/.exec(term))) {
    const items = rank(catalog.get(m[1]) ?? [], m[3]).map((v) => ({ label: v, insert: `${m![1]}${m![2]}${v}`, done: true }))
    return items.length ? { start, end, items } : null
  }
  // A key, possibly negated with !
  if ((m = /^(!?)([\w./-]*)$/.exec(term))) {
    const items = rank([...catalog.keys()], m[2]).map((k) => ({
      label: m![1] + k, insert: m![1] ? `!${k}` : `${k}=`, done: !!m![1],
      hint: `${catalog.get(k)?.length ?? 0} values`,
    }))
    return items.length ? { start, end, items } : null
  }
  return null
}

// ParsedInput keeps what's typed and only passes it on when it parses. Problems are
// reported up, so the section can't be saved with text that would be lost. With a
// catalog, it suggests label keys and values as a selector is typed: arrow keys move,
// Enter or Tab picks, Escape closes.
function ParsedInput<T>({ value, format, parse, onChange, onProblem, catalog, ...props }: {
  value: T; format: (v: T) => string; parse: (t: string) => T | string; onChange: (v: T) => void
  onProblem: (id: string, problem: string | null) => void; catalog?: Catalog
} & Omit<React.ComponentProps<typeof Input>, "value" | "onChange">) {
  const id = useId()
  const box = useRef<HTMLInputElement>(null)
  const [text, setText] = useState(() => format(value))
  const [problem, setProblem] = useState<string | null>(null)
  const [caret, setCaret] = useState<number | null>(null) // Null while not focused
  const [active, setActive] = useState(0)
  const [dismissed, setDismissed] = useState<string | null>(null)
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
  const suggestions = catalog && caret !== null && dismissed !== `${text}@${caret}` ? suggestSelector(text, caret, catalog) : null
  const items = suggestions?.items ?? []
  const pick = (item: Suggestion) => {
    if (!suggestions) return
    const next = text.slice(0, suggestions.start) + item.insert + text.slice(suggestions.end)
    const pos = suggestions.start + item.insert.length
    update(next)
    setActive(0)
    setCaret(pos)
    if (item.done) setDismissed(`${next}@${pos}`)
    requestAnimationFrame(() => { box.current?.focus(); box.current?.setSelectionRange(pos, pos) })
  }
  const track = (e: React.SyntheticEvent<HTMLInputElement>) => setCaret(e.currentTarget.selectionStart ?? e.currentTarget.value.length)

  return (
    <div className="relative grid min-w-0 flex-1 gap-1">
      <Input {...props} ref={box} value={text} aria-invalid={!!problem} autoComplete="off"
        role={catalog ? "combobox" : undefined} aria-expanded={catalog ? items.length > 0 : undefined}
        onChange={(e) => { update(e.target.value); setActive(0); track(e) }}
        onSelect={track} onFocus={track} onBlur={() => setCaret(null)}
        onKeyDown={(e) => {
          if (!items.length) return
          if (e.key === "ArrowDown") { e.preventDefault(); setActive((a) => (a + 1) % items.length) }
          else if (e.key === "ArrowUp") { e.preventDefault(); setActive((a) => (a - 1 + items.length) % items.length) }
          else if (e.key === "Enter" || e.key === "Tab") { e.preventDefault(); pick(items[Math.min(active, items.length - 1)]) }
          else if (e.key === "Escape") { e.preventDefault(); setDismissed(`${text}@${caret}`) }
        }} />
      {items.length > 0 && (
        <div role="listbox" className="bg-popover text-popover-foreground absolute inset-x-0 top-full z-50 mt-1 max-h-56 overflow-y-auto rounded-md border p-1 shadow-md">
          {items.map((item, i) => (
            <button key={item.label} type="button" role="option" aria-selected={i === active}
              className={cn("flex w-full items-center justify-between gap-3 rounded-sm px-2 py-1 text-left font-mono text-xs", i === active && "bg-accent text-accent-foreground")}
              onMouseDown={(e) => { e.preventDefault(); pick(item) }} onMouseEnter={() => setActive(i)}>
              <span className="truncate">{item.label}</span>
              {item.hint && <span className="text-muted-foreground shrink-0 font-sans">{item.hint}</span>}
            </button>
          ))}
        </div>
      )}
      {problem && <span className="text-destructive text-xs">{problem}</span>}
    </div>
  )
}

// PolicyFocus points at the rules behind a canvas link or node, so the drawer can scroll
// to them and highlight them.
export type FocusTarget =
  | { kind: "app"; name: string; envId?: string }
  | { kind: "workload"; envId: string }
  | { kind: "namespace"; name: string }
  | { kind: "destination"; id: string }
  | { kind: "selector"; label: string }
  | { kind: "cidr"; cidr: string }
export type PolicyFocus = { direction: "ingress" | "egress"; target: FocusTarget; nonce: number }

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
    case "workload": return p.kind === "workload" && p.environment === t.envId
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

type NamespaceScope = "same" | "all" | "match"

function scopeOf(p: Peer): NamespaceScope {
  if (!p.namespaceSelector) return "same"
  return formatSelector(p.namespaceSelector) === "" ? "all" : "match"
}

interface Ctx {
  focus?: PolicyFocus
  envId: string // This environment
  self: string // This app
  targets: NetworkTarget[]
  apps: string[]
  namespaceLabels: Catalog
  podLabels: Catalog
  destinations: NetworkDestination[]
  onProblem: (id: string, problem: string | null) => void
}

// WorkloadPicker names traffic by project, environment and app. The backend turns that
// into the namespace and pod selectors, so nobody types labels for aduana's own apps.
// Older rules that name an app in this environment show here too, and become workload
// rules when changed.
function WorkloadPicker({ peer, onChange, ctx, ports }: { peer: Peer; onChange: (p: Peer) => void; ctx: Ctx; ports: ReactNode }) {
  const envId = peer.kind === "app" ? ctx.envId : peer.environment ?? ""
  const app = peer.kind === "app" ? peer.app : peer.app
  const target = ctx.targets.find((t) => t.environmentId === envId)
  const projects = [...new Map(ctx.targets.map((t) => [t.projectId, t.projectName])).entries()]
  const projectId = target?.projectId ?? ""
  const envs = ctx.targets.filter((t) => t.projectId === projectId)
  const apps = (target?.apps ?? []).filter((a) => !(envId === ctx.envId && a === ctx.self))
  const set = (environment: string, appName: string | undefined) =>
    onChange({ kind: "workload", environment, app: appName, ports: peer.ports })
  return (
    <div className="grid grid-cols-[1fr_1fr_1fr_15rem] items-start gap-2">
      <Select value={projectId} onValueChange={(pid) => {
        const first = ctx.targets.find((t) => t.projectId === pid)
        if (first) set(first.environmentId, undefined)
      }}>
        <SelectTrigger aria-label="Project" className="w-full min-w-0"><SelectValue placeholder="Project" /></SelectTrigger>
        <SelectContent>{projects.map(([id, name]) => <SelectItem key={id} value={id}>{name}</SelectItem>)}</SelectContent>
      </Select>
      <Select value={envId} onValueChange={(e) => set(e, undefined)}>
        <SelectTrigger aria-label="Environment" className="w-full min-w-0"><SelectValue placeholder="Environment" /></SelectTrigger>
        <SelectContent>
          {envs.map((t) => <SelectItem key={t.environmentId} value={t.environmentId}>{t.environmentName}{t.environmentId === ctx.envId ? " (this one)" : ""}</SelectItem>)}
          {!target && envId && <SelectItem value={envId}>Unknown or deleted</SelectItem>}
        </SelectContent>
      </Select>
      <Select value={app ?? ""} onValueChange={(a) => set(envId, a)}>
        <SelectTrigger aria-label="App" className="w-full min-w-0"><SelectValue placeholder="App" /></SelectTrigger>
        <SelectContent>
          <SelectItem value={ALL_APPS}>All apps</SelectItem>
          {apps.map((a) => <SelectItem key={a} value={a}>{a}</SelectItem>)}
          {app && app !== ALL_APPS && !apps.includes(app) && <SelectItem value={app}>{app} (deleted)</SelectItem>}
        </SelectContent>
      </Select>
      {ports}
    </div>
  )
}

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
        <SelectContent>{protocols.map((p) => <SelectItem key={p} value={p} className="font-mono text-xs">{p}</SelectItem>)}</SelectContent>
      </Select>
    </div>
  )
}

function PeerEditor({ peer, onChange, onRemove, ctx }: { peer: Peer; onChange: (p: Peer) => void; onRemove: () => void; ctx: Ctx }) {
  const scope = scopeOf(peer)
  const workload = peer.kind === "workload" || peer.kind === "app"
  const ports = <PortsField ports={peer.ports ?? []} onChange={(p) => onChange({ ...peer, ports: p })} onProblem={ctx.onProblem} />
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
          ...(kind === "selector" ? { podSelector: {} } : kind === "workload" ? { environment: ctx.envId } : {}),
        })}>
          <SelectTrigger aria-label="Kind" className="w-64"><SelectValue /></SelectTrigger>
          <SelectContent>{peerKinds.map((k) => <SelectItem key={k.value} value={k.value}>{k.label}</SelectItem>)}</SelectContent>
        </Select>
        {workload && <span className="flex-1" />}
        {peer.kind === "destination" && (
          <Select value={peer.destination ?? ""} onValueChange={(destination) => onChange({ ...peer, destination })}>
            <SelectTrigger aria-label="Destination" className="min-w-0 flex-1"><SelectValue placeholder="Choose a destination" /></SelectTrigger>
            <SelectContent>
              {ctx.destinations.map((d) => (
                <SelectItem key={d.id} value={d.id}>{d.name} <span className="text-muted-foreground font-mono text-xs">{d.cidrs.join(", ")}</span></SelectItem>
              ))}
            </SelectContent>
          </Select>
        )}
        {peer.kind === "selector" && <span className="flex-1" />}
        {!workload && <div className="w-60 shrink-0">{ports}</div>}
        <Button variant="ghost" size="icon" className="size-8 shrink-0" aria-label="Remove peer" onClick={onRemove}><Trash2 /></Button>
      </div>
      {workload && <WorkloadPicker peer={peer} onChange={onChange} ctx={ctx} ports={ports} />}
      {peer.kind === "selector" && (
        <>
          <label className="flex items-center gap-2 text-xs">
            <span className="text-muted-foreground w-24 shrink-0">Namespaces</span>
            <Select value={scope} onValueChange={(v) => onChange({
              ...peer,
              namespaceSelector: v === "same" ? undefined : v === "all" ? {} : { matchLabels: { "kubernetes.io/metadata.name": "" } },
              podSelector: peer.podSelector ?? {},
            })}>
              <SelectTrigger aria-label="Namespaces" className="w-52"><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectItem value="same">This environment</SelectItem>
                <SelectItem value="all">All namespaces</SelectItem>
                <SelectItem value="match">Namespaces with labels</SelectItem>
              </SelectContent>
            </Select>
          </label>
          {scope === "match" && (
            <label className="flex items-center gap-2 text-xs">
              <span className="text-muted-foreground w-24 shrink-0">Namespace labels</span>
              <ParsedInput aria-label="Namespace labels" className="font-mono text-xs" placeholder="kubernetes.io/metadata.name=monitoring"
                value={peer.namespaceSelector} format={formatSelector} parse={parseSelector} onProblem={ctx.onProblem} catalog={ctx.namespaceLabels}
                onChange={(namespaceSelector) => onChange({ ...peer, namespaceSelector })} />
            </label>
          )}
          <label className="flex items-center gap-2 text-xs">
            <span className="text-muted-foreground w-24 shrink-0">Pod labels</span>
            <ParsedInput aria-label="Pod labels" className="font-mono text-xs" placeholder="Empty means every pod. e.g. tier=web, env in (a,b)"
              value={peer.podSelector} format={formatSelector} parse={parseSelector} onProblem={ctx.onProblem} catalog={ctx.podLabels}
              onChange={(podSelector) => onChange({ ...peer, podSelector })} />
          </label>
        </>
      )}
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
              className={cn("rounded-md transition-shadow duration-700", focused && "ring-2 ring-violet-500 ring-offset-2 ring-offset-background")}>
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
function incompleteRule(n: NetworkSpec): string | null {
  for (const [dir, rules] of [["ingress", n.ingress], ["egress", n.egress]] as const) {
    for (const [i, r] of rules.entries()) {
      if (r.peers.length === 0) return `${dir} rule ${i + 1} needs a source or destination`
      for (const p of r.peers) {
        if (p.kind === "app" && !p.app) return `choose an app in ${dir} rule ${i + 1}`
        if (p.kind === "workload" && (!p.environment || !p.app)) return `choose an environment and an app in ${dir} rule ${i + 1}`
        if (p.kind === "destination" && !p.destination) return `choose a destination in ${dir} rule ${i + 1}`
        if (p.kind === "cidr") return `replace the IP block in ${dir} rule ${i + 1} with a named destination`
      }
    }
  }
  return null
}

// NetworkPolicies edits an app's ingress and egress rules. They decide which apps are
// linked on the canvas.
export function NetworkPolicies({ base, spec, appName, apps, canEdit, onChanged, focus }: {
  base: string; spec: AppSpec; appName: string; apps: string[]; canEdit: boolean; onChanged: () => void; focus?: PolicyFocus
}) {
  // Scroll to what a canvas click pointed at, highlight it for a moment, and fall back to
  // the whole section when no rule matches, such as traffic only the other side allows.
  const box = useRef<HTMLDivElement>(null)
  const [shown, setShown] = useState<PolicyFocus | undefined>(undefined)
  const [flashSection, setFlashSection] = useState(false)
  useEffect(() => {
    if (!focus) return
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
  const targets = useQuery({
    queryKey: ["network-targets", envBase],
    queryFn: () => api.get<{ targets: NetworkTarget[] }>(`${envBase}/network-targets`).then((r) => r.targets),
    staleTime: 30_000,
  })
  const labels = useQuery({
    queryKey: ["label-suggestions", envBase],
    queryFn: () => api.get<{ namespaces: { name: string; labels: Record<string, string> }[]; podLabels: { key: string; values: string[] }[] }>(`${envBase}/label-suggestions`),
    staleTime: 60_000,
  })
  const catalogs = useMemo(() => {
    const ns: Catalog = new Map()
    for (const n of labels.data?.namespaces ?? []) {
      for (const [k, v] of Object.entries({ "kubernetes.io/metadata.name": n.name, ...n.labels })) ns.set(k, [...new Set([...(ns.get(k) ?? []), v])].sort())
    }
    return { ns, pods: new Map((labels.data?.podLabels ?? []).map((l) => [l.key, l.values])) as Catalog }
  }, [labels.data])
  const ctx: Ctx = { focus: shown, envId, self: appName, targets: targets.data ?? [], apps: apps.filter((a) => a !== appName), namespaceLabels: catalogs.ns, podLabels: catalogs.pods, destinations: destinations.data ?? [], onProblem }
  const defaults = (destinations.data ?? []).filter((d) => d.defaultEgress)
  const incomplete = incompleteRule(n)
  const problem = Object.values(problems)[0] ?? incomplete
  const status = useAutosave(base + "/network", n, dirty && canEdit, problem, onChanged)

  return (
    <div ref={box} className={cn("rounded-lg transition-shadow duration-700", flashSection && "ring-2 ring-violet-500 ring-offset-4 ring-offset-background")}>
    <Section title="Network policies" canEdit={canEdit} permission="Edit app network policies"
      description="Apps are linked on the canvas when these rules let traffic through. Public routes always reach the app."
      status={status}>
      <div className="flex items-center gap-2 border-b px-4 py-3">
        <ArrowDownToLine className="text-muted-foreground size-4" />
        <div className="grid gap-0.5">
          <span className="text-sm font-medium">Ingress</span>
          <span className="text-muted-foreground text-xs">
            {n.ingress.length ? "Only these sources can reach the app." : "Nothing in the cluster can reach the app. Add a rule to let traffic in."}
          </span>
        </div>
      </div>
      <RuleList rules={n.ingress} direction="ingress" ctx={ctx} onChange={(ingress) => setDraft({ ...n, ingress })} />
      <div className="flex items-center justify-between gap-4 border-y px-4 py-3">
        <div className="flex items-center gap-2">
          <ArrowUpFromLine className="text-muted-foreground size-4" />
          <div className="grid gap-0.5">
            <span className="text-sm font-medium">Egress</span>
            <span className="text-muted-foreground text-xs">
              {n.egressRestricted ? "Only DNS and these destinations can be reached." : "The app can reach anything. Restrict it to list what it may call."}
            </span>
          </div>
        </div>
        <Switch checked={n.egressRestricted} aria-label="Restrict outbound traffic"
          onCheckedChange={(v) => setDraft({ ...n, egressRestricted: v, egress: v ? n.egress : [] })} />
      </div>
      {n.egressRestricted && defaults.length > 0 && (
        <div className="text-muted-foreground border-b px-4 py-2 text-xs">
          Always allowed by your platform team, on every deploy:{" "}
          {defaults.map((d, i) => <span key={d.id}>{i > 0 && ", "}<span className="text-foreground font-mono">{d.name}</span></span>)}
        </div>
      )}
      {n.egressRestricted && <RuleList rules={n.egress} direction="egress" ctx={ctx} onChange={(egress) => setDraft({ ...n, egress })} />}
    </Section>
    </div>
  )
}
