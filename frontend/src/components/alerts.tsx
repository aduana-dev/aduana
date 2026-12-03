import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { toast } from "@yusufceng1z/ding-react"
import { BellRing, Check, Pencil, Plus, SlidersHorizontal, Trash2 } from "lucide-react"
import { useEffect, useRef, useState, type ReactNode } from "react"

import { ConfirmDialog } from "@/components/name-dialog"
import { ErrorNotice } from "@/components/page"
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia } from "@/components/ui/empty"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue, SelectGroup } from "@/components/ui/select"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import {
  alertKinds, api, type Alert, type AlertFlag as Flag, type AlertKind, type AlertMeasure, type AlertRule, type AlertRules, type Alerts,
  type BuiltinAlertKind, type CustomAlertRule, type CustomAlertRuleInput, type ObservabilityRed,
} from "@/lib/api"
import { cn, timeAgo } from "@/lib/utils"

export const alertTitle: Record<AlertKind, string> = { errors: "Errors", duration: "Slow requests", traffic: "Traffic stopped", custom: "Custom rule" }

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
  }
}

// AlertFlag marks an app card that has open alerts: red while nobody has acknowledged
// them, amber once someone has.
export function AlertFlag({ alerts, className }: { alerts: Flag[]; className?: string }) {
  if (alerts.length === 0) return null
  const fresh = alerts.some((a) => !a.acknowledged)
  const label = alerts.map((a) => `${alertName(a)}: ${alertReading(a)}${a.acknowledged ? " (acknowledged)" : ""}`).join("\n")
  return (
    <span className={cn("flex shrink-0 items-center gap-1 rounded border px-1.5 py-px text-[10px] font-medium",
      fresh ? "border-destructive/30 bg-destructive/10 text-destructive" : "border-warning/30 bg-warning/10 text-warning", className)}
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

// worst is the worst reading while an alert was open.
function worst(a: Alert) {
  if (a.kind === "errors") return pct(a.peak)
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
          {!st.observed ? "Alerts need the cluster's request metrics, which are off."
            : st.error ? <span className="text-warning">Not checked since {st.checkedAt ? timeAgo(st.checkedAt) : "it was turned on"}: {st.error}.</span>
            : st.checkedAt ? `Every app's errors, duration and traffic are checked each minute. Last checked ${timeAgo(st.checkedAt)}.`
            : "The first check runs within a minute."}
        </p>
        <AlertRulesDialog base={base} names={names} canWrite={canWrite}
          trigger={<Button variant="outline" size="sm" className="ml-auto"><SlidersHorizontal /> Rules</Button>} />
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
            <div key={a.id} className={cn("flex flex-wrap items-center gap-3 rounded-xl border p-3", a.acknowledgedAt ? "border-warning/40" : "border-destructive/40 bg-destructive/5")}>
              <BellRing className={cn("size-4 shrink-0", a.acknowledgedAt ? "text-warning" : "text-destructive")} />
              <div className="grid min-w-0 flex-1 gap-0.5">
                <p className="text-sm font-medium">{names.get(a.appId) ?? "deleted app"} · {alertName(a)}</p>
                <p className="text-muted-foreground text-xs">
                  {alertReading(a)} · opened {timeAgo(a.openedAt)}
                  {a.kind !== "traffic" && a.peak !== a.value && ` · worst ${worst(a)}`}
                </p>
              </div>
              {a.acknowledgedAt ? (
                <span className="text-muted-foreground text-xs">Acknowledged by {a.acknowledgedLabel || "someone"} {timeAgo(a.acknowledgedAt)}</span>
              ) : canWrite && (
                <Button size="sm" variant="outline" disabled={acknowledge.isPending} onClick={() => acknowledge.mutate(a.id)}>Acknowledge</Button>
              )}
            </div>
          ))}
        </div>
      )}
      <CustomRules base={base} names={names} canWrite={canWrite} />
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

// ---- Rules

const thresholdUnit: Record<BuiltinAlertKind, string> = { errors: "%", duration: "ms", traffic: "" }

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

