import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Check, Globe, Hourglass, Link2, Pencil, Plus, Radio, Search, ShieldCheck, Trash2, X } from "lucide-react"
import { useState, type FormEvent, type ReactNode } from "react"
import { Link, useSearchParams } from "react-router-dom"
import { toast } from "@yusufceng1z/ding-react"

import { ConfirmDialog } from "@/components/name-dialog"
import { EmptyState, ErrorNotice, Page } from "@/components/page"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardAction, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Checkbox } from "@/components/ui/checkbox"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { Textarea } from "@/components/ui/textarea"
import { api, type Domain, type DomainAnalytics, type DomainsPage as DomainsData, type EndpointRequest, type EndpointUse } from "@/lib/api"
import { timeAgo } from "@/lib/utils"

const ALL = "all"

function useDomains() {
  return useQuery({ queryKey: ["domains"], queryFn: () => api.get<DomainsData>("/domains") })
}

function useRefresh() {
  const queryClient = useQueryClient()
  return () => Promise.all([
    queryClient.invalidateQueries({ queryKey: ["domains"] }),
    queryClient.invalidateQueries({ queryKey: ["domain-requests"] }),
    queryClient.invalidateQueries({ queryKey: ["domain-analytics"] }),
    queryClient.invalidateQueries({ queryKey: ["clusters"] }),
  ])
}

const count = (n: number, one: string, many = `${one}s`) => `${n} ${n === 1 ? one : many}`

// CheckList is a scrolling list of things to tick, with a filter once it gets long.
function CheckList({ label, items, picked, onChange, locked = {}, empty }: {
  label: string; items: { id: string; name: string }[]; picked: string[]; onChange: (ids: string[]) => void
  locked?: Record<string, string> // Items that can't be unticked, and why
  empty: string
}) {
  const [filter, setFilter] = useState("")
  const shown = items.filter((i) => i.name.toLowerCase().includes(filter.trim().toLowerCase()))
  return (
    <div className="grid gap-2">
      {items.length > 8 && (
        <div className="relative">
          <Search className="text-muted-foreground absolute top-2.5 left-2.5 size-4" />
          <Input aria-label={`Filter ${label}`} className="pl-8" placeholder="Filter" value={filter} onChange={(e) => setFilter(e.target.value)} />
        </div>
      )}
      <div role="group" aria-label={label} className="max-h-44 overflow-y-auto rounded-md border">
        {items.length === 0 && <p className="text-muted-foreground px-3 py-2 text-sm">{empty}</p>}
        {shown.map((i) => {
          const on = picked.includes(i.id)
          return (
            <label key={i.id} className="hover:bg-muted/50 flex items-center gap-2.5 px-3 py-2 text-sm">
              <Checkbox checked={on} disabled={on && !!locked[i.id]}
                onCheckedChange={(v) => onChange(v ? [...picked, i.id] : picked.filter((x) => x !== i.id))} />
              <span className="min-w-0 flex-1 truncate">{i.name}</span>
              {on && locked[i.id] && <span className="text-muted-foreground shrink-0 text-xs">{locked[i.id]}</span>}
            </label>
          )
        })}
      </div>
    </div>
  )
}

