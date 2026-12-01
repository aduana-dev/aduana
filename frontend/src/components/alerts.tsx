import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { toast } from "@yusufceng1z/ding-react"
import { BellRing, Check, Plus, SlidersHorizontal, Trash2 } from "lucide-react"
import { useEffect, useRef, useState, type ReactNode } from "react"

import { ErrorNotice } from "@/components/page"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { alertKinds, api, type Alert, type AlertFlag as Flag, type AlertKind, type AlertRule, type AlertRules, type Alerts } from "@/lib/api"
import { cn, timeAgo } from "@/lib/utils"

export const alertTitle: Record<AlertKind, string> = { errors: "Errors", duration: "Slow requests", traffic: "Traffic stopped" }

function ms(v: number) {
  return v >= 1000 ? `${(v / 1000).toFixed(v >= 10_000 ? 0 : 1)} s` : `${Math.round(v)} ms`
}

function pct(v: number) {
  return `${v >= 10 ? v.toFixed(0) : v.toFixed(1)}%`
}

// alertReading says in words what an alert saw.
export function alertReading(kind: AlertKind, value: number, threshold: number, windowMinutes?: number) {
  const over = windowMinutes ? ` over ${windowMinutes} min` : ""
  switch (kind) {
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
  const label = alerts.map((a) => `${alertTitle[a.kind]}: ${alertReading(a.kind, a.value, a.threshold)}${a.acknowledged ? " (acknowledged)" : ""}`).join("\n")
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
        if (!before.ids.has(f.id)) toast.error(`${app}: ${alertTitle[f.kind].toLowerCase()}`, { description: alertReading(f.kind, f.value, f.threshold) })
      }
    }
    seen.current = { env: envId, ids: new Set(open.map((x) => x.f.id)) }
  }, [envId, apps])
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
        <div className="text-muted-foreground flex items-center gap-2 rounded-xl border border-dashed px-4 py-6 text-sm">
          <Check className="text-success size-4" /> No open alerts{app ? " for this app" : ""}.
        </div>
      ) : (
        <div className="grid gap-2">
          {open.map((a) => (
            <div key={a.id} className={cn("flex flex-wrap items-center gap-3 rounded-xl border p-3", a.acknowledgedAt ? "border-warning/40" : "border-destructive/40 bg-destructive/5")}>
              <BellRing className={cn("size-4 shrink-0", a.acknowledgedAt ? "text-warning" : "text-destructive")} />
              <div className="grid min-w-0 flex-1 gap-0.5">
                <p className="text-sm font-medium">{names.get(a.appId) ?? "deleted app"} · {alertTitle[a.kind]}</p>
                <p className="text-muted-foreground text-xs">
                  {alertReading(a.kind, a.value, a.threshold, a.windowMinutes)} · opened {timeAgo(a.openedAt)}
                  {a.kind !== "traffic" && a.peak !== a.value && ` · worst ${a.kind === "errors" ? pct(a.peak) : ms(a.peak)}`}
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
                    <TableCell>{alertTitle[a.kind]}</TableCell>
                    <TableCell className="text-muted-foreground" title={new Date(a.openedAt).toLocaleString()}>{timeAgo(a.openedAt)}</TableCell>
                    <TableCell className="tabular-nums">{duration(a.openedAt, a.resolvedAt!)}</TableCell>
                    <TableCell className="tabular-nums">{a.kind === "errors" ? pct(a.peak) : a.kind === "duration" ? ms(a.peak) : "—"}</TableCell>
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

const thresholdUnit: Record<AlertKind, string> = { errors: "%", duration: "ms", traffic: "" }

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

const kindHelp: Record<AlertKind, string> = {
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
  const envRule = (kind: AlertKind) => draft?.environment.find((r) => r.kind === kind)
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
                          <SelectContent>{appIds.map((id) => <SelectItem key={id} value={id}>{names.get(id)}</SelectItem>)}</SelectContent>
                        </Select>
                        <Select value={r.kind} disabled={disabled} onValueChange={(k) => update({ ...envRule(k as AlertKind)!, appId: r.appId, enabled: r.enabled })}>
                          <SelectTrigger size="sm" className="w-36" aria-label="Alert"><SelectValue /></SelectTrigger>
                          <SelectContent>{alertKinds.map((k) => <SelectItem key={k} value={k}>{alertTitle[k]}</SelectItem>)}</SelectContent>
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
