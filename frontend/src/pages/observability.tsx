import { useQuery } from "@tanstack/react-query"
import { BellRing, Check } from "lucide-react"
import { useEffect, useMemo } from "react"
import { Link } from "react-router-dom"

import { alertName, alertReading, worst } from "@/components/alerts"
import { Notice, ObservabilityView, type Section, type Source } from "@/components/observability"
import { ErrorNotice } from "@/components/page"
import { RememberFilters } from "@/components/remember-filters"
import { Button } from "@/components/ui/button"
import { Combobox } from "@/components/ui/combobox"
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia } from "@/components/ui/empty"
import { MultiCombobox } from "@/components/ui/multi-combobox"
import { SidebarTrigger } from "@/components/ui/sidebar"
import { Skeleton } from "@/components/ui/skeleton"
import { api, type GlobalAlert, type ObservabilityScope } from "@/lib/api"
import { defaultEnvs, globalKeys, useFilterParams } from "@/lib/observability-filters"
import { timeAgo } from "@/lib/utils"

type ScopeEnv = ObservabilityScope["projects"][number]["environments"][number]

// The environments picker: production by default, every environment, every one with the
// pull requests' copies too, or one environment by name. Names never start with @.
const production = defaultEnvs
const everyEnv = "@all"
const withPullRequests = "@pr"

// inScope says whether an environment is picked, as the server reads the same filters.
function inScope(e: ScopeEnv, envs: string) {
  if (envs === production) return e.production
  if (envs === everyEnv) return !e.pullRequest
  if (envs === withPullRequests) return true
  return e.name === envs
}

// GlobalAlerts lists the open alerts across the projects picked. Acknowledging and tuning
// them stays in each project's view, which each alert links to.
function GlobalAlerts({ alerts, app }: { alerts: { data?: GlobalAlert[]; error: Error | null }; app: string | null }) {
  if (alerts.error) return <ErrorNotice error={alerts.error} />
  if (!alerts.data) return <Skeleton className="h-64" />
  const open = alerts.data.filter((a) => !app || a.appId === app)
  if (open.length === 0) {
    return (
      <Empty className="border px-4 py-6">
        <EmptyHeader>
          <EmptyMedia variant="icon"><Check className="text-success" /></EmptyMedia>
          <EmptyDescription>No open alerts{app ? " for this app" : ""}.</EmptyDescription>
        </EmptyHeader>
      </Empty>
    )
  }
  return (
    <div className="grid gap-2">
      <p className="text-muted-foreground text-sm">To acknowledge an alert or change its rules, open it in its project.</p>
      {open.map((a) => (
        <div key={a.id} className="border-destructive/40 bg-destructive/5 flex flex-wrap items-center gap-3 rounded-xl border p-3">
          <BellRing className="text-destructive size-4 shrink-0" />
          <div className="grid min-w-0 flex-1 gap-0.5">
            <p className="text-sm font-medium">{a.appName || "deleted app"} · {alertName(a)}</p>
            <p className="text-muted-foreground text-xs">
              {a.projectName} / {a.environmentName} · {alertReading(a)} · opened {timeAgo(a.openedAt)}
              {a.kind !== "traffic" && a.peak !== a.value && ` · worst ${worst(a)}`}
            </p>
          </div>
          <Button size="sm" variant="outline" asChild>
            <Link to={`/projects/${a.projectId}?${new URLSearchParams({ env: a.environmentName, view: "observability", section: "alerts", oapp: a.appId })}`}>Open in project</Link>
          </Button>
        </div>
      ))}
    </div>
  )
}

// ObservabilityPage is the Observability view across projects: the requests, logs and
// traces of every environment the person may read, together, so a request can be followed
// from one project into another.
export function ObservabilityPage() {
  return <RememberFilters scope="all" keys={globalKeys}><AcrossProjects /></RememberFilters>
}