// One dialog adds a domain and edits one. A domain's name never changes.
function DomainDialog({ existing, data, trigger }: { existing?: Domain; data: DomainsData; trigger: ReactNode }) {
  const refresh = useRefresh()
  const [open, setOpen] = useState(false)
  const initial = () => ({
    name: existing?.name ?? "",
    allProjects: existing?.allProjects ?? true,
    projectIds: existing?.projects.map((p) => p.id) ?? [],
    requiresApproval: existing?.requiresApproval ?? false,
    clusterIds: existing?.clusters.map((c) => c.id) ?? [],
  })
  const [form, setForm] = useState(initial)
  const save = useMutation({
    mutationFn: () => existing ? api.put(`/domains/${existing.id}`, form) : api.post("/domains", form),
    onSuccess: () => { setOpen(false); return refresh() },
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    save.mutate()
  }
  const defaults = Object.fromEntries((existing?.clusters ?? []).filter((c) => c.isDefault).map((c) => [c.id, "Its default domain"]))
  const releases = !!existing?.requiresApproval && !form.requiresApproval && existing.pending > 0
  return (
    <Dialog open={open} onOpenChange={(v) => { setOpen(v); save.reset(); if (v) setForm(initial()) }}>
      <DialogTrigger asChild>{trigger}</DialogTrigger>
      <DialogContent className="max-h-[90svh] overflow-y-auto">
        <form onSubmit={submit} className="grid gap-5">
          <DialogHeader>
            <DialogTitle>{existing ? existing.name : "Add a domain"}</DialogTitle>
            <DialogDescription>
              Apps get addresses one name under a domain, such as <code>my-app.{form.name || "example.com"}</code>. Each cluster it's on serves it with a wildcard certificate.
            </DialogDescription>
          </DialogHeader>
          {save.error && <Alert variant="destructive"><AlertDescription>{save.error.message}</AlertDescription></Alert>}
          {!existing && (
            <div className="grid gap-2">
              <Label htmlFor="domain-name">Domain</Label>
              <Input id="domain-name" required autoFocus className="font-mono" placeholder="example.com" value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} />
              <p className="text-muted-foreground text-xs">It can't be renamed later.</p>
            </div>
          )}
          <div className="grid gap-2">
            <Label>Clusters</Label>
            <CheckList label="Clusters" items={data.clusters} picked={form.clusterIds} locked={defaults}
              onChange={(clusterIds) => setForm({ ...form, clusterIds })} empty="No clusters yet. Register one first." />
            <p className="text-muted-foreground text-xs leading-relaxed">
              The clusters that serve this domain. On more than one, each hostname belongs to the cluster that claims it first.
            </p>
          </div>
          <div className="grid gap-2">
            <Label>Who can use it</Label>
            <div className="flex items-start gap-3 rounded-lg border p-3">
              <Switch id="domain-all" className="mt-0.5" checked={form.allProjects} onCheckedChange={(allProjects) => setForm({ ...form, allProjects })} />
              <Label htmlFor="domain-all" className="grid gap-1 font-normal">
                <span>All projects</span>
                <span className="text-muted-foreground text-xs">Turn off to choose which projects may add endpoints under this domain.</span>
              </Label>
            </div>
            {!form.allProjects && (
              <>
                <CheckList label="Projects" items={data.projects} picked={form.projectIds}
                  onChange={(projectIds) => setForm({ ...form, projectIds })} empty="No projects yet." />
                <p className="text-muted-foreground text-xs">
                  {form.projectIds.length === 0 ? "No project can use it until you pick some." : `${count(form.projectIds.length, "project")} can use it.`} A project with endpoints under the domain has to stay on the list.
                </p>
              </>
            )}
          </div>
          <div className="grid gap-2">
            <div className="flex items-start gap-3 rounded-lg border p-3">
              <Switch id="domain-approval" className="mt-0.5" checked={form.requiresApproval} onCheckedChange={(requiresApproval) => setForm({ ...form, requiresApproval })} />
              <Label htmlFor="domain-approval" className="grid gap-1 font-normal">
                <span>Requires approval</span>
                <span className="text-muted-foreground text-xs leading-relaxed">
                  A new endpoint under this domain doesn't serve until someone who manages domains approves it. Endpoints that already exist keep serving.
                </span>
              </Label>
            </div>
            {releases && (
              <p className="text-xs text-amber-700 dark:text-amber-400">
                {count(existing.pending, "endpoint")} waiting for approval will start serving when you save.
              </p>
            )}
          </div>
          <DialogFooter><Button type="submit" disabled={save.isPending}>{existing ? "Save" : "Add domain"}</Button></DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function DomainsTab({ data, onOpenRequests }: { data: DomainsData; onOpenRequests: () => void }) {
  const refresh = useRefresh()
  if (data.domains.length === 0) {
    return (
      <EmptyState title="No domains yet" body="Add a domain, choose the clusters that serve it, and decide which projects may use it."
        action={<DomainDialog data={data} trigger={<Button><Plus /> Add domain</Button>} />} />
    )
  }
  return (
    <div className="grid gap-4">
      {data.domains.map((d) => (
        <Card key={d.id}>
          <CardHeader>
            <CardTitle className="flex flex-wrap items-center gap-2">
              <span className="font-mono text-base">{d.name}</span>
              {d.requiresApproval && <Badge variant="outline" className="gap-1"><ShieldCheck /> Requires approval</Badge>}
              {d.pending > 0 && (
                <Badge asChild>
                  <button type="button" onClick={onOpenRequests}>{d.pending} to approve</button>
                </Badge>
              )}
            </CardTitle>
            <CardDescription>
              {d.endpoints === 0 ? "Not used yet" : `${count(d.endpoints, "endpoint")} on ${count(d.hostnames, "hostname")}`}
            </CardDescription>
            <CardAction className="flex gap-1">
              <DomainDialog existing={d} data={data} trigger={<Button variant="ghost" size="icon" aria-label={`Edit ${d.name}`}><Pencil /></Button>} />
              <ConfirmDialog
                trigger={<Button variant="ghost" size="icon" aria-label={`Delete ${d.name}`}><Trash2 /></Button>}
                title={`Delete ${d.name}?`}
                description="Its clusters stop serving it. A domain that apps still use, or that is a cluster's default, can't be deleted."
                confirmLabel="Delete domain"
                onConfirm={() => api.delete(`/domains/${d.id}`).then(refresh)}
              />
            </CardAction>
          </CardHeader>
          <CardContent className="grid gap-3 text-sm sm:grid-cols-2">
            <div className="grid content-start gap-1.5">
              <span className="text-muted-foreground text-xs">Clusters</span>
              <div className="flex flex-wrap gap-1.5">
                {d.clusters.length === 0 && <span className="text-muted-foreground">On no cluster, so nothing can use it yet</span>}
                {d.clusters.map((c) => (
                  <Badge key={c.id} variant="secondary" className="gap-1">{c.name}{c.isDefault && <span className="text-muted-foreground">default</span>}</Badge>
                ))}
              </div>
            </div>
            <div className="grid content-start gap-1.5">
              <span className="text-muted-foreground text-xs">Who can use it</span>
              <div className="flex flex-wrap gap-1.5">
                {d.allProjects && <span>All projects</span>}
                {!d.allProjects && d.projects.length === 0 && <span className="text-muted-foreground">No project</span>}
                {!d.allProjects && d.projects.map((p) => <Badge key={p.id} variant="outline">{p.name}</Badge>)}
              </div>
            </div>
          </CardContent>
        </Card>
      ))}
    </div>
  )
}

const person = (name: string, email: string) => name || email || "aduana"
const canvasLink = (r: { projectId: string; environmentId: string; appId: string }) => `/projects/${r.projectId}?env=${r.environmentId}&app=${r.appId}`

function EndpointName({ host, path }: { host: string; path: string }) {
  return <span className="font-mono text-sm break-all">{host}<span className="text-violet-600 dark:text-violet-400">{path === "/" ? "" : path}</span></span>
}

// RejectDialog asks why, since the reason is what the app's owners read.
function RejectDialog({ request, trigger }: { request: EndpointRequest; trigger: ReactNode }) {
  const refresh = useRefresh()
  const [open, setOpen] = useState(false)
  const [reason, setReason] = useState("")
  const reject = useMutation({
    mutationFn: () => api.post(`/domains/requests/${request.id}/reject`, { reason }),
    onSuccess: () => { setOpen(false); return refresh() },
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    reject.mutate()
  }
  return (
    <Dialog open={open} onOpenChange={(v) => { setOpen(v); reject.reset(); if (v) setReason("") }}>
      <DialogTrigger asChild>{trigger}</DialogTrigger>
      <DialogContent>
        <form onSubmit={submit} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>Reject this endpoint?</DialogTitle>
            <DialogDescription>
              <EndpointName host={request.host} path={request.path} /> {request.status === "approved" ? "stops serving straight away" : "won't serve"}. The people working on {request.appName} see your reason in the app's settings.
            </DialogDescription>
          </DialogHeader>
          {reject.error && <Alert variant="destructive"><AlertDescription>{reject.error.message}</AlertDescription></Alert>}
          <div className="grid gap-2">
            <Label htmlFor="reject-reason">Reason</Label>
            <Textarea id="reject-reason" maxLength={500} placeholder="Optional. Such as which hostname to use instead." value={reason} onChange={(e) => setReason(e.target.value)} />
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => setOpen(false)}>Cancel</Button>
            <Button type="submit" variant="destructive" disabled={reject.isPending}>Reject</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function RequestsTab() {
  const refresh = useRefresh()
  const requests = useQuery({
    queryKey: ["domain-requests", "list"],
    queryFn: () => api.get<{ requests: EndpointRequest[] }>("/domains/requests").then((r) => r.requests),
    refetchInterval: 15_000,
  })
  const approve = useMutation({
    mutationFn: (id: string) => api.post(`/domains/requests/${id}/approve`),
    onSuccess: refresh,
    onError: (e) => toast.error(e.message),
  })
  if (requests.isPending) return <Skeleton className="h-40" />
  if (requests.isError) return <ErrorNotice error={requests.error} />
  const open = requests.data.filter((r) => r.status === "pending")
  const decided = requests.data.filter((r) => r.status !== "pending")
  const where = (r: EndpointRequest) => (
    <span className="text-muted-foreground text-xs">
      <Link to={canvasLink(r)} className="text-foreground underline-offset-4 hover:underline">{r.appName}</Link> in {r.projectName} · {r.environmentName} · {r.clusterName} cluster
    </span>
  )
  return (
    <div className="grid gap-6">
      {open.length === 0 && (
        <EmptyState title="Nothing to approve" body="New endpoints under a domain that requires approval show up here. They don't serve until someone approves them." />
      )}
      {open.length > 0 && (
        <div className="divide-y rounded-xl border">
          {open.map((r) => (
            <div key={r.id} className="flex flex-wrap items-center gap-x-4 gap-y-3 px-4 py-3">
              <Hourglass className="size-4 shrink-0 text-amber-600 dark:text-amber-400" />
              <div className="grid min-w-0 flex-1 basis-64 gap-1">
                <EndpointName host={r.host} path={r.path} />
                {where(r)}
                <span className="text-muted-foreground text-xs">
                  Asked by {person(r.requestedByName, r.requestedByEmail)} · <time dateTime={r.requestedAt} title={new Date(r.requestedAt).toLocaleString()}>{timeAgo(r.requestedAt)}</time>
                </span>
              </div>
              <div className="flex shrink-0 gap-2">
                <RejectDialog request={r} trigger={<Button variant="outline" size="sm"><X /> Reject</Button>} />
                <Button size="sm" disabled={approve.isPending} onClick={() => approve.mutate(r.id)}><Check /> Approve</Button>
              </div>
            </div>
          ))}
        </div>
      )}
      {decided.length > 0 && (
        <div className="grid gap-2">
          <h2 className="text-sm font-medium">Decided</h2>
          <div className="divide-y rounded-xl border">
            {decided.map((r) => (
              <div key={r.id} className="flex flex-wrap items-center gap-x-4 gap-y-3 px-4 py-3">
                <div className="grid min-w-0 flex-1 basis-64 gap-1">
                  <div className="flex flex-wrap items-center gap-2">
                    <EndpointName host={r.host} path={r.path} />
                    {r.status === "approved"
                      ? <Badge variant="secondary" className="gap-1"><Check /> Approved</Badge>
                      : <Badge variant="destructive" className="gap-1"><X /> Rejected</Badge>}
                  </div>
                  {where(r)}
                  <span className="text-muted-foreground text-xs">
                    By {person(r.decidedByName, r.decidedByEmail)}{r.decidedAt && <> · <time dateTime={r.decidedAt} title={new Date(r.decidedAt).toLocaleString()}>{timeAgo(r.decidedAt)}</time></>}
                    {r.reason && <> · “{r.reason}”</>}
                  </span>
                </div>
                {r.status === "approved"
                  ? <RejectDialog request={r} trigger={<Button variant="ghost" size="sm">Reject</Button>} />
                  : <Button variant="ghost" size="sm" disabled={approve.isPending} onClick={() => approve.mutate(r.id)}>Approve</Button>}
              </div>
            ))}
          </div>
        </div>
      )}
    </div>
  )
}

function Figure({ title, icon: Icon, value, detail }: { title: string; icon: typeof Globe; value: ReactNode; detail: ReactNode }) {
  return (
    <div className="grid gap-1 rounded-lg border p-4">
      <p className="text-muted-foreground flex items-center gap-2 text-sm"><Icon className="size-4" />{title}</p>
      <p className="text-2xl font-semibold tabular-nums tracking-tight">{value}</p>
      <p className="text-muted-foreground min-h-5 text-sm">{detail}</p>
    </div>
  )
}

// Ranked is a list of bars, largest first, on one baseline and in one colour, with each
// figure at the end of its bar. Picking a row filters the page by it.
function Ranked({ title, description, rows, unit, picked, onPick, empty }: {
  title: string; description: string; rows: { key: string; label: string; value: number }[]
  unit: string; picked?: string; onPick?: (key: string) => void; empty: string
}) {
  const [all, setAll] = useState(false)
  const sorted = [...rows].sort((a, b) => b.value - a.value || a.label.localeCompare(b.label))
  const shown = all ? sorted : sorted.slice(0, 6)
  const max = Math.max(1, ...sorted.map((r) => r.value))
  return (
    <Card>
      <CardHeader>
        <CardTitle>{title}</CardTitle>
        <CardDescription>{description}</CardDescription>
      </CardHeader>
      <CardContent className="grid gap-1">
        {sorted.length === 0 && <p className="text-muted-foreground text-sm">{empty}</p>}
        {shown.map((r) => {
          const body = (
            <>
              <span className="min-w-0 truncate text-sm">{r.label}</span>
              <span className="flex items-center gap-2">
                <span className="bg-primary h-2 min-w-0.5 rounded-r-sm" style={{ width: `calc((100% - 3rem) * ${r.value / max})` }} />
                <span className="text-muted-foreground text-xs tabular-nums">{r.value}</span>
              </span>
            </>
          )
          const label = `${r.label}: ${count(r.value, unit)}`
          const cls = "grid w-full grid-cols-[minmax(0,2fr)_minmax(0,3fr)] items-center gap-3 rounded-md px-2 py-1.5 text-left"
          return onPick
            ? <button key={r.key} type="button" title={label} aria-pressed={picked === r.key} onClick={() => onPick(r.key)}
                className={`${cls} hover:bg-muted/60 aria-pressed:bg-muted`}>{body}</button>
            : <div key={r.key} title={label} className={cls}>{body}</div>
        })}
        {sorted.length > 6 && (
          <Button variant="ghost" size="sm" className="justify-self-start" onClick={() => setAll(!all)}>{all ? "Show fewer" : `Show all ${sorted.length}`}</Button>
        )}
      </CardContent>
    </Card>
  )
}

const states: Record<EndpointUse["state"], { label: string; badge: ReactNode }> = {
  live: { label: "Live", badge: <Badge variant="secondary" className="gap-1.5"><span className="size-2 rounded-full bg-emerald-500" /> Live</Badge> },
  not_deployed: { label: "Not deployed", badge: <Badge variant="outline">Not deployed</Badge> },
  pending: { label: "Waiting for approval", badge: <Badge variant="outline" className="gap-1 border-amber-500/50 text-amber-700 dark:text-amber-400"><Hourglass /> Waiting for approval</Badge> },
  rejected: { label: "Rejected", badge: <Badge variant="destructive" className="gap-1"><X /> Rejected</Badge> },
}

function tally<T>(items: T[], key: (i: T) => string, label: (i: T) => string) {
  const out = new Map<string, { key: string; label: string; value: number }>()
  for (const i of items) {
    const k = key(i)
    const row = out.get(k) ?? { key: k, label: label(i), value: 0 }
    row.value++
    out.set(k, row)
  }
  return [...out.values()]
}

const PAGE = 25

// AnalyticsTab shows how the domains are used and by whom. Every figure follows the
// filters, which live in the URL so a view can be shared.
function AnalyticsTab() {
  const [params, setParams] = useSearchParams()
  const get = (k: string) => params.get(k) ?? ALL
  const set = (k: string, v: string) => setParams((p) => {
    if (v === ALL || v === "") p.delete(k)
    else p.set(k, v)
    return p
  }, { replace: true })
  const toggle = (k: string, v: string) => set(k, get(k) === v ? ALL : v)
  const [search, setSearch] = useState("")
  const [limit, setLimit] = useState(PAGE)
  const analytics = useQuery({
    queryKey: ["domain-analytics"],
    queryFn: () => api.get<DomainAnalytics>("/domains/analytics"),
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
        <Select value={domain} onValueChange={(v) => set("domain", v)}>
          <SelectTrigger aria-label="Domain" className="w-48"><SelectValue /></SelectTrigger>
          <SelectContent>{option(ALL, "All domains")}{domains.map((d) => option(d.name, d.name))}</SelectContent>
        </Select>
        <Select value={project} onValueChange={(v) => set("project", v)}>
          <SelectTrigger aria-label="Project" className="w-44"><SelectValue /></SelectTrigger>
          <SelectContent>{option(ALL, "All projects")}{projects.map((p) => option(p.key, p.label))}</SelectContent>
        </Select>
        <Select value={state} onValueChange={(v) => set("state", v)}>
          <SelectTrigger aria-label="State" className="w-48"><SelectValue /></SelectTrigger>
          <SelectContent>{option(ALL, "Any state")}{Object.entries(states).map(([k, v]) => option(k, v.label))}</SelectContent>
        </Select>
        {filtered && (
          <Button variant="ghost" size="sm" onClick={() => { setSearch(""); setParams((p) => { for (const k of ["domain", "project", "state", "by"]) p.delete(k); return p }, { replace: true }) }}>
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

export function DomainsPage() {
  const [params, setParams] = useSearchParams()
  const tab = params.get("tab") ?? "domains"
  const setTab = (t: string) => setParams((p) => {
    if (t === "domains") p.delete("tab")
    else p.set("tab", t)
    return p
  }, { replace: true })
  const data = useDomains()
  const pending = data.data?.domains.reduce((n, d) => n + d.pending, 0) ?? 0
  return (
    <Page title="Domains" description="The domains apps get addresses under: which clusters serve each one, which projects may use it, and what needs approval."
      action={data.data && tab === "domains" && data.data.domains.length > 0 ? <DomainDialog data={data.data} trigger={<Button><Plus /> Add domain</Button>} /> : undefined}>
      <Tabs value={tab} onValueChange={setTab} className="gap-6">
        <TabsList>
          <TabsTrigger value="domains">Domains</TabsTrigger>
          <TabsTrigger value="requests">Requests{pending > 0 && <Badge className="ml-1 h-4 px-1.5">{pending}</Badge>}</TabsTrigger>
          <TabsTrigger value="analytics">Analytics</TabsTrigger>
        </TabsList>
        <TabsContent value="domains">
          {data.isPending && <Skeleton className="h-40" />}
          {data.isError && <ErrorNotice error={data.error} />}
          {data.data && <DomainsTab data={data.data} onOpenRequests={() => setTab("requests")} />}
        </TabsContent>
        <TabsContent value="requests"><RequestsTab /></TabsContent>
        <TabsContent value="analytics"><AnalyticsTab /></TabsContent>
      </Tabs>
    </Page>
  )
}