// RuleFields edits one rule. What a field means depends on the kind.
function RuleFields({ rule, onChange, disabled, lead }: { rule: AlertRule; onChange: (r: AlertRule) => void; disabled: boolean; lead: ReactNode }) {
  const set = (patch: Partial<AlertRule>) => onChange({ ...rule, ...patch })
  return (
    <div className="flex flex-wrap items-end gap-3 rounded-lg border p-3">
      <div className="flex min-w-40 flex-1 items-center gap-2 self-center">
        <Switch checked={rule.enabled} disabled={disabled} onCheckedChange={(enabled) => set({ enabled })} aria-label={`${alertTitle[rule.kind]} alert on`} />
        {lead}
      </div>
      {rule.kind !== "traffic" && (
        <NumberField label={rule.kind === "errors" ? "Failed above" : "p95 above"} value={rule.threshold} unit={thresholdUnit[rule.kind]}
          step={rule.kind === "errors" ? "0.1" : "1"} disabled={disabled || !rule.enabled} onChange={(threshold) => set({ threshold })} />
      )}
      <NumberField label={rule.kind === "traffic" ? "Silent for" : "Over"} value={rule.windowMinutes} unit="min" disabled={disabled || !rule.enabled}
        onChange={(windowMinutes) => set({ windowMinutes })} />
      <NumberField label={rule.kind === "traffic" ? "After requests in the hour before, at least" : "Only with requests, at least"} value={rule.minRequests} unit=""
        disabled={disabled || !rule.enabled} onChange={(minRequests) => set({ minRequests })} />
    </div>
  )
}

const kindHelp: Record<BuiltinAlertKind, string> = {
  errors: "Requests answered with a 5xx, or failed RPC calls, as a share of all requests.",
  duration: "How long the slowest 5% of requests took.",
  traffic: "The app stops getting requests after steady traffic: requests in at least half the minutes of the hour before.",
}

// AlertRulesDialog shows, and with app:alerts-write changes, when the environment's
// alerts open: its own rule for each kind, and any app's own.
export function AlertRulesDialog({ base, names, canWrite, trigger }: { base: string; names: Map<string, string>; canWrite: boolean; trigger: ReactNode }) {
  const queryClient = useQueryClient()
  const [open, setOpen] = useState(false)
  const rules = useQuery({ queryKey: ["alert-rules", base], queryFn: () => api.get<AlertRules>(`${base}/alert-rules`), enabled: open })
  const [draft, setDraft] = useState<AlertRules | null>(null)
  useEffect(() => { if (open && rules.data) setDraft(rules.data) }, [open, rules.data])
  const save = useMutation({
    mutationFn: (d: AlertRules) => api.put<AlertRules>(`${base}/alert-rules`, { environment: d.environment, apps: d.apps }),
    onSuccess: (r) => {
      queryClient.setQueryData(["alert-rules", base], r)
      toast.success("Alert rules saved. They apply from the next check, within a minute.")
      setOpen(false)
    },
    onError: (e) => toast.error((e as Error).message),
  })
  const appIds = [...names.keys()].sort((a, b) => names.get(a)!.localeCompare(names.get(b)!))
  const envRule = (kind: BuiltinAlertKind) => draft?.environment.find((r) => r.kind === kind)
  function addOverride() {
    if (!draft) return
    const taken = new Set(draft.apps.map((r) => `${r.appId}/${r.kind}`))
    for (const appId of appIds) {
      const kind = alertKinds.find((k) => !taken.has(`${appId}/${k}`))
      if (kind) {
        setDraft({ ...draft, apps: [...draft.apps, { ...envRule(kind)!, appId }] })
        return
      }
    }
  }
  const disabled = !canWrite || save.isPending
  return (
    <Dialog open={open} onOpenChange={(o) => { setOpen(o); if (!o) setDraft(null) }}>
      <DialogTrigger asChild>{trigger}</DialogTrigger>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-3xl">
        <DialogHeader>
          <DialogTitle>Alert rules</DialogTitle>
          <DialogDescription>
            Every app in this environment has these three alerts. An alert opens when its rule holds at a check, each minute, and resolves by itself once it doesn't.
            {!canWrite && " Changing them needs app:alerts-write or app:write."}
          </DialogDescription>
        </DialogHeader>
        {rules.isError ? <ErrorNotice error={rules.error} /> : !draft ? <Skeleton className="h-64" /> : (
          <div className="grid gap-5">
            <section className="grid gap-2">
              <p className="text-sm font-medium">For every app</p>
              {alertKinds.map((kind) => (
                <RuleFields key={kind} rule={envRule(kind)!} disabled={disabled}
                  onChange={(r) => setDraft({ ...draft, environment: draft.environment.map((x) => (x.kind === kind ? r : x)) })}
                  lead={<span className="grid"><span className="text-sm font-medium">{alertTitle[kind]}</span><span className="text-muted-foreground text-xs">{kindHelp[kind]}</span></span>} />
              ))}
            </section>
            <section className="grid gap-2">
              <div className="flex items-center gap-2">
                <p className="text-sm font-medium">For one app</p>
                <p className="text-muted-foreground text-xs">An app's own rule wins over the one above.</p>
                {canWrite && appIds.length > 0 && (
                  <Button variant="outline" size="sm" className="ml-auto" disabled={disabled} onClick={addOverride}><Plus /> Add</Button>
                )}
              </div>
              {draft.apps.length === 0 && <p className="text-muted-foreground text-sm">None: every app follows the rules above.</p>}
              {draft.apps.map((r, i) => {
                const update = (next: AlertRule & { appId: string }) => setDraft({ ...draft, apps: draft.apps.map((x, j) => (j === i ? next : x)) })
                return (
                  <RuleFields key={i} rule={r} disabled={disabled} onChange={(next) => update({ ...next, appId: r.appId })}
                    lead={(
                      <span className="flex flex-wrap items-center gap-2">
                        <Select value={r.appId} disabled={disabled} onValueChange={(appId) => update({ ...r, appId })}>
                          <SelectTrigger size="sm" className="w-36" aria-label="App"><SelectValue placeholder="deleted app" /></SelectTrigger>
                          <SelectContent><SelectGroup>{appIds.map((id) => <SelectItem key={id} value={id}>{names.get(id)}</SelectItem>)}</SelectGroup></SelectContent>
                        </Select>
                        <Select value={r.kind} disabled={disabled} onValueChange={(k) => update({ ...envRule(k as BuiltinAlertKind)!, appId: r.appId, enabled: r.enabled })}>
                          <SelectTrigger size="sm" className="w-36" aria-label="Alert"><SelectValue /></SelectTrigger>
                          <SelectContent><SelectGroup>{alertKinds.map((k) => <SelectItem key={k} value={k}>{alertTitle[k]}</SelectItem>)}</SelectGroup></SelectContent>
                        </Select>
                        {canWrite && (
                          <Button variant="ghost" size="icon" className="size-8" disabled={disabled} aria-label="Remove this app's rule"
                            onClick={() => setDraft({ ...draft, apps: draft.apps.filter((_, j) => j !== i) })}><Trash2 /></Button>
                        )}
                      </span>
                    )} />
                )
              })}
            </section>
          </div>
        )}
        {canWrite && draft && (
          <DialogFooter>
            <Button variant="ghost" disabled={disabled} onClick={() => rules.data && setDraft({ ...rules.data, environment: rules.data.defaults, apps: [] })}>Reset to built-in</Button>
            <Button disabled={disabled} onClick={() => save.mutate(draft)}>{save.isPending ? "Saving…" : "Save rules"}</Button>
          </DialogFooter>
        )}
      </DialogContent>
    </Dialog>
  )
}

