import { useInfiniteQuery, useQuery } from "@tanstack/react-query"
import { CalendarDays, Check, ShieldAlert, ShieldCheck, X } from "lucide-react"
import { useCallback, useMemo, useState } from "react"
import { useSearchParams } from "react-router-dom"
import { cn } from "cn"

import { ErrorNotice, Page } from "@/components/page"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import type { ComboboxGroup, ComboboxOption } from "@/components/ui/combobox"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { MultiCombobox } from "@/components/ui/multi-combobox"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { Skeleton } from "@/components/ui/skeleton"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { api, type AuditEvent, type AuditFilterOptions, type Integrity } from "@/lib/api"

const PAGE = 50

function OutcomeBadge({ outcome }: { outcome: AuditEvent["outcome"] }) {
  const variant = outcome === "success" ? "secondary" : outcome === "denied" ? "destructive" : "outline"
  return <Badge variant={variant}>{outcome}</Badge>
}

function IntegrityBadge() {
  const q = useQuery({
    queryKey: ["audit-integrity"],
    queryFn: () => api.get<{ integrity: Integrity | null }>("/audit/integrity").then((r) => r.integrity),
    refetchInterval: 60_000,
  })
  if (!q.data || (q.data.ok && q.data.checked === 0)) return null
  return q.data.ok ? (
    <Badge variant="outline" className="gap-1" title={`Checked ${new Date(q.data.checkedAt).toLocaleString()}`}>
      <ShieldCheck className="size-3" /> {q.data.checked} {q.data.checked === 1 ? "record" : "records"} verified
    </Badge>
  ) : (
    <Badge variant="destructive" className="gap-1"><ShieldAlert className="size-3" /> History check failed</Badge>
  )
}

function Detail({ event, onClose }: { event: AuditEvent | null; onClose: () => void }) {
  return (
    <Sheet open={!!event} onOpenChange={(v) => !v && onClose()}>
      <SheetContent className="overflow-y-auto data-[side=right]:sm:max-w-xl">
        {event && (
          <>
            <SheetHeader>
              <SheetTitle className="font-mono text-sm">{event.action}</SheetTitle>
              <SheetDescription>{new Date(event.occurredAt).toLocaleString()}</SheetDescription>
            </SheetHeader>
            <dl className="grid gap-3 px-4 pb-4 text-sm">
              {([
                ["Who", event.actorLabel],
                ["Outcome", event.outcome],
                ["Target", `${event.targetType} ${event.targetId}`],
                ["IP address", event.ip],
                ["Client", event.userAgent],
                ["Request", event.requestId],
              ] as const).map(([k, v]) => (
                <div key={k}>
                  <dt className="text-muted-foreground text-xs">{k}</dt>
                  <dd className="break-words">{v || "None"}</dd>
                </div>
              ))}
              <div>
                <dt className="text-muted-foreground text-xs">Changes</dt>
                <dd><pre className="bg-muted mt-1 overflow-x-auto rounded-md p-3 text-xs">{JSON.stringify(event.changes, null, 2)}</pre></dd>
              </div>
            </dl>
          </>
        )}
      </SheetContent>
    </Sheet>
  )
}

const outcomes: ComboboxOption[] = [
  { value: "success", label: "Success" },
  { value: "denied", label: "Denied" },
  { value: "failed", label: "Failed" },
]

const presets = [
  { value: "1h", label: "Last hour", ms: 3_600_000 },
  { value: "24h", label: "Last 24 hours", ms: 86_400_000 },
  { value: "7d", label: "Last 7 days", ms: 7 * 86_400_000 },
  { value: "30d", label: "Last 30 days", ms: 30 * 86_400_000 },
  { value: "90d", label: "Last 90 days", ms: 90 * 86_400_000 },
]

const listKeys = ["who", "action", "project", "app", "outcome"] as const
type ListKey = (typeof listKeys)[number]

