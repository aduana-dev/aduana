import { useInfiniteQuery, useQuery } from "@tanstack/react-query"
import { Activity, FolderKanban, Hammer, HeartPulse, Timer } from "lucide-react"
import type { ReactNode } from "react"
import { useNavigate, useSearchParams } from "react-router-dom"
import { CartesianGrid, Line, LineChart, XAxis, YAxis } from "recharts"

import { describe, timeAgo, type ActivityEvent } from "@/components/activity-panel"
import { ErrorNotice, Page } from "@/components/page"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardAction, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { ChartContainer, ChartTooltip, ChartTooltipContent, type ChartConfig } from "@/components/ui/chart"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Skeleton } from "@/components/ui/skeleton"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { api, type AnalyticsDay, type AnalyticsStats, type DirectoryUser, type Project } from "@/lib/api"

const ALL = "all"
const PAGE = 5
const tz = Intl.DateTimeFormat().resolvedOptions().timeZone

type AnalyticsEvent = ActivityEvent & { projectId: string; projectName: string }

// Filters live in the URL so a filtered view can be shared. Each has a default that
// leaves it out of the URL.
const defaults = { chartProject: ALL, chartDays: "7", project: ALL, service: ALL, user: ALL, range: "7" }
type Filter = keyof typeof defaults

function useFilters() {
  const [params, setParams] = useSearchParams()
  const get = (k: Filter) => params.get(k) ?? defaults[k]
  const set = (changes: Partial<Record<Filter, string>>) => setParams((p) => {
    for (const [k, v] of Object.entries(changes)) {
      if (v === defaults[k as Filter]) p.delete(k)
      else p.set(k, v)
    }
    return p
  }, { replace: true })
  return { get, set }
}

function useProjects() {
  return useQuery({
    queryKey: ["projects"],
    queryFn: () => api.get<{ projects: Project[] }>("/projects").then((r) => r.projects),
  })
}

function duration(seconds: number | null) {
  if (seconds === null) return "—"
  const s = Math.round(seconds)
  if (s < 60) return `${s}s`
  if (s < 3600) return `${Math.floor(s / 60)}m ${s % 60}s`
  return `${Math.floor(s / 3600)}h ${Math.round((s % 3600) / 60)}m`
}

function FilterSelect({ label, value, onChange, options, disabled, className = "w-40" }: {
  label: string; value: string; onChange: (v: string) => void; options: [string, string][]; disabled?: boolean; className?: string
}) {
  return (
    <Select value={value} onValueChange={onChange} disabled={disabled}>
      <SelectTrigger size="sm" className={className} aria-label={label}><SelectValue /></SelectTrigger>
      <SelectContent>
        {options.map(([v, text]) => <SelectItem key={v} value={v}>{text}</SelectItem>)}
      </SelectContent>
    </Select>
  )
}

function StatCard({ title, icon: Icon, value, detail, loading }: {
  title: string; icon: typeof Timer; value: ReactNode; detail: ReactNode; loading: boolean
}) {
  return (
    <Card className="gap-2">
      <CardHeader>
        <CardDescription className="flex items-center gap-2"><Icon className="size-4" />{title}</CardDescription>
      </CardHeader>
      <CardContent>
        {loading ? <Skeleton className="h-8 w-24" /> : <p className="text-3xl font-semibold tabular-nums tracking-tight">{value}</p>}
        <p className="text-muted-foreground mt-1 min-h-5 text-sm">{loading ? "" : detail}</p>
      </CardContent>
    </Card>
  )
}

function Stats() {
  const stats = useQuery({
    queryKey: ["analytics", "stats"],
    queryFn: () => api.get<AnalyticsStats>("/analytics/stats?days=7"),
    refetchInterval: 30_000,
  })
  if (stats.isError) return <ErrorNotice error={stats.error} />
  const s = stats.data
  const services = s?.services
  const time = s?.deployTime
  const builds = s?.builds
  const buildsDone = builds ? builds.succeeded + builds.failed : 0
  return (
    <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
      <StatCard title="Projects" icon={FolderKanban} loading={!s} value={s?.projects}
        detail={s && (s.projects === 1 ? "You can see 1 project" : `You can see ${s.projects} projects`)} />
      <StatCard title="Healthy services" icon={HeartPulse} loading={!s}
        value={services && (services.total ? `${Math.round((services.online / services.total) * 100)}%` : "—")}
        detail={services && (services.total ? `${services.online} of ${services.total} deployed services online` : "Nothing deployed yet")} />
      <StatCard title="Average deploy time" icon={Timer} loading={!s} value={time && duration(time.avgSeconds)}
        detail={time && (time.deploys
          ? `Build ${duration(time.avgBuildSeconds)} · deploy ${duration(time.avgApplySeconds)} · last 7 days`
          : "No deploys in the last 7 days")} />
      <StatCard title="Successful builds" icon={Hammer} loading={!s}
        value={builds && (buildsDone ? `${Math.round((builds.succeeded / buildsDone) * 100)}%` : "—")}
        detail={builds && (buildsDone ? `${builds.succeeded} of ${buildsDone} builds · last 7 days` : "No builds in the last 7 days")} />
    </div>
  )
}

