import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { toast } from "@yusufceng1z/ding-react"
import { BellOff, BellRing, Check, Pencil, Plus, RotateCcw, Trash2 } from "lucide-react"
import { useEffect, useRef, useState, type ReactNode } from "react"

import { ConfirmDialog } from "@/components/name-dialog"
import { Badge } from "@/components/ui/badge"
import { ErrorNotice } from "@/components/page"
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia } from "@/components/ui/empty"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue, SelectGroup } from "@/components/ui/select"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import {
  alertKinds, api, type Alert, type AlertFlag as Flag, type AlertKind, type AlertMeasure, type AlertRule, type AlertRules, type Alerts,
  type BuiltinAlertKind, isResourceAlert, type CustomAlertRule, type CustomAlertRuleInput, type ObservabilityRed, type OffRange,
} from "@/lib/api"
import { cn, timeAgo } from "@/lib/utils"

export const alertTitle: Record<AlertKind, string> = {
  errors: "Errors", duration: "Slow requests", traffic: "Traffic stopped", storage: "Storage full", memory: "Memory high", cpu: "CPU high", custom: "Custom rule",
}

export const measureLabel: Record<AlertMeasure, string> = { rate: "Requests a minute", error_rate: "Error rate", p50: "p50 duration", p95: "p95 duration", p99: "p99 duration" }
const measureUnit: Record<AlertMeasure, string> = { rate: "/min", error_rate: "%", p50: "ms", p95: "ms", p99: "ms" }

// What an alert says about itself, as the API returns it in its several shapes.
type Seen = {
  kind: AlertKind; value: number; threshold: number; windowMinutes?: number
  name?: string; ruleName?: string; measure?: AlertMeasure | ""; comparison?: string
}

// alertName is a built-in alert's kind, or a custom rule's name.
export function alertName(a: Pick<Seen, "kind" | "name" | "ruleName">) {
  return a.kind === "custom" ? a.name || a.ruleName || alertTitle.custom : alertTitle[a.kind]
}

function measured(m: AlertMeasure, v: number) {
  if (m === "rate") return `${v >= 10 ? Math.round(v) : v.toFixed(1)} a minute`
  if (m === "error_rate") return pct(v)
  return ms(v)
}

function ms(v: number) {
  return v >= 1000 ? `${(v / 1000).toFixed(v >= 10_000 ? 0 : 1)} s` : `${Math.round(v)} ms`
}

function pct(v: number) {
  return `${v >= 10 ? v.toFixed(0) : v.toFixed(1)}%`
}

// alertReading says in words what an alert saw.
export function alertReading({ kind, value, threshold, windowMinutes, measure, comparison }: Seen) {
  const over = windowMinutes ? ` over ${windowMinutes} min` : ""
  switch (kind) {
    case "custom": {
      if (!measure) return ""
      return `${measureLabel[measure]} ${measured(measure, value)}${over} (alerts ${comparison} ${measured(measure, threshold)})`
    }
    case "errors": return `${pct(value)} of requests failed${over} (alerts above ${pct(threshold)})`
    case "duration": return `p95 of ${ms(value)}${over} (alerts above ${ms(threshold)})`
    case "traffic": return `No requests${windowMinutes ? ` for ${windowMinutes} min` : ""}, after ${value >= 10 ? Math.round(value) : value.toFixed(1)} a minute`
    case "storage": return `A volume is ${pct(value)} full (alerts above ${pct(threshold)})`
    case "memory": return `Memory at ${pct(value)} of the limits${windowMinutes ? ` for ${windowMinutes} min` : ""} (alerts above ${pct(threshold)})`
    case "cpu": return `CPU at ${pct(value)} of the requests${windowMinutes ? ` for ${windowMinutes} min` : ""} (alerts above ${pct(threshold)})`
  }
}

// AlertFlag marks an app card that has open alerts. Acknowledging one closes it, so
// every alert here still needs someone.
export function AlertFlag({ alerts, className }: { alerts: Flag[]; className?: string }) {
  if (alerts.length === 0) return null
  const label = alerts.map((a) => `${alertName(a)}: ${alertReading(a)}`).join("\n")
  return (
    <span className={cn("flex shrink-0 items-center gap-1 rounded border px-1.5 py-px text-[10px] font-medium",
      "border-destructive/30 bg-destructive/10 text-destructive", className)}
      title={label} aria-label={`Open alerts. ${label}`}>
      <BellRing className="size-3" />{alerts.length}
    </span>
  )
}

// useAlertToasts announces alerts that open while the environment is on screen. Those
// already open when it's first shown are on the cards, so they aren't announced.
export function useAlertToasts(envId: string | undefined, apps: { id: string; name: string; alerts?: Flag[] }[] | undefined) {
  const seen = useRef<{ env: string; ids: Set<string> } | null>(null)
  useEffect(() => {
    if (!envId || !apps) return
    const open = apps.flatMap((a) => (a.alerts ?? []).map((f) => ({ app: a.name, f })))
    const before = seen.current
    if (before?.env === envId) {
      for (const { app, f } of open) {
        if (!before.ids.has(f.id)) toast.error(`${app}: ${alertName(f)}`, { description: alertReading(f) })
      }
    }
    seen.current = { env: envId, ids: new Set(open.map((x) => x.f.id)) }
  }, [envId, apps])
}

// ---- Turning alerts off for a while

