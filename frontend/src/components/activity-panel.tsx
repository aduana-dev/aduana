import { useInfiniteQuery, useQuery } from "@tanstack/react-query"
import { BellOff, BellRing, Box, Braces, Check, ChevronRight, CircleX, FolderPlus, GitBranch, GitPullRequest, Globe, Hammer, History, Network, Pencil, Plus, Power, Rocket, RotateCcw, Settings2, Shield, Trash2, Undo2, X, type LucideIcon } from "lucide-react"
import { Spinner } from "@/components/ui/spinner"

import { ItemIcon, Value, opStyle, type AppChanges } from "@/components/changes"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Skeleton } from "@/components/ui/skeleton"
import { alertName, offSpan } from "@/components/alerts"
import { api, type AlertKind } from "@/lib/api"
import { cn } from "@/lib/utils"
import { useState } from "react"

export interface ActivityEvent {
  id: string
  seq: number
  occurredAt: string
  actor: string
  actorType: "user" | "agent" | "system" | "anonymous"
  action: string
  targetType: string
  targetId: string
  targetName: string
  environmentId: string | null
  environmentName: string
  failed: boolean
  via?: string // The MCP client, such as Claude Code, the person acted through
  details: { apps?: string[]; app?: string; name?: string; pullRequest?: number; toRevision?: number; host?: string; summary?: string; commit?: string; kind?: AlertKind
    revision?: number; abortedRevision?: number; stopped?: number; step?: string; from?: string; until?: string | null; to?: string; outcome?: string }
}

type Page = { events: ActivityEvent[]; next: number | null }

// ActivityChanges is what one activity event changed: each app's settings diff, the other
// values it recorded, and why it failed.
type ActivityChanges = { apps: AppChanges[]; fields: { key: string; label: string; before?: string; after: string }[]; error?: string }

// actorName is who did something, as Activity names them: "Ada via Claude Code" for a
// change made through an MCP connection.
function actorName(e: Pick<ActivityEvent, "actor" | "actorType" | "via">): string {
  const who = e.actorType === "user" ? e.actor.replace(/\s*<[^>]*>$/, "") || e.actor : e.actorType === "agent" ? "Cluster agent" : "aduana"
  return e.via ? `${who} via ${e.via}` : who
}

export const activityKey = (projectId: string) => ["activity", projectId]

export function useActivity(projectId: string, enabled: boolean) {
  return useInfiniteQuery({
    queryKey: activityKey(projectId),
    enabled,
    initialPageParam: null as number | null,
    queryFn: ({ pageParam }) => api.get<Page>(`/projects/${projectId}/activity${pageParam ? `?before=${pageParam}` : ""}`),
    getNextPageParam: (last) => last.next,
    refetchInterval: 30_000, // Live events refresh it sooner
  })
}

// releaseText says how a deploy that waited for a scan ended.
function releaseText(d: ActivityEvent["details"]) {
  const what = d.apps?.length ? d.apps.join(", ") : "the changes"
  switch (d.outcome) {
    case "deployed": return `The scan passed, so ${what} deployed`
    case "requested": return `The scan passed, so deploying ${what} waits for approval`
    case "blocked": return `Didn't deploy ${what}: the security gate blocked an image`
    case "cancelled": return "Dropped a deploy that waited for a scan, as its changes moved on"
    default: return `Couldn't deploy ${what} after its scan`
  }
}

