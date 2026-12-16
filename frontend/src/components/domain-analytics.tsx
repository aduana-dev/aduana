import { useQuery } from "@tanstack/react-query"
import { Globe, Hourglass, Link2, Radio, Search, X } from "lucide-react"
import { useState, type ReactNode } from "react"
import { Link, useSearchParams } from "react-router-dom"

import { ErrorNotice } from "@/components/page"
import { count, Figure, Ranked, tally } from "@/components/ranked"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Combobox } from "@/components/ui/combobox"
import { Input } from "@/components/ui/input"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Skeleton } from "@/components/ui/skeleton"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { api, type DomainAnalytics as DomainAnalyticsData, type EndpointUse } from "@/lib/api"
import { timeAgo } from "@/lib/utils"

const ALL = "all"
const canvasLink = (r: { projectId: string; environmentId: string; appId: string }) => `/projects/${r.projectId}?env=${r.environmentId}&app=${r.appId}`

const states: Record<EndpointUse["state"], { label: string; badge: ReactNode }> = {
  live: { label: "Live", badge: <Badge variant="secondary" className="gap-1.5"><span className="size-2 rounded-full bg-success" /> Live</Badge> },
  not_deployed: { label: "Not deployed", badge: <Badge variant="outline">Not deployed</Badge> },
  pending: { label: "Waiting for approval", badge: <Badge variant="outline" className="gap-1 border-warning/50 text-warning"><Hourglass /> Waiting for approval</Badge> },
  rejected: { label: "Rejected", badge: <Badge variant="destructive" className="gap-1"><X /> Rejected</Badge> },
}

const PAGE = 25

// The URL keys of the filters. The Analytics page's other tabs have filters of their own,
// so these carry a prefix, except domain, which only this tab uses.
const keys: Record<string, string> = { domain: "domain", project: "domainProject", state: "domainState", by: "domainBy" }

