import { useQuery } from "@tanstack/react-query"
import { ArrowDown, ArrowDownToLine, ArrowUp, ArrowUpDown, Clock, Pause, Play, RotateCcw, Waypoints } from "lucide-react"
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from "react"
import { Area, AreaChart, CartesianGrid, Line, LineChart, ReferenceLine, XAxis, YAxis } from "recharts"

import { LineProperties, LogSearchBar, addFilter, isFilter, pickKeys, lineFields, searchText, splitFilters, toggleLevel, type FieldFilter, type Suggestion } from "@/components/log-filters"
import { useFollowScroll } from "@/hooks/use-follow-scroll"
import { ItemIcon, Value, opStyle, type ChangeItem } from "@/components/changes"
import { LogRow, levelStyle, parseLine, type Level } from "@/components/app-inspector"
import { ErrorNotice } from "@/components/page"
import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from "@/components/ui/empty"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { ChartContainer, ChartTooltip, ChartTooltipContent, type ChartConfig } from "@/components/ui/chart"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue, SelectGroup } from "@/components/ui/select"
import { Combobox, type ComboboxGroup } from "@/components/ui/combobox"
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { Skeleton } from "@/components/ui/skeleton"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import {
  api, ApiError, type DeployMarker, type ObservabilityLogs, type ObservabilityRed,
  type ObservabilityTrace, type ObservabilityTraces, type ObservabilityUsage, type RedStats, type TraceSpan, type TraceSummary, type UnavailableEnvironment,
} from "@/lib/api"
import { defaultRange, dropInstance, traceIdKeys, useFilterParams, withChanges, type FilterChanges } from "@/lib/observability-filters"
import { cn } from "@/lib/utils"

const ranges = [
  { value: "15m", label: "Last 15 min" },
  { value: "1h", label: "Last 1 hr" },
  { value: "3h", label: "Last 3 hr" },
  { value: "24h", label: "Last 24 hr" },
  { value: "7d", label: "Last 7 days" },
]

const allApps = "all"
export type Section = "metrics" | "logs" | "traces" | "alerts"

// Source is where a view reads its telemetry: one environment's routes, or the routes
// across projects with the filters that narrow them.
export type Source = {
  base: string // What /observability follows: an environment's path, or nothing across projects
  scope?: string // Query parameters every read adds, such as the projects picked
  clusterName?: string // The environment's cluster, to name when its telemetry can't be read
  envPath: (environmentId: string) => string | null // An environment's path, for a deployment's changes
}

// observabilityUrl is a read of a source. A trace is followed wherever it went, so its
// reads leave the scope out.
function observabilityUrl(source: Source, path: string, params = "", scoped = true) {
  const query = [scoped ? source.scope : "", params].filter(Boolean).join("&")
  return `${source.base}/observability/${path}${query ? `?${query}` : ""}`
}

// The view's state lives in the URL, so a link opens the same app, range, section and trace.
function useView() {
  const { params, set, edit, draft, reset, dropApp, filtered } = useFilterParams()
  const section = params.get("section")
  return {
    section: (section === "logs" || section === "traces" || section === "alerts" ? section : "metrics") as Section,
    range: ranges.some((r) => r.value === params.get("range")) ? params.get("range")! : defaultRange,
    app: params.get("oapp") ?? allApps,
    trace: params.get("trace"),
    traceAt: params.get("at"),
    traceLogs: params.get("tlog"), // Logs and Traces narrowed to one trace
    sort: (traceSorts.some((t) => t === params.get("sort")) ? params.get("sort") : "newest") as TraceSort,
    params, set, edit, draft, reset, dropApp, filtered,
  }
}

// The orders the trace list can be read in.
const traceSorts = ["newest", "oldest", "slowest", "fastest"] as const
type TraceSort = (typeof traceSorts)[number]

// A Search is what one section's search bar holds. Pills that mean the same in Logs and
// Traces are kept apart from it and shown in both: see sharedPill.
type Search = { typed: string; filters: FieldFilter[] }
type SearchBox = Search & { setFilters: (f: FieldFilter[]) => void; setTyped: (t: string) => void }

const isTraceId = (v: string) => /^[0-9a-f]{32}$/i.test(v)
// sharedPill says whether a pill follows from Logs to Traces and back: the instance, and a
// trace ID under one of traceIdKeys. The trace pill itself is shared through the URL.
const sharedPill = (f: FieldFilter) => !f.not && (f.key === "instance" || (traceIdKeys.has(f.key) && isTraceId(f.value)))

// Searches is what both search bars hold, and the pills they share.
type Searches = { logs: Search; traces: Search; shared: FieldFilter[] }

const writePill = (f: FieldFilter) => `${f.key}${f.not ? "!" : ""}=${f.value}`
// readPills reads the pills a URL holds, leaving out any the section can't filter by: a link
// may be cut short or written by hand, and one bad filter would fail the whole search.
function readPills(params: URLSearchParams, name: string, accept: (f: FieldFilter) => boolean) {
  return params.getAll(name).reduce<FieldFilter[]>((pills, v) => {
    const m = /^([^=!]+)(!?)=([\s\S]*)$/.exec(v)
    const f = m && { key: m[1], value: m[3], not: m[2] === "!" }
    return f && isFilter(f) && accept(f) ? addFilter(pills, f) : pills
  }, [])
}
const readSearches = (params: URLSearchParams): Searches => ({
  logs: { typed: params.get("lq") ?? "", filters: readPills(params, "lf", (f) => f.key !== "trace" && !sharedPill(f) && logsCanFilter(f)) },
  traces: { typed: params.get("tq") ?? "", filters: readPills(params, "tf", (f) => f.key !== "trace" && !sharedPill(f) && tracesCanFilter(f)) },
  shared: readPills(params, "pill", sharedPill),
})
const writeSearches = (s: Searches): FilterChanges => ({
  lq: s.logs.typed, lf: s.logs.filters.map(writePill),
  tq: s.traces.typed, tf: s.traces.filters.map(writePill),
  pill: s.shared.map(writePill),
})

// useSearches keeps the search bars and the URL the same. An edit is remembered at once, and
// goes to the URL a moment after typing stops, since browsers limit how often a page may
// change its address.
function useSearches({ params, set, edit, draft }: ReturnType<typeof useView>) {
  // An edit still on its way to the URL survives switching environments. Its instance
  // doesn't: that belongs to the environment left.
  const [searches, setSearches] = useState(() => {
    const p = withChanges(params, draft?.current ?? {})
    if (draft?.current) dropInstance(p)
    return readSearches(p)
  })
  useEffect(() => {
    if (!draft?.current?.pill) return
    const p = withChanges(new URLSearchParams(), draft.current)
    dropInstance(p)
    draft.current = { ...draft.current, pill: p.getAll("pill") }
  }, [draft])

  // The URL changed by other means, such as another app or going back: the bars follow it,
  // unless they hold a newer edit.
  const inUrl = JSON.stringify(writeSearches(readSearches(params)))
  const seen = useRef(inUrl)
  useEffect(() => {
    if (inUrl === seen.current) return
    seen.current = inUrl
    if (!draft?.current) setSearches(readSearches(params))
  }, [inUrl, params, draft])
  useEffect(() => {
    const t = setTimeout(() => { if (draft?.current) set({}) }, 300)
    return () => clearTimeout(t)
  }, [searches, set, draft])

  return {
    searches,
    setTyped: (sec: "logs" | "traces", typed: string) => {
      edit({ [sec === "logs" ? "lq" : "tq"]: typed })
      setSearches((cur) => ({ ...cur, [sec]: { ...cur[sec], typed } }))
    },
    setPills: (sec: "logs" | "traces", filters: FieldFilter[], shared: FieldFilter[]) => {
      edit({ [sec === "logs" ? "lf" : "tf"]: filters.map(writePill), pill: shared.map(writePill) })
      setSearches((cur) => ({ ...cur, shared, [sec]: { ...cur[sec], filters } }))
    },
    // Clears the bars, for when the URL is reset: an edit it never got would stay in them.
    clear: () => setSearches(readSearches(new URLSearchParams())),
  }
}

// useDebouncedText is the text a search bar's words search for, read a moment after typing stops.
function useDebouncedText(typed: string) {
  const [text, setText] = useState(() => searchText(typed))
  useEffect(() => {
    const t = setTimeout(() => setText(searchText(typed)), 300)
    return () => clearTimeout(t)
  }, [typed])
  return text
}

// SortHead is a column heading that sorts by its column.
function SortHead({ label, dir, onClick, className }: { label: string; dir: "asc" | "desc" | null; onClick: () => void; className?: string }) {
  const Icon = dir === "asc" ? ArrowUp : dir === "desc" ? ArrowDown : ArrowUpDown
  return (
    <TableHead className={className} aria-sort={dir === "asc" ? "ascending" : dir === "desc" ? "descending" : undefined}>
      <button type="button" onClick={onClick} className={cn("hover:text-foreground inline-flex items-center gap-1", dir && "text-foreground")}>
        {label}<Icon className={cn("size-3", !dir && "opacity-40")} />
      </button>
    </TableHead>
  )
}

// How often each range is read again while it isn't paused.
const refreshEvery = (range: string) => (range === "15m" || range === "1h" ? 15_000 : 60_000)