const chartConfig = {
  total: { label: "Deployments", color: "var(--primary)" },
  failed: { label: "Failed", color: "var(--destructive)" },
} satisfies ChartConfig

const dayLabel = (day: string, long = false) =>
  new Date(`${day}T00:00:00`).toLocaleDateString(undefined, long ? { weekday: "short", month: "short", day: "numeric" } : { month: "short", day: "numeric" })

function DeploymentsChart({ projects }: { projects: Project[] }) {
  const f = useFilters()
  const project = f.get("chartProject")
  const days = f.get("chartDays")
  const chart = useQuery({
    queryKey: ["analytics", "deployments", project, days],
    queryFn: () => {
      const p = new URLSearchParams({ days, tz })
      if (project !== ALL) p.set("project", project)
      return api.get<{ days: AnalyticsDay[] }>(`/analytics/deployments?${p}`).then((r) => r.days)
    },
    refetchInterval: 60_000,
  })
  const total = chart.data?.reduce((n, d) => n + d.total, 0) ?? 0
  return (
    <Card>
      <CardHeader>
        <CardTitle>Deployments</CardTitle>
        <CardDescription>{chart.data ? `${total} in the last ${days} days, per day` : "Per day"}</CardDescription>
        <CardAction className="flex flex-wrap justify-end gap-2">
          <FilterSelect label="Project" value={project} onChange={(v) => f.set({ chartProject: v })} className="w-44"
            options={[[ALL, "All projects"], ...projects.map((p): [string, string] => [p.id, p.name])]} />
          <FilterSelect label="Time range" value={days} onChange={(v) => f.set({ chartDays: v })} className="w-36"
            options={[["7", "Last 7 days"], ["14", "Last 14 days"], ["30", "Last 30 days"], ["90", "Last 90 days"]]} />
        </CardAction>
      </CardHeader>
      <CardContent>
        {chart.isError && <ErrorNotice error={chart.error} />}
        {chart.isPending && <Skeleton className="h-64" />}
        {chart.data && (
          <ChartContainer config={chartConfig} className="aspect-auto h-64 w-full">
            <LineChart data={chart.data} margin={{ left: 0, right: 12, top: 8 }}>
              <CartesianGrid vertical={false} />
              <XAxis dataKey="day" tickLine={false} axisLine={false} tickMargin={8} minTickGap={24} tickFormatter={(d: string) => dayLabel(d)} />
              <YAxis allowDecimals={false} tickLine={false} axisLine={false} width={32} />
              <ChartTooltip content={<ChartTooltipContent labelFormatter={(_, payload) => payload?.[0] ? dayLabel(payload[0].payload.day, true) : ""} />} />
              <Line dataKey="total" type="monotone" stroke="var(--color-total)" strokeWidth={2} dot={Number(days) <= 14} />
              <Line dataKey="failed" type="monotone" stroke="var(--color-failed)" strokeWidth={1.5} strokeDasharray="4 4" dot={false} />
            </LineChart>
          </ChartContainer>
        )}
      </CardContent>
    </Card>
  )
}