// describe turns an audit action into what people did, in words.
export function describe(e: ActivityEvent): { text: string; icon: LucideIcon } {
  const d = e.details
  switch (e.action) {
    case "project.create": return { text: "Created the project", icon: FolderPlus }
    case "environment.create": return { text: "Created the environment", icon: Plus }
    case "environment.delete": return { text: "Deleted the environment", icon: Trash2 }
    case "environment.pr_create": return { text: `Created a PR environment for #${d.pullRequest ?? "?"}`, icon: GitPullRequest }
    case "environment.pr_delete": return { text: `Removed the PR environment for #${d.pullRequest ?? "?"}`, icon: Trash2 }
    case "environment.pr_rule_update": return { text: "Changed PR environments", icon: GitPullRequest }
    case "environment.deploy": return { text: d.apps?.length ? `Deployed ${d.apps.join(", ")}` : "Deployed changes", icon: Rocket }
    case "environment.approval_update": return { text: "Changed who approves deploys", icon: Shield }
    case "deploy.hold": return { text: `Deployed ${d.apps?.length ? d.apps.join(", ") : "changes"}, waiting for a scan`, icon: Rocket }
    case "deploy.release": return { text: releaseText(d), icon: d.outcome === "deployed" || d.outcome === "requested" ? Rocket : X }
    case "deploy.cancel": return { text: "Called off a deploy that waited for a scan", icon: X }
    case "deploy.approve": return { text: "Approved a deploy", icon: Check }
    case "deploy.reject": return { text: "Rejected a deploy", icon: X }
    case "app.create": return { text: "Created the app", icon: Plus }
    case "app.delete": return { text: "Deleted the app", icon: Trash2 }
    case "app.restore": return { text: "Restored the app", icon: Undo2 }
    case "app.duplicate": return { text: "Duplicated the app", icon: Plus }
    case "app.update": return { text: "Changed settings", icon: Settings2 }
    case "app.variables_update": return { text: "Changed variables", icon: Braces }
    case "app.security_update": return { text: "Changed security settings", icon: Shield }
    case "app.connect": return { text: d.to ? `Let it call ${d.to}` : "Let it call a destination", icon: Network }
    case "app.disconnect": return { text: d.to ? `Stopped it calling ${d.to}` : "Removed a connection", icon: Network }
    case "app.auto_deploy.set": return { text: "Changed how it follows new image versions", icon: Settings2 }
    case "app.base_update.set": return { text: "Changed when its base image updates", icon: Settings2 }
    case "app.rebuild.set": return { text: "Changed automatic rebuilds", icon: Settings2 }
    case "app.network_update": return { text: "Changed network policies", icon: Network }
    case "app.repo.update": return { text: "Changed the repository settings", icon: GitBranch }
    case "app.deploy": return { text: "Deployed", icon: Rocket }
    case "app.restart": return { text: "Restarted", icon: RotateCcw }
    case "app.stop": return { text: "Shut down", icon: Power }
    case "app.start": return { text: "Started", icon: Power }
    case "app.rollback": return { text: d.toRevision ? `Rolled back to revision ${d.toRevision}` : "Rolled back", icon: Undo2 }
    case "app.discard": return { text: "Discarded changes", icon: Undo2 }
    case "app.rollout_promote": return { text: d.revision ? `Promoted revision ${d.revision}` : "Promoted the new revision", icon: Rocket }
    case "app.rollout_abort": return { text: d.abortedRevision ? `Aborted revision ${d.abortedRevision}` : "Aborted the new revision", icon: X }
    case "app.rollout_ready": return { text: d.revision ? `Revision ${d.revision} is ready to promote` : "New revision is ready to promote", icon: Check }
    case "app.rollout_failed": return { text: d.revision ? `Revision ${d.revision} isn't healthy` : "New revision isn't healthy", icon: X }
    case "app.rollout_settle": return { text: d.stopped ? `Stopped revision ${d.stopped}` : "Stopped the previous revision", icon: Check }
    case "app.rollout_complete": return { text: d.step ? `${d.step[0].toUpperCase()}${d.step.slice(1)}` : "Finished moving slots", icon: Check }
    case "build.queue": return { text: d.commit ? `Started a build of ${d.commit.slice(0, 7)}` : "Started a build", icon: Hammer }
    case "domain.add": return { text: `Added ${d.host ?? "a domain"}`, icon: Globe }
    case "domain.verify": return { text: `Verified ${d.host ?? "a domain"}`, icon: Globe }
    case "domain.delete": return { text: `Removed ${d.host ?? "a domain"}`, icon: Globe }
    case "endpoint.approve": return { text: `Approved the endpoint ${d.host ?? ""}`.trim(), icon: Check }
    case "alert.open": return { text: `${d.kind ? alertName({ kind: d.kind, name: d.name }) : "An"} alert opened${d.summary ? `: ${d.summary}` : ""}`, icon: BellRing }
    case "alert.resolve": return { text: `${d.kind ? alertName({ kind: d.kind, name: d.name }) : "An"} alert resolved${d.summary ? `: ${d.summary.toLowerCase()}` : ""}`, icon: BellOff }
    case "alert.acknowledge": return { text: d.kind ? `Acknowledged the alert "${alertName({ kind: d.kind, name: d.name })}"` : "Acknowledged an alert", icon: Check }
    case "alert.disable": {
      const what = d.kind ? `the alert "${alertName({ kind: d.kind, name: d.name })}"` : "an alert"
      return { text: `Turned off ${what} for this app ${offSpan(d.from ?? null, d.until ?? null)}`, icon: BellOff }
    }
    case "alert.enable": return { text: `${d.kind ? alertName({ kind: d.kind, name: d.name }) : "An"} alert is on again for this app${d.summary ? `, ${d.summary}` : ""}`, icon: BellRing }
    case "environment.alert_rule_reenable": return { text: `${d.kind ? alertName({ kind: d.kind, name: d.name }) : "An"} alert rule is on again${d.summary ? `, ${d.summary}` : ""}`, icon: BellRing }
    case "environment.alert_rules_update": return { text: "Changed the built-in alert rules", icon: BellRing }
    case "environment.alert_rule_create": return { text: d.name ? `Added the alert rule "${d.name}"` : "Added an alert rule", icon: BellRing }
    case "environment.alert_rule_update": return { text: d.name ? `Changed the alert rule "${d.name}"` : "Changed an alert rule", icon: BellRing }
    case "environment.alert_rule_delete": return { text: d.name ? `Deleted the alert rule "${d.name}"` : "Deleted an alert rule", icon: Trash2 }
    case "endpoint.reject": return { text: `Rejected the endpoint ${d.host ?? ""}`.trim(), icon: X }
  }
  // Anything newer reads well enough from its name: app.foo_bar is "Foo bar".
  const verb = e.action.split(".").pop()!.replace(/_/g, " ")
  return { text: verb[0].toUpperCase() + verb.slice(1), icon: Pencil }
}