function rate(requests: number, seconds: number) {
  if (seconds <= 0 || requests === 0) return "0"
  const perSecond = requests / seconds
  if (perSecond >= 100) return `${Math.round(perSecond)}/s`
  if (perSecond >= 1) return `${perSecond.toFixed(1)}/s`
  return `${(perSecond * 60).toFixed(perSecond * 60 >= 10 ? 0 : 1)}/min`
}

function duration(seconds: number | null | undefined) {
  if (seconds == null) return "—"
  if (seconds === 0) return "0"
  if (seconds >= 1) return `${seconds.toFixed(seconds >= 10 ? 0 : 2)} s`
  const ms = seconds * 1000
  if (ms >= 1) return `${ms.toFixed(ms >= 100 ? 0 : 1)} ms`
  return `${Math.max(1, Math.round(ms * 1000))} µs`
}

const errorShare = (r: Pick<RedStats, "requests" | "errors">) => (r.requests > 0 ? (r.errors / r.requests) * 100 : 0)
const percent = (p: number) => `${p >= 10 || p === 0 ? p.toFixed(0) : p.toFixed(1)}%`
// Above 5% of requests failing is the default alert threshold; above 1% is worth a look.
const errorTone = (p: number) => (p >= 5 ? "text-destructive" : p >= 1 ? "text-warning" : "text-muted-foreground")

export function Notice({ title, children }: { title: string; children: ReactNode }) {
  return (
    <Empty className="border px-6 py-16">
      <EmptyHeader className="max-w-md">
        <EmptyTitle>{title}</EmptyTitle>
        <EmptyDescription>{children}</EmptyDescription>
      </EmptyHeader>
    </Empty>
  )
}

// Unread says why a cluster's telemetry couldn't be read: its agent is offline, or its
// ClickHouse refused. Both are in the server's own words.
function Unread({ error, clusterName }: { error: Error; clusterName?: string }) {
  if (!clusterName || !(error instanceof ApiError) || (error.code !== "unreachable" && error.code !== "store_error")) return <ErrorNotice error={error} />
  return (
    <Notice title={error.code === "unreachable" ? `${clusterName} can't be reached right now` : `${clusterName}'s store refused the query`}>
      {error.code === "unreachable"
        ? "This environment's telemetry is read through its cluster's agent, which isn't connected. The cluster keeps recording; it shows here once the agent is back."
        : error.message}
    </Notice>
  )
}

// Unavailable names the environments a read across projects had to leave out. What the
// clusters that answered sent is still shown.
function Unavailable({ envs }: { envs?: UnavailableEnvironment[] }) {
  if (!envs?.length) return null
  const names = envs.map((e) => `${e.projectName} / ${e.environmentName}`)
  const shown = names.length > 4 ? `${names.slice(0, 3).join(", ")} and ${names.length - 3} more` : names.join(", ")
  return (
    <p role="status" className="border-warning/40 bg-warning/10 text-foreground rounded-lg border px-3 py-2 text-sm">
      Telemetry from {shown} can't be shown right now. The rest is below.
    </p>
  )
}

function Panel({ title, value, children }: { title: string; value?: ReactNode; children: ReactNode }) {
  return (
    <div className="rounded-xl border p-4">
      <div className="mb-3 flex items-baseline justify-between gap-2">
        <p className="text-sm font-medium">{title}</p>
        {value && <p className="text-muted-foreground text-sm tabular-nums">{value}</p>}
      </div>
      {children}
    </div>
  )
}

// Three cards in an app's panel, by the panel's width: a row of three, or two side by side
// with the third as wide as both.
const compactCards = "@xl:grid-cols-2 @xl:[&>*:last-child]:col-span-2 @3xl:grid-cols-3 @3xl:[&>*:last-child]:col-span-1"

const durationConfig = {
  p50: { label: "p50", color: "var(--ctp-green)" },
  p95: { label: "p95", color: "var(--ctp-blue)" },
  p99: { label: "p99", color: "var(--ctp-mauve)" },
} satisfies ChartConfig
const requestConfig = { rps: { label: "Requests per second", color: "var(--ctp-blue)" } } satisfies ChartConfig
const errorConfig = { errorPct: { label: "Requests that failed", color: "var(--ctp-red)" } } satisfies ChartConfig
type Box = { x?: number; y?: number }
const deployVerb: Record<string, string> = { deploy: "Deployed", rollback: "Rolled back", restart: "Restarted", stop: "Stopped", start: "Started" }

// DeployFlag is the small flag at the top of a deployment's line, with its details on hover.
function DeployFlag({ x, y, marker, appName, showApp, onOpen }: { x?: number; y?: number; marker: DeployMarker; appName?: string; showApp: boolean; onOpen: () => void }) {
  if (x === undefined || y === undefined) return null
  const verb = marker.failed ? "Failed to deploy" : deployVerb[marker.kind] ?? "Deployed"
  const title = [
    `${verb}${showApp ? ` ${appName ?? "deleted app"}` : ""} · revision ${marker.revision}`,
    `${new Date(marker.time).toLocaleString()}${marker.author ? ` · ${marker.author}` : ""}`,
    marker.commit && `${marker.commit}${marker.message ? ` ${marker.message}` : ""}`,
  ].filter(Boolean).join("\n")
  return (
    <g transform={`translate(${x},${y})`} className="cursor-pointer" role="button" tabIndex={0} aria-label={`${verb}, revision ${marker.revision}. Show details`}
      onClick={onOpen} onKeyDown={(k) => (k.key === "Enter" || k.key === " ") && onOpen()}>
      <title>{title}</title>
      <rect x={-8} y={-2} width={16} height={16} fill="transparent" />
      <rect x={-3.5} y={-3.5} width={7} height={7} transform="translate(0 6) rotate(45)" fill={marker.failed ? "var(--ctp-red)" : "var(--ctp-overlay1)"} />
    </g>
  )
}