function ActivityTable({ projects }: { projects: Project[] }) {
  const f = useFilters()
  const navigate = useNavigate()
  const project = f.get("project")
  const service = f.get("service")
  const user = f.get("user")
  const range = f.get("range")

  const users = useQuery({
    queryKey: ["user-directory"],
    queryFn: () => api.get<{ users: DirectoryUser[] }>("/user-directory").then((r) => r.users),
  })
  const services = projects.find((p) => p.id === project)?.environments
    .flatMap((e) => e.apps.map((a): [string, string] => [a.id, `${a.name} · ${e.name}`])) ?? []

  const events = useInfiniteQuery({
    queryKey: ["analytics", "activity", project, service, user, range],
    initialPageParam: null as number | null,
    queryFn: ({ pageParam }) => {
      const p = new URLSearchParams({ days: range, limit: String(PAGE) })
      if (project !== ALL) p.set("project", project)
      if (service !== ALL) p.set("app", service)
      if (user !== ALL) p.set("actor", user)
      if (pageParam) p.set("before", String(pageParam))
      return api.get<{ events: AnalyticsEvent[]; next: number | null }>(`/analytics/activity?${p}`)
    },
    getNextPageParam: (last) => last.next,
    refetchInterval: 30_000,
  })
  const rows = events.data?.pages.flatMap((p) => p.events) ?? []

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2"><Activity className="size-4" />Activity</CardTitle>
        <CardDescription>Changes across your projects, newest first</CardDescription>
      </CardHeader>
      <CardContent className="grid gap-4">
        <div className="flex flex-wrap gap-2">
          <FilterSelect label="Project" value={project} onChange={(v) => f.set({ project: v, service: ALL })} className="w-44"
            options={[[ALL, "All projects"], ...projects.map((p): [string, string] => [p.id, p.name])]} />
          <FilterSelect label="Service" value={service} onChange={(v) => f.set({ service: v })} className="w-48"
            disabled={project === ALL} options={[[ALL, project === ALL ? "Pick a project first" : "All services"], ...services]} />
          <FilterSelect label="User" value={user} onChange={(v) => f.set({ user: v })} className="w-44"
            options={[[ALL, "Everyone"], ...(users.data ?? []).map((u): [string, string] => [u.id, u.displayName || u.email])]} />
          <FilterSelect label="Time range" value={range} onChange={(v) => f.set({ range: v })} className="w-36"
            options={[["1", "Last 24 hours"], ["7", "Last 7 days"], ["30", "Last 30 days"], ["90", "Last 90 days"]]} />
        </div>
        {events.isError && <ErrorNotice error={events.error} />}
        {events.isPending && <Skeleton className="h-64" />}
        {events.data && (
          <div className="overflow-x-auto rounded-lg border">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>When</TableHead>
                  <TableHead>User</TableHead>
                  <TableHead>Project</TableHead>
                  <TableHead>Service</TableHead>
                  <TableHead>Action</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {rows.length === 0 && (
                  <TableRow><TableCell colSpan={5} className="text-muted-foreground py-8 text-center text-sm">Nothing matches these filters.</TableCell></TableRow>
                )}
                {rows.map((e) => {
                  const { text, icon: Icon } = describe(e)
                  const open = () => navigate(`/projects/${e.projectId}`)
                  return (
                    <TableRow key={e.id} className="cursor-pointer" tabIndex={0} onClick={open} onKeyDown={(k) => k.key === "Enter" && open()}>
                      <TableCell className="text-muted-foreground text-sm whitespace-nowrap" title={new Date(e.occurredAt).toLocaleString()}>
                        {timeAgo(e.occurredAt)}
                      </TableCell>
                      <TableCell className="max-w-48 truncate text-sm">{e.actor}</TableCell>
                      <TableCell className="text-sm">{e.projectName}</TableCell>
                      <TableCell className="text-sm">
                        {e.targetName || "—"}
                        {e.environmentName && e.targetType !== "environment" && <span className="text-muted-foreground"> · {e.environmentName}</span>}
                      </TableCell>
                      <TableCell className="text-sm">
                        <span className="flex items-center gap-2">
                          <Icon className="text-muted-foreground size-4 shrink-0" />
                          {text}
                          {e.failed && <Badge variant="destructive">Failed</Badge>}
                        </span>
                      </TableCell>
                    </TableRow>
                  )
                })}
              </TableBody>
            </Table>
          </div>
        )}
        {events.hasNextPage && (
          <div><Button variant="outline" disabled={events.isFetchingNextPage} onClick={() => events.fetchNextPage()}>Load more</Button></div>
        )}
      </CardContent>
    </Card>
  )
}

export function AnalyticsPage() {
  const projects = useProjects()
  return (
    <Page title="Analytics" description="How your projects are doing, across every project you can see.">
      <Stats />
      {projects.isError && <ErrorNotice error={projects.error} />}
      <DeploymentsChart projects={projects.data ?? []} />
      <ActivityTable projects={projects.data ?? []} />
    </Page>
  )
}