// Settings save as people type, so one sitting leaves many records. Runs of the same
// change by the same person to the same thing collapse into one row.
type Row = ActivityEvent & { count: number; oldestId: string }
function collapse(events: ActivityEvent[]): Row[] {
  const rows: Row[] = []
  for (const e of events) {
    const last = rows[rows.length - 1]
    const edit = e.action === "app.update" || e.action.endsWith("_update")
    if (last && edit && !e.failed && !last.failed && last.action === e.action && last.targetId === e.targetId && last.actor === e.actor && last.via === e.via
      && new Date(last.occurredAt).getTime() - new Date(e.occurredAt).getTime() < 30 * 60_000) {
      last.count++
      last.oldestId = e.id
      continue
    }
    rows.push({ ...e, count: 1, oldestId: e.id })
  }
  return rows
}

const rtf = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" })
const units: [number, Intl.RelativeTimeFormatUnit][] = [[60, "second"], [60, "minute"], [24, "hour"], [7, "day"], [4.345, "week"], [12, "month"], [Infinity, "year"]]
export function timeAgo(iso: string) {
  let v = (new Date(iso).getTime() - Date.now()) / 1000
  for (const [n, unit] of units) {
    if (Math.abs(v) < n) return rtf.format(Math.round(v), unit)
    v /= n
  }
  return ""
}

