import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Check, Hourglass, Pencil, Plus, Search, ShieldCheck, Trash2, X } from "lucide-react"
import { useState, type FormEvent, type ReactNode } from "react"
import { Link, useSearchParams } from "react-router-dom"
import { toast } from "@yusufceng1z/ding-react"

import { count } from "@/components/ranked"
import { ConfirmDialog } from "@/components/name-dialog"
import { CopyButton } from "@/components/copy-button"
import { EmptyState, ErrorNotice, Page } from "@/components/page"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardAction, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Checkbox } from "@/components/ui/checkbox"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { Textarea } from "@/components/ui/textarea"
import { api, type Domain, type DomainsPage as DomainsData, type EndpointRequest, type GatewayStatus } from "@/lib/api"
import { timeAgo } from "@/lib/utils"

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
              Apps get addresses one name under a domain, such as <code>my-app.{form.name || "example.com"}</code>. Each cluster it's on serves it with a wildcard certificate. Point its DNS at the cluster's gateway; each domain's card shows the record to create.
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
              <p className="text-xs text-warning">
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
            <div className="grid content-start gap-1.5 sm:col-span-2">
              <span className="text-muted-foreground text-xs">Clusters, and where to point DNS</span>
              {d.clusters.length === 0 && <span className="text-muted-foreground">On no cluster, so nothing can use it yet</span>}
              {d.clusters.length > 0 && (
                <ul className="grid gap-2">
                  {d.clusters.map((c) => (
                    <li key={c.id} className="flex flex-wrap items-center gap-x-3 gap-y-1">
                      <Badge variant="secondary" className="gap-1">{c.name}{c.isDefault && <span className="text-muted-foreground">default</span>}</Badge>
                      <DNSRecords domain={d.name} gateway={c.gateway} />
                    </li>
                  ))}
                </ul>
              )}
              {d.clusters.length > 1 && (
                <p className="text-muted-foreground text-xs">
                  A wildcard record points at one cluster only. For hostnames another cluster serves, add a record for each hostname. Analytics shows which cluster serves each one.
                </p>
              )}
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

// recordType is the DNS record that points a name at a gateway address.
const recordType = (a: { type: string; value: string }) => a.type === "Hostname" ? "CNAME" : a.value.includes(":") ? "AAAA" : "A"

// DNSRecords shows the records to create so the domain's names reach a cluster's
// gateway, or why there's nothing to point at yet.
function DNSRecords({ domain, gateway }: { domain: string; gateway: GatewayStatus | null }) {
  if (!gateway) {
    return <span className="text-muted-foreground">No address reported yet. Connect the cluster&apos;s agent, or update it.</span>
  }
  const seen = gateway.stale && <span className="text-muted-foreground text-xs">last reported {timeAgo(gateway.reportedAt)}</span>
  if (!gateway.found) {
    return <span className="text-muted-foreground">The cluster has no gateway yet. It&apos;s created once the agent applies the cluster&apos;s settings. {seen}</span>
  }
  if (gateway.addresses.length === 0) {
    const why = gateway.message || gateway.reason
    return (
      <span className="text-muted-foreground">
        The gateway has no address yet{why ? `: ${why}` : "."} Its load balancer may still be starting, or the cluster has none to give it an external address. {seen}
      </span>
    )
  }
  return (
    <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
      {gateway.addresses.map((a) => (
        <span key={a.value} className="inline-flex items-center gap-2 font-mono text-xs">
          <span>*.{domain}</span>
          <span className="text-muted-foreground">{recordType(a)}</span>
          <span className="break-all">{a.value}</span>
          <CopyButton text={a.value} label="address" />
        </span>
      ))}
      {!gateway.programmed && <span className="text-muted-foreground text-xs">The gateway isn&apos;t ready yet</span>}
      {seen}
    </div>
  )
}

const person = (name: string, email: string) => name || email || "aduana"
const canvasLink = (r: { projectId: string; environmentId: string; appId: string }) => `/projects/${r.projectId}?env=${r.environmentId}&app=${r.appId}`

function EndpointName({ host, path }: { host: string; path: string }) {
  return <span className="font-mono text-sm break-all">{host}<span className="text-primary">{path === "/" ? "" : path}</span></span>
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
              <Hourglass className="size-4 shrink-0 text-warning" />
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

export function DomainsPage() {
  const [params, setParams] = useSearchParams()
  const tab = params.get("tab") === "requests" ? "requests" : "domains"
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
        </TabsList>
        <TabsContent value="domains">
          {data.isPending && <Skeleton className="h-40" />}
          {data.isError && <ErrorNotice error={data.error} />}
          {data.data && <DomainsTab data={data.data} onOpenRequests={() => setTab("requests")} />}
        </TabsContent>
        <TabsContent value="requests"><RequestsTab /></TabsContent>
      </Tabs>
    </Page>
  )
}