// when says a time briefly: today's as 14:00, others with their date.
export function when(iso: string) {
  const d = new Date(iso)
  return d.toDateString() === new Date().toDateString()
    ? d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })
    : d.toLocaleString([], { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" })
}

// offSpan says for how long something is off.
export function offSpan(from: string | null, until: string | null) {
  if (!until) return "until someone turns it back on"
  if (from && new Date(from) > new Date()) return `from ${when(from)} to ${when(until)}`
  return `until ${when(until)}`
}

type Switchable = OffRange & { enabled: boolean }

// isOn says whether a rule is judged now: on, and not inside its time off.
export function isOn(r: Switchable, now = new Date()) {
  if (!r.enabled) return false
  return !(r.disabledFrom && r.disabledUntil && new Date(r.disabledFrom) <= now && now < new Date(r.disabledUntil))
}

// offLabel is what a rule's switch says beside it, or nothing while it's simply on.
function offLabel(r: Switchable) {
  if (!r.enabled) return "Off"
  if (!r.disabledUntil) return ""
  return `Off ${offSpan(r.disabledFrom, r.disabledUntil)}`
}

// OffChoice is a time off picked: a range, or null for until someone turns it back on.
export type OffChoice = { from: string; until: string } | null

const offPresets: [string, number][] = [["1 hour", 1], ["8 hours", 8], ["1 day", 24], ["7 days", 24 * 7]]
const maxOffDays = 90

// localInput is a date as a datetime-local input shows it.
function localInput(d: Date) {
  return new Date(d.getTime() - d.getTimezoneOffset() * 60_000).toISOString().slice(0, 16)
}

// DisableForDialog asks how long to turn an alert off: a preset from now, until someone
// turns it back on, or a range of its own, such as a maintenance window tonight.
export function DisableForDialog({ open, onOpenChange, title, description, pending, onPick }: {
  open: boolean; onOpenChange: (open: boolean) => void; title: string; description: string; pending?: boolean; onPick: (off: OffChoice) => void
}) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{description}</DialogDescription>
        </DialogHeader>
        {/* Mounted while open, so each opening starts afresh. */}
        <DisableForm pending={pending} onPick={onPick} />
      </DialogContent>
    </Dialog>
  )
}

function DisableForm({ pending, onPick }: { pending?: boolean; onPick: (off: OffChoice) => void }) {
  const [opened] = useState(() => Date.now())
  const [custom, setCustom] = useState(false)
  const [from, setFrom] = useState(() => localInput(new Date(opened)))
  const [to, setTo] = useState(() => localInput(new Date(opened + 3_600_000)))
  const preset = (hours: number) => {
    const now = new Date()
    onPick({ from: now.toISOString(), until: new Date(now.getTime() + hours * 3_600_000).toISOString() })
  }
  const f = new Date(from)
  const t = new Date(to)
  const problem = !from || !to || Number.isNaN(f.getTime()) || Number.isNaN(t.getTime()) ? "Pick when it starts and ends."
    : t <= f ? "It ends after it starts."
    : t.getTime() <= opened ? "It ends in the future."
    : t.getTime() - opened > maxOffDays * 86_400_000 ? `It ends within ${maxOffDays} days.`
    : ""
  return (
    <div className="grid gap-2">
      <div className="grid grid-cols-2 gap-2">
        {offPresets.map(([label, hours]) => (
          <Button key={label} variant="outline" disabled={pending} onClick={() => preset(hours)}>For {label}</Button>
        ))}
      </div>
      <Button variant="outline" disabled={pending} onClick={() => onPick(null)}>Until I turn it back on</Button>
      <Button variant={custom ? "secondary" : "ghost"} disabled={pending} onClick={() => setCustom(!custom)}>Choose a time range…</Button>
      {custom && (
        <form className="grid gap-3 rounded-lg border p-3" onSubmit={(e) => { e.preventDefault(); if (!problem) onPick({ from: f.toISOString(), until: t.toISOString() }) }}>
          <div className="grid grid-cols-2 gap-2">
            <label className="grid gap-1 text-xs">
              <span className="text-muted-foreground">From</span>
              <Input type="datetime-local" value={from} onChange={(e) => setFrom(e.target.value)} required />
            </label>
            <label className="grid gap-1 text-xs">
              <span className="text-muted-foreground">To</span>
              <Input type="datetime-local" value={to} onChange={(e) => setTo(e.target.value)} required />
            </label>
          </div>
          {problem && <p className="text-muted-foreground text-xs">{problem}</p>}
          <Button type="submit" disabled={pending || !!problem}>{problem ? "Turn off" : `Turn off ${offSpan(f.toISOString(), t.toISOString())}`}</Button>
        </form>
      )}
    </div>
  )
}

// offPatch is what turning a rule off with a choice sets: no end turns it off outright, a
// range keeps it on outside that time.
function offPatch(off: OffChoice): Switchable {
  return off ? { enabled: true, disabledFrom: off.from, disabledUntil: off.until } : { enabled: false, disabledFrom: null, disabledUntil: null }
}

const onPatch: Switchable = { enabled: true, disabledFrom: null, disabledUntil: null }

// OffSwitch is a rule's switch. Turning it off asks for how long; turning it on clears that.
function OffSwitch({ rule, name, disabled, onChange }: { rule: Switchable; name: string; disabled: boolean; onChange: (patch: Switchable) => void }) {
  const [asking, setAsking] = useState(false)
  const label = offLabel(rule)
  return (
    <>
      <Switch checked={isOn(rule)} disabled={disabled} aria-label={`${name} alert on`}
        onCheckedChange={(on) => (on ? onChange(onPatch) : setAsking(true))} />
      {label && <span className="text-muted-foreground shrink-0 text-xs" title={label}>{label}</span>}
      <DisableForDialog open={asking} onOpenChange={setAsking} title={`Turn off ${name}`}
        description="For how long? It turns itself back on when the time ends."
        onPick={(off) => { onChange(offPatch(off)); setAsking(false) }} />
    </>
  )
}