// ActivityPanel lists every change made in the project, newest first. A change to an
// app in the environment on screen opens that app.
export function ActivityPanel({ projectId, environmentId, appIds, onOpenApp, onClose }: {
  projectId: string; environmentId?: string; appIds: Set<string>; onOpenApp: (id: string) => void; onClose: () => void
}) {
  const activity = useActivity(projectId, true)
  const rows = collapse(activity.data?.pages.flatMap((p) => p.events) ?? [])
  const [open, setOpen] = useState<Row | null>(null)

  return (
    <aside aria-label="Activity" className="bg-card flex min-h-0 flex-1 flex-col overflow-hidden rounded-xl border">
      <header className="flex items-center gap-2 border-b px-4 py-3">
        <History className="text-muted-foreground size-4" />
        <h2 className="text-sm font-semibold">Activity</h2>
        <Button variant="ghost" size="icon" className="ml-auto size-7" aria-label="Close activity" onClick={onClose}><X /></Button>
      </header>
      <div className="min-h-0 flex-1 overflow-y-auto">
        {activity.isPending && (
          <div className="grid gap-4 p-4">{[0, 1, 2, 3].map((i) => <Skeleton key={i} className="h-12" />)}</div>
        )}
        {activity.isError && <p className="text-destructive p-4 text-sm">{activity.error.message}</p>}
        {activity.isSuccess && rows.length === 0 && (
          <p className="text-muted-foreground px-4 py-10 text-center text-sm">Nothing has changed yet. Changes people make show up here.</p>
        )}
        <ol className="grid">
          {rows.map((e) => {
            const { text, icon: Icon } = describe(e)
            const elsewhere = e.environmentId && environmentId && e.environmentId !== environmentId
            const body = (
              <>
                <span className={cn("mt-0.5 flex size-7 shrink-0 items-center justify-center rounded-full border",
                  e.failed ? "border-destructive/40 text-destructive" : "text-muted-foreground")}>
                  {e.failed ? <CircleX className="size-3.5" /> : <Icon className="size-3.5" />}
                </span>
                <span className="grid min-w-0 flex-1 gap-0.5">
                  {e.targetName && e.targetType !== "project" && (
                    <span className="flex min-w-0 items-center gap-1.5 text-xs font-medium">
                      <span className="truncate">{e.targetName}</span>
                      {elsewhere && <span className="text-muted-foreground shrink-0 rounded border px-1 text-[10px] font-normal">{e.environmentName}</span>}
                    </span>
                  )}
                  <span className={cn("text-sm", e.failed && "text-destructive")}>
                    {e.failed ? `Failed: ${text.toLowerCase()}` : text}
                    {e.count > 1 && <span className="text-muted-foreground"> · {e.count} times</span>}
                  </span>
                  <span className="text-muted-foreground truncate text-xs">
                    <span title={e.actor}>{actorName(e)}</span> · <time dateTime={e.occurredAt} title={new Date(e.occurredAt).toLocaleString()}>{timeAgo(e.occurredAt)}</time>
                  </span>
                </span>
                <ChevronRight className="text-muted-foreground/60 mt-2 size-4 shrink-0 opacity-0 transition-opacity group-hover:opacity-100" />
              </>
            )
            return (
              <li key={e.id} className="border-b last:border-b-0">
                <button type="button" onClick={() => setOpen(e)} className="group hover:bg-muted/50 flex w-full gap-3 px-4 py-3 text-left transition-colors">{body}</button>
              </li>
            )
          })}
        </ol>
        {activity.hasNextPage && (
          <div className="p-3">
            <Button variant="ghost" size="sm" className="w-full" disabled={activity.isFetchingNextPage} onClick={() => activity.fetchNextPage()}>
              {activity.isFetchingNextPage && <Spinner />} Show older
            </Button>
          </div>
        )}
      </div>
      <ActivityDialog projectId={projectId} row={open} onClose={() => setOpen(null)}
        onOpenApp={open && open.targetType === "app" && appIds.has(open.targetId) ? () => { onOpenApp(open.targetId); setOpen(null) } : undefined} />
    </aside>
  )
}

