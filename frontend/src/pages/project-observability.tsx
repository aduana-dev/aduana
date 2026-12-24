import { useQuery } from "@tanstack/react-query"
import { useMemo } from "react"
import { Link } from "react-router-dom"

import { AlertsSection } from "@/components/alerts"
import { Notice, ObservabilityView, type Section, type Source } from "@/components/observability"
import { ErrorNotice } from "@/components/page"
import { Skeleton } from "@/components/ui/skeleton"
import { api, type App, type Environment, type ObservabilityStatus } from "@/lib/api"

function SettingsLink({ env }: { env: Environment }) {
  return <Link to={`/clusters/${env.clusterId}?tab=observability`} className="text-foreground underline underline-offset-2">{env.clusterName}'s settings</Link>
}

// Alerts are judged on the request metrics.
const signal = { metrics: "metrics", logs: "logs", traces: "traces", alerts: "metrics" } as const

// ProjectObservability shows what the cluster observed of an environment's apps: the
// requests they served, the lines they logged and the traces of their requests, with
// nothing added to the apps.
// With appId it is the Observability tab of one app: the same sections, narrowed to that app and
// laid out to sit inside the app's panel instead of filling the page. metricsOnly leaves out
// the other sections and their picker, for the app's Metrics tab.
export function ProjectObservability({ projectId, env, apps, appsLoaded = true, canAlert, appId, metricsOnly }: { projectId: string; env: Environment; apps: App[]; appsLoaded?: boolean; canAlert: boolean; appId?: string; metricsOnly?: boolean }) {
  const base = `/projects/${projectId}/environments/${env.id}`
  const source: Source = useMemo(() => ({ base, clusterName: env.clusterName, envPath: () => base }), [base, env.clusterName])
  const status = useQuery({
    queryKey: ["observability", "status", base],
    queryFn: () => api.get<ObservabilityStatus>(`${base}/observability/status`),
    refetchInterval: 30_000,
  })
  const names = useMemo(() => new Map(apps.map((a) => [a.id, a.name])), [apps])
  const appOptions = useMemo(() => [{ options: [...apps].sort((a, b) => a.name.localeCompare(b.name)).map((a) => ({ value: a.id, label: a.name })) }], [apps])
  const openAlerts = apps.filter((a) => !appId || a.id === appId).reduce((n, a) => n + (a.alerts?.length ?? 0), 0)
  const s = status.data
  const blocked = (section: Section) => {
    if (status.isError) return <ErrorNotice error={status.error} />
    if (!s) return <Skeleton className="h-64" />
    // Storage, memory and CPU alerts need only the cluster's agent.
    if (section === "alerts") return null
    if (!s.enabled) {
      return (
        <Notice title={`${env.clusterName} isn't observed`}>
          Observability is turned on per cluster, in <SettingsLink env={env} />. Once it's on, this environment's apps show up here without any change to them.
        </Notice>
      )
    }
    if (!s.signals[signal[section]]) {
      return (
        <Notice title={`${section[0].toUpperCase()}${section.slice(1)} are off for this cluster`}>
          They're turned on in <SettingsLink env={env} />.{section === "logs" && " Live logs are still in each app's panel."}
        </Notice>
      )
    }
    return null
  }
  return (
    <ObservabilityView source={source} appOptions={appOptions} appsLoaded={appsLoaded} names={names} openAlerts={openAlerts} blocked={blocked} appId={appId} metricsOnly={metricsOnly}
      alerts={(app, paused) => <AlertsSection base={base} app={app} names={names} canWrite={canAlert} paused={paused} />} />
  )
}