// DeployDialog tells what a deployment was and what it changed against the one before.
function DeployDialog({ source, marker, appName, onClose }: { source: Source; marker: DeployMarker | null; appName?: string; onClose: () => void }) {
  const envPath = marker ? source.envPath(marker.environmentId) : null
  const diff = useQuery({
    queryKey: ["observability", "deployment-diff", envPath, marker?.appId, marker?.id],
    queryFn: () => api.get<{ revision: number; fromRevision: number | null; items: ChangeItem[] }>(`${envPath}/apps/${marker!.appId}/deployments/${marker!.id}/diff`),
    enabled: !!marker && !!envPath,
  })
  const verb = marker ? (marker.failed ? "Failed to deploy" : deployVerb[marker.kind] ?? "Deployed") : ""
  return (
    <Dialog open={!!marker} onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-2xl">
        {marker && (
          <>
            <DialogHeader>
              <DialogTitle>{verb} {appName ?? "deleted app"} · revision {marker.revision}</DialogTitle>
              <DialogDescription>
                {new Date(marker.time).toLocaleString()} · {marker.author ? `by ${marker.author}` : "no one in particular"}
              </DialogDescription>
            </DialogHeader>
            {marker.commit && (
              <p className="text-sm"><span className="font-mono text-xs">{marker.commit}</span>{marker.message && <span className="text-muted-foreground"> {marker.message}</span>}</p>
            )}
            <h3 className="text-sm font-medium">
              Changes{diff.data ? (diff.data.fromRevision ? ` since revision ${diff.data.fromRevision}` : " (first deployment)") : ""}
            </h3>
            {diff.isError && <ErrorNotice error={diff.error} />}
            {diff.isPending && <Skeleton className="h-24" />}
            {diff.data && diff.data.items.length === 0 && <p className="text-muted-foreground text-sm">Nothing in the app's settings, variables or secrets changed. It was deployed again as it was.</p>}
            {diff.data && diff.data.items.length > 0 && (
              <div className="rounded-lg border px-3 pb-2">
                <div className="text-muted-foreground grid grid-cols-[minmax(0,1.1fr)_minmax(0,1fr)_minmax(0,1fr)] gap-2 py-2 text-xs">
                  <span>Change</span><span>Before</span><span>After</span>
                </div>
                {diff.data.items.map((it) => {
                  const st = opStyle[it.op]
                  return (
                    <div key={it.key} className="grid grid-cols-[minmax(0,1.1fr)_minmax(0,1fr)_minmax(0,1fr)] items-center gap-2 py-1">
                      <span className={cn("flex min-w-0 items-center gap-1.5 text-xs", st.text)}>
                        <span aria-hidden className="w-2 font-mono">{st.sign}</span>
                        <ItemIcon kind={it.kind} />
                        <span className="text-foreground truncate font-mono" title={it.name}>{it.name}</span>
                      </span>
                      <Value text={it.from} kind={it.kind} className={it.op === "remove" ? "line-through decoration-destructive/60" : undefined} />
                      {it.op === "remove" ? <div className="text-muted-foreground px-2 text-xs italic">removed</div> : <Value text={it.to} kind={it.kind} className={st.to} />}
                    </div>
                  )
                })}
              </div>
            )}
          </>
        )}
      </DialogContent>
    </Dialog>
  )
}

const splitLabel: Record<string, string> = { app: "App", route: "Route", status: "Status" }
type GroupSortKey = "label" | "requests" | "errors" | "p50" | "p95" | "p99"

// Metrics charts the requests apps served and, whether or not they served any, what they use.
// compact is for an app's panel: what it uses comes first, and the split by route or status is
// left to the Observability view.
function Metrics({ source, app, range, paused, names, onApp, compact }: {
  source: Source; app: string; range: string; paused: boolean; names: Map<string, string>; onApp: (id: string) => void; compact?: boolean
}) {
  // With every app shown, the split defaults to apps; within one, to its routes.
  const [chosen, setBy] = useState<string | null>(null)
  const by = chosen === "app" && app !== allApps ? "route" : chosen ?? (app === allApps ? "app" : "route")
  const red = useQuery({
    queryKey: ["observability", "red", source.base, source.scope, app, range, by],
    queryFn: () => api.get<ObservabilityRed>(observabilityUrl(source, "red", `range=${range}&by=${by}${app === allApps ? "" : `&app=${app}`}`)),
    refetchInterval: paused ? false : refreshEvery(range),
    placeholderData: (prev) => prev,
  })
  const [picked, setPicked] = useState<DeployMarker | null>(null)
  // The split's rows come busiest first; any column can sort them instead.
  const [groupSort, setGroupSort] = useState<{ key: GroupSortKey; desc: boolean }>({ key: "requests", desc: true })
  const sortGroups = (key: GroupSortKey) => setGroupSort((cur) => ({ key, desc: cur.key === key ? !cur.desc : key !== "label" }))
  const dirOf = (key: GroupSortKey) => (groupSort.key === key ? (groupSort.desc ? "desc" : "asc") : null)
  // Deployments in the range, drawn as markers on the charts. Charts still draw without them.
  const deploys = useQuery({
    queryKey: ["observability", "deployments", source.base, source.scope, app, range],
    queryFn: () => api.get<{ deployments: DeployMarker[] }>(observabilityUrl(source, "deployments", `range=${range}${app === allApps ? "" : `&app=${app}`}`)),
    refetchInterval: paused ? false : refreshEvery(range),
    placeholderData: (prev) => prev,
  })
  const d = red.data
  const rows = useMemo(() => (d?.total?.points ?? []).map((p) => ({
    t: Date.parse(p.t),
    rps: p.requests / (d?.stepSeconds || 60),
    errorPct: p.requests > 0 ? (p.errors / p.requests) * 100 : 0,
    p50: p.p50 == null ? null : p.p50 * 1000, p95: p.p95 == null ? null : p.p95 * 1000, p99: p.p99 == null ? null : p.p99 * 1000,
  })), [d])
  // When the cluster can't be read at all, that is said once, for usage too.
  if (red.isError) return <Unread error={red.error} clusterName={source.clusterName} />
  const usage = <Usage source={source} app={app} range={range} paused={paused} compact={compact} told={d?.unavailable} />
  if (!d) return <div className="grid gap-4">{compact && usage}<Skeleton className="h-64" />{!compact && usage}</div>
  if (!d.total) {
    return (
      <div className="grid gap-4">
        <Unavailable envs={d.unavailable} />
        {compact && usage}
        <Notice title="No requests in this time">Requests the {app !== allApps ? "app" : source.base ? "environment's apps" : "apps"} served show up here about a minute after they happen.</Notice>
        {!compact && usage}
      </div>
    )
  }
  const from = Date.parse(d.from), to = Date.parse(d.to)
  const seconds = (to - from) / 1000
  const tick = (t: number) => new Date(t).toLocaleString([], seconds > 86_400 ? { month: "short", day: "numeric" } : { hour: "2-digit", minute: "2-digit" })
  const axis = <XAxis dataKey="t" type="number" scale="time" domain={[from, to]} tickLine={false} axisLine={false} tickMargin={8} minTickGap={40} tickFormatter={tick} />
  const tooltip = (format: (v: number) => string, config: ChartConfig) => (
    <ChartTooltip content={<ChartTooltipContent
      labelFormatter={(_, payload) => (payload?.[0] ? new Date(payload[0].payload.t as number).toLocaleString() : "")}
      formatter={(value, name) => (
        <span className="flex w-full justify-between gap-4">
          <span className="text-muted-foreground">{config[name as string]?.label ?? name}</span>
          <span className="font-mono tabular-nums">{format(Number(value))}</span>
        </span>
      )} />} />
  )
  const markers = (deploys.data?.deployments ?? [])
    .map((m) => ({ ...m, t: Date.parse(m.time) }))
    .filter((m) => m.t >= from && m.t <= to)
    .map((m) => (
      <ReferenceLine key={m.id} x={m.t} ifOverflow="hidden" stroke={m.failed ? "var(--ctp-red)" : "var(--ctp-overlay1)"} strokeDasharray="4 3" strokeWidth={1.25}
        label={{ position: "insideTopRight", content: (p: { viewBox?: unknown }) => <DeployFlag x={(p.viewBox as Box | undefined)?.x} y={(p.viewBox as Box | undefined)?.y} marker={m} appName={names.get(m.appId)} showApp={app === allApps} onOpen={() => setPicked(m)} /> }} />
    ))
  const peak = Math.max(1, ...d.groups.map((g) => g.requests))
  const labelOf = (g: RedStats & { key: string }) => (by === "app" ? names.get(g.key) ?? "deleted app" : g.key)
  const sortValue = (g: RedStats & { key: string }): number | string | null =>
    groupSort.key === "label" ? labelOf(g) : groupSort.key === "requests" ? g.requests : groupSort.key === "errors" ? errorShare(g) : g[groupSort.key] ?? null
  // Rows with nothing to sort by go last either way.
  const groups = [...d.groups].sort((a, b) => {
    const x = sortValue(a), y = sortValue(b)
    if (x === null || y === null) return x === y ? 0 : x === null ? 1 : -1
    const c = typeof x === "string" ? x.localeCompare(y as string) : x - (y as number)
    return groupSort.desc ? -c : c
  })
  const requests = (
    <Panel title="Requests" value={rate(d.total.requests, seconds)}>
      <ChartContainer config={requestConfig} className="aspect-auto h-52 w-full">
        <AreaChart data={rows} margin={{ left: 0, right: 8, top: 8 }}>
          <CartesianGrid vertical={false} />
          {axis}
          <YAxis tickLine={false} axisLine={false} width={44} tickFormatter={(v: number) => (v >= 10 ? v.toFixed(0) : v.toFixed(1))} />
          {tooltip((v) => `${v.toFixed(v >= 10 ? 0 : 2)}/s`, requestConfig)}
          {markers}
          <Area dataKey="rps" type="monotone" stroke="var(--color-rps)" fill="var(--color-rps)" fillOpacity={0.15} strokeWidth={2} isAnimationActive={false} />
        </AreaChart>
      </ChartContainer>
    </Panel>
  )
  const errors = (
    <Panel title="Errors" value={percent(errorShare(d.total))}>
      <ChartContainer config={errorConfig} className="aspect-auto h-52 w-full">
        <AreaChart data={rows} margin={{ left: 0, right: 8, top: 8 }}>
          <CartesianGrid vertical={false} />
          {axis}
          <YAxis tickLine={false} axisLine={false} width={44} domain={[0, (max: number) => Math.max(5, Math.ceil(max))]} tickFormatter={(v: number) => `${v}%`} />
          {tooltip((v) => percent(v), errorConfig)}
          {markers}
          <Area dataKey="errorPct" type="monotone" stroke="var(--color-errorPct)" fill="var(--color-errorPct)" fillOpacity={0.2} strokeWidth={2} isAnimationActive={false} />
        </AreaChart>
      </ChartContainer>
    </Panel>
  )
  const responseTime = (
    <Panel title="Response time" value={`p95 ${duration(d.total.p95)}`}>
      <ChartContainer config={durationConfig} className="aspect-auto h-52 w-full">
        <LineChart data={rows} margin={{ left: 0, right: 8, top: 8 }}>
          <CartesianGrid vertical={false} />
          {axis}
          <YAxis tickLine={false} axisLine={false} width={56} tickFormatter={(v: number) => duration(v / 1000)} />
          {tooltip((v) => duration(v / 1000), durationConfig)}
          {markers}
          {(["p50", "p95", "p99"] as const).map((k) => (
            <Line key={k} dataKey={k} type="monotone" stroke={`var(--color-${k})`} strokeWidth={k === "p95" ? 2 : 1.5} dot={false} connectNulls={false} isAnimationActive={false} />
          ))}
        </LineChart>
      </ChartContainer>
    </Panel>
  )
  return (
    <div className="grid gap-4">
      <Unavailable envs={d.unavailable} />
      <DeployDialog source={source} marker={picked} appName={picked ? names.get(picked.appId) : undefined} onClose={() => setPicked(null)} />
      {compact && usage}
      <div className={cn("grid gap-4", compact ? compactCards : "xl:grid-cols-3")}>
        {compact ? <>{responseTime}{requests}{errors}</> : <>{requests}{errors}{responseTime}</>}
      </div>
      {!compact && usage}
      {!compact && <div className="rounded-xl border">
        <div className="flex items-center justify-between gap-2 border-b px-4 py-2.5">
          <p className="text-sm font-medium">By {splitLabel[by].toLowerCase()}</p>
          <Select value={by} onValueChange={setBy}>
            <SelectTrigger size="sm" className="w-auto" aria-label="Split requests by"><SelectValue /></SelectTrigger>
            <SelectContent align="end">
              <SelectGroup>
                {app === allApps && <SelectItem value="app">Split by app</SelectItem>}
                <SelectItem value="route">Split by route</SelectItem>
                <SelectItem value="status">Split by status</SelectItem>
              </SelectGroup>
            </SelectContent>
          </Select>
        </div>
        <Table>
          <TableHeader>
            <TableRow>
              <SortHead label={splitLabel[by]} dir={dirOf("label")} onClick={() => sortGroups("label")} />
              <TableHead className="w-1/4">Share of requests</TableHead>
              <SortHead label="Requests" className="text-right" dir={dirOf("requests")} onClick={() => sortGroups("requests")} />
              <SortHead label="Errors" className="text-right" dir={dirOf("errors")} onClick={() => sortGroups("errors")} />
              <SortHead label="p50" className="text-right" dir={dirOf("p50")} onClick={() => sortGroups("p50")} />
              <SortHead label="p95" className="text-right" dir={dirOf("p95")} onClick={() => sortGroups("p95")} />
              <SortHead label="p99" className="text-right" dir={dirOf("p99")} onClick={() => sortGroups("p99")} />
            </TableRow>
          </TableHeader>
          <TableBody>
            {groups.map((g) => {
              const share = errorShare(g)
              const label = labelOf(g)
              return (
                <TableRow key={g.key} className={cn(by === "app" && "cursor-pointer")} onClick={by === "app" ? () => onApp(g.key) : undefined}
                  title={by === "app" ? `Show ${label} only` : g.key}>
                  <TableCell className={cn("max-w-0 truncate", by === "app" ? "font-medium" : "font-mono text-xs")}>{label}</TableCell>
                  <TableCell><div className="bg-muted h-1.5 overflow-hidden rounded-full"><div className="bg-primary h-full rounded-full" style={{ width: `${(g.requests / peak) * 100}%` }} /></div></TableCell>
                  <TableCell className="text-right tabular-nums">{rate(g.requests, seconds)}</TableCell>
                  <TableCell className={cn("text-right tabular-nums", errorTone(share))}>{percent(share)}</TableCell>
                  <TableCell className="text-right tabular-nums">{duration(g.p50)}</TableCell>
                  <TableCell className="text-right tabular-nums">{duration(g.p95)}</TableCell>
                  <TableCell className="text-right tabular-nums">{duration(g.p99)}</TableCell>
                </TableRow>
              )
            })}
          </TableBody>
        </Table>
        {d.moreGroups > 0 && <p className="text-muted-foreground border-t px-4 py-2 text-xs">The {d.groups.length} busiest are shown. {d.moreGroups} more had requests.</p>}
      </div>}
      {!compact && <p className="text-muted-foreground text-xs">Requests the apps served, counted in full whatever the trace sampling. A request fails when it's answered with a 5xx or an RPC error. Dashed lines mark deployments (red when one failed); click the flag at the top of one for its details and changes. {app === allApps ? "CPU and memory add up every instance" : "CPU and memory are per instance"}, and network is all the traffic in and out of the {app === allApps ? "apps" : "app"}, other apps' included.</p>}
    </div>
  )
}

const cpuConfig = {
  cpuMax: { label: "Busiest instance", color: "var(--ctp-peach)" },
  cpuAvg: { label: "Average", color: "var(--ctp-blue)" },
  cpuTotal: { label: "All instances", color: "var(--ctp-blue)" },
} satisfies ChartConfig
const memoryConfig = {
  memoryMax: { label: "Busiest instance", color: "var(--ctp-peach)" },
  memoryAvg: { label: "Average", color: "var(--ctp-blue)" },
  memoryTotal: { label: "All instances", color: "var(--ctp-blue)" },
} satisfies ChartConfig
const networkConfig = {
  networkIn: { label: "In (ingress)", color: "var(--ctp-teal)" },
  networkOut: { label: "Out (egress)", color: "var(--ctp-mauve)" },
} satisfies ChartConfig
type UsageKey = keyof typeof cpuConfig | keyof typeof memoryConfig | keyof typeof networkConfig

const cores = (m: number) => (m >= 1000 ? `${(m / 1000).toFixed(m >= 10_000 ? 0 : 1)} cores` : `${Math.round(m)}m`)
function bytes(b: number) {
  if (b >= 1 << 30) return `${(b / (1 << 30)).toFixed(1)} GiB`
  return `${Math.round(b / (1 << 20))} MiB`
}
function bytesPerSecond(b: number) {
  const units = ["B/s", "KiB/s", "MiB/s", "GiB/s"]
  let i = 0
  while (b >= 1024 && i < units.length - 1) { b /= 1024; i++ }
  return `${b.toFixed(i === 0 || b >= 10 ? 0 : 1)} ${units[i]}`
}

// Usage charts the CPU, memory and network traffic of what is shown. CPU and memory of one app
// are per instance, against what each is given: its CPU request and its memory limit, past
// which it's restarted. Of several apps, which are given different amounts, they are totals.
// told are the environments the page already says can't be shown.
function Usage({ source, app, range, paused, compact, told }: { source: Source; app: string; range: string; paused: boolean; compact?: boolean; told?: UnavailableEnvironment[] }) {
  const usage = useQuery({
    queryKey: ["observability", "usage", source.base, source.scope, app, range],
    queryFn: () => api.get<ObservabilityUsage>(observabilityUrl(source, "usage", `range=${range}${app === allApps ? "" : `&app=${app}`}`)),
    refetchInterval: paused ? false : refreshEvery(range),
    placeholderData: (prev) => prev,
  })
  const u = usage.data
  // The reason stays out of the page; it's for whoever looks into it.
  useEffect(() => { if (usage.error) console.error("CPU, memory and network can't be read:", usage.error) }, [usage.error])
  const rows = useMemo(() => (u?.points ?? []).map((p) => ({ ...p, t: Date.parse(p.t) })), [u])
  if (usage.isError) return <Notice title="CPU, memory and network can't be shown right now">They show here again once they can be read.</Notice>
  if (!u) return <Skeleton className="h-64" />
  const missing = <Unavailable envs={u.unavailable?.filter((e) => !told?.some((t) => t.environmentId === e.environmentId))} />
  if (rows.length === 0) {
    return (
      <div className="grid gap-4">
        {missing}
        <Notice title="No CPU, memory or network readings in this time">
          They show up a minute or two after {app === allApps ? "an app" : "the app"} starts running. If they don't, ask your platform team.
        </Notice>
      </div>
    )
  }
  const from = Date.parse(u.from), to = Date.parse(u.to)
  const tick = (t: number) => new Date(t).toLocaleString([], to - from > 86_400_000 ? { month: "short", day: "numeric" } : { hour: "2-digit", minute: "2-digit" })
  const latest = (key: UsageKey) => rows.findLast((r) => r[key] != null)?.[key]
  const of = (now: number | null | undefined, limit: number | null, fmt: (n: number) => string) =>
    now == null ? undefined : limit ? `${fmt(now)} of ${fmt(limit)}` : fmt(now)
  const panel = (title: string, value: ReactNode, config: ChartConfig, lines: UsageKey[], format: (v: number) => string, limit?: { at: number | null; label: string; color: string }) => (
    <Panel title={title} value={value}>
      {lines.every((k) => latest(k) == null) ? (
        <p className="text-muted-foreground flex h-52 items-center justify-center text-sm">No readings in this time</p>
      ) : (
        <ChartContainer config={config} className="aspect-auto h-52 w-full">
          <LineChart data={rows} margin={{ left: 0, right: 8, top: 8 }}>
            <CartesianGrid vertical={false} />
            <XAxis dataKey="t" type="number" scale="time" domain={[from, to]} tickLine={false} axisLine={false} tickMargin={8} minTickGap={40} tickFormatter={tick} />
            <YAxis tickLine={false} axisLine={false} width={format === bytesPerSecond ? 80 : 68} tickFormatter={format} />
            <ChartTooltip content={<ChartTooltipContent
              labelFormatter={(_, payload) => (payload?.[0] ? new Date(payload[0].payload.t as number).toLocaleString() : "")}
              formatter={(v, name) => (
                <span className="flex w-full justify-between gap-4">
                  <span className="text-muted-foreground">{config[name as string]?.label ?? name}</span>
                  <span className="font-mono tabular-nums">{format(Number(v))}</span>
                </span>
              )} />} />
            {limit?.at && (
              <ReferenceLine y={limit.at} ifOverflow="extendDomain" stroke={limit.color} strokeDasharray="4 3" strokeWidth={1.25}
                label={{ value: limit.label, position: "insideTopRight", fill: limit.color, fontSize: 11 }} />
            )}
            {lines.map((k) => (
              <Line key={k} dataKey={k} type="monotone" stroke={`var(--color-${k})`} strokeWidth={k.endsWith("Avg") ? 1.5 : 2} dot={false} connectNulls={false} isAnimationActive={false} />
            ))}
          </LineChart>
        </ChartContainer>
      )}
    </Panel>
  )
  const several = app === allApps
  const cpu: UsageKey[] = several ? ["cpuTotal"] : ["cpuAvg", "cpuMax"]
  const memory: UsageKey[] = several ? ["memoryTotal"] : ["memoryAvg", "memoryMax"]
  const received = latest("networkIn"), sent = latest("networkOut")
  const flow = (now: number | null | undefined, label: string, color: string) => (
    <span className="inline-flex items-center gap-1.5"><span aria-hidden className="size-2 rounded-full" style={{ background: color }} />{bytesPerSecond(now ?? 0)} {label}</span>
  )
  return (
    <div className="grid gap-4">
      {missing}
      <div className={cn("grid gap-4", compact ? compactCards : "xl:grid-cols-3")}>
        {panel("CPU", of(latest(several ? "cpuTotal" : "cpuMax"), u.cpuRequestMillicores, cores), cpuConfig, cpu, cores, { at: u.cpuRequestMillicores, label: "Request", color: "var(--ctp-overlay1)" })}
        {panel("Memory", of(latest(several ? "memoryTotal" : "memoryMax"), u.memoryLimitBytes, bytes), memoryConfig, memory, bytes, { at: u.memoryLimitBytes, label: "Limit", color: "var(--ctp-red)" })}
        {panel("Network", received == null && sent == null ? undefined
          : <span className="flex flex-wrap justify-end gap-x-3">{flow(received, "in", networkConfig.networkIn.color)}{flow(sent, "out", networkConfig.networkOut.color)}</span>, networkConfig, ["networkIn", "networkOut"], bytesPerSecond)}
      </div>
    </div>
  )
}

// ---- Logs

const shownLevels: (Level | "unknown")[] = ["fatal", "error", "warn", "info", "debug", "trace", "unknown"]
const instanceColors = ["text-ctp-sky", "text-ctp-mauve", "text-ctp-green", "text-ctp-yellow", "text-ctp-pink", "text-ctp-teal", "text-ctp-peach", "text-ctp-lavender"]
type Line = ObservabilityLogs["lines"][number]
// How many lines the view keeps; older ones are read again when scrolled back to.
const maxLines = 500
const pageSize = 200
const followEvery = 4000
const lineKey = (l: Line) => `${l.cursor}:${l.instance}:${l.body.length}`

// useLogStream reads a search's newest lines, then keeps adding newer ones while it
// isn't paused, and reads older ones on request. Lines are kept oldest first.
function useLogStream(source: Source, query: string, paused: boolean) {
  const [lines, setLines] = useState<Line[]>([])
  const [unavailable, setUnavailable] = useState<UnavailableEnvironment[]>([])
  const [facets, setFacets] = useState<Pick<ObservabilityLogs, "levels" | "instances" | "fields">>({})
  const [hasOlder, setHasOlder] = useState(false)
  const [loading, setLoading] = useState(true)
  const [loadingOlder, setLoadingOlder] = useState(false)
  const [error, setError] = useState<Error | null>(null)
  const [arrived, setArrived] = useState(0) // Lines added at the bottom by the last read
  const generation = useRef(0)
  const linesRef = useRef<Line[]>([])
  linesRef.current = lines

  const reset = useCallback(async () => {
    const gen = ++generation.current
    setLoading(true)
    try {
      const r = await api.get<ObservabilityLogs>(observabilityUrl(source, "logs", `${query}&limit=${pageSize}`))
      if (gen !== generation.current) return
      setLines([...r.lines].reverse())
      setUnavailable(r.unavailable ?? [])
      setFacets({ levels: r.levels, instances: r.instances, fields: r.fields })
      setHasOlder(r.more)
      setError(null)
      setArrived(0)
    } catch (e) {
      if (gen === generation.current) setError(e as Error)
    } finally {
      if (gen === generation.current) setLoading(false)
    }
  }, [source, query])

  useEffect(() => { void reset() }, [reset])

  useEffect(() => {
    if (paused || loading || error) return
    const timer = setInterval(async () => {
      const gen = generation.current
      const newest = linesRef.current[linesRef.current.length - 1]
      if (!newest) return void reset()
      try {
        const r = await api.get<ObservabilityLogs>(observabilityUrl(source, "logs", `${query}&limit=500&after=${newest.cursor}`))
        if (gen !== generation.current) return
        setUnavailable(r.unavailable ?? [])
        if (r.more) return void reset() // Too far behind to catch up line by line.
        if (r.lines.length === 0) return
        const seen = new Set(linesRef.current.slice(-1000).map(lineKey))
        const fresh = r.lines.filter((l) => !seen.has(lineKey(l)))
        setLines((cur) => {
          const next = [...cur, ...fresh]
          if (next.length > maxLines) setHasOlder(true)
          return next.slice(-maxLines)
        })
        setArrived(fresh.length)
      } catch (e) {
        if (gen === generation.current) setError(e as Error)
      }
    }, followEvery)
    return () => clearInterval(timer)
  }, [source, query, paused, loading, error, reset])

  const loadOlder = useCallback(async () => {
    const oldest = linesRef.current[0]
    if (!oldest || loadingOlder || !hasOlder) return
    const gen = generation.current
    setLoadingOlder(true)
    try {
      const r = await api.get<ObservabilityLogs>(observabilityUrl(source, "logs", `${query}&limit=${pageSize}&before=${oldest.cursor}`))
      if (gen !== generation.current) return
      setLines((cur) => [...[...r.lines].reverse(), ...cur])
      setHasOlder(r.more)
      setArrived(0)
    } catch (e) {
      if (gen === generation.current) setError(e as Error)
    } finally {
      setLoadingOlder(false)
    }
  }, [source, query, hasOlder, loadingOlder])

  return { lines, facets, hasOlder, loading, loadingOlder, error, arrived, unavailable, loadOlder, retry: reset }
}

// LineDetails is what an open line adds to the log row: its properties, each one a filter,
// and a way to its trace.
function LineDetails({ line, onFilter, onTrace }: { line: Line; onFilter: (f: FieldFilter) => void; onTrace?: () => void }) {
  const props = useMemo(() => lineFields(parseLine(0, line.instance, line.time, line.body)), [line])
  if (props.length === 0 && !onTrace) return null
  return (
    <div className="bg-ctp-mantle border-ctp-surface0/70 grid gap-2 border-b px-3 pb-3 pl-[8.5rem] font-sans text-xs">
      {onTrace && (
        <div><Button variant="outline" size="xs" className="h-6 px-2 text-[11px]" onClick={onTrace}><Waypoints /> Open trace {line.traceId?.slice(0, 8)}</Button></div>
      )}
      <LineProperties props={props} onFilter={onFilter} />
    </div>
  )
}

// Only a whole trace ID narrows the lines, and one instance at a time.
const logsCanFilter = (f: FieldFilter) => (f.key === "trace" ? !f.not && isTraceId(f.value) : f.key === "instance" ? !f.not : true)

function Logs({ source, app, range, paused, names, onTrace, search }: {
  source: Source; app: string; range: string; paused: boolean; names: Map<string, string>; onTrace: (traceId: string, at: string) => void
  search: SearchBox
}) {
  const { typed, setTyped, filters, setFilters } = search
  const text = useDebouncedText(typed)
  const traceId = filters.find((f) => f.key === "trace")?.value.toLowerCase()
  const want = splitFilters(filters.filter((f) => f.key !== "trace"))
  const { fields, instance } = want
  // Levels left out are sent as the levels kept.
  const levels = want.notLevels.length > 0
    ? (want.levels.length ? want.levels : shownLevels).filter((l) => !want.notLevels.includes(l))
    : want.levels
  const [open, setOpen] = useState<Set<string>>(new Set())
  const [unseen, setUnseen] = useState(0)
  const { box, follow, followRef, setFollow, toBottom, onScroll: followScroll, paneProps } = useFollowScroll()
  const params = new URLSearchParams({ range })
  if (app !== allApps) params.set("app", app)
  if (instance) params.set("instance", instance)
  if (levels.length > 0) params.set("level", levels.join(","))
  if (text) params.set("q", text)
  for (const f of fields) params.append("field", `${f.key}${f.not ? "!" : ""}=${f.value}`)
  if (traceId) params.set("trace", traceId)
  const query = params.toString()
  // Not following pauses the stream, so the lines being read hold still.
  const stream = useLogStream(source, query, paused || !follow)
  const { lines, facets } = stream
  // The properties the search bar offers. A narrower search finds fewer, so the ones seen
  // stay offered until the app changes.
  const [keys, setKeys] = useState<string[]>([])
  useEffect(() => setKeys([]), [app])
  useEffect(() => {
    if (facets.fields?.length) setKeys((cur) => [...new Set([...facets.fields!, ...cur])].slice(0, 200))
  }, [facets.fields])

  // A new search starts at its newest lines.
  useEffect(() => { setFollow(true); setUnseen(0); setOpen(new Set()) }, [query, setFollow])

  // Following keeps the newest line in view; otherwise new lines are counted.
  useLayoutEffect(() => {
    const el = box.current
    if (!el) return
    if (followRef.current) el.scrollTop = el.scrollHeight
    else if (stream.arrived) setUnseen((n) => n + stream.arrived)
  }, [lines, stream.arrived, box, followRef])

  // Older lines go in above, so the view keeps its place while they do.
  const heightBefore = useRef<number | null>(null)
  useLayoutEffect(() => {
    const el = box.current
    if (el && heightBefore.current !== null) {
      el.scrollTop += el.scrollHeight - heightBefore.current
      heightBefore.current = null
    }
  }, [lines, box])

  function onScroll() {
    const el = box.current
    if (!el) return
    if (followScroll()) setUnseen(0)
    if (el.scrollTop < 48 && stream.hasOlder && !stream.loadingOlder) {
      heightBefore.current = el.scrollHeight
      void stream.loadOlder()
    }
  }

  function toggleFollow() {
    setFollow(!follow)
    if (!follow) { setUnseen(0); toBottom() }
  }

  // Opening a line stops following, so new lines don't push it out of view.
  function toggle(key: string) {
    if (!open.has(key)) setFollow(false)
    setOpen((s) => { const n = new Set(s); if (n.has(key)) n.delete(key); else n.add(key); return n })
  }
  const addField = (f: FieldFilter) => { if (logsCanFilter(f)) setFilters(addFilter(filters, f)) }
  const levelShown = (l: string) => (want.levels.length === 0 || want.levels.includes(l)) && !want.notLevels.includes(l)
  // What the search bar suggests after key=.
  const values = (key: string): Suggestion[] => {
    if (key === "level") return shownLevels.map((l) => ({ value: l, hint: l === "unknown" ? "no level" : (facets.levels?.[l] ?? 0).toLocaleString() }))
    if (key === "instance") return (facets.instances ?? []).map((i) => ({ value: i }))
    if (key === "trace") return [...new Set(lines.map((l) => l.traceId).filter(Boolean) as string[])].reverse().slice(0, 40).map((value) => ({ value }))
    // Any other property: the values the lines shown have for it, the most common first.
    const counts = new Map<string, number>()
    for (const l of lines) {
      const v = lineFields(parseLine(0, l.instance, l.time, l.body)).find(([k]) => k === key)?.[1]
      if (v !== undefined && v.length <= 200) counts.set(v, (counts.get(v) ?? 0) + 1)
    }
    return [...counts.entries()].sort((a, b) => b[1] - a[1]).slice(0, 40).map(([value, n]) => ({ value, hint: n.toLocaleString() }))
  }

  // With every app listed, a line is told apart by its app; within one app, by its instance.
  const mixed = app === allApps
  const colorOf = useMemo(() => {
    const keys = [...new Set(lines.map((l) => (mixed ? l.appId : l.instance)))].sort()
    return (key: string) => instanceColors[keys.indexOf(key) % instanceColors.length]
  }, [lines, mixed])
  if (stream.error) return <Unread error={stream.error} clusterName={source.clusterName} />
  const filtered = text || filters.length > 0
  return (
    <div className="flex min-h-0 flex-1 flex-col gap-3">
      <Unavailable envs={stream.unavailable} />
      <div className="flex flex-wrap items-center gap-2">
        <LogSearchBar filters={filters} onFiltersChange={setFilters} text={typed} onTextChange={setTyped} canFilter={logsCanFilter}
          keys={keys} specialKeys={pickKeys("level", "instance", "trace")} values={values}
          pillLabel={(f) => (f.key === "trace" && f.value.length > 12 ? `${f.value.slice(0, 12)}…` : f.key === "level" && f.value === "unknown" ? "no level" : undefined)} />
      </div>
      <div className="flex flex-wrap items-center gap-1.5">
        {shownLevels.filter((l) => (facets.levels?.[l] ?? 0) > 0 || want.levels.includes(l)).map((l) => (
          <button key={l} type="button" aria-pressed={want.levels.includes(l)} title={`Only ${l === "unknown" ? "lines with no level" : `${l} lines`}`}
            onClick={() => setFilters(toggleLevel(filters, l))}
            className={cn("dark rounded px-2 py-0.5 text-[11px] font-semibold uppercase transition-opacity",
              l === "unknown" ? "bg-ctp-surface0 text-ctp-subtext0" : levelStyle[l],
              !levelShown(l) && "opacity-40")}>
            {l === "unknown" ? "no level" : l} <span className="font-normal tabular-nums opacity-80">{(facets.levels?.[l] ?? 0).toLocaleString()}</span>
          </button>
        ))}
        <span className="text-muted-foreground ml-auto flex items-center gap-2 text-xs">
          <span className={cn("size-2 rounded-full", paused || !follow ? "bg-muted-foreground" : "bg-success")} />
          {paused || !follow ? "Paused" : "Live"} <span className="tabular-nums">· {lines.length.toLocaleString()} lines</span>
        </span>
        <Button variant={follow ? "default" : "outline"} size="sm" aria-pressed={follow} onClick={toggleFollow}>
          <ArrowDownToLine />{follow ? "Following" : unseen ? `Follow (${unseen} new)` : "Follow logs"}
        </Button>
      </div>
      <div ref={box} onScroll={onScroll} {...paneProps}
        className="dark bg-ctp-crust text-foreground border-border min-h-80 min-w-0 flex-1 overflow-y-auto overscroll-contain rounded-lg border font-mono text-[12.5px] leading-5 shadow-inner focus-visible:outline-none">
        {stream.loading && lines.length === 0 ? (
          <p className="text-ctp-overlay1 px-4 py-6 text-center">Loading…</p>
        ) : lines.length === 0 ? (
          <p className="text-ctp-overlay1 px-4 py-6 text-center">{filtered ? "Nothing matches these filters in this time." : "No log lines in this time."}</p>
        ) : (
          <>
            <p className="text-ctp-overlay1 px-4 py-2 text-center font-sans text-xs">
              {stream.loadingOlder ? "Loading older lines…" : stream.hasOlder ? "Scroll up for older lines" : "That's every line in this time."}
            </p>
            {lines.map((l) => {
              const key = lineKey(l)
              const isOpen = open.has(key)
              return (
                <div key={key}>
                  <LogRow line={parseLine(0, l.instance, l.time, l.body)} open={isOpen} onToggle={() => toggle(key)}
                    query={text.toLowerCase()} color={colorOf(mixed ? l.appId : l.instance)} label={mixed ? names.get(l.appId) ?? "deleted app" : undefined} />
                  {isOpen && <LineDetails line={l} onFilter={addField} onTrace={l.traceId ? () => onTrace(l.traceId!, l.cursor) : undefined} />}
                </div>
              )
            })}
          </>
        )}
      </div>
    </div>
  )
}

// ---- Traces

// traceKeys are what the requests' search bar filters by besides a span attribute.
const traceKeys: Record<string, string> = {
  method: "The HTTP method",
  route: "The route or path",
  status: "The response status",
  instance: "The instance that served it",
  trace: "The trace ID",
  failed: "true or false",
  min_duration: "At least this slow",
}

// durationMs reads a duration typed as 250, 250ms, 1.5s or 2m, in milliseconds.
function durationMs(v: string): number | null {
  const m = /^(\d+(?:\.\d+)?)(ms|s|m)?$/i.exec(v.trim())
  if (!m) return null
  const unit = (m[2] ?? "ms").toLowerCase()
  return Math.round(Number(m[1]) * (unit === "m" ? 60000 : unit === "s" ? 1000 : 1))
}

const ms = (v: number) => duration(v / 1000)

function StatusChip({ status, error }: { status: string; error: boolean }) {
  return <span className={cn("rounded px-1.5 py-0.5 font-mono text-[11px]", error ? "bg-destructive/15 text-destructive" : "bg-muted text-muted-foreground")}>{status || (error ? "error" : "ok")}</span>
}

// A failed or min_duration pill the requests can't be filtered by stays text to fix, and
// so does a trace pill without a whole trace ID.
const tracesCanFilter = (f: FieldFilter) =>
  f.key === "failed" ? ["true", "false"].includes(f.value.toLowerCase())
    : f.key === "min_duration" ? !f.not && durationMs(f.value) !== null
    : f.key === "trace" ? !f.not && isTraceId(f.value)
    : true

function Traces({ source, app, range, paused, names, onOpen, search, sort, onSort }: {
  source: Source; app: string; range: string; paused: boolean; names: Map<string, string>; onOpen: (t: TraceSummary) => void
  search: SearchBox; sort: TraceSort; onSort: (s: TraceSort) => void
}) {
  const { typed, setTyped, filters, setFilters } = search
  const text = useDebouncedText(typed)
  const failed = filters.find((f) => f.key === "failed")
  const minPill = filters.find((f) => f.key === "min_duration")
  // A trace ID that came from a log property filters by the trace.
  const fields = filters.filter((f) => f.key !== "failed" && f.key !== "min_duration").map((f) => (traceIdKeys.has(f.key) && isTraceId(f.value) ? { ...f, key: "trace" } : f))
  const [older, setOlder] = useState<TraceSummary[]>([])
  const [next, setNext] = useState<string | null>(null) // The page after the ones read further on
  const [loadingMore, setLoadingMore] = useState(false)
  const params = new URLSearchParams({ range })
  if (app !== allApps) params.set("app", app)
  if (text) params.set("q", text)
  if (failed) params.set("errors", String((failed.value.toLowerCase() === "true") !== failed.not))
  if (minPill) params.set("minMs", String(durationMs(minPill.value)))
  for (const f of fields) params.append("field", `${f.key}${f.not ? "!" : ""}=${f.value}`)
  if (sort !== "newest") params.set("sort", sort)
  const query = params.toString()
  useEffect(() => { setOlder([]); setNext(null) }, [query])
  const traces = useQuery({
    queryKey: ["observability", "traces", source.base, source.scope, query],
    queryFn: () => api.get<ObservabilityTraces>(observabilityUrl(source, "traces", query)),
    // Pages read further on stop the refresh, so they don't shift underneath.
    refetchInterval: paused || older.length > 0 ? false : refreshEvery(range),
    placeholderData: (prev) => prev,
  })
  const list = [...(traces.data?.traces ?? []), ...older]
  const token = older.length > 0 ? next : traces.data?.next ?? null
  async function loadMore() {
    if (!token) return
    setLoadingMore(true)
    try {
      const r = await api.get<ObservabilityTraces>(observabilityUrl(source, "traces", `${query}&before=${encodeURIComponent(token)}`))
      setOlder((cur) => [...cur, ...r.traces])
      setNext(r.next ?? null)
    } catch (e) {
      console.error("Couldn't read more traces:", e)
    } finally {
      setLoadingMore(false)
    }
  }
  if (traces.isError) return <Unread error={traces.error} clusterName={source.clusterName} />
  const slowest = Math.max(1, ...list.map((t) => t.durationMs))
  // What the search bar suggests after key=: the values in the requests listed.
  const values = (key: string): Suggestion[] => {
    if (key === "failed") return [{ value: "true", hint: "Only failed requests" }, { value: "false", hint: "Only requests that succeeded" }]
    if (key === "min_duration") return ["100ms", "500ms", "1s", "5s"].map((v) => ({ value: v }))
    const pick: Partial<Record<string, (t: TraceSummary) => string>> = { method: (t) => t.method, route: (t) => t.route, status: (t) => t.status, instance: (t) => t.instance, trace: (t) => t.traceId }
    const of = pick[key]
    if (!of) return []
    const counts = new Map<string, number>()
    for (const t of list) { const v = of(t); if (v) counts.set(v, (counts.get(v) ?? 0) + 1) }
    return [...counts.entries()].sort((a, b) => b[1] - a[1]).slice(0, 40).map(([value, n]) => ({ value, hint: `${n}` }))
  }
  return (
    <div className="grid gap-3">
      <Unavailable envs={traces.data?.unavailable} />
      <div className="flex flex-wrap items-center gap-2">
        <LogSearchBar filters={filters} onFiltersChange={setFilters} text={typed} onTextChange={setTyped} canFilter={tracesCanFilter}
          keys={[]} specialKeys={traceKeys} values={values} label="Search and filter requests" placeholder="Search by route or name, or filter with key=value"
          pillLabel={(f) => (f.key === "trace" && f.value.length > 12 ? `${f.value.slice(0, 12)}…` : undefined)} />
      </div>
      {!traces.data ? <Skeleton className="h-64" /> : list.length === 0 ? (
        <Notice title="No traces in this time">
          Requests show up here a minute or so after they happen. Only a share of requests is traced; it's set per cluster.
        </Notice>
      ) : (
        <div className="rounded-xl border">
          <Table>
            <TableHeader>
              <TableRow>
                <SortHead label="Time" className="w-28" dir={sort === "newest" ? "desc" : sort === "oldest" ? "asc" : null}
                  onClick={() => onSort(sort === "newest" ? "oldest" : "newest")} />
                <TableHead className="w-40">App</TableHead>
                <TableHead>Request</TableHead>
                <TableHead className="w-20">Status</TableHead>
                <SortHead label="Duration" className="w-64" dir={sort === "slowest" ? "desc" : sort === "fastest" ? "asc" : null}
                  onClick={() => onSort(sort === "slowest" ? "fastest" : "slowest")} />
              </TableRow>
            </TableHeader>
            <TableBody>
              {list.map((t) => (
                <TableRow key={t.traceId} className="cursor-pointer" onClick={() => onOpen(t)}>
                  <TableCell className="text-muted-foreground font-mono text-xs tabular-nums" title={t.time}>{new Date(t.time).toLocaleTimeString([], { hour12: false })}</TableCell>
                  <TableCell className="max-w-0 truncate">{names.get(t.appId) ?? "deleted app"}</TableCell>
                  <TableCell className="max-w-0 truncate font-mono text-xs" title={t.name}>{t.method && t.route ? `${t.method} ${t.route}` : t.name}</TableCell>
                  <TableCell><StatusChip status={t.status} error={t.error} /></TableCell>
                  <TableCell>
                    <div className="flex items-center gap-2">
                      <div className="bg-muted h-1.5 flex-1 overflow-hidden rounded-full">
                        <div className={cn("h-full rounded-full", t.error ? "bg-destructive" : "bg-primary")} style={{ width: `${Math.max(2, (t.durationMs / slowest) * 100)}%` }} />
                      </div>
                      <span className="w-16 text-right text-xs tabular-nums">{ms(t.durationMs)}</span>
                    </div>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
          <div className="text-muted-foreground flex justify-center border-t px-4 py-2 text-xs">
            {token ? (
              <Button variant="ghost" size="sm" disabled={loadingMore || traces.isPlaceholderData} onClick={loadMore}>
                {loadingMore ? "Loading…" : sort === "newest" ? "Load older" : sort === "oldest" ? "Load newer" : sort === "slowest" ? "Load faster" : "Load slower"}
              </Button>
            ) : "That's every traced request in this time."}
          </div>
        </div>
      )}
    </div>
  )
}

// spanTree orders a trace's spans so each follows its parent, and says how deep each is.
// A span whose parent this environment didn't record starts a tree of its own.
function spanTree(spans: TraceSpan[]): { span: TraceSpan; depth: number }[] {
  const ids = new Set(spans.map((s) => s.spanId))
  const children = new Map<string, TraceSpan[]>()
  const roots: TraceSpan[] = []
  for (const s of spans) {
    if (s.parentId && ids.has(s.parentId)) children.set(s.parentId, [...(children.get(s.parentId) ?? []), s])
    else roots.push(s)
  }
  const out: { span: TraceSpan; depth: number }[] = []
  const walk = (s: TraceSpan, depth: number) => {
    out.push({ span: s, depth })
    for (const c of (children.get(s.spanId) ?? []).sort((a, b) => a.startNs - b.startNs)) walk(c, Math.min(depth + 1, 12))
  }
  roots.sort((a, b) => a.startNs - b.startNs).forEach((r) => walk(r, 0))
  return out
}

const kindStyle: Record<string, string> = { Server: "bg-ctp-blue", Client: "bg-ctp-mauve", Producer: "bg-ctp-teal", Consumer: "bg-ctp-teal", Internal: "bg-ctp-overlay1" }

function TraceDrawer({ source, traceId, at, names, onClose, onLogs }: {
  source: Source; traceId: string | null; at: string | null; names: Map<string, string>; onClose: () => void; onLogs: (traceId: string) => void
}) {
  const [selected, setSelected] = useState<string | null>(null)
  useEffect(() => setSelected(null), [traceId])
  const trace = useQuery({
    queryKey: ["observability", "trace", source.base, traceId],
    queryFn: () => api.get<ObservabilityTrace>(observabilityUrl(source, `traces/${traceId}`, at ? `at=${at}` : "", false)),
    enabled: !!traceId,
  })
  const logs = useQuery({
    queryKey: ["observability", "trace-logs", source.base, traceId],
    queryFn: () => api.get<ObservabilityLogs>(observabilityUrl(source, "logs", `range=7d&trace=${traceId}&limit=200`, false)),
    enabled: !!traceId,
  })
  const spans = useMemo(() => spanTree(trace.data?.spans ?? []), [trace.data])
  const start = Math.min(...(trace.data?.spans ?? []).map((s) => s.startNs))
  const end = Math.max(...(trace.data?.spans ?? []).map((s) => s.startNs + s.durationMs * 1e6))
  const total = Math.max(1, end - start)
  const root = spans[0]?.span
  const chosen = trace.data?.spans.find((s) => s.spanId === selected) ?? root
  const traceLines = [...(logs.data?.lines ?? [])].reverse()
  return (
    <Sheet open={!!traceId} onOpenChange={(v) => { if (!v) onClose() }}>
      <SheetContent className="overflow-y-auto data-[side=right]:w-full data-[side=right]:sm:max-w-4xl">
        <SheetHeader>
          <SheetTitle className="font-mono text-base">{root ? root.name : "Trace"}</SheetTitle>
          <SheetDescription className="font-mono text-xs">
            {traceId}{root && <> · {new Date(root.start).toLocaleString()} · {ms(total / 1e6)} · {spans.length} span{spans.length === 1 ? "" : "s"}</>}
          </SheetDescription>
        </SheetHeader>
        <div className="grid gap-4 px-4 pb-6">
          <Unavailable envs={trace.data?.unavailable} />
          {trace.isError ? <ErrorNotice error={trace.error} /> : !trace.data ? <Skeleton className="h-48" /> : spans.length === 0 ? (
            <Notice title="This trace isn't here">It may have expired, or only reached apps of other environments.</Notice>
          ) : (
            <>
              <div className="rounded-lg border">
                <div className="text-muted-foreground grid grid-cols-[minmax(0,2fr)_minmax(0,3fr)] gap-3 border-b px-3 py-1.5 text-[11px]">
                  <span>Span</span>
                  <span className="flex justify-between"><span>0</span><span>{ms(total / 2e6)}</span><span>{ms(total / 1e6)}</span></span>
                </div>
                {spans.map(({ span, depth }) => (
                  <button key={span.spanId} type="button" onClick={() => setSelected(span.spanId)}
                    className={cn("hover:bg-muted/60 grid w-full grid-cols-[minmax(0,2fr)_minmax(0,3fr)] items-center gap-3 px-3 py-1 text-left text-xs", chosen?.spanId === span.spanId && "bg-muted")}>
                    <span className="flex min-w-0 items-center gap-1.5" style={{ paddingLeft: depth * 14 }}>
                      <span className={cn("size-2 shrink-0 rounded-full", span.error ? "bg-destructive" : kindStyle[span.kind] ?? "bg-ctp-overlay1")} title={span.kind} />
                      <span className="truncate font-mono" title={span.name}>{span.name}</span>
                      <span className="text-muted-foreground shrink-0 truncate">{names.get(span.appId) ?? ""}</span>
                      <span className="text-muted-foreground ml-auto shrink-0 pl-2 text-[10px] tabular-nums">{ms(span.durationMs)}</span>
                    </span>
                    <span className="relative h-4">
                      <span className={cn("absolute top-1 h-2 rounded-sm", span.error ? "bg-destructive" : kindStyle[span.kind] ?? "bg-ctp-overlay1")}
                        style={{ left: `${((span.startNs - start) / total) * 100}%`, width: `max(2px, ${((span.durationMs * 1e6) / total) * 100}%)` }} />
                    </span>
                  </button>
                ))}
                {trace.data.truncated && <p className="text-muted-foreground border-t px-3 py-1.5 text-xs">Only the first 2,000 spans are shown.</p>}
              </div>
              {chosen && (
                <div className="grid gap-2 rounded-lg border p-3">
                  <div className="flex flex-wrap items-center gap-2 text-sm">
                    <span className="font-mono font-medium">{chosen.name}</span>
                    <Badge variant="outline">{chosen.kind}</Badge>
                    <StatusChip status={chosen.status} error={chosen.error} />
                    <span className="text-muted-foreground text-xs">{names.get(chosen.appId) ?? "deleted app"} · {chosen.instance} · {ms(chosen.durationMs)}</span>
                  </div>
                  {chosen.message && <p className="text-destructive text-xs">{chosen.message}</p>}
                  <dl className="grid grid-cols-[minmax(0,1fr)_minmax(0,2fr)] gap-x-4 gap-y-1 font-mono text-xs">
                    {Object.entries(chosen.attributes).sort(([a], [b]) => a.localeCompare(b)).map(([k, v]) => (
                      <div key={k} className="contents"><dt className="text-muted-foreground truncate" title={k}>{k}</dt><dd className="break-all">{v}</dd></div>
                    ))}
                  </dl>
                </div>
              )}
            </>
          )}
          <div className="grid gap-2">
            <div className="flex items-center justify-between">
              <p className="text-sm font-medium">Logs of this request</p>
              {traceId && traceLines.length > 0 && <Button variant="ghost" size="sm" onClick={() => onLogs(traceId)}>Show in Logs</Button>}
            </div>
            <div className="dark bg-ctp-crust text-foreground border-border max-h-80 overflow-x-hidden overflow-y-auto rounded-lg border font-mono text-[12.5px] leading-5">
              {logs.isError ? <p className="text-ctp-overlay1 px-4 py-3">The logs couldn't be read.</p>
                : !logs.data ? <p className="text-ctp-overlay1 px-4 py-3">Loading…</p>
                : traceLines.length === 0 ? <p className="text-ctp-overlay1 px-4 py-3">No log line carries this trace. Lines get one when the app writes them while serving the request, on nodes that support it.</p>
                : traceLines.map((l) => (
                  <LogRow key={lineKey(l)} line={parseLine(0, l.instance, l.time, l.body)} open={false} onToggle={() => undefined} query=""
                    color="text-ctp-sky" label={names.get(l.appId) ?? "deleted app"} />
                ))}
            </div>
          </div>
        </div>
      </SheetContent>
    </Sheet>
  )
}

// ObservabilityView is the frame of an Observability view: its sections, the app, range and
// pause controls, and the trace drawer. The canvas shows one environment in it, and the
// Observability page every project the person may read.
// With appId it is one app's tab: the same sections, narrowed to that app and laid out to sit
// inside the app's panel instead of filling the page. metricsOnly leaves out the other
// sections and their picker, for the app's Metrics tab.
const everyApp = { value: allApps, label: "All apps" }

export function ObservabilityView({ source, appOptions, appsLoaded, names, openAlerts, alerts, blocked, filters, appId, metricsOnly }: {
  source: Source
  appOptions: ComboboxGroup[] // The app picker's choices, "All apps" aside
  appsLoaded: boolean // Whether appOptions was read, so an app missing from it is gone
  names: Map<string, string> // Each app's name as the view shows it, by ID, including apps a trace reaches outside the picker's
  openAlerts: number
  alerts: (app: string | null, paused: boolean) => ReactNode
  blocked?: (section: Section) => ReactNode // Shown instead of a section that can't be read, such as one of a cluster that isn't observed
  filters?: ReactNode // More pickers, before the app's
  appId?: string
  metricsOnly?: boolean
}) {
  const view = useView()
  const [paused, setPaused] = useState(false)
  const section: Section = metricsOnly ? "metrics" : view.section
  const app = appId ?? (appOptions.some((g) => g.options.some((o) => o.value === view.app)) ? view.app : allApps)
  // An app that's deleted, or of another environment, drops out of the filter.
  const { dropApp } = view
  const gone = !appId && view.app !== allApps && app === allApps && appsLoaded
  useEffect(() => { if (gone) dropApp() }, [gone, dropApp])
  const sections: [Section, string][] = [["metrics", "Metrics"], ["logs", "Logs"], ["traces", "Traces"], ["alerts", "Alerts"]]
  const openTrace = (traceId: string, at: string | null) => view.set({ trace: traceId, at })

  // Each section's search stays as it was when switching between them, and the pills that
  // mean the same in both (sharedPill, and the trace in the URL) show in both.
  const { searches, setTyped, setPills, clear } = useSearches(view)
  const traceId = view.traceLogs && isTraceId(view.traceLogs) ? view.traceLogs.toLowerCase() : null
  const searchBox = (sec: "logs" | "traces"): SearchBox => ({
    typed: searches[sec].typed,
    filters: [...searches[sec].filters, ...searches.shared, ...(traceId ? [{ key: "trace", value: traceId, not: false }] : [])],
    setTyped: (typed) => setTyped(sec, typed),
    setFilters: (next) => {
      // The search bar only lets through a trace pill with a whole trace ID.
      const trace = next.find((f) => f.key === "trace" && !f.not)
      const id = trace ? trace.value.toLowerCase() : null
      setPills(sec, next.filter((f) => f !== trace && !sharedPill(f)), next.filter(sharedPill))
      if (id !== traceId) view.set({ tlog: id })
    },
  })
  const notice = blocked?.(section)
  return (
    <div className={cn("flex min-h-0 flex-1 flex-col", !appId && "overflow-auto")}>
      <div className={cn("flex flex-wrap items-center gap-2 border-b py-2", !appId && "px-4")}>
        {!metricsOnly && <nav aria-label="Observability sections" className="flex items-center gap-1">
          {sections.map(([value, label]) => (
            <Button key={value} variant={section === value ? "secondary" : "ghost"} size="sm" aria-current={section === value ? "page" : undefined}
              onClick={() => view.set({ section: value === "metrics" ? null : value })}>
              {label}
              {value === "alerts" && openAlerts > 0 && (
                <span className="bg-destructive text-destructive-foreground rounded-full px-1.5 text-[10px] leading-4 font-medium tabular-nums" aria-label={`${openAlerts} open`}>{openAlerts}</span>
              )}
            </Button>
          ))}
        </nav>}
        <div className="ml-auto flex flex-wrap items-center justify-end gap-2">
          {view.filtered && !appId && (
            <Button variant="ghost" size="sm" onClick={() => { clear(); view.reset() }}><RotateCcw /> Reset filters</Button>
          )}
          {filters}
          {!appId && (
            <Combobox value={app} onValueChange={(v) => view.set({ oapp: v === allApps ? null : v })} size="sm" align="end" aria-label="App" className="w-auto max-w-56"
              searchPlaceholder="Search apps" emptyText="No app matches."
              groups={appOptions.length === 1 && !appOptions[0].heading
                ? [{ options: [everyApp, ...appOptions[0].options] }]
                : [{ options: [everyApp] }, ...appOptions]} />
          )}
          {section !== "alerts" && (
            <Select value={view.range} onValueChange={(v) => view.set({ range: v })}>
              <SelectTrigger size="sm" className="w-auto gap-2" aria-label="Time range"><Clock className="size-4" /><SelectValue /></SelectTrigger>
              <SelectContent align="end"><SelectGroup>{ranges.map((r) => <SelectItem key={r.value} value={r.value}>{r.label}</SelectItem>)}</SelectGroup></SelectContent>
            </Select>
          )}
          <Button variant="outline" size="icon" className="size-8" onClick={() => setPaused((p) => !p)}
            aria-label={paused ? "Resume live updates" : "Pause live updates"} title={paused ? "Resume live updates" : "Pause live updates"}>
            {paused ? <Play className="size-4" /> : <Pause className="text-success size-4" />}
          </Button>
        </div>
      </div>
      <div className={cn("flex min-h-0 flex-1 flex-col", appId ? "@container pt-4" : "p-4")}>
        {notice ? notice
          : section === "alerts" ? alerts(app === allApps ? null : app, paused)
          : section === "metrics" ? (
            <Metrics source={source} app={app} range={view.range} paused={paused} names={names} onApp={(id) => view.set({ oapp: id })} compact={metricsOnly} />
          ) : section === "logs" ? (
            <Logs source={source} app={app} range={view.range} paused={paused} names={names} onTrace={openTrace} search={searchBox("logs")} />
          ) : (
            <Traces source={source} app={app} range={view.range} paused={paused} names={names} onOpen={(t) => openTrace(t.traceId, t.cursor)}
              search={searchBox("traces")} sort={view.sort} onSort={(v) => view.set({ sort: v === "newest" ? null : v })} />
          )}
      </div>
      <TraceDrawer source={source} traceId={view.trace} at={view.traceAt} names={names} onClose={() => view.set({ trace: null, at: null })}
        onLogs={(id) => view.set({ trace: null, at: null, section: "logs", range: "7d", tlog: id })} />
    </div>
  )
}