// ActivityDialog shows what one change did: each app's settings and variables before and
// after, the same way the list of changes to apply shows them. A run of edits shown as one
// row is compared from before the first edit to after the last.
function ActivityDialog({ projectId, row, onClose, onOpenApp }: {
  projectId: string; row: Row | null; onClose: () => void; onOpenApp?: () => void
}) {
  const since = row && row.oldestId !== row.id ? `?since=${row.oldestId}` : ""
  const changes = useQuery({
    queryKey: ["activity-changes", projectId, row?.id, row?.oldestId],
    enabled: !!row,
    queryFn: () => api.get<ActivityChanges>(`/projects/${projectId}/activity/${row!.id}/changes${since}`),
    staleTime: Infinity, // What happened doesn't change
  })
  if (!row) return null
  const { text } = describe(row)
  const apps = changes.data?.apps ?? []
  const fields = changes.data?.fields ?? []
  const error = changes.data?.error
  const withBefore = fields.some((f) => f.before)

  return (
    <Dialog open onOpenChange={(v) => !v && onClose()}>
      <DialogContent className="max-h-[85svh] overflow-y-auto sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>
            {row.failed ? `Failed: ${text.toLowerCase()}` : text}
            {row.targetName && row.targetType !== "project" && <span className="text-muted-foreground font-normal"> · {row.targetName}</span>}
          </DialogTitle>
          <DialogDescription>
            {actorName(row)}
            {" · "}{new Date(row.occurredAt).toLocaleString()}
            {row.count > 1 && ` · ${row.count} edits, shown together`}
            {row.environmentName && row.targetType !== "environment" && ` · ${row.environmentName}`}
          </DialogDescription>
        </DialogHeader>

        {changes.isPending && <Skeleton className="h-24" />}
        {changes.isError && <p className="text-muted-foreground text-sm">{changes.error.message}</p>}
        {error && (
          <p className="border-destructive/40 bg-destructive/5 text-destructive rounded-lg border px-3 py-2.5 text-sm break-words">{error}</p>
        )}
        {fields.length > 0 && (
          <section className="rounded-lg border px-3 pb-2">
            <div className={cn("text-muted-foreground grid gap-2 py-2 text-xs", withBefore ? "grid-cols-[minmax(0,1.1fr)_minmax(0,1fr)_minmax(0,1fr)]" : "grid-cols-[minmax(0,1fr)_minmax(0,2fr)]")}>
              <span>Field</span>{withBefore && <span>Before</span>}<span>{withBefore ? "After" : "Value"}</span>
            </div>
            {fields.map((f) => (
              <div key={f.key} className={cn("grid items-start gap-2 py-1 text-sm", withBefore ? "grid-cols-[minmax(0,1.1fr)_minmax(0,1fr)_minmax(0,1fr)]" : "grid-cols-[minmax(0,1fr)_minmax(0,2fr)]")}>
                <span className="text-muted-foreground break-words">{f.label}</span>
                {withBefore && (f.before
                  ? <span className={cn("break-words", f.before !== f.after && "text-muted-foreground line-through decoration-destructive/60")}>{f.before}</span>
                  : <span className="text-muted-foreground text-xs italic">—</span>)}
                <span className={cn("break-words", withBefore && f.before && f.before !== f.after && "text-emerald-600 dark:text-emerald-400")}>{f.after || <span className="text-muted-foreground text-xs italic">none</span>}</span>
              </div>
            ))}
          </section>
        )}
        {changes.isSuccess && apps.length === 0 && fields.length === 0 && !error && (
          <p className="text-muted-foreground text-sm">There are no further details for this change.</p>
        )}
        {apps.map((app) => (
          <section key={app.appId} className="rounded-lg border">
            <header className="flex items-center gap-2 px-3 py-2.5 text-sm">
              <Box className="text-muted-foreground size-4" />
              <span className="font-medium text-primary">{app.name}</span>
              <span className="text-muted-foreground">{app.new ? "created" : app.items.length ? `${app.items.length} ${app.items.length === 1 ? "change" : "changes"}` : "no visible changes"}</span>
            </header>
            {app.items.length > 0 && (
              <div className="border-t px-3 pb-2">
                <div className="text-muted-foreground grid grid-cols-[minmax(0,1.1fr)_minmax(0,1fr)_minmax(0,1fr)] gap-2 py-2 text-xs">
                  <span>Change</span><span>Before</span><span>After</span>
                </div>
                {app.items.map((it) => {
                  const st = opStyle[it.op]
                  return (
                    <div key={it.key} className="grid grid-cols-[minmax(0,1.1fr)_minmax(0,1fr)_minmax(0,1fr)] items-start gap-2 py-1">
                      <span className={cn("flex min-h-8 min-w-0 items-center gap-1.5 text-xs", st.text)}>
                        <span aria-hidden className="w-2 font-mono">{st.sign}</span>
                        <ItemIcon kind={it.kind} />
                        <span className="text-foreground truncate font-mono" title={it.name}>{it.name}</span>
                      </span>
                      {!it.from ? <div className="text-muted-foreground px-2 text-xs italic">none</div>
                        : <Value text={it.from} kind={it.kind} className={cn("break-words whitespace-normal", it.op === "remove" && "line-through decoration-destructive/60")} />}
                      {it.op === "remove" ? <div className="text-muted-foreground px-2 text-xs italic">removed</div>
                        : !it.to ? <div className="text-muted-foreground px-2 text-xs italic">none</div>
                        : <Value text={it.to} kind={it.kind} className={cn("break-words whitespace-normal", st.to)} />}
                    </div>
                  )
                })}
              </div>
            )}
          </section>
        ))}

        <DialogFooter>
          {onOpenApp && <Button variant="outline" onClick={onOpenApp}>Open {row.targetName || "app"}</Button>}
          <Button onClick={onClose}>Close</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
