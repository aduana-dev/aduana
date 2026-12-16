import { useInfiniteQuery, useQuery } from "@tanstack/react-query"
import { Activity, CircleCheck, CircleHelp, ExternalLink, EyeOff, FolderKanban, Hammer, HeartPulse, Bug, KeyRound, Lightbulb, ScanSearch, ShieldAlert, Timer, TriangleAlert, Wrench } from "lucide-react"
import { cn } from "cn"
import type { ReactNode } from "react"
import { Link, Navigate, useSearchParams } from "react-router-dom"
import { CartesianGrid, Line, LineChart, XAxis, YAxis } from "recharts"

import { describe, timeAgo, type ActivityEvent } from "@/components/activity-panel"
import { DomainAnalytics } from "@/components/domain-analytics"
import { ImageAnalytics } from "@/components/image-analytics"
import { SeverityPill } from "@/components/security"
import { ErrorNotice, h2, Page } from "@/components/page"
import { Empty, EmptyDescription, EmptyHeader } from "@/components/ui/empty"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardAction, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { ChartContainer, ChartLegend, ChartLegendContent, ChartTooltip, ChartTooltipContent, type ChartConfig } from "@/components/ui/chart"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue, SelectGroup } from "@/components/ui/select"
import { Skeleton } from "@/components/ui/skeleton"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { allowedAnalyticsPages } from "@/lib/analytics-pages"
import { can, useMe } from "@/lib/auth"
import { api, severities, type Advice, type AnalyticsAdvisory, type AnalyticsDay, type AnalyticsIgnore, type AnalyticsSecurity, type AnalyticsStats, type DirectoryUser, type Project, type Severity } from "@/lib/api"

const ALL = "all"
const PAGE = 20
const tz = Intl.DateTimeFormat().resolvedOptions().timeZone

type AnalyticsEvent = ActivityEvent & { projectId: string; projectName: string }

// Filters live in the URL so a filtered view can be shared. Each has a default that
// leaves it out of the URL.
const defaults = { chartProject: ALL, chartDays: "7", securityProject: ALL, ignoreStatus: "active", advisoryProject: ALL, project: ALL, service: ALL, user: ALL, range: "7" }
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

const srOnly = (text: string) => <span className="sr-only">{text}</span>