// worst is the worst reading while an alert was open.
function worst(a: Alert) {
  if (a.kind === "errors" || isResourceAlert(a.kind)) return pct(a.peak)
  if (a.kind === "custom") return a.measure ? measured(a.measure, a.peak) : "—"
  return ms(a.peak)
}

function duration(from: string, to: string) {
  const min = Math.max(1, Math.round((new Date(to).getTime() - new Date(from).getTime()) / 60_000))
  return min >= 120 ? `${Math.round(min / 60)} h` : `${min} min`
}

// AlertsSection lists an environment's open alerts, those resolved in the last 7 days,
// and opens the rules.
export function AlertsSection({ base, app, names, canWrite, paused }: {
  base: string; app: string | null; names: Map<string, string>; canWrite: boolean; paused: boolean
}) {
  const queryClient = useQueryClient()
  const alerts = useQuery({
    queryKey: ["alerts", base],
    queryFn: () => api.get<Alerts>(`${base}/alerts`),
    refetchInterval: paused ? false : 30_000,
  })
  const acknowledge = useMutation({
    mutationFn: (id: string) => api.post<Alert>(`${base}/alerts/${id}/acknowledge`),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: ["alerts", base] })
      void queryClient.invalidateQueries({ queryKey: ["apps"] })
    },
    onError: (e) => toast.error((e as Error).message),
  })
  const [disabling, setDisabling] = useState<Alert | null>(null)
  const refresh = () => {
    void queryClient.invalidateQueries({ queryKey: ["alerts", base] })
    void queryClient.invalidateQueries({ queryKey: ["alert-rules", base] })
    void queryClient.invalidateQueries({ queryKey: ["apps"] })
  }
  const disable = useMutation({
    mutationFn: ({ id, off }: { id: string; off: OffChoice }) => api.post(`${base}/alerts/${id}/disable`, off ?? {}),
    onSuccess: (_, { off }) => {
      toast.success(`Turned off for this app ${off ? offSpan(off.from, off.until) : "until someone turns it back on"}.`)
      setDisabling(null)
      refresh()
    },
    onError: (e) => toast.error((e as Error).message),
  })
  const enable = useMutation({
    mutationFn: (id: string) => api.delete(`${base}/alert-silences/${id}`),
    onSuccess: refresh,
    onError: (e) => toast.error((e as Error).message),
  })
  if (alerts.isError) return <ErrorNotice error={alerts.error} />
  if (!alerts.data) return <Skeleton className="h-64" />
  const shown = alerts.data.alerts.filter((a) => !app || a.appId === app)
  const open = shown.filter((a) => !a.resolvedAt)
  const resolved = shown.filter((a) => a.resolvedAt)
  const st = alerts.data.status
  return (
    <div className="grid gap-4">
      <div className="flex flex-wrap items-center gap-2">
        <p className="text-muted-foreground text-sm">
          {!st.observed ? "Storage, memory and CPU alerts are checked each minute. Errors, duration and traffic need the cluster's request metrics, which are off."
            : st.error ? <span className="text-warning">Not checked since {st.checkedAt ? timeAgo(st.checkedAt) : "it was turned on"}: {st.error}.</span>
            : st.checkedAt ? `Every app's errors, duration, traffic, storage, memory and CPU are checked each minute. Last checked ${timeAgo(st.checkedAt)}.`
            : "The first check runs within a minute."}
        </p>
      </div>
      {open.length === 0 ? (
        <Empty className="border px-4 py-6">
          <EmptyHeader>
            <EmptyMedia variant="icon"><Check className="text-success" /></EmptyMedia>
            <EmptyDescription>No open alerts{app ? " for this app" : ""}.</EmptyDescription>
          </EmptyHeader>
        </Empty>
      ) : (
        <div className="grid gap-2">
          {open.map((a) => (
            <div key={a.id} className="border-destructive/40 bg-destructive/5 flex flex-wrap items-center gap-3 rounded-xl border p-3">
              <BellRing className="text-destructive size-4 shrink-0" />
              <div className="grid min-w-0 flex-1 gap-0.5">
                <p className="text-sm font-medium">{names.get(a.appId) ?? "deleted app"} · {alertName(a)}</p>
                <p className="text-muted-foreground text-xs">
                  {alertReading(a)} · opened {timeAgo(a.openedAt)}
                  {a.kind !== "traffic" && a.peak !== a.value && ` · worst ${worst(a)}`}
                </p>
              </div>
              {canWrite && (
                <span className="flex gap-2">
                  <Button size="sm" variant="outline" disabled={acknowledge.isPending} onClick={() => acknowledge.mutate(a.id)}
                    title="Closes it. If the rule still holds at the next check, it opens again.">Acknowledge</Button>
                  <Button size="sm" variant="ghost" disabled={a.kind === "custom" && !a.ruleId} onClick={() => setDisabling(a)}
                    title="Stop this alert for this app for a while"><BellOff /> Turn off…</Button>
                </span>
              )}
            </div>
          ))}
        </div>
      )}
      <DisableForDialog open={!!disabling} onOpenChange={(o) => { if (!o) setDisabling(null) }} pending={disable.isPending}
        title={disabling ? `Turn off ${alertName(disabling)} for ${names.get(disabling.appId) ?? "this app"}` : ""}
        description="The alert closes and doesn't open for this app while it's off. Other apps keep it."
        onPick={(off) => disabling && disable.mutate({ id: disabling.id, off })} />
      <TurnedOff base={base} silences={alerts.data.silences.filter((x) => !app || x.appId === app)} names={names} app={app}
        canWrite={canWrite} enabling={enable.isPending} onEnable={(id) => enable.mutate(id)} onChanged={refresh} />
      <Rules base={base} names={names} canWrite={canWrite} />
      <div className="grid gap-2">
        <p className="text-sm font-medium">Resolved in the last 7 days</p>
        {resolved.length === 0 ? <p className="text-muted-foreground text-sm">None.</p> : (
          <div className="rounded-xl border">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>App</TableHead>
                  <TableHead>Alert</TableHead>
                  <TableHead>Opened</TableHead>
                  <TableHead>Lasted</TableHead>
                  <TableHead>Worst</TableHead>
                  <TableHead>Closed</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {resolved.map((a) => (
                  <TableRow key={a.id}>
                    <TableCell>{names.get(a.appId) ?? "deleted app"}</TableCell>
                    <TableCell>{alertName(a)}</TableCell>
                    <TableCell className="text-muted-foreground" title={new Date(a.openedAt).toLocaleString()}>{timeAgo(a.openedAt)}</TableCell>
                    <TableCell className="tabular-nums">{duration(a.openedAt, a.resolvedAt!)}</TableCell>
                    <TableCell className="tabular-nums">{a.kind === "traffic" ? "—" : worst(a)}</TableCell>
                    <TableCell className="text-muted-foreground text-xs">{a.acknowledgedAt ? `Acknowledged by ${a.acknowledgedLabel || "someone"}` : "By itself"}</TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </div>
        )}
      </div>
    </div>
  )
}

// TurnedOff lists what's off now or soon: alerts turned off for one app, and rules turned
// off for every app they cover, each with a way back on.
function TurnedOff({ base, silences, names, app, canWrite, enabling, onEnable, onChanged }: {
  base: string; silences: Alerts["silences"]; names: Map<string, string>; app: string | null; canWrite: boolean
  enabling: boolean; onEnable: (id: string) => void; onChanged: () => void
}) {
  const rules = useQuery({ queryKey: ["alert-rules", base], queryFn: () => api.get<AlertRules>(`${base}/alert-rules`) })
  const saveBuiltin = useMutation({
    mutationFn: (d: AlertRules) => api.put<AlertRules>(`${base}/alert-rules`, { environment: d.environment, apps: d.apps }),
    onSuccess: onChanged,
    onError: (e) => toast.error((e as Error).message),
  })
  const saveCustom = useMutation({
    mutationFn: (r: CustomAlertRule) => api.put<CustomAlertRule>(`${base}/alert-rules/custom/${r.id}`, { ...input(r), ...onPatch }),
    onSuccess: onChanged,
    onError: (e) => toast.error((e as Error).message),
  })
  const off = (r: Switchable) => !!offLabel(r)
  const d = rules.data
  type Row = { key: string; what: string; span: string; by?: string; turnOn: () => void }
  const rows: Row[] = []
  for (const x of silences) {
    rows.push({ key: x.id, what: `${alertName({ kind: x.kind, ruleName: x.ruleName })} · ${names.get(x.appId) ?? "deleted app"}`,
      span: offSpan(x.disabledFrom, x.disabledUntil), by: x.createdLabel, turnOn: () => onEnable(x.id) })
  }
  if (d) {
    for (const r of d.environment.filter(off)) {
      rows.push({ key: `env/${r.kind}`, what: `${alertTitle[r.kind]} · every app`, span: offLabel(r).replace(/^Off ?/, "") || "until someone turns it back on",
        turnOn: () => saveBuiltin.mutate({ ...d, environment: d.environment.map((x) => (x.kind === r.kind ? { ...x, ...onPatch } : x)) }) })
    }
    for (const r of d.apps.filter((x) => off(x) && (!app || x.appId === app))) {
      rows.push({ key: `app/${r.appId}/${r.kind}`, what: `${alertTitle[r.kind]} · ${names.get(r.appId) ?? "deleted app"}`, span: offLabel(r).replace(/^Off ?/, "") || "until someone turns it back on",
        turnOn: () => saveBuiltin.mutate({ ...d, apps: d.apps.map((x) => (x.appId === r.appId && x.kind === r.kind ? { ...x, ...onPatch } : x)) }) })
    }
    for (const r of d.custom.filter((x) => off(x) && (!app || !x.appId || x.appId === app))) {
      rows.push({ key: `custom/${r.id}`, what: `${r.name} · ${r.appId ? names.get(r.appId) ?? "deleted app" : "each app"}`,
        span: offLabel(r).replace(/^Off ?/, "") || "until someone turns it back on", turnOn: () => saveCustom.mutate(r) })
    }
  }
  if (rows.length === 0) return null
  const busy = enabling || saveBuiltin.isPending || saveCustom.isPending
  return (
    <div className="grid gap-2">
      <p className="text-sm font-medium">Turned off</p>
      <div className="grid gap-2">
        {rows.map((r) => (
          <div key={r.key} className="flex flex-wrap items-center gap-3 rounded-xl border p-3">
            <BellOff className="text-muted-foreground size-4 shrink-0" />
            <div className="grid min-w-0 flex-1 gap-0.5">
              <p className="text-sm font-medium">{r.what}</p>
              <p className="text-muted-foreground text-xs">Off {r.span}{r.by ? ` · by ${r.by}` : ""}</p>
            </div>
            {canWrite && <Button size="sm" variant="outline" disabled={busy} onClick={r.turnOn}>Turn on</Button>}
          </div>
        ))}
      </div>
    </div>
  )
}

// ---- Rules

function NumberField({ label, value, onChange, unit, disabled, step }: {
  label: string; value: number; onChange: (v: number) => void; unit: string; disabled?: boolean; step?: string
}) {
  return (
    <label className="grid gap-1 text-xs">
      <span className="text-muted-foreground">{label}</span>
      <span className="flex items-center gap-1">
        <Input type="number" min={0} step={step ?? "1"} className="h-8 w-24" value={Number.isFinite(value) ? value : ""} disabled={disabled}
          onChange={(e) => onChange(e.target.value === "" ? NaN : Number(e.target.value))} />
        <span className="text-muted-foreground w-6">{unit}</span>
      </span>
    </label>
  )
}

const kindHelp: Record<BuiltinAlertKind, string> = {
  errors: "Requests answered with a 5xx, or failed RPC calls, as a share of all requests.",
  duration: "How long the slowest 5% of requests took.",
  traffic: "The app stops getting requests after steady traffic: requests in at least half the minutes of the hour before.",
  storage: "How full the fullest volume of any instance is, as a share of its size.",
  memory: "Memory the instances use, as a share of their memory limits. Near 100% they risk being killed for running out.",
  cpu: "CPU the instances use, as a share of what they request. Above 100% they use more than requested and may be slowed when the node is busy.",
}

// What each built-in kind measures, as a rule someone writes would.
// Usage alerts measure no requests; their measure only gives the percent unit.
const builtinMeasure: Record<BuiltinAlertKind, AlertMeasure> = { errors: "error_rate", duration: "p95", traffic: "rate", storage: "error_rate", memory: "error_rate", cpu: "error_rate" }

const describeFilter = (r: Pick<CustomAlertRuleInput, "method" | "route" | "status">) =>
  [r.method, r.route, r.status && `status ${r.status}`].filter(Boolean).join(" ") || "all requests"

// RuleDraft is what the rule form edits: a rule someone writes (kind custom), or a
// built-in one, for every app or one app's own.
type RuleDraft = CustomAlertRuleInput & { kind: AlertKind }

// RuleTarget is the rule a form opens on: a new one, a custom one, or a built-in one
// (appId null for every app's).
type RuleTarget = { type: "new" } | { type: "custom"; rule: CustomAlertRule } | { type: "builtin"; kind: BuiltinAlertKind; appId: string | null }

// opensWhen says when a rule opens an alert, in words.
function opensWhen(d: RuleDraft) {
  const over = `over ${d.windowMinutes} min`
  switch (d.kind) {
    case "custom": return `${measureLabel[d.measure]} of ${describeFilter(d)} is ${d.comparison} ${measured(d.measure, d.threshold)} ${over}`
    case "errors": return `Error rate of all requests is above ${pct(d.threshold)} ${over}`
    case "duration": return `p95 duration of all requests is above ${ms(d.threshold)} ${over}`
    case "traffic": return `No requests for ${d.windowMinutes} min after steady traffic`
    case "storage": return `A volume is more than ${pct(d.threshold)} full${d.windowMinutes > 1 ? ` for ${d.windowMinutes} min` : ""}`
    case "memory": return `Memory is above ${pct(d.threshold)} of the limits for ${d.windowMinutes} min`
    case "cpu": return `CPU is above ${pct(d.threshold)} of the requests for ${d.windowMinutes} min`
  }
}

function builtinDraft(r: AlertRule, appId: string | null): RuleDraft {
  return {
    kind: r.kind, appId, name: alertTitle[r.kind], enabled: r.enabled, measure: builtinMeasure[r.kind], comparison: r.kind === "traffic" ? "below" : "above",
    threshold: r.threshold, windowMinutes: r.windowMinutes, minRequests: r.minRequests, route: "", method: "", status: "",
    disabledFrom: r.disabledFrom, disabledUntil: r.disabledUntil,
  }
}

function customDraft(r: CustomAlertRuleInput): RuleDraft {
  return { ...input(r), kind: "custom" }
}

function toAlertRule(d: RuleDraft): AlertRule {
  return { kind: d.kind as BuiltinAlertKind, enabled: d.enabled, threshold: d.kind === "traffic" ? 0 : d.threshold, windowMinutes: d.windowMinutes,
    minRequests: d.minRequests, disabledFrom: d.disabledFrom, disabledUntil: d.disabledUntil }
}

function input(r: CustomAlertRuleInput): CustomAlertRuleInput {
  return { appId: r.appId, name: r.name, enabled: r.enabled, measure: r.measure, comparison: r.comparison, threshold: r.threshold,
    windowMinutes: r.windowMinutes, minRequests: r.minRequests, route: r.route, method: r.method, status: r.status,
    disabledFrom: r.disabledFrom, disabledUntil: r.disabledUntil }
}

const blankRule: RuleDraft = {
  kind: "custom", appId: null, name: "", enabled: true, measure: "p99", comparison: "above", threshold: 1000, windowMinutes: 5, minRequests: 10,
  route: "", method: "", status: "", disabledFrom: null, disabledUntil: null,
}
const everyApp = "every"

// Rules lists every rule of the environment in one table: the three built-in ones every
// app has, any app's own version of them, and the rules people wrote. Each opens the same
// form.
function Rules({ base, names, canWrite }: { base: string; names: Map<string, string>; canWrite: boolean }) {
  const queryClient = useQueryClient()
  const rules = useQuery({ queryKey: ["alert-rules", base], queryFn: () => api.get<AlertRules>(`${base}/alert-rules`) })
  const [editing, setEditing] = useState<RuleTarget | null>(null)
  const refresh = () => {
    void queryClient.invalidateQueries({ queryKey: ["alert-rules", base] })
    void queryClient.invalidateQueries({ queryKey: ["alerts", base] })
    void queryClient.invalidateQueries({ queryKey: ["apps"] })
  }
  const saveBuiltin = useMutation({
    mutationFn: (d: Pick<AlertRules, "environment" | "apps">) => api.put<AlertRules>(`${base}/alert-rules`, { environment: d.environment, apps: d.apps }),
    onSuccess: (r) => { queryClient.setQueryData(["alert-rules", base], r); refresh() },
    onError: (e) => toast.error((e as Error).message),
  })
  const saveCustom = useMutation({
    mutationFn: ({ r, patch }: { r: CustomAlertRule; patch: Switchable }) => api.put<CustomAlertRule>(`${base}/alert-rules/custom/${r.id}`, { ...input(r), ...patch }),
    onSuccess: refresh,
    onError: (e) => toast.error((e as Error).message),
  })
  if (rules.isError) return <ErrorNotice error={rules.error} />
  const d = rules.data
  const busy = !canWrite || saveBuiltin.isPending || saveCustom.isPending
  type Row = { key: string; draft: RuleDraft; builtin: boolean; target: RuleTarget; toggle: (patch: Switchable) => void; reset?: () => void; remove?: ReactNode }
  const rows: Row[] = []
  if (d) {
    for (const r of d.environment) {
      const isDefault = JSON.stringify(toAlertRule(builtinDraft(r, null))) === JSON.stringify(toAlertRule(builtinDraft(d.defaults.find((x) => x.kind === r.kind)!, null)))
      rows.push({
        key: `env/${r.kind}`, draft: builtinDraft(r, null), builtin: true, target: { type: "builtin", kind: r.kind, appId: null },
        toggle: (patch) => saveBuiltin.mutate({ ...d, environment: d.environment.map((x) => (x.kind === r.kind ? { ...x, ...patch } : x)) }),
        reset: isDefault ? undefined : () => saveBuiltin.mutate({ ...d, environment: d.environment.map((x) => (x.kind === r.kind ? d.defaults.find((y) => y.kind === r.kind)! : x)) }),
      })
    }
    for (const r of d.apps) {
      const drop = () => saveBuiltin.mutate({ ...d, apps: d.apps.filter((x) => !(x.appId === r.appId && x.kind === r.kind)) })
      rows.push({
        key: `app/${r.appId}/${r.kind}`, draft: builtinDraft(r, r.appId), builtin: true, target: { type: "builtin", kind: r.kind, appId: r.appId },
        toggle: (patch) => saveBuiltin.mutate({ ...d, apps: d.apps.map((x) => (x.appId === r.appId && x.kind === r.kind ? { ...x, ...patch } : x)) }),
        remove: (
          <ConfirmDialog
            trigger={<Button variant="ghost" size="icon" className="size-8" disabled={busy} aria-label={`Remove ${names.get(r.appId) ?? "the app"}'s own ${alertTitle[r.kind]} rule`}><Trash2 /></Button>}
            title={`Remove ${names.get(r.appId) ?? "this app"}'s own rule?`}
            description={`${names.get(r.appId) ?? "The app"} follows the ${alertTitle[r.kind]} rule for every app again.`}
            confirmLabel="Remove rule"
            onConfirm={async () => drop()} />
        ),
      })
    }
    for (const r of d.custom) {
      rows.push({
        key: `custom/${r.id}`, draft: customDraft(r), builtin: false, target: { type: "custom", rule: r },
        toggle: (patch) => saveCustom.mutate({ r, patch }),
        remove: (
          <ConfirmDialog
            trigger={<Button variant="ghost" size="icon" className="size-8" disabled={busy} aria-label={`Delete ${r.name}`}><Trash2 /></Button>}
            title={`Delete ${r.name}?`}
            description="Its open alerts close. Resolved ones stay listed under its name."
            confirmLabel="Delete rule"
            onConfirm={() => api.delete(`${base}/alert-rules/custom/${r.id}`).then(refresh)} />
        ),
      })
    }
  }
  return (
    <div className="grid gap-2">
      <div className="flex flex-wrap items-center gap-2">
        <p className="text-sm font-medium">Rules</p>
        <p className="text-muted-foreground text-xs">
          An alert opens when its rule holds at a check, each minute, and resolves once it doesn't. Acknowledging closes it, but it opens again while the rule still holds:
          turn a rule off to keep it quiet.{!canWrite && " Changing rules needs app:alerts-write or app:write."}
        </p>
        {canWrite && <Button variant="outline" size="sm" className="ml-auto" onClick={() => setEditing({ type: "new" })}><Plus /> New rule</Button>}
      </div>
      {!d ? <Skeleton className="h-40" /> : (
        <div className="rounded-xl border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className="w-12"><span className="sr-only">On</span></TableHead>
                <TableHead>Rule</TableHead>
                <TableHead>For</TableHead>
                <TableHead>Opens when</TableHead>
                <TableHead className="w-28"><span className="sr-only">Actions</span></TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.map((r) => (
                <TableRow key={r.key} className={cn(!isOn(r.draft) && "text-muted-foreground")}>
                  <TableCell>
                    <span className="flex items-center gap-2">
                      <OffSwitch rule={r.draft} name={r.draft.name} disabled={busy} onChange={r.toggle} />
                    </span>
                  </TableCell>
                  <TableCell className="font-medium" title={r.builtin ? kindHelp[r.draft.kind as BuiltinAlertKind] : undefined}>
                    <span className="flex items-center gap-2">{r.draft.name}{r.builtin && <Badge variant="secondary">Built-in</Badge>}</span>
                  </TableCell>
                  <TableCell>{r.draft.appId ? names.get(r.draft.appId) ?? "deleted app" : "Each app"}</TableCell>
                  <TableCell className="text-xs">{opensWhen(r.draft)}</TableCell>
                  <TableCell>
                    {canWrite && (
                      <span className="flex justify-end gap-1">
                        {r.reset && (
                          <Button variant="ghost" size="icon" className="size-8" disabled={busy} onClick={r.reset} title="Reset to the built-in values"
                            aria-label={`Reset ${r.draft.name} to the built-in values`}><RotateCcw /></Button>
                        )}
                        <Button variant="ghost" size="icon" className="size-8" aria-label={`Edit ${r.draft.name}`} onClick={() => setEditing(r.target)}><Pencil /></Button>
                        {r.remove}
                      </span>
                    )}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
      {d && (
        <RuleDialog base={base} names={names} rules={d} target={editing} onClose={() => setEditing(null)}
          onSaved={(next) => { if (next) queryClient.setQueryData(["alert-rules", base], next); refresh(); setEditing(null) }} />
      )}
    </div>
  )
}

// RuleDialog is the one form for every rule: writing a new one, changing one someone
// wrote, or changing a built-in one for every app or one app. A new rule can be a
// built-in kind for one app, which then follows it instead of the rule for every app.
function RuleDialog({ base, names, rules, target, onClose, onSaved }: {
  base: string; names: Map<string, string>; rules: AlertRules; target: RuleTarget | null; onClose: () => void; onSaved: (rules?: AlertRules) => void
}) {
  return (
    <Dialog open={!!target} onOpenChange={(o) => { if (!o) onClose() }}>
      <DialogContent className="sm:max-w-xl">
        {/* Mounted while open, so each opening starts from the rule as saved. */}
        {target && <RuleForm base={base} names={names} rules={rules} target={target} onSaved={onSaved} />}
      </DialogContent>
    </Dialog>
  )
}

function RuleForm({ base, names, rules, target, onSaved }: {
  base: string; names: Map<string, string>; rules: AlertRules; target: RuleTarget; onSaved: (rules?: AlertRules) => void
}) {
  const initial = (): RuleDraft => {
    if (target.type === "custom") return customDraft(target.rule)
    if (target.type === "builtin") {
      const r = target.appId ? rules.apps.find((x) => x.appId === target.appId && x.kind === target.kind) : rules.environment.find((x) => x.kind === target.kind)
      return builtinDraft(r!, target.appId)
    }
    return blankRule
  }
  const [draft, setDraft] = useState<RuleDraft>(initial)
  const set = (patch: Partial<RuleDraft>) => setDraft((d) => ({ ...d, ...patch }))
  const builtin = draft.kind !== "custom"
  const isNew = target.type === "new"
  // Which app a built-in rule is for can't change once saved; a custom rule's can.
  const appFixed = target.type === "builtin"
  const appIds = [...names.keys()].sort((a, b) => names.get(a)!.localeCompare(names.get(b)!))
  // The routes the apps served in the last day, so a filter names a route as it's recorded.
  const routes = useQuery({
    queryKey: ["alert-routes", base, draft.appId],
    queryFn: () => api.get<ObservabilityRed>(`${base}/observability/red?by=route&range=24h${draft.appId ? `&app=${draft.appId}` : ""}`),
    enabled: !builtin,
    staleTime: 60_000,
  })
  const seen = (routes.data?.groups ?? []).map((g) => g.key)
  const routeNames = [...new Set(seen.map((k) => (k.includes(" ") ? k.slice(k.indexOf(" ") + 1) : "")).filter(Boolean))]
  // Picking a kind starts from what that kind has now for every app.
  function pickKind(kind: AlertKind) {
    if (kind === "custom") return setDraft({ ...blankRule, appId: draft.appId })
    const env = rules.environment.find((x) => x.kind === kind)!
    setDraft(builtinDraft(env, draft.appId ?? appIds[0] ?? null))
  }
  const save = useMutation({
    mutationFn: async (d: RuleDraft): Promise<AlertRules | undefined> => {
      if (d.kind === "custom") {
        const body = input(d)
        if (target.type === "custom") await api.put<CustomAlertRule>(`${base}/alert-rules/custom/${target.rule.id}`, body)
        else await api.post<CustomAlertRule>(`${base}/alert-rules/custom`, body)
        return undefined
      }
      const rule = toAlertRule(d)
      if (!d.appId) {
        return api.put<AlertRules>(`${base}/alert-rules`, { environment: rules.environment.map((x) => (x.kind === rule.kind ? rule : x)), apps: rules.apps })
      }
      const exists = rules.apps.some((x) => x.appId === d.appId && x.kind === rule.kind)
      if (isNew && exists) throw new Error(`${names.get(d.appId) ?? "That app"} already has its own ${alertTitle[rule.kind]} rule: edit it in the list.`)
      const apps = exists
        ? rules.apps.map((x) => (x.appId === d.appId && x.kind === rule.kind ? { ...rule, appId: d.appId! } : x))
        : [...rules.apps, { ...rule, appId: d.appId }]
      return api.put<AlertRules>(`${base}/alert-rules`, { environment: rules.environment, apps })
    },
    onSuccess: (next, d) => {
      toast.success(d.kind === "custom" && target.type === "custom" ? "Rule saved. Its open alerts closed; the next check opens them again if it still holds."
        : isNew ? "Rule added. It's checked from the next minute." : "Rule saved. It applies from the next check, within a minute.")
      onSaved(next)
    },
    onError: (e) => toast.error((e as Error).message),
  })
  const title = isNew ? "New alert rule" : builtin ? `Edit ${alertTitle[draft.kind as BuiltinAlertKind]}${draft.appId ? ` for ${names.get(draft.appId) ?? "deleted app"}` : ""}` : `Edit ${draft.name}`
  return (
    <>
      <DialogHeader>
        <DialogTitle>{title}</DialogTitle>
        <DialogDescription>
          {builtin ? kindHelp[draft.kind as BuiltinAlertKind]
            : "An alert opens for an app when the measure of the requests that match crosses the threshold at a check, each minute, and resolves once it doesn't."}
        </DialogDescription>
      </DialogHeader>
      <form className="grid gap-4" onSubmit={(e) => { e.preventDefault(); save.mutate(draft) }}>
        {isNew && (
          <label className="grid gap-1 text-sm">
            <span>Kind</span>
            <Select value={draft.kind} onValueChange={(v) => pickKind(v as AlertKind)}>
              <SelectTrigger aria-label="Kind"><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectGroup>
                  <SelectItem value="custom">Your own rule</SelectItem>
                  {alertKinds.map((k) => <SelectItem key={k} value={k} disabled={appIds.length === 0}>{alertTitle[k]}, for one app</SelectItem>)}
                </SelectGroup>
              </SelectContent>
            </Select>
          </label>
        )}
        {!builtin && (
          <label className="grid gap-1 text-sm">
            <span>Name</span>
            <Input value={draft.name} maxLength={80} placeholder="Slow checkout" onChange={(e) => set({ name: e.target.value })} required />
          </label>
        )}
        <label className="grid gap-1 text-sm">
          <span>For</span>
          <Select value={draft.appId ?? everyApp} disabled={appFixed} onValueChange={(v) => set({ appId: v === everyApp ? null : v })}>
            <SelectTrigger aria-label="App"><SelectValue placeholder="deleted app" /></SelectTrigger>
            <SelectContent>
              <SelectGroup>
                {(!builtin || appFixed) && <SelectItem value={everyApp}>Each app in the environment</SelectItem>}
                {appIds.map((id) => <SelectItem key={id} value={id}>{names.get(id)}</SelectItem>)}
              </SelectGroup>
            </SelectContent>
          </Select>
          {builtin && draft.appId && <span className="text-muted-foreground text-xs">This app follows this rule instead of the one for every app.</span>}
        </label>
        {!builtin && (
          <fieldset className="grid gap-2">
            <legend className="mb-1 text-sm">Requests that match <span className="text-muted-foreground text-xs">(empty matches any)</span></legend>
            <div className="grid grid-cols-[6rem_1fr_6rem] gap-2">
              <Input aria-label="Method" placeholder="Method" value={draft.method} onChange={(e) => set({ method: e.target.value })} />
              <Input aria-label="Route" placeholder="Route, such as /orders/*" list="alert-route-options" value={draft.route} onChange={(e) => set({ route: e.target.value })} />
              <Input aria-label="Status" placeholder="5xx or 503" value={draft.status} onChange={(e) => set({ status: e.target.value })} />
            </div>
            <datalist id="alert-route-options">{routeNames.map((r) => <option key={r} value={r} />)}</datalist>
          </fieldset>
        )}
        {isResourceAlert(draft.kind) ? (
          <div className="flex flex-wrap items-end gap-4">
            <NumberField label={draft.kind === "storage" ? "A volume fuller than" : draft.kind === "memory" ? "Memory above, of the limits" : "CPU above, of the requests"}
              value={draft.threshold} unit="%" step="1" onChange={(threshold) => set({ threshold })} />
            <NumberField label="For at least" value={draft.windowMinutes} unit="min" onChange={(windowMinutes) => set({ windowMinutes })} />
          </div>
        ) : draft.kind !== "traffic" && (
          <div className="flex flex-wrap items-end gap-2">
            <label className="grid gap-1 text-xs">
              <span className="text-muted-foreground">Measure</span>
              <Select value={draft.measure} disabled={builtin} onValueChange={(v) => set({ measure: v as AlertMeasure })}>
                <SelectTrigger size="sm" className="w-40" aria-label="Measure"><SelectValue /></SelectTrigger>
                <SelectContent><SelectGroup>{(Object.keys(measureLabel) as AlertMeasure[]).map((m) => <SelectItem key={m} value={m}>{measureLabel[m]}</SelectItem>)}</SelectGroup></SelectContent>
              </Select>
            </label>
            <label className="grid gap-1 text-xs">
              <span className="text-muted-foreground">Opens</span>
              <Select value={draft.comparison} disabled={builtin} onValueChange={(v) => set({ comparison: v as "above" | "below" })}>
                <SelectTrigger size="sm" className="w-24" aria-label="Comparison"><SelectValue /></SelectTrigger>
                <SelectContent><SelectGroup><SelectItem value="above">above</SelectItem><SelectItem value="below">below</SelectItem></SelectGroup></SelectContent>
              </Select>
            </label>
            <NumberField label="Threshold" value={draft.threshold} unit={measureUnit[draft.measure]} step={draft.measure === "error_rate" ? "0.1" : "any"}
              onChange={(threshold) => set({ threshold })} />
          </div>
        )}
        {!isResourceAlert(draft.kind) && <div className="flex flex-wrap items-end gap-4">
          <NumberField label={draft.kind === "traffic" ? "Silent for" : "Over the last"} value={draft.windowMinutes} unit="min" onChange={(windowMinutes) => set({ windowMinutes })} />
          {draft.measure !== "rate" || draft.kind === "traffic" ? (
            <NumberField label={draft.kind === "traffic" ? "After requests in the hour before, at least" : "Only with requests, at least"} value={draft.minRequests} unit=""
              onChange={(minRequests) => set({ minRequests })} />
          ) : null}
        </div>}
        {draft.kind === "custom" && draft.measure === "rate" && draft.comparison === "below" && !draft.appId && (
          <p className="text-muted-foreground text-xs">For each app, an app that serves none of these requests isn't judged, so apps without that route stay quiet.</p>
        )}
        <DialogFooter>
          <Button type="submit" disabled={save.isPending}>{save.isPending ? "Saving…" : isNew ? "Add rule" : "Save rule"}</Button>
        </DialogFooter>
      </form>
    </>
  )
}