function AcrossProjects() {
  const { params, set: setParam } = useFilterParams()
  const scope = useQuery({ queryKey: ["observability", "scope"], queryFn: () => api.get<ObservabilityScope>("/observability/scope"), refetchInterval: 60_000 })
  const allProjects = useMemo(() => scope.data?.projects ?? [], [scope.data])
  const picked = useMemo(() => (params.get("project") ?? "").split(",").filter(Boolean), [params])
  const envs = params.get("env") ?? production

  // A project that's gone, or no longer readable, drops out of the filter.
  const known = useMemo(() => picked.filter((id) => allProjects.some((p) => p.id === id)), [picked, allProjects])
  const projects = useMemo(() => (known.length > 0 ? allProjects.filter((p) => known.includes(p.id)) : allProjects), [known, allProjects])
  const shown = useMemo(() => projects.map((p) => ({ ...p, environments: p.environments.filter((e) => inScope(e, envs)) })).filter((p) => p.environments.length > 0), [projects, envs])

  // Apps are named with their project, and with their environment when several of the
  // project's are shown, or theirs isn't: a trace can reach apps outside the filters.
  const { names, appOptions } = useMemo(() => {
    const names = new Map<string, string>()
    const shownEnvs = new Map(shown.map((p) => [p.id, p.environments.map((e) => e.id)]))
    const nameOf = (projectId: string, env: ScopeEnv, app: string) => {
      const envs = shownEnvs.get(projectId) ?? []
      return envs.length > 1 || !envs.includes(env.id) ? `${app} · ${env.name}` : app
    }
    for (const p of allProjects) for (const e of p.environments) for (const a of e.apps) names.set(a.id, `${p.name} / ${nameOf(p.id, e, a.name)}`)
    const appOptions = shown.map((p) => ({
      heading: p.name,
      options: p.environments.flatMap((e) => e.apps.map((a) => {
        const name = nameOf(p.id, e, a.name)
        return { value: a.id, label: name, text: `${p.name} ${name}` }
      })).sort((a, b) => a.label.localeCompare(b.label)),
    })).filter((g) => g.options.length > 0)
    return { names, appOptions }
  }, [shown, allProjects])

  const scopeQuery = useMemo(() => {
    const q = new URLSearchParams()
    if (known.length > 0) q.set("project", known.join(","))
    if (envs === production) q.set("production", "true")
    else if (envs === withPullRequests) q.set("pullRequests", "true")
    else if (envs !== everyEnv) q.set("environment", envs)
    return q.toString()
  }, [known, envs])
  const envPaths = useMemo(() => new Map(allProjects.flatMap((p) => p.environments.map((e) => [e.id, `/projects/${p.id}/environments/${e.id}`]))), [allProjects])
  const source: Source = useMemo(() => ({ base: "", scope: scopeQuery, envPath: (id) => envPaths.get(id) ?? null }), [scopeQuery, envPaths])

  const alerts = useQuery({
    queryKey: ["observability", "alerts", scopeQuery],
    queryFn: () => api.get<{ alerts: GlobalAlert[] }>(`/observability/alerts?${scopeQuery}`),
    refetchInterval: 30_000,
    enabled: !!scope.data,
  })
  useEffect(() => { if (alerts.error) console.error("Open alerts can't be read:", alerts.error) }, [alerts.error])

  // The environments a name can pick: those of the projects shown, pull requests' copies aside.
  const envNames = [...new Set(projects.flatMap((p) => p.environments.filter((e) => !e.pullRequest).map((e) => e.name)))].sort()
  const filters = (
    <>
      <MultiCombobox value={known} onValueChange={(v) => setParam({ project: v.join(","), oapp: null })} size="sm" align="end"
        options={allProjects.map((p) => ({ value: p.id, label: p.name }))} disabled={!scope.data}
        placeholder="All projects" aria-label="Projects" searchPlaceholder="Search projects" emptyText="No project matches." />
      <Combobox value={envs} onValueChange={(v) => setParam({ env: v, oapp: null })} size="sm" align="end" aria-label="Environments" className="w-auto max-w-56"
        searchPlaceholder="Search environments" emptyText="No environment matches." disabled={!scope.data}
        groups={[
          { options: [{ value: production, label: "Production" }, { value: everyEnv, label: "All environments" }, { value: withPullRequests, label: "All, with pull requests" }] },
          ...(envNames.length > 0 ? [{ heading: "Environment", options: envNames.map((n) => ({ value: n, label: n })) }] : []),
        ]} />
    </>
  )

  const blocked = (section: Section) => {
    if (scope.isError) return <ErrorNotice error={scope.error} />
    if (!scope.data) return <Skeleton className="h-64" />
    if (allProjects.length === 0) {
      return <Notice title="Nothing to show yet">You can see an app's requests, logs and traces here once you're given access to them in a project.</Notice>
    }
    if (shown.length === 0) {
      return (
        <Notice title="No environment matches">
          {envs === production ? "None of these projects has a production environment you can read. Pick other environments above." : "Pick other projects or environments above."}
        </Notice>
      )
    }
    if (section !== "alerts" && !shown.some((p) => p.environments.some((e) => e.observed))) {
      return <Notice title="These environments aren't observed">Observability is turned on per cluster by your platform team. Once it's on, the apps show up here without any change to them.</Notice>
    }
    return null
  }

  return (
    <div className="bg-sidebar flex h-svh flex-col">
      <header className="flex min-h-11 items-center gap-1.5 px-3 py-2 md:px-4">
        <SidebarTrigger className="md:hidden" />
        <span aria-hidden className="bg-border mx-1 h-4 w-px md:hidden" />
        <h1 className="text-sm font-semibold">Observability</h1>
        <p className="text-muted-foreground ml-2 hidden truncate text-sm md:block">Requests, logs and traces across your projects</p>
      </header>
      <div className="flex min-h-0 flex-1 px-2 pb-2">
        <main className="bg-background relative flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden rounded-xl border">
          <ObservabilityView source={source} appOptions={appOptions} appsLoaded={!!scope.data} names={names} openAlerts={alerts.data?.alerts.length ?? 0}
            blocked={blocked} filters={filters}
            alerts={(app) => <GlobalAlerts alerts={{ data: alerts.data?.alerts, error: alerts.error }} app={app} />} />
        </main>
      </div>
    </div>
  )
}