// The filters live in the URL, so a link opens the same view of the log. Lists are
// comma-separated; the date range is a preset ("7d") or days ("2026-12-01").
function useFilters() {
  const [params, setParams] = useSearchParams()
  const list = (k: ListKey) => params.get(k)?.split(",").filter(Boolean) ?? []
  const set = useCallback((changes: Record<string, string[] | string | null>) => setParams((p) => {
    for (const [k, v] of Object.entries(changes)) {
      const s = Array.isArray(v) ? v.join(",") : v
      if (!s) p.delete(k)
      else p.set(k, s)
    }
    return p
  }, { replace: true }), [setParams])
  const range = params.get("range") ?? ""
  return {
    who: list("who"), action: list("action"), project: list("project"), app: list("app"), outcome: list("outcome"),
    range: presets.some((p) => p.value === range) ? range : "",
    from: params.get("from") ?? "", to: params.get("to") ?? "",
    set,
  }
}

// A local day as the moment it starts.
const dayStart = (day: string) => new Date(`${day}T00:00:00`)
const nextDay = (day: string) => { const d = dayStart(day); d.setDate(d.getDate() + 1); return d }
const dayLabel = (day: string) => dayStart(day).toLocaleDateString(undefined, { month: "short", day: "numeric", year: "numeric" })

function DateRange({ range, from, to, onChange }: {
  range: string; from: string; to: string
  onChange: (v: { range: string | null; from: string | null; to: string | null }) => void
}) {
  const [open, setOpen] = useState(false)
  const preset = presets.find((p) => p.value === range)
  const label = preset ? preset.label
    : from && to ? `${dayLabel(from)} – ${dayLabel(to)}`
    : from ? `From ${dayLabel(from)}`
    : to ? `Until ${dayLabel(to)}`
    : "Any time"
  const active = !!(preset || from || to)
  const [today] = useState(() => new Date().toLocaleDateString("en-CA")) // YYYY-MM-DD in local time
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <div className="relative w-fit">
        <PopoverTrigger asChild>
          <Button variant="outline" aria-label="Date range" className={cn("h-8 font-normal", active ? "border-primary/40 pr-8" : "text-muted-foreground")}>
            <CalendarDays className="size-4" /> {label}
          </Button>
        </PopoverTrigger>
        {active && (
          <button type="button" aria-label="Clear date range" onClick={() => onChange({ range: null, from: null, to: null })}
            className="text-muted-foreground hover:text-foreground absolute top-1/2 right-1.5 -translate-y-1/2 rounded-sm p-0.5 outline-none focus-visible:ring-2 focus-visible:ring-ring/50">
            <X className="size-3.5" />
          </button>
        )}
      </div>
      <PopoverContent align="start" className="w-72 p-2">
        <div className="grid gap-0.5">
          {presets.map((p) => (
            <button key={p.value} type="button" data-checked={p.value === range}
              className="hover:bg-muted data-[checked=true]:bg-muted flex items-center justify-between rounded-sm px-2 py-1.5 text-left text-sm"
              onClick={() => { onChange({ range: p.value, from: null, to: null }); setOpen(false) }}>
              {p.label}
              {p.value === range && <Check className="size-4" />}
            </button>
          ))}
        </div>
        <div className="mt-2 grid grid-cols-2 gap-2 border-t pt-2">
          <Label className="grid gap-1 text-xs font-normal text-muted-foreground">
            From
            <Input type="date" value={from} max={to || today} aria-label="From day"
              onChange={(e) => onChange({ range: null, from: e.target.value || null, to: to || null })} />
          </Label>
          <Label className="grid gap-1 text-xs font-normal text-muted-foreground">
            To
            <Input type="date" value={to} min={from || undefined} max={today} aria-label="To day"
              onChange={(e) => onChange({ range: null, from: from || null, to: e.target.value || null })} />
          </Label>
        </div>
      </PopoverContent>
    </Popover>
  )
}

