import { useQuery } from "@tanstack/react-query"
import { ArrowDownToLine, ArrowUpFromLine, Check, CircleX, LoaderCircle, Plus, Trash2 } from "lucide-react"
import { useEffect, useId, useRef, useState, type ReactNode } from "react"

import { Section, useDraft } from "@/components/security-tab"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Switch } from "@/components/ui/switch"
import {
  api, type AppSpec, type LabelExpression, type LabelSelector, type NetworkDestination, type NetworkSpec, type Peer,
  type PeerKind, type PolicyPort, type PolicyRule,
} from "@/lib/api"

const emptyNetwork: NetworkSpec = { ingress: [], egressRestricted: false, egress: [] }

const peerKinds: { value: PeerKind; label: string }[] = [
  { value: "app", label: "App in this environment" },
  { value: "destination", label: "Named destination" },
  { value: "cidr", label: "IP block (CIDR)" },
  { value: "selector", label: "Label selector" },
]

// --- Text forms for ports and selectors, so people can type what they'd write in YAML ---

// formatPorts writes ports as "8080, 9000-9100, 53/UDP". TCP is the default.
export function formatPorts(ports: PolicyPort[]): string {
  return ports.map((p) => `${p.port}${p.endPort && p.endPort > p.port ? `-${p.endPort}` : ""}${p.protocol !== "TCP" ? `/${p.protocol}` : ""}`).join(", ")
}

export function parsePorts(text: string): PolicyPort[] | string {
  const out: PolicyPort[] = []
  for (const part of text.split(",").map((p) => p.trim()).filter(Boolean)) {
    const m = /^(\d+)(?:\s*-\s*(\d+))?(?:\s*\/\s*(tcp|udp|sctp))?$/i.exec(part)
    if (!m) return `"${part}" isn't a port. Use 8080, 9000-9100, or 53/UDP`
    const port = Number(m[1]), end = m[2] ? Number(m[2]) : undefined
    if (port < 1 || port > 65535 || (end !== undefined && (end < port || end > 65535))) return `"${part}" is out of range`
    out.push({ protocol: (m[3]?.toUpperCase() ?? "TCP") as PolicyPort["protocol"], port, ...(end && end > port ? { endPort: end } : {}) })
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
  return (
    <div className="grid min-w-0 flex-1 gap-1">
      <Input {...props} value={text} aria-invalid={!!problem} onChange={(e) => {
        setText(e.target.value)
        const parsed = parse(e.target.value)
        if (typeof parsed === "string") { setProblem(parsed); onProblem(id, parsed) } else { setProblem(null); onProblem(id, null); onChange(parsed) }
      }} />
      {problem && <span className="text-destructive text-xs">{problem}</span>}
    </div>
  )
}

const parseList = (t: string) => t.split(",").map((x) => x.trim()).filter(Boolean)
const formatList = (l: string[] | undefined) => (l ?? []).join(", ")

type NamespaceScope = "same" | "all" | "match"

function scopeOf(p: Peer): NamespaceScope {
  if (!p.namespaceSelector) return "same"
  return formatSelector(p.namespaceSelector) === "" ? "all" : "match"
}

interface Ctx {
  apps: string[]
  destinations: NetworkDestination[]
  onProblem: (id: string, problem: string | null) => void
}

function PeerEditor({ peer, onChange, onRemove, ctx }: { peer: Peer; onChange: (p: Peer) => void; onRemove: () => void; ctx: Ctx }) {
  const scope = scopeOf(peer)
  return (
    <div className="grid gap-2 rounded-md border bg-muted/30 p-3">
      <div className="flex items-center gap-2">
        <Select value={peer.kind} onValueChange={(kind) => onChange({ kind: kind as PeerKind, ports: peer.ports, ...(kind === "selector" ? { podSelector: {} } : {}) })}>
          <SelectTrigger aria-label="Kind" className="w-52"><SelectValue /></SelectTrigger>
          <SelectContent>{peerKinds.map((k) => <SelectItem key={k.value} value={k.value}>{k.label}</SelectItem>)}</SelectContent>
        </Select>
        {peer.kind === "app" && (
          <Select value={peer.app ?? ""} onValueChange={(app) => onChange({ ...peer, app })}>
            <SelectTrigger aria-label="App" className="min-w-0 flex-1"><SelectValue placeholder="Choose an app" /></SelectTrigger>
            <SelectContent>
              {ctx.apps.map((a) => <SelectItem key={a} value={a}>{a}</SelectItem>)}
              {peer.app && !ctx.apps.includes(peer.app) && <SelectItem value={peer.app}>{peer.app} (deleted)</SelectItem>}
            </SelectContent>
          </Select>
        )}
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
        {peer.kind === "cidr" && (
          <Input aria-label="CIDR" className="min-w-0 flex-1 font-mono text-xs" placeholder="10.0.0.0/8" value={peer.cidr ?? ""}
            onChange={(e) => onChange({ ...peer, cidr: e.target.value })} />
        )}
        {peer.kind === "selector" && <span className="flex-1" />}
        <div className="w-44 shrink-0">
          <ParsedInput aria-label="Ports" className="font-mono text-xs" placeholder="All ports"
            title="One port, several, or a range: 8080, 9000-9100, 53/UDP"
            value={peer.ports ?? []} format={formatPorts} parse={parsePorts} onProblem={ctx.onProblem}
            onChange={(ports) => onChange({ ...peer, ports })} />
        </div>
        <Button variant="ghost" size="icon" className="size-8 shrink-0" aria-label="Remove peer" onClick={onRemove}><Trash2 /></Button>
      </div>
      {peer.kind === "cidr" && (
        <label className="flex items-center gap-2 text-xs">
          <span className="text-muted-foreground w-16 shrink-0">Except</span>
          <ParsedInput aria-label="Except" className="font-mono text-xs" placeholder="10.1.0.0/16, 10.2.0.0/16 (optional)"
            value={peer.except ?? []} format={formatList} parse={parseList} onProblem={ctx.onProblem}
            onChange={(except) => onChange({ ...peer, except: except.length ? except : undefined })} />
        </label>
      )}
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
                value={peer.namespaceSelector} format={formatSelector} parse={parseSelector} onProblem={ctx.onProblem}
                onChange={(namespaceSelector) => onChange({ ...peer, namespaceSelector })} />
            </label>
          )}
          <label className="flex items-center gap-2 text-xs">
            <span className="text-muted-foreground w-24 shrink-0">Pod labels</span>
            <ParsedInput aria-label="Pod labels" className="font-mono text-xs" placeholder="Empty means every pod. e.g. tier=web, env in (a,b)"
              value={peer.podSelector} format={formatSelector} parse={parseSelector} onProblem={ctx.onProblem}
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
          <span className="mr-12 w-44">Ports, e.g. 8080, 9000-9100, 53/UDP</span>
        </div>
        {rule.peers.map((p, i) => (
          <PeerEditor key={i} peer={p} ctx={ctx}
            onChange={(np) => onChange({ ...rule, peers: rule.peers.map((x, j) => (j === i ? np : x)) })}
            onRemove={() => onChange({ ...rule, peers: rule.peers.filter((_, j) => j !== i) })} />
        ))}
        <Button variant="outline" size="sm" className="justify-self-start"
          onClick={() => onChange({ ...rule, peers: [...rule.peers, { kind: "app", ports: [] }] })}><Plus />Add {word.toLowerCase()}</Button>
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
        <Button variant="outline" size="sm" onClick={() => onChange([...rules, { peers: [{ kind: "app", ports: [] }] }])}>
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
        if (p.kind === "destination" && !p.destination) return `choose a destination in ${dir} rule ${i + 1}`
        if (p.kind === "cidr" && !p.cidr?.trim()) return `enter a CIDR in ${dir} rule ${i + 1}`
      }
    }
  }
  return null
}