function FilterSelect({ label, value, onChange, options, disabled, className = "w-40" }: {
  label: string; value: string; onChange: (v: string) => void; options: [string, string][]; disabled?: boolean; className?: string
}) {
  return (
    <Select value={value} onValueChange={onChange} disabled={disabled}>
      <SelectTrigger size="sm" className={className} aria-label={label}><SelectValue /></SelectTrigger>
      <SelectContent>
        <SelectGroup>
          {options.map(([v, text]) => <SelectItem key={v} value={v}>{text}</SelectItem>)}
        </SelectGroup>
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
  if (stats.isError) return <ErrorNotice error={stats.error} onRetry={() => stats.refetch()} />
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
  const failed = chart.data?.reduce((n, d) => n + d.failed, 0) ?? 0
  const peak = chart.data?.reduce((best, d) => (d.total > best.total ? d : best), { day: "", total: 0, failed: 0 })
  return (
    <Card>
      <CardHeader>
        <CardTitle {...h2}>Deployments</CardTitle>
        <CardDescription>{chart.data ? `${total} in the last ${days} days, per day` : "Per day"}</CardDescription>
        <CardAction className="flex flex-wrap justify-end gap-2">
          <FilterSelect label="Deployments project" value={project} onChange={(v) => f.set({ chartProject: v })} className="w-44"
            options={[[ALL, "All projects"], ...projects.map((p): [string, string] => [p.id, p.name])]} />
          <FilterSelect label="Deployments time range" value={days} onChange={(v) => f.set({ chartDays: v })} className="w-36"
            options={[["7", "Last 7 days"], ["14", "Last 14 days"], ["30", "Last 30 days"], ["90", "Last 90 days"]]} />
        </CardAction>
      </CardHeader>
      <CardContent>
        {chart.isError && <ErrorNotice error={chart.error} onRetry={() => chart.refetch()} />}
        {chart.isPending && <Skeleton className="h-64" role="status" aria-busy="true" aria-label="Loading deployments" />}
        {chart.data && total === 0 && (
          <Empty className="h-64 flex-none border">
            <EmptyHeader>
              <EmptyDescription>No deployments in the last {days} days.</EmptyDescription>
            </EmptyHeader>
          </Empty>
        )}
        {chart.data && total > 0 && (
          <>
            <ChartContainer config={chartConfig} className="aspect-auto h-64 w-full"
              role="img" aria-label={`Line chart of deployments per day over the last ${days} days: ${total} in total, ${failed} failed${peak?.total ? `, busiest on ${dayLabel(peak.day, true)} with ${peak.total}` : ""}. The data is in the table below.`}>
              <LineChart accessibilityLayer data={chart.data} margin={{ left: 0, right: 12, top: 8 }}>
                <CartesianGrid vertical={false} />
                <XAxis dataKey="day" tickLine={false} axisLine={false} tickMargin={8} minTickGap={24} tickFormatter={(d: string) => dayLabel(d)} />
                <YAxis allowDecimals={false} tickLine={false} axisLine={false} width={32} />
                <ChartTooltip content={<ChartTooltipContent labelFormatter={(_, payload) => payload?.[0] ? dayLabel(payload[0].payload.day, true) : ""} />} />
                <ChartLegend content={<ChartLegendContent />} />
                <Line dataKey="total" type="monotone" stroke="var(--color-total)" strokeWidth={2} dot={Number(days) <= 14} />
                <Line dataKey="failed" type="monotone" stroke="var(--color-failed)" strokeWidth={1.5} strokeDasharray="4 4" dot={false} />
              </LineChart>
            </ChartContainer>
            <table className="sr-only">
              <caption>Deployments per day</caption>
              <thead><tr><th scope="col">Day</th><th scope="col">Deployments</th><th scope="col">Failed</th></tr></thead>
              <tbody>
                {chart.data.map((d) => <tr key={d.day}><th scope="row">{dayLabel(d.day, true)}</th><td>{d.total}</td><td>{d.failed}</td></tr>)}
              </tbody>
            </table>
          </>
        )}
      </CardContent>
    </Card>
  )
}

// Figure is a stat tile inside a card: one number, what it counts, and its context.
function Figure({ title, icon: Icon, iconClass, value, detail }: {
  title: string; icon: typeof Timer; iconClass?: string; value: ReactNode; detail: ReactNode
}) {
  return (
    <div className="grid gap-1 rounded-lg border p-4">
      <p className="text-muted-foreground flex items-center gap-2 text-sm"><Icon className={cn("size-4", iconClass)} />{title}</p>
      <p className="text-2xl font-semibold tabular-nums tracking-tight">{value}</p>
      <p className="text-muted-foreground text-sm">{detail}</p>
    </div>
  )
}

const percent = (part: number, whole: number) => (whole ? `${Math.round((part / whole) * 100)}%` : "—")

function SeverityCounts({ counts }: { counts: Record<Severity, number> }) {
  const shown = severities.filter((s) => counts[s] > 0)
  if (!shown.length) return <span className="text-muted-foreground">None</span>
  return <span className="flex flex-wrap gap-1">{shown.map((s) => <SeverityPill key={s} severity={s}>{counts[s]} {s}</SeverityPill>)}</span>
}

// SecuritySection sums up what scans found in the images deployed services run now.
function SecuritySection({ projects }: { projects: Project[] }) {
  const f = useFilters()
  const project = f.get("securityProject")
  const security = useQuery({
    queryKey: ["analytics", "security", project],
    queryFn: () => api.get<AnalyticsSecurity>(`/analytics/security${project === ALL ? "" : `?project=${project}`}`),
    refetchInterval: 60_000,
  })
  const d = security.data
  const vulns = d && severities.reduce((n, s) => n + d.vulnerabilities.counts[s], 0)
  const exposed = d ? d.services.withCritical + d.services.withHigh : 0
  return (
    <Card>
      <CardHeader>
        <CardTitle {...h2} className="flex items-center gap-2"><ShieldAlert className="size-4" />Security</CardTitle>
        <CardDescription>Known vulnerabilities and secrets in the images deployed services run now</CardDescription>
        <CardAction>
          <FilterSelect label="Security project" value={project} onChange={(v) => f.set({ securityProject: v })} className="w-44"
            options={[[ALL, "All projects"], ...projects.map((p): [string, string] => [p.id, p.name])]} />
        </CardAction>
      </CardHeader>
      <CardContent className="grid gap-6">
        {security.isError && <ErrorNotice error={security.error} onRetry={() => security.refetch()} />}
        {security.isPending && <Skeleton className="h-28" role="status" aria-busy="true" aria-label="Loading security summary" />}
        {d && (
          <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-5">
            <Figure title="Services at risk" icon={ShieldAlert} iconClass={exposed ? "text-destructive" : ""}
              value={d.services.scanned ? exposed : "—"}
              detail={d.services.scanned
                ? `${d.services.withCritical} with critical, ${d.services.withHigh} with high, of ${d.services.scanned} scanned`
                : "No scanned services yet"} />
            <Figure title="Open vulnerabilities" icon={Bug} value={vulns ?? 0}
              detail={vulns ? `${d.vulnerabilities.counts.critical} critical · ${d.vulnerabilities.counts.high} high, in ${d.vulnerabilities.images} ${d.vulnerabilities.images === 1 ? "image" : "images"}` : "Nothing found"} />
            <Figure title="Exposed secrets" icon={KeyRound} iconClass={d.secrets.total ? "text-destructive" : ""} value={d.secrets.total}
              detail={d.secrets.total
                ? `in ${d.secrets.images} ${d.secrets.images === 1 ? "image" : "images"}, ${d.services.withSecrets} ${d.services.withSecrets === 1 ? "service" : "services"}`
                : "None found in image files"} />
            <Figure title="Fixable" icon={Wrench} value={percent(d.vulnerabilities.fixable, vulns ?? 0)}
              detail={vulns ? `${d.vulnerabilities.fixable} of ${vulns} have a fixed version` : "Nothing to fix"} />
            <Figure title="Scan coverage" icon={ScanSearch} value={percent(d.services.scanned, d.services.deployed)}
              detail={d.services.deployed
                ? `${d.services.scanned} of ${d.services.deployed} deployed services scanned`
                : "Nothing deployed yet"} />
          </div>
        )}
        {d && (
          <div className="grid gap-6">
            <div className="grid content-start gap-2">
              <h3 className="text-sm font-medium">Most exposed services</h3>
              <div className="overflow-x-auto rounded-lg border">
                <Table>
                  <caption className="sr-only">Most exposed services</caption>
                  <TableHeader>
                    <TableRow>
                      <TableHead>Service</TableHead>
                      <TableHead>Vulnerabilities</TableHead>
                      <TableHead className="text-right">Secrets</TableHead>
                      <TableHead className="text-right">Fixable</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {d.topServices.length === 0 && (
                      <TableRow><TableCell colSpan={4} className="text-muted-foreground py-8 text-center text-sm">No known vulnerabilities or secrets in scanned services.</TableCell></TableRow>
                    )}
                    {d.topServices.map((s) => {
                      return (
                        <TableRow key={s.appId} className="focus-within:bg-muted/50 relative">
                          <TableCell className="max-w-72">
                            <Link to={`/projects/${s.projectId}?env=${s.environmentId}&app=${s.appId}&tab=vulnerabilities`}
                              className="block truncate text-sm font-medium outline-none after:absolute after:inset-0 hover:underline focus-visible:underline">{s.appName}</Link>
                            <p className="text-muted-foreground truncate text-xs">{s.projectName} · {s.environmentName}</p>
                          </TableCell>
                          <TableCell className="text-xs"><SeverityCounts counts={s.counts} /></TableCell>
                          <TableCell className={cn("text-right text-sm tabular-nums", s.secrets && "text-destructive font-medium")}>{s.secrets}</TableCell>
                          <TableCell className="text-right text-sm tabular-nums">{s.fixable}</TableCell>
                        </TableRow>
                      )
                    })}
                  </TableBody>
                </Table>
              </div>
            </div>
            <div className="grid content-start gap-2">
              <h3 className="text-sm font-medium">Most widespread vulnerabilities</h3>
              <div className="overflow-x-auto rounded-lg border">
                <Table>
                  <caption className="sr-only">Most widespread vulnerabilities</caption>
                  <TableHeader>
                    <TableRow>
                      <TableHead>Vulnerability</TableHead>
                      <TableHead>Severity</TableHead>
                      <TableHead className="text-right">Services</TableHead>
                      <TableHead>Fix</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {d.topFindings.length === 0 && (
                      <TableRow><TableCell colSpan={4} className="text-muted-foreground py-8 text-center text-sm">Nothing found.</TableCell></TableRow>
                    )}
                    {d.topFindings.map((v) => (
                      <TableRow key={`${v.ruleId}-${v.package}`}>
                        <TableCell className="max-w-md">
                          {v.url ? (
                            <a href={v.url} target="_blank" rel="noreferrer noopener" className="text-sm font-medium hover:underline">{v.ruleId}<ExternalLink aria-hidden="true" className="ml-1 inline size-3 opacity-60" />{srOnly(" (opens in new tab)")}</a>
                          ) : <span className="text-sm font-medium">{v.ruleId}</span>}
                          <p className="text-muted-foreground font-mono text-xs break-words">{v.package}{v.title && <span className="font-sans"> · {v.title}</span>}</p>
                        </TableCell>
                        <TableCell className="text-xs"><SeverityPill severity={v.severity}>{v.severity}</SeverityPill></TableCell>
                        <TableCell className="text-right text-sm tabular-nums">{v.services}</TableCell>
                        <TableCell className="text-muted-foreground text-sm">{v.fixable ? "Available" : "None yet"}</TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              </div>
            </div>
          </div>
        )}
      </CardContent>
    </Card>
  )
}

const ignoreStatuses: [string, string][] = [["active", "Active"], ["expired", "Expired"], ["removed", "Removed"], [ALL, "Any status"]]
const ignoreDate = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric", year: "numeric" })
const soon = (iso: string) => new Date(iso).getTime() - Date.now() < 7 * 24 * 3600 * 1000

// IgnoresSection lists the findings services ignore, with who ignored them, why and until
// when, so the security team can review the reasons. Expired and removed ones stay listed.
function IgnoresSection({ projects }: { projects: Project[] }) {
  const f = useFilters()
  const project = f.get("securityProject")
  const status = f.get("ignoreStatus")
  const ignores = useQuery({
    queryKey: ["analytics", "ignores", project, status],
    queryFn: () => {
      const q = new URLSearchParams()
      if (project !== ALL) q.set("project", project)
      if (status !== ALL) q.set("status", status)
      const qs = q.toString()
      return api.get<{ ignores: AnalyticsIgnore[] }>(`/analytics/security/ignores${qs ? `?${qs}` : ""}`).then((r) => r.ignores)
    },
    refetchInterval: 60_000,
  })
  return (
    <Card>
      <CardHeader>
        <CardTitle {...h2} className="flex items-center gap-2"><EyeOff className="size-4" />Ignored findings</CardTitle>
        <CardDescription>Vulnerabilities and secrets the security gate skips for a service until a date, and why</CardDescription>
        <CardAction>
          <FilterSelect label="Ignore status" value={status} onChange={(v) => f.set({ ignoreStatus: v })} className="w-36" options={ignoreStatuses} />
        </CardAction>
      </CardHeader>
      <CardContent>
        {ignores.isError && <ErrorNotice error={ignores.error} onRetry={() => ignores.refetch()} />}
        {ignores.isPending && <Skeleton className="h-28" role="status" aria-busy="true" aria-label="Loading ignored findings" />}
        {ignores.data && (
          <div className="overflow-x-auto rounded-lg border">
            <Table>
              <caption className="sr-only">Ignored findings</caption>
              <TableHeader>
                <TableRow>
                  <TableHead>Service</TableHead>
                  <TableHead>Finding</TableHead>
                  <TableHead>Reason</TableHead>
                  <TableHead>Ignored by</TableHead>
                  <TableHead>Until</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {ignores.data.length === 0 && (
                  <TableRow><TableCell colSpan={5} className="text-muted-foreground py-8 text-center text-sm">
                    {status === "active" ? "No service ignores a finding right now." : "Nothing matches."}
                  </TableCell></TableRow>
                )}
                {ignores.data.map((i) => (
                  <TableRow key={i.id}>
                    <TableCell className="max-w-56 align-top">
                      <Link to={`/projects/${i.projectId}?env=${i.environmentId}&app=${i.appId}&tab=vulnerabilities`}
                        className="block truncate text-sm font-medium hover:underline">{i.appName}</Link>
                      <p className="text-muted-foreground truncate text-xs">{projects.find((p) => p.id === i.projectId)?.name ?? i.projectName} · {i.environmentName}</p>
                    </TableCell>
                    <TableCell className="max-w-64 align-top">
                      <div className="flex items-center gap-2">
                        {i.kind === "secret" && <KeyRound aria-label="Secret" className="text-muted-foreground size-3.5 shrink-0" />}
                        <span className="text-sm font-medium">{i.ruleId}</span>
                        {i.severity && <SeverityPill severity={i.severity}>{i.severity}</SeverityPill>}
                      </div>
                      <p className="text-muted-foreground truncate font-mono text-xs" title={i.package}>{i.package}</p>
                    </TableCell>
                    <TableCell className="max-w-md align-top text-sm whitespace-normal break-words">{i.reason}</TableCell>
                    <TableCell className="text-muted-foreground align-top text-xs">
                      {i.createdByEmail ?? "A deleted user"}
                      <p>{timeAgo(i.createdAt)}</p>
                    </TableCell>
                    <TableCell className="align-top text-xs whitespace-nowrap">
                      <span className={cn(i.status === "active" && soon(i.expiresAt) && "text-warning font-medium")}>{ignoreDate.format(new Date(i.expiresAt))}</span>
                      {i.status !== "active" && (
                        <p className="text-muted-foreground">
                          {i.status === "expired" ? "Expired" : `Removed${i.endedByEmail ? ` by ${i.endedByEmail}` : ""}`}
                        </p>
                      )}
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </div>
        )}
      </CardContent>
    </Card>
  )
}

type FailSeverity = Exclude<Severity, "unknown">
const failSeverities: FailSeverity[] = ["critical", "high", "medium", "low"]
const failing = (advice: Advice[], s: FailSeverity) => advice.filter((a) => a.status === "fail" && a.severity === s).length
const plural = (n: number, one: string, many = `${one}s`) => `${n} ${n === 1 ? one : many}`

// AdvisorySection sums up how deployed services follow the advisory's practices, so the
// gaps across projects show in one place.
function AdvisorySection({ projects }: { projects: Project[] }) {
  const f = useFilters()
  const project = f.get("advisoryProject")
  const advisory = useQuery({
    queryKey: ["analytics", "advisory", project],
    queryFn: () => api.get<AnalyticsAdvisory>(`/analytics/advisory${project === ALL ? "" : `?project=${project}`}`),
    refetchInterval: 60_000,
  })
  const d = advisory.data
  const apps = d?.apps ?? []
  const followAll = apps.filter((a) => a.advice.every((x) => x.status === "pass")).length
  const urgent = apps.filter((a) => failing(a.advice, "critical") + failing(a.advice, "high") > 0).length
  const checks = apps.reduce((n, a) => n + a.advice.length, 0)
  const passed = apps.reduce((n, a) => n + a.advice.filter((x) => x.status === "pass").length, 0)
  const unknown = apps.reduce((n, a) => n + a.advice.filter((x) => x.status === "unknown").length, 0)

  // Per practice: how many services fail it, at its worst severity, and how many follow it.
  const practices = new Map<string, { id: string; title: string; failed: number; passed: number; unknown: number; severity?: FailSeverity }>()
  for (const a of apps) {
    for (const x of a.advice) {
      const p = practices.get(x.id) ?? { id: x.id, title: x.title, failed: 0, passed: 0, unknown: 0 }
      if (x.status === "pass") p.passed++
      else if (x.status === "unknown") p.unknown++
      else {
        p.failed++
        if (x.severity && (!p.severity || failSeverities.indexOf(x.severity) < failSeverities.indexOf(p.severity))) p.severity = x.severity
      }
      practices.set(x.id, p)
    }
  }
  const sevRank = (s?: FailSeverity) => (s ? failSeverities.indexOf(s) : 9)
  const byPractice = [...practices.values()].sort((a, b) => sevRank(a.severity) - sevRank(b.severity) || b.failed - a.failed || a.title.localeCompare(b.title))
  const mostCommon = byPractice.reduce<(typeof byPractice)[number] | undefined>((best, p) => (p.failed > (best?.failed ?? 0) ? p : best), undefined)

  const attention = apps
    .filter((a) => a.advice.some((x) => x.status === "fail"))
    .sort((a, b) => {
      for (const s of failSeverities) {
        const n = failing(b.advice, s) - failing(a.advice, s)
        if (n) return n
      }
      return a.appName.localeCompare(b.appName)
    })
    .slice(0, 10)

  return (
    <Card>
      <CardHeader>
        <CardTitle {...h2} className="flex items-center gap-2"><Lightbulb className="size-4" />Advisory</CardTitle>
        <CardDescription>How deployed services follow recommended practices for images and logs</CardDescription>
        <CardAction>
          <FilterSelect label="Advisory project" value={project} onChange={(v) => f.set({ advisoryProject: v })} className="w-44"
            options={[[ALL, "All projects"], ...projects.map((p): [string, string] => [p.id, p.name])]} />
        </CardAction>
      </CardHeader>
      <CardContent className="grid gap-6">
        {advisory.isError && <ErrorNotice error={advisory.error} onRetry={() => advisory.refetch()} />}
        {advisory.isPending && <Skeleton className="h-28" role="status" aria-busy="true" aria-label="Loading advisory summary" />}
        {d && (
          <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
            <Figure title="Following every practice" icon={CircleCheck} iconClass={apps.length && followAll === apps.length ? "text-success" : ""}
              value={percent(followAll, apps.length)}
              detail={apps.length ? `${followAll} of ${plural(apps.length, "deployed service")}` : "Nothing deployed yet"} />
            <Figure title="Need attention" icon={TriangleAlert} iconClass={urgent ? "text-destructive" : ""} value={apps.length ? urgent : "—"}
              detail={apps.length ? `${urgent === 1 ? "service misses" : "services miss"} a critical or high practice` : "Nothing deployed yet"} />
            <Figure title="Most common gap" icon={Lightbulb} value={mostCommon ? plural(mostCommon.failed, "service") : "—"}
              detail={mostCommon ? mostCommon.title : "No gaps found"} />
            <Figure title="Can't tell yet" icon={CircleHelp} value={percent(unknown, checks)}
              detail={checks ? `${unknown} of ${plural(checks, "check")} · ${passed} followed` : "Nothing to check"} />
          </div>
        )}
        {d && (
          <div className="grid gap-6">
            <div className="grid content-start gap-2">
              <h3 className="text-sm font-medium">By practice</h3>
              <div className="overflow-x-auto rounded-lg border">
                <Table>
                  <caption className="sr-only">How many services follow each practice</caption>
                  <TableHeader>
                    <TableRow>
                      <TableHead>Practice</TableHead>
                      <TableHead>Severity</TableHead>
                      <TableHead className="text-right">Not followed</TableHead>
                      <TableHead className="text-right">Followed</TableHead>
                      <TableHead className="text-right">Can't tell</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {byPractice.length === 0 && (
                      <TableRow><TableCell colSpan={5} className="text-muted-foreground py-8 text-center text-sm">Nothing deployed to check yet.</TableCell></TableRow>
                    )}
                    {byPractice.map((p) => (
                      <TableRow key={p.id}>
                        <TableCell className="text-sm font-medium">{p.title}</TableCell>
                        <TableCell className="text-xs">{p.severity ? <SeverityPill severity={p.severity}>{p.severity}</SeverityPill> : <span className="text-muted-foreground">—</span>}</TableCell>
                        <TableCell className={cn("text-right text-sm tabular-nums", p.failed && "font-medium")}>{p.failed}</TableCell>
                        <TableCell className="text-right text-sm tabular-nums">{p.passed}</TableCell>
                        <TableCell className="text-muted-foreground text-right text-sm tabular-nums">{p.unknown}</TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              </div>
            </div>
            <div className="grid content-start gap-2">
              <h3 className="text-sm font-medium">Services with the most to fix</h3>
              <div className="overflow-x-auto rounded-lg border">
                <Table>
                  <caption className="sr-only">Services with the most practices not followed</caption>
                  <TableHeader>
                    <TableRow>
                      <TableHead>Service</TableHead>
                      <TableHead>Not followed</TableHead>
                      <TableHead className="text-right">Followed</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {attention.length === 0 && (
                      <TableRow><TableCell colSpan={3} className="text-muted-foreground py-8 text-center text-sm">Every checked service follows the recommended practices.</TableCell></TableRow>
                    )}
                    {attention.map((a) => (
                      <TableRow key={a.appId} className="focus-within:bg-muted/50 relative">
                        <TableCell className="max-w-72">
                          <Link to={`/projects/${a.projectId}?env=${a.environmentId}&app=${a.appId}&tab=advisory`}
                            className="block truncate text-sm font-medium outline-none after:absolute after:inset-0 hover:underline focus-visible:underline">{a.appName}</Link>
                          <p className="text-muted-foreground truncate text-xs">{a.projectName} · {a.environmentName}</p>
                        </TableCell>
                        <TableCell className="text-xs">
                          <span className="flex flex-wrap gap-1">
                            {failSeverities.filter((s) => failing(a.advice, s) > 0).map((s) => <SeverityPill key={s} severity={s}>{failing(a.advice, s)} {s}</SeverityPill>)}
                          </span>
                        </TableCell>
                        <TableCell className="text-right text-sm tabular-nums">
                          {a.advice.filter((x) => x.status === "pass").length} of {a.advice.length}
                        </TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              </div>
            </div>
            <p className="text-muted-foreground text-xs">Checked {timeAgo(d.checkedAt)}</p>
          </div>
        )}
      </CardContent>
    </Card>
  )
}

function ActivityTable({ projects }: { projects: Project[] }) {
  const f = useFilters()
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
        <CardTitle {...h2} className="flex items-center gap-2"><Activity className="size-4" />Activity</CardTitle>
        <CardDescription>Changes across your projects, newest first</CardDescription>
      </CardHeader>
      <CardContent className="grid gap-4">
        <div className="flex flex-wrap gap-2">
          <FilterSelect label="Activity project" value={project} onChange={(v) => f.set({ project: v, service: ALL })} className="w-44"
            options={[[ALL, "All projects"], ...projects.map((p): [string, string] => [p.id, p.name])]} />
          <FilterSelect label="Activity service" value={service} onChange={(v) => f.set({ service: v })} className="w-48"
            disabled={project === ALL} options={[[ALL, project === ALL ? "Pick a project first" : "All services"], ...services]} />
          <FilterSelect label="Activity user" value={user} onChange={(v) => f.set({ user: v })} className="w-44"
            options={[[ALL, "Everyone"], ...(users.data ?? []).map((u): [string, string] => [u.id, u.displayName || u.email])]} />
          <FilterSelect label="Activity time range" value={range} onChange={(v) => f.set({ range: v })} className="w-36"
            options={[["1", "Last 24 hours"], ["7", "Last 7 days"], ["30", "Last 30 days"], ["90", "Last 90 days"]]} />
        </div>
        {events.isError && <ErrorNotice error={events.error} onRetry={() => events.refetch()} />}
        {events.isPending && <Skeleton className="h-64" role="status" aria-busy="true" aria-label="Loading activity" />}
        {events.data && (
          <div className="overflow-x-auto rounded-lg border">
            <Table>
              <caption className="sr-only">Activity across your projects, newest first</caption>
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
                  return (
                    <TableRow key={e.id} className="focus-within:bg-muted/50 relative">
                      <TableCell className="text-muted-foreground text-sm whitespace-nowrap">
                        <time dateTime={e.occurredAt} title={new Date(e.occurredAt).toLocaleString()}>
                          {timeAgo(e.occurredAt)}{srOnly(`, ${new Date(e.occurredAt).toLocaleString()}`)}
                        </time>
                      </TableCell>
                      <TableCell className="max-w-48 truncate text-sm">{e.actor}</TableCell>
                      <TableCell className="text-sm">{e.projectName}</TableCell>
                      <TableCell className="text-sm">
                        {e.targetName || "—"}
                        {e.environmentName && e.targetType !== "environment" && <span className="text-muted-foreground"> · {e.environmentName}</span>}
                      </TableCell>
                      <TableCell className="text-sm">
                        <span className="flex items-center gap-2">
                          <Icon aria-hidden="true" className="text-muted-foreground size-4 shrink-0" />
                          <Link to={`/projects/${e.projectId}`} className="outline-none after:absolute after:inset-0 hover:underline focus-visible:underline">{text}</Link>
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
        <p className="sr-only" role="status" aria-live="polite">{events.data ? `${rows.length} events shown` : ""}</p>
        {events.hasNextPage && (
          <div><Button variant="outline" disabled={events.isFetchingNextPage} onClick={() => events.fetchNextPage()}>{events.isFetchingNextPage ? "Loading…" : "Load more"}</Button></div>
        )}
      </CardContent>
    </Card>
  )
}

// Each section of Analytics is a page of its own, listed under Analytics in the sidebar,
// and each needs its own permission (see lib/analytics-pages). Every page covers the
// projects you can see, except Images and Domains, which cover every project's apps.
function ProjectsPage({ title, description, children: body }: { title: string; description: string; children: (projects: Project[]) => ReactNode }) {
  const projects = useProjects()
  return (
    <Page title={title} description={description}>
      {projects.isError && <ErrorNotice error={projects.error} onRetry={() => projects.refetch()} />}
      <div className="grid gap-6">{body(projects.data ?? [])}</div>
    </Page>
  )
}

export function AnalyticsOverviewPage() {
  return <ProjectsPage title="Analytics" description="How your projects are doing, across every project you can see.">{(projects) => (
    <>
      <Stats />
      <DeploymentsChart projects={projects} />
    </>
  )}</ProjectsPage>
}

export function AnalyticsSecurityPage() {
  return <ProjectsPage title="Security" description="Vulnerabilities and secrets across every project you can see, and the findings people ignored.">{(projects) => (
    <>
      <SecuritySection projects={projects} />
      <IgnoresSection projects={projects} />
    </>
  )}</ProjectsPage>
}

export function AnalyticsAdvisoryPage() {
  return <ProjectsPage title="Advisory" description="Suggestions for apps across every project you can see.">{(projects) => <AdvisorySection projects={projects} />}</ProjectsPage>
}

export function AnalyticsActivityPage() {
  return <ProjectsPage title="Activity" description="What changed, and who changed it, across every project you can see.">{(projects) => <ActivityTable projects={projects} />}</ProjectsPage>
}

export function AnalyticsImagesPage() {
  return (
    <Page title="Images" description="Which images apps run, from which registries, and what they weigh, across every project.">
      <ImageAnalytics />
    </Page>
  )
}

export function AnalyticsDomainsPage() {
  return (
    <Page title="Domains" description="Every endpoint under each domain, which projects use them, and who added them, across every project.">
      <DomainAnalytics />
    </Page>
  )
}

// Links from before Analytics had pages carry ?tab=. They open the page that tab became,
// keeping their other filters.
const tabPages: Record<string, string> = { overview: "", security: "/security", advisory: "/advisory", activity: "/activity", images: "/images", domains: "/domains" }

export function AnalyticsIndexPage() {
  const [params] = useSearchParams()
  const me = useMe().data
  const tab = params.get("tab")
  if (tab && tab in tabPages) {
    const rest = new URLSearchParams(params)
    rest.delete("tab")
    const query = rest.toString()
    return <Navigate to={`/analytics${tabPages[tab]}${query ? `?${query}` : ""}`} replace />
  }
  if (can(me, "analytics:overview")) return <AnalyticsOverviewPage />
  // Without the overview, Analytics opens on the first page you may see.
  return <Navigate to={allowedAnalyticsPages(me)[0]?.to ?? "/projects"} replace />
}