// DomainAnalytics shows how the domains are used and by whom. Every figure follows the
// filters, which live in the URL so a view can be shared.
export function DomainAnalytics() {
  const [params, setParams] = useSearchParams()
  const get = (k: string) => params.get(keys[k]) ?? ALL
  const set = (k: string, v: string) => setParams((p) => {
    if (v === ALL || v === "") p.delete(keys[k])
    else p.set(keys[k], v)
    return p
  }, { replace: true })
  const toggle = (k: string, v: string) => set(k, get(k) === v ? ALL : v)
  const [search, setSearch] = useState("")
  const [limit, setLimit] = useState(PAGE)
  const analytics = useQuery({
    queryKey: ["domain-analytics"],
    queryFn: () => api.get<DomainAnalyticsData>("/domains/analytics"),
    refetchInterval: 60_000,
  })
  if (analytics.isPending) return <Skeleton className="h-64" />
  if (analytics.isError) return <ErrorNotice error={analytics.error} />
  const { domains, endpoints } = analytics.data
  const domain = get("domain"), project = get("project"), state = get("state"), addedBy = get("by")
  const unknown = "Not recorded"
  const needle = search.trim().toLowerCase()
  const matches = (e: EndpointUse, skip?: string) =>
    (skip === "domain" || domain === ALL || e.domain === domain)
    && (skip === "project" || project === ALL || e.projectId === project)
    && (skip === "by" || addedBy === ALL || (e.addedBy || unknown) === addedBy)
    && (state === ALL || e.state === state)
    && (!needle || `${e.protocol}://${e.host}${e.path} ${e.port} ${e.portName} ${e.appName} ${e.projectName} ${e.environmentName} ${e.clusterName} ${e.addedBy}`.toLowerCase().includes(needle))
  const shown = endpoints.filter((e) => matches(e))
  // Each list keeps its own filter out, so the other choices stay visible beside the picked one.
  const byDomain = tally(endpoints.filter((e) => matches(e, "domain")), (e) => e.domain, (e) => e.domain)
  for (const d of domains) if (!byDomain.some((r) => r.key === d.name) && domain === ALL && project === ALL && addedBy === ALL && state === ALL && !needle) byDomain.push({ key: d.name, label: d.name, value: 0 })
  const byProject = tally(endpoints.filter((e) => matches(e, "project")), (e) => e.projectId, (e) => e.projectName)
  const byPerson = tally(endpoints.filter((e) => matches(e, "by")), (e) => e.addedBy || unknown, (e) => e.addedBy || unknown)
  const projects = tally(endpoints, (e) => e.projectId, (e) => e.projectName).sort((a, b) => a.label.localeCompare(b.label))
  const hostnames = new Set(shown.map((e) => e.host)).size
  const live = shown.filter((e) => e.state === "live").length
  const waiting = shown.filter((e) => e.state === "pending").length
  const undeployed = shown.filter((e) => e.state === "not_deployed").length
  const filtered = domain !== ALL || project !== ALL || state !== ALL || addedBy !== ALL || !!needle
  const option = (v: string, text: string) => <SelectItem key={v} value={v}>{text}</SelectItem>
  return (
    <div className="grid gap-6">
      <div className="flex flex-wrap items-center gap-2">
        <div className="relative min-w-48 flex-1">
          <Search className="text-muted-foreground absolute top-2.5 left-2.5 size-4" />
          <Input aria-label="Search endpoints" className="pl-8" placeholder="Search hostnames, paths, ports, apps, people" value={search} onChange={(e) => { setSearch(e.target.value); setLimit(PAGE) }} />
        </div>
        <Combobox value={domain} onValueChange={(v) => set("domain", v)} aria-label="Domain" className="w-48" searchPlaceholder="Search domains" emptyText="No domain matches."
          options={[{ value: ALL, label: "All domains" }, ...domains.map((d) => ({ value: d.name, label: d.name }))]} />
        <Combobox value={project} onValueChange={(v) => set("project", v)} aria-label="Project" className="w-44" searchPlaceholder="Search projects" emptyText="No project matches."
          options={[{ value: ALL, label: "All projects" }, ...projects.map((p) => ({ value: p.key, label: p.label }))]} />
        <Select value={state} onValueChange={(v) => set("state", v)}>
          <SelectTrigger aria-label="State" className="w-48"><SelectValue /></SelectTrigger>
          <SelectContent>{option(ALL, "Any state")}{Object.entries(states).map(([k, v]) => option(k, v.label))}</SelectContent>
        </Select>
        {filtered && (
          <Button variant="ghost" size="sm" onClick={() => { setSearch(""); setParams((p) => { for (const k of Object.values(keys)) p.delete(k); return p }, { replace: true }) }}>
            Clear filters
          </Button>
        )}
      </div>

      <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
        <Figure title="Endpoints" icon={Link2} value={shown.length}
          detail={shown.length ? `In ${count(new Set(shown.map((e) => e.appId)).size, "app")}` : "Nothing matches"} />
        <Figure title="Hostnames" icon={Globe} value={hostnames}
          detail={`Under ${count(new Set(shown.map((e) => e.domain)).size, "domain")}`} />
        <Figure title="Live" icon={Radio} value={live}
          detail={undeployed ? `${undeployed} more not deployed yet` : "Deployed and serving"} />
        <Figure title="To approve" icon={Hourglass} value={waiting}
          detail={waiting ? "Not serving until approved" : "Nothing waits for approval"} />
      </div>

      <div className="grid gap-4 lg:grid-cols-3">
        <Ranked title="By domain" description="Endpoints under each domain" unit="endpoint" rows={byDomain}
          picked={domain} onPick={(k) => toggle("domain", k)} empty="No domains yet." />
        <Ranked title="By project" description="Which projects use them" unit="endpoint" rows={byProject}
          picked={project} onPick={(k) => toggle("project", k)} empty="No project uses a domain yet." />
        <Ranked title="By person" description="Who added the endpoints" unit="endpoint" rows={byPerson}
          picked={addedBy} onPick={(k) => toggle("by", k)} empty="No endpoints yet." />
      </div>

      <Card>
        <CardHeader>
          <CardTitle>Endpoints</CardTitle>
          <CardDescription>
            {filtered ? `${shown.length} of ${count(endpoints.length, "endpoint")}` : count(endpoints.length, "endpoint")}, from each app's latest and running settings
          </CardDescription>
        </CardHeader>
        <CardContent>
          {shown.length === 0 && <p className="text-muted-foreground text-sm">{endpoints.length ? "No endpoint matches these filters." : "No app has an external endpoint yet."}</p>}
          {shown.length > 0 && (
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>Host</TableHead>
                  <TableHead>Protocol</TableHead>
                  <TableHead>Path</TableHead>
                  <TableHead>App port</TableHead>
                  <TableHead>App</TableHead>
                  <TableHead>State</TableHead>
                  <TableHead>Added</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {shown.slice(0, limit).map((e) => (
                  <TableRow key={`${e.appId}${e.host}${e.path}`}>
                    <TableCell className="max-w-64 font-mono text-sm break-all whitespace-normal">{e.host}</TableCell>
                    <TableCell>
                      {e.protocol}
                      <div className="text-muted-foreground text-xs">Port {e.listenPort}</div>
                    </TableCell>
                    <TableCell className="max-w-40 whitespace-normal">
                      <span className="font-mono text-sm break-all">{e.path}</span>
                      {e.path !== "/" && <div className="text-muted-foreground text-xs">{e.stripPrefix ? "Removed before the app" : "Kept as it is"}</div>}
                    </TableCell>
                    <TableCell>
                      {e.port
                        ? <span className="font-mono text-sm">{e.port}</span>
                        : <span className="text-destructive text-sm">Missing</span>}
                      <div className="text-muted-foreground text-xs">{e.portName || "application"}</div>
                    </TableCell>
                    <TableCell className="whitespace-normal">
                      <Link to={canvasLink(e)} className="font-medium underline-offset-4 hover:underline">{e.appName}</Link>
                      <div className="text-muted-foreground text-xs">{e.projectName} · {e.environmentName} · {e.clusterName} cluster</div>
                    </TableCell>
                    <TableCell>{states[e.state].badge}</TableCell>
                    <TableCell className="whitespace-normal">
                      {e.addedBy || <span className="text-muted-foreground">{unknown}</span>}
                      {e.addedAt && <div className="text-muted-foreground text-xs"><time dateTime={e.addedAt} title={new Date(e.addedAt).toLocaleString()}>{timeAgo(e.addedAt)}</time></div>}
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
          {shown.length > limit && (
            <Button variant="outline" size="sm" className="mt-4" onClick={() => setLimit(limit + PAGE)}>Show {Math.min(PAGE, shown.length - limit)} more</Button>
          )}
        </CardContent>
      </Card>
    </div>
  )
}