export function AuditPage() {
  const f = useFilters()
  const [open, setOpen] = useState<AuditEvent | null>(null)
  const options = useQuery({
    queryKey: ["audit-filters"],
    queryFn: () => api.get<AuditFilterOptions>("/audit/filters"),
    staleTime: 60_000,
  })
  if (options.isError) console.error("audit filter options", options.error)
  const o = options.data

  const whoGroups = useMemo<ComboboxGroup[]>(() => {
    const actors = o?.actors ?? []
    const of = (types: string[]) => actors.filter((a) => types.includes(a.type)).map((a) => ({ value: a.id, label: a.label }))
    return [
      { heading: "People", options: of(["user"]) },
      { heading: "Clusters", options: of(["agent"]) },
      { heading: "Other", options: of(["system", "anonymous"]) },
    ]
  }, [o])

  // Actions grouped by what they act on, each group led by an option for all of them.
  const actionGroups = useMemo<ComboboxGroup[]>(() => {
    const byArea = new Map<string, string[]>()
    for (const a of o?.actions ?? []) {
      const area = a.split(".")[0]
      byArea.set(area, [...(byArea.get(area) ?? []), a])
    }
    return [...byArea].map(([area, actions]) => ({
      heading: area,
      options: [
        ...(actions.length > 1 ? [{ value: area, label: <span>All <span className="font-mono text-xs">{area}</span> actions</span>, text: `${area} all`, display: <span className="font-mono text-xs">{area}.*</span> }] : []),
        ...actions.map((a) => ({ value: a, label: <span className="font-mono text-xs">{a}</span>, text: a })),
      ],
    }))
  }, [o])

  const projectOptions = useMemo<ComboboxOption[]>(() => (o?.projects ?? []).map((p) => ({ value: p.id, label: p.name })), [o])

  // Apps grouped by project; picking projects narrows the list to theirs.
  const appGroups = useMemo<ComboboxGroup[]>(() => {
    const byProject = new Map<string, ComboboxOption[]>()
    for (const a of o?.apps ?? []) {
      if (f.project.length && !f.project.includes(a.projectId)) continue
      const label = <span className="flex min-w-0 items-baseline gap-1.5"><span className="truncate">{a.name}</span><span className="text-muted-foreground truncate text-xs">{a.environmentName}</span></span>
      byProject.set(a.projectName, [...(byProject.get(a.projectName) ?? []), {
        value: a.id, label, text: `${a.name} ${a.environmentName} ${a.projectName}`,
        display: <span className="truncate">{a.name} <span className="text-muted-foreground text-xs">{a.environmentName}</span></span>,
      }])
    }
    return [...byProject].map(([heading, options]) => ({ heading, options }))
  }, [o, f.project])

  const names = useMemo(() => ({
    projects: new Map((o?.projects ?? []).map((p) => [p.id, p.name])),
    apps: new Map((o?.apps ?? []).map((a) => [a.id, `${a.name} (${a.environmentName})`])),
  }), [o])

  const filterKey = [f.who, f.action, f.project, f.app, f.outcome, f.range, f.from, f.to].map(String)
  const events = useInfiniteQuery({
    queryKey: ["audit", ...filterKey],
    initialPageParam: undefined as number | undefined,
    queryFn: ({ pageParam }) => {
      const p = new URLSearchParams({ limit: String(PAGE) })
      for (const [k, v] of [["actor", f.who], ["action", f.action], ["project", f.project], ["app", f.app], ["outcome", f.outcome]] as const) {
        if (v.length) p.set(k, v.join(","))
      }
      const preset = presets.find((r) => r.value === f.range)
      if (preset) p.set("from", new Date(Date.now() - preset.ms).toISOString())
      if (f.from) p.set("from", dayStart(f.from).toISOString())
      if (f.to) p.set("to", nextDay(f.to).toISOString()) // The To day is included
      if (pageParam) p.set("before", String(pageParam))
      return api.get<{ events: AuditEvent[] }>(`/audit?${p}`).then((r) => r.events)
    },
    getNextPageParam: (last) => (last.length === PAGE ? last[last.length - 1].seq : undefined),
  })
  const rows = events.data?.pages.flat() ?? []
  const filtered = listKeys.some((k) => f[k].length > 0) || !!(f.range || f.from || f.to)
  const loading = options.isPending
  return (
    <Page title="Audit log" description="Every action, and who took it. Records are kept for one year." action={<IntegrityBadge />}>
      <div className="flex flex-wrap items-center gap-2">
        <MultiCombobox value={f.who} onValueChange={(v) => f.set({ who: v })} groups={whoGroups} disabled={loading}
          placeholder="Who" aria-label="Who" searchPlaceholder="Search people" emptyText="No one matches." />
        <MultiCombobox value={f.action} onValueChange={(v) => f.set({ action: v })} groups={actionGroups} disabled={loading}
          placeholder="Action" aria-label="Action" searchPlaceholder="Search actions" emptyText="No action matches." contentClassName="w-80" />
        <MultiCombobox value={f.project} onValueChange={(v) => f.set({ project: v })} options={projectOptions} disabled={loading}
          placeholder="Project" aria-label="Project" searchPlaceholder="Search projects" emptyText="No project matches." />
        <MultiCombobox value={f.app} onValueChange={(v) => f.set({ app: v })} groups={appGroups} disabled={loading}
          placeholder="App" aria-label="App" searchPlaceholder="Search apps" emptyText="No app matches." contentClassName="w-80" />
        <MultiCombobox value={f.outcome} onValueChange={(v) => f.set({ outcome: v })} options={outcomes}
          placeholder="Outcome" aria-label="Outcome" searchPlaceholder="Search outcomes" emptyText="No outcome matches." contentClassName="w-56" />
        <DateRange range={f.range} from={f.from} to={f.to} onChange={(v) => f.set(v)} />
        {filtered && (
          <Button variant="ghost" size="sm" onClick={() => f.set(Object.fromEntries([...listKeys, "range", "from", "to"].map((k) => [k, null])))}>
            Clear filters
          </Button>
        )}
      </div>
      {options.isError && <p className="text-muted-foreground text-sm">The filter lists can't be loaded right now. The log still shows every record.</p>}
      {events.isPending && <Skeleton className="h-64" />}
      {events.isError && <ErrorNotice error={events.error} />}
      {events.data && (
        <div className="overflow-x-auto rounded-lg border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>When</TableHead>
                <TableHead>Who</TableHead>
                <TableHead>Action</TableHead>
                <TableHead>Project</TableHead>
                <TableHead>Target</TableHead>
                <TableHead>Outcome</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.length === 0 && (
                <TableRow><TableCell colSpan={6} className="text-muted-foreground text-sm">Nothing matches these filters.</TableCell></TableRow>
              )}
              {rows.map((e) => (
                <TableRow key={e.id} className="cursor-pointer" tabIndex={0} onClick={() => setOpen(e)}
                  onKeyDown={(k) => k.key === "Enter" && setOpen(e)}>
                  <TableCell className="text-muted-foreground text-sm whitespace-nowrap">{new Date(e.occurredAt).toLocaleString()}</TableCell>
                  <TableCell className="max-w-56 truncate text-sm">{e.actorLabel}</TableCell>
                  <TableCell className="font-mono text-xs">{e.action}</TableCell>
                  <TableCell className="max-w-40 truncate text-sm">{e.projectId ? (names.projects.get(e.projectId) ?? "Deleted project") : ""}</TableCell>
                  <TableCell className="text-muted-foreground max-w-48 truncate text-sm">{targetName(e, names.apps)}</TableCell>
                  <TableCell><OutcomeBadge outcome={e.outcome} /></TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
      {events.hasNextPage && (
        <div><Button variant="outline" disabled={events.isFetchingNextPage} onClick={() => events.fetchNextPage()}>Load more</Button></div>
      )}
      <Detail event={open} onClose={() => setOpen(null)} />
    </Page>
  )
}

// What an event acted on: an app by name, from the record when the app is gone, and
// anything else by its kind.
function targetName(e: AuditEvent, apps: Map<string, string>) {
  if (e.targetType !== "app") return e.targetType.replaceAll("_", " ")
  const changes = (e.changes ?? {}) as Record<string, unknown>
  const recorded = [changes.app, changes.name].find((v): v is string => typeof v === "string")
  return apps.get(e.targetId) ?? recorded ?? "app"
}