// useAutosaveNetwork saves the rules a moment after the last edit, like the other
// settings. They go live with the other changes through Apply. A version the server
// refused isn't sent again until it changes.
function useAutosaveNetwork(path: string, draft: NetworkSpec, dirty: boolean, problem: string | null, onChanged: () => void): ReactNode {
  const key = JSON.stringify(draft)
  const [saving, setSaving] = useState(false)
  const [failure, setFailure] = useState<{ key: string; message: string } | null>(null)
  const latest = useRef({ path, draft, key, onChanged, ready: false })
  latest.current = { path, draft, key, onChanged, ready: dirty && !problem && failure?.key !== key }

  const flush = useRef(async () => {
    const { path: p, draft: d, key: k, onChanged: changed, ready } = latest.current
    if (!ready) return
    setSaving(true)
    try {
      await api.put(p, d)
      setFailure(null)
      changed()
    } catch (e) {
      setFailure({ key: k, message: e instanceof Error ? e.message : String(e) })
    } finally {
      setSaving(false)
    }
  }).current

  useEffect(() => {
    if (!dirty || saving || problem || failure?.key === key) return
    const t = setTimeout(flush, 700)
    return () => clearTimeout(t)
  }, [key, dirty, saving, problem, failure, flush])

  // Save what's left when the panel closes.
  useEffect(() => () => { void flush() }, [flush])

  if (saving) return <span className="text-muted-foreground flex items-center gap-1.5"><LoaderCircle className="size-3.5 animate-spin" />Saving…</span>
  if (dirty && problem) return <span className="text-muted-foreground">Not saved yet: {problem}</span>
  if (failure?.key === key) return <span className="text-destructive flex items-center gap-1.5"><CircleX className="size-3.5 shrink-0" />Not saved: {failure.message}</span>
  if (dirty) return <span className="text-muted-foreground">Saving…</span>
  return <span className="text-muted-foreground flex items-center gap-1.5"><Check className="size-3.5" />Saved. Apply to deploy</span>
}

// NetworkPolicies edits an app's ingress and egress rules. They decide which apps are
// linked on the canvas.
export function NetworkPolicies({ base, spec, appName, apps, canEdit, onChanged }: {
  base: string; spec: AppSpec; appName: string; apps: string[]; canEdit: boolean; onChanged: () => void
}) {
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
  const ctx: Ctx = { apps: apps.filter((a) => a !== appName), destinations: destinations.data ?? [], onProblem }
  const incomplete = incompleteRule(n)
  const problem = Object.values(problems)[0] ?? incomplete
  const status = useAutosaveNetwork(base + "/network", n, dirty && canEdit, problem, onChanged)

  return (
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
      {n.egressRestricted && <RuleList rules={n.egress} direction="egress" ctx={ctx} onChange={(egress) => setDraft({ ...n, egress })} />}
    </Section>
  )
}