// ---- Custom rules

const describeFilter = (r: CustomAlertRuleInput) =>
  [r.method, r.route, r.status && `status ${r.status}`].filter(Boolean).join(" ") || "all requests"

// CustomRules lists the rules people wrote for the environment, beside the built-in ones.
function CustomRules({ base, names, canWrite }: { base: string; names: Map<string, string>; canWrite: boolean }) {
  const queryClient = useQueryClient()
  const rules = useQuery({ queryKey: ["alert-rules", base], queryFn: () => api.get<AlertRules>(`${base}/alert-rules`) })
  const refresh = () => {
    void queryClient.invalidateQueries({ queryKey: ["alert-rules", base] })
    void queryClient.invalidateQueries({ queryKey: ["alerts", base] })
    void queryClient.invalidateQueries({ queryKey: ["apps"] })
  }
  const toggle = useMutation({
    mutationFn: (r: CustomAlertRule) => api.put<CustomAlertRule>(`${base}/alert-rules/custom/${r.id}`, { ...input(r), enabled: !r.enabled }),
    onSuccess: refresh,
    onError: (e) => toast.error((e as Error).message),
  })
  const custom = rules.data?.custom ?? []
  return (
    <div className="grid gap-2">
      <div className="flex items-center gap-2">
        <p className="text-sm font-medium">Your rules</p>
        <p className="text-muted-foreground text-xs">Alerts on a measure of the requests you choose, beside the three built-in ones.</p>
        {canWrite && (
          <CustomRuleDialog base={base} names={names} onSaved={refresh}
            trigger={<Button variant="outline" size="sm" className="ml-auto"><Plus /> New rule</Button>} />
        )}
      </div>
      {rules.isError ? <ErrorNotice error={rules.error} /> : !rules.data ? <Skeleton className="h-16" /> : custom.length === 0 ? (
        <p className="text-muted-foreground text-sm">None yet. A rule can watch one route's p99, a status's rate, or any app's error rate, above or below a threshold.</p>
      ) : (
        <div className="rounded-xl border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className="w-12"><span className="sr-only">On</span></TableHead>
                <TableHead>Rule</TableHead>
                <TableHead>For</TableHead>
                <TableHead>Opens when</TableHead>
                <TableHead className="w-24"><span className="sr-only">Actions</span></TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {custom.map((r) => (
                <TableRow key={r.id} className={cn(!r.enabled && "text-muted-foreground")}>
                  <TableCell>
                    <Switch checked={r.enabled} disabled={!canWrite || toggle.isPending} onCheckedChange={() => toggle.mutate(r)} aria-label={`${r.name} on`} />
                  </TableCell>
                  <TableCell className="font-medium">{r.name}</TableCell>
                  <TableCell>{r.appId ? names.get(r.appId) ?? "deleted app" : "Each app"}</TableCell>
                  <TableCell className="text-xs">
                    {measureLabel[r.measure]} of {describeFilter(r)} is {r.comparison} {measured(r.measure, r.threshold)} over {r.windowMinutes} min
                  </TableCell>
                  <TableCell>
                    {canWrite && (
                      <span className="flex justify-end gap-1">
                        <CustomRuleDialog base={base} names={names} rule={r} onSaved={refresh}
                          trigger={<Button variant="ghost" size="icon" className="size-8" aria-label={`Edit ${r.name}`}><Pencil /></Button>} />
                        <ConfirmDialog
                          trigger={<Button variant="ghost" size="icon" className="size-8" aria-label={`Delete ${r.name}`}><Trash2 /></Button>}
                          title={`Delete ${r.name}?`}
                          description="Its open alerts close. Resolved ones stay listed under its name."
                          confirmLabel="Delete rule"
                          onConfirm={() => api.delete(`${base}/alert-rules/custom/${r.id}`).then(refresh)} />
                      </span>
                    )}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
    </div>
  )
}

function input(r: CustomAlertRule): CustomAlertRuleInput {
  return { appId: r.appId, name: r.name, enabled: r.enabled, measure: r.measure, comparison: r.comparison, threshold: r.threshold,
    windowMinutes: r.windowMinutes, minRequests: r.minRequests, route: r.route, method: r.method, status: r.status }
}

const blankRule: CustomAlertRuleInput = {
  appId: null, name: "", enabled: true, measure: "p99", comparison: "above", threshold: 1000, windowMinutes: 5, minRequests: 10, route: "", method: "", status: "",
}
const everyApp = "every"

// CustomRuleDialog writes a new rule or changes one.
function CustomRuleDialog({ base, names, rule, trigger, onSaved }: {
  base: string; names: Map<string, string>; rule?: CustomAlertRule; trigger: ReactNode; onSaved: () => void
}) {
  const [open, setOpen] = useState(false)
  const [draft, setDraft] = useState<CustomAlertRuleInput>(rule ? input(rule) : blankRule)
  // The routes the apps served in the last day, so a filter names a route as it's recorded.
  const routes = useQuery({
    queryKey: ["alert-routes", base, draft.appId],
    queryFn: () => api.get<ObservabilityRed>(`${base}/observability/red?by=route&range=24h${draft.appId ? `&app=${draft.appId}` : ""}`),
    enabled: open,
    staleTime: 60_000,
  })
  const seen = (routes.data?.groups ?? []).map((g) => g.key)
  const routeNames = [...new Set(seen.map((k) => (k.includes(" ") ? k.slice(k.indexOf(" ") + 1) : "")).filter(Boolean))]
  const save = useMutation({
    mutationFn: (d: CustomAlertRuleInput) => rule
      ? api.put<CustomAlertRule>(`${base}/alert-rules/custom/${rule.id}`, d)
      : api.post<CustomAlertRule>(`${base}/alert-rules/custom`, d),
    onSuccess: () => {
      toast.success(rule ? "Rule saved. Its open alerts closed; the next check opens them again if it still holds." : "Rule added. It's checked from the next minute.")
      onSaved()
      setOpen(false)
    },
    onError: (e) => toast.error((e as Error).message),
  })
  const set = (patch: Partial<CustomAlertRuleInput>) => setDraft((d) => ({ ...d, ...patch }))
  const appIds = [...names.keys()].sort((a, b) => names.get(a)!.localeCompare(names.get(b)!))
  return (
    <Dialog open={open} onOpenChange={(o) => { setOpen(o); if (o) setDraft(rule ? input(rule) : blankRule) }}>
      <DialogTrigger asChild>{trigger}</DialogTrigger>
      <DialogContent className="sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{rule ? `Edit ${rule.name}` : "New alert rule"}</DialogTitle>
          <DialogDescription>
            An alert opens for an app when the measure of the requests that match crosses the threshold at a check, each minute, and resolves once it doesn't.
          </DialogDescription>
        </DialogHeader>
        <form className="grid gap-4" onSubmit={(e) => { e.preventDefault(); save.mutate(draft) }}>
          <label className="grid gap-1 text-sm">
            <span>Name</span>
            <Input value={draft.name} maxLength={80} placeholder="Slow checkout" onChange={(e) => set({ name: e.target.value })} required />
          </label>
          <label className="grid gap-1 text-sm">
            <span>For</span>
            <Select value={draft.appId ?? everyApp} onValueChange={(v) => set({ appId: v === everyApp ? null : v })}>
              <SelectTrigger aria-label="App"><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectGroup>
                  <SelectItem value={everyApp}>Each app in the environment</SelectItem>
                  {appIds.map((id) => <SelectItem key={id} value={id}>{names.get(id)}</SelectItem>)}
                </SelectGroup>
              </SelectContent>
            </Select>
          </label>
          <fieldset className="grid gap-2">
            <legend className="mb-1 text-sm">Requests that match <span className="text-muted-foreground text-xs">(empty matches any)</span></legend>
            <div className="grid grid-cols-[6rem_1fr_6rem] gap-2">
              <Input aria-label="Method" placeholder="Method" value={draft.method} onChange={(e) => set({ method: e.target.value })} />
              <Input aria-label="Route" placeholder="Route, such as /orders/*" list="alert-route-options" value={draft.route} onChange={(e) => set({ route: e.target.value })} />
              <Input aria-label="Status" placeholder="5xx or 503" value={draft.status} onChange={(e) => set({ status: e.target.value })} />
            </div>
            <datalist id="alert-route-options">{routeNames.map((r) => <option key={r} value={r} />)}</datalist>
          </fieldset>
          <div className="flex flex-wrap items-end gap-2">
            <label className="grid gap-1 text-xs">
              <span className="text-muted-foreground">Measure</span>
              <Select value={draft.measure} onValueChange={(v) => set({ measure: v as AlertMeasure })}>
                <SelectTrigger size="sm" className="w-40" aria-label="Measure"><SelectValue /></SelectTrigger>
                <SelectContent><SelectGroup>{(Object.keys(measureLabel) as AlertMeasure[]).map((m) => <SelectItem key={m} value={m}>{measureLabel[m]}</SelectItem>)}</SelectGroup></SelectContent>
              </Select>
            </label>
            <label className="grid gap-1 text-xs">
              <span className="text-muted-foreground">Opens</span>
              <Select value={draft.comparison} onValueChange={(v) => set({ comparison: v as "above" | "below" })}>
                <SelectTrigger size="sm" className="w-24" aria-label="Comparison"><SelectValue /></SelectTrigger>
                <SelectContent><SelectGroup><SelectItem value="above">above</SelectItem><SelectItem value="below">below</SelectItem></SelectGroup></SelectContent>
              </Select>
            </label>
            <NumberField label="Threshold" value={draft.threshold} unit={measureUnit[draft.measure]} step="any" onChange={(threshold) => set({ threshold })} />
          </div>
          <div className="flex flex-wrap items-end gap-4">
            <NumberField label="Over the last" value={draft.windowMinutes} unit="min" onChange={(windowMinutes) => set({ windowMinutes })} />
            {draft.measure !== "rate" && (
              <NumberField label="Only with requests, at least" value={draft.minRequests} unit="" onChange={(minRequests) => set({ minRequests })} />
            )}
          </div>
          {draft.measure === "rate" && draft.comparison === "below" && !draft.appId && (
            <p className="text-muted-foreground text-xs">For each app, an app that serves none of these requests isn't judged, so apps without that route stay quiet.</p>
          )}
          <DialogFooter>
            <Button type="submit" disabled={save.isPending}>{save.isPending ? "Saving…" : rule ? "Save rule" : "Add rule"}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
