import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Check, Copy, Download, Pencil, Plus, RefreshCw, Trash2, X } from "lucide-react"
import { useState, type FormEvent } from "react"
import { toast } from "@yusufceng1z/ding-react"

import { ConfirmDialog } from "@/components/name-dialog"
import { EmptyState, ErrorNotice, Page } from "@/components/page"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardAction, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { api, type Cluster, type Me, type Registry } from "@/lib/api"
import { can } from "@/lib/auth"

// applyCommand wraps the manifest in a heredoc that can be pasted into a shell. The
// quoted delimiter stops the shell from expanding anything inside the YAML.
function applyCommand(manifest: string) {
  let delim = "ADUANA_AGENT_EOF"
  while (manifest.split("\n").includes(delim)) delim += "_"
  return `kubectl apply -f - <<'${delim}'\n${manifest.replace(/\n*$/, "")}\n${delim}\n`
}

function InstallDialog({ manifest, onClose }: { manifest: string | null; onClose: () => void }) {
  const [copied, setCopied] = useState<"command" | "yaml" | null>(null)
  const command = applyCommand(manifest ?? "")
  async function copy(what: "command" | "yaml") {
    try {
      await navigator.clipboard.writeText(what === "command" ? command : manifest ?? "")
      setCopied(what)
    } catch {
      toast.error("Couldn't copy. Use the download instead.")
    }
  }
  function download() {
    const url = URL.createObjectURL(new Blob([manifest ?? ""], { type: "application/yaml" }))
    const a = document.createElement("a")
    a.href = url
    a.download = "aduana-agent.yaml"
    a.click()
    URL.revokeObjectURL(url)
  }
  return (
    <Dialog open={!!manifest} onOpenChange={(v) => { if (!v) { onClose(); setCopied(null) } }}>
      <DialogContent className="sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>Install the agent</DialogTitle>
          <DialogDescription>
            Paste this command into a terminal whose kubectl points at the cluster. Any token inside is single-use and expires in one hour.
          </DialogDescription>
        </DialogHeader>
        <pre className="bg-muted max-h-64 overflow-auto rounded-md p-3 text-xs">{command}</pre>
        <p className="text-muted-foreground text-xs">Or download the YAML and run <code>kubectl apply -f aduana-agent.yaml</code>.</p>
        <DialogFooter>
          <Button variant="outline" onClick={download}><Download /> Download YAML</Button>
          <Button variant="outline" onClick={() => copy("yaml")}>{copied === "yaml" ? <Check /> : <Copy />} Copy YAML</Button>
          <Button onClick={() => copy("command")}>{copied === "command" ? <Check /> : <Copy />} {copied === "command" ? "Copied" : "Copy command"}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function RegisterDialog({ onManifest }: { onManifest: (m: string) => void }) {
  const queryClient = useQueryClient()
  const [open, setOpen] = useState(false)
  const [form, setForm] = useState({ name: "", baseDomain: "", gatewayClass: "", gatewayNamespace: "", clusterIssuer: "" })
  const save = useMutation({
    mutationFn: () => api.post<{ installManifest: string }>("/clusters", form),
    onSuccess: (r) => {
      setOpen(false)
      onManifest(r.installManifest)
      return queryClient.invalidateQueries({ queryKey: ["clusters"] })
    },
  })
  const field = (key: keyof typeof form, label: string, hint?: string, required = true) => (
    <div className="grid gap-2">
      <Label htmlFor={key}>{label}</Label>
      <Input id={key} required={required} value={form[key]} onChange={(e) => setForm({ ...form, [key]: e.target.value })} />
      {hint && <p className="text-muted-foreground text-xs">{hint}</p>}
    </div>
  )
  function submit(e: FormEvent) {
    e.preventDefault()
    save.mutate()
  }
  return (
    <Dialog open={open} onOpenChange={(v) => { setOpen(v); save.reset() }}>
      <DialogTrigger asChild><Button><Plus /> Register cluster</Button></DialogTrigger>
      <DialogContent>
        <form onSubmit={submit} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>Register a cluster</DialogTitle>
            <DialogDescription>aduana never connects to the cluster. You'll install an agent that connects out to aduana.</DialogDescription>
          </DialogHeader>
          {save.error && <Alert variant="destructive"><AlertDescription>{save.error.message}</AlertDescription></Alert>}
          {field("name", "Name")}
          {field("baseDomain", "Base domain", "Apps get addresses under this domain. Add more later.")}
          {field("gatewayClass", "Gateway class")}
          {field("gatewayNamespace", "Gateway proxy namespace", "Where the gateway's proxy pods run. Envoy Gateway uses its own namespace, usually envoy-gateway-system.", false)}
          {field("clusterIssuer", "Certificate issuer", "The cert-manager ClusterIssuer to use.")}
          <DialogFooter><Button type="submit" disabled={save.isPending}>Continue</Button></DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function Domains({ cluster, manage }: { cluster: Cluster; manage: boolean }) {
  const queryClient = useQueryClient()
  const [domain, setDomain] = useState("")
  const refresh = () => queryClient.invalidateQueries({ queryKey: ["clusters"] })
  const add = useMutation({
    mutationFn: () => api.post(`/clusters/${cluster.id}/domains`, { domain }),
    onSuccess: () => { setDomain(""); return refresh() },
    onError: (e) => toast.error(e.message),
  })
  const remove = useMutation({
    mutationFn: (id: string) => api.delete(`/clusters/${cluster.id}/domains/${id}`),
    onSuccess: refresh,
    onError: (e) => toast.error(e.message),
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    add.mutate()
  }
  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap gap-2">
        {cluster.domains?.map((d) => (
          <Badge key={d.id} variant="secondary" className="gap-1">
            {d.domain}
            {d.isDefault && <span className="text-muted-foreground">default</span>}
            {manage && !d.isDefault && (
              <button type="button" aria-label={`Remove ${d.domain}`} onClick={() => remove.mutate(d.id)} className="hover:bg-muted rounded p-0.5">
                <X className="size-3" />
              </button>
            )}
          </Badge>
        ))}
      </div>
      {manage && (
        <form onSubmit={submit} className="flex max-w-sm gap-2">
          <Input aria-label="New base domain" placeholder="internal.example.com" required value={domain} onChange={(e) => setDomain(e.target.value)} />
          <Button type="submit" variant="outline" disabled={add.isPending}>Add</Button>
        </form>
      )}
    </div>
  )
}

function GatewaySetting({ cluster, manage }: { cluster: Cluster; manage: boolean }) {
  const queryClient = useQueryClient()
  const [form, setForm] = useState({ gatewayClass: cluster.gatewayClass, gatewayNamespace: cluster.gatewayNamespace })
  const save = useMutation({
    mutationFn: () => api.patch(`/clusters/${cluster.id}`, form),
    onSuccess: () => {
      toast.success("Saved. Public URLs on this cluster are being updated.")
      return queryClient.invalidateQueries({ queryKey: ["clusters"] })
    },
    onError: (e) => toast.error(e.message),
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    save.mutate()
  }
  const unchanged = form.gatewayClass === cluster.gatewayClass && form.gatewayNamespace === cluster.gatewayNamespace
  return (
    <form onSubmit={submit} className="grid max-w-sm gap-3">
      <div className="grid gap-2">
        <Label htmlFor={`gwc-${cluster.id}`}>Gateway class</Label>
        <Input id={`gwc-${cluster.id}`} required disabled={!manage} value={form.gatewayClass} onChange={(e) => setForm({ ...form, gatewayClass: e.target.value })} />
        <p className="text-muted-foreground text-xs">The GatewayClass that serves this cluster's Gateway. Changing it moves all public traffic to the new class.</p>
      </div>
      <div className="grid gap-2">
        <Label htmlFor={`gw-${cluster.id}`}>Gateway proxy namespace</Label>
        <Input id={`gw-${cluster.id}`} required disabled={!manage} value={form.gatewayNamespace} onChange={(e) => setForm({ ...form, gatewayNamespace: e.target.value })} />
        <p className="text-muted-foreground text-xs">Only traffic from this namespace can reach apps with a Public URL.</p>
      </div>
      {manage && <div><Button type="submit" variant="outline" disabled={save.isPending || unchanged}>Save</Button></div>}
    </form>
  )
}

// ProductionSetting marks the cluster that runs each project's prod environment. It only
// runs prod, and the server refuses the switch while it runs anything else.
function ProductionSetting({ cluster, manage }: { cluster: Cluster; manage: boolean }) {
  const queryClient = useQueryClient()
  const save = useMutation({
    mutationFn: (production: boolean) => api.patch(`/clusters/${cluster.id}`, { gatewayNamespace: cluster.gatewayNamespace, production }),
    onSuccess: (_, production) => {
      toast.success(production ? `${cluster.name} is a production cluster` : `${cluster.name} is no longer a production cluster`)
      return queryClient.invalidateQueries({ queryKey: ["clusters"] })
    },
    onError: (e) => toast.error(e.message),
  })
  return (
    <div className="grid max-w-sm gap-2">
      <div className="flex items-center gap-2">
        <Switch id={`prod-${cluster.id}`} checked={cluster.production} disabled={!manage || save.isPending} onCheckedChange={(v) => save.mutate(v)} />
        <Label htmlFor={`prod-${cluster.id}`} className="font-normal">Production cluster</Label>
      </div>
      <p className="text-muted-foreground text-xs">
        A production cluster only runs the prod environment, and prod only runs on one. People see a production notice while they work there.
      </p>
    </div>
  )
}

const noCluster = "00000000-0000-0000-0000-000000000000"

function BuildSettings({ cluster, all, registry, manage, canRegistry }: {
  cluster: Cluster; all: Cluster[]; registry?: Registry; manage: boolean; canRegistry: boolean
}) {
  const queryClient = useQueryClient()
  const [form, setForm] = useState({ host: registry?.host ?? "", username: registry?.username ?? "", password: "", insecure: registry?.insecure ?? false })
  const saveRegistry = useMutation({
    mutationFn: () => api.put(`/clusters/${cluster.id}/registry`, form),
    onSuccess: () => {
      toast.success("Registry saved")
      setForm({ ...form, password: "" })
      return queryClient.invalidateQueries({ queryKey: ["registries"] })
    },
    onError: (e) => toast.error(e.message),
  })
  const setTarget = useMutation({
    mutationFn: (buildClusterId: string) => api.patch(`/clusters/${cluster.id}`, { gatewayNamespace: cluster.gatewayNamespace, buildClusterId }),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["clusters"] }),
    onError: (e) => toast.error(e.message),
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    saveRegistry.mutate()
  }
  return (
    <div className="grid max-w-sm gap-3">
      <div className="grid gap-2">
        <Label>Run builds on</Label>
        <Select value={cluster.buildClusterId ?? noCluster} disabled={!manage} onValueChange={(v) => setTarget.mutate(v)}>
          <SelectTrigger aria-label="Run builds on"><SelectValue /></SelectTrigger>
          <SelectContent>
            <SelectItem value={noCluster}>This cluster</SelectItem>
            {all.filter((c) => c.id !== cluster.id).map((c) => <SelectItem key={c.id} value={c.id}>{c.name}</SelectItem>)}
          </SelectContent>
        </Select>
      </div>
      {canRegistry && (
        <form onSubmit={submit} className="grid gap-2">
          <Label htmlFor={`reg-${cluster.id}`}>Image registry</Label>
          <Input id={`reg-${cluster.id}`} required placeholder="registry.example.com" value={form.host} onChange={(e) => setForm({ ...form, host: e.target.value })} />
          <Input aria-label="Registry username" required placeholder="Username" value={form.username} onChange={(e) => setForm({ ...form, username: e.target.value })} />
          <Input aria-label="Registry password" required type="password" autoComplete="off" placeholder={registry ? "Enter to replace the saved password" : "Password"}
            value={form.password} onChange={(e) => setForm({ ...form, password: e.target.value })} />
          <div className="flex items-center gap-2">
            <Switch id={`ins-${cluster.id}`} checked={form.insecure} onCheckedChange={(insecure) => setForm({ ...form, insecure })} />
            <Label htmlFor={`ins-${cluster.id}`} className="font-normal">Plain HTTP (development only)</Label>
          </div>
          <div><Button type="submit" variant="outline" disabled={saveRegistry.isPending}>Save registry</Button></div>
        </form>
      )}
    </div>
  )
}

function agentState(c: Cluster) {
  if (c.connected) return <Badge variant="secondary" className="gap-1.5"><span className="size-2 rounded-full bg-emerald-500" /> Connected</Badge>
  if (c.enrolled) return <Badge variant="destructive">Unreachable</Badge>
  return <Badge variant="outline">Waiting for agent</Badge>
}

const pct = (part: number, whole: number) => (whole > 0 ? Math.round((part / whole) * 100) : 0)
const cores = (milli: number) => `${(milli / 1000).toFixed(milli < 10000 ? 1 : 0)}`
const gib = (bytes: number) => `${(bytes / 2 ** 30).toFixed(bytes < 10 * 2 ** 30 ? 1 : 0)} GiB`

// Above 85% a cluster can't fit much more; above 70% it's worth watching.
type Level = "ok" | "warn" | "bad"
const level = (p: number): Level => (p >= 85 ? "bad" : p >= 70 ? "warn" : "ok")
const levelText: Record<Level, string> = { ok: "text-emerald-600 dark:text-emerald-400", warn: "text-amber-600 dark:text-amber-400", bad: "text-red-600 dark:text-red-400" }
const levelBar: Record<Level, string> = { ok: "bg-emerald-500", warn: "bg-amber-500", bad: "bg-red-500" }

function Meter({ label, value, whole, detail }: { label: string; value: number | null; whole: number; detail: (v: number) => string }) {
  if (value == null) {
    return (
      <div className="grid gap-1" title="Install metrics-server to see usage">
        <div className="flex justify-between text-xs"><span className="text-muted-foreground">{label}</span><span className="text-muted-foreground">—</span></div>
        <div className="bg-muted h-1.5 rounded-full" />
      </div>
    )
  }
  const p = pct(value, whole)
  const l = level(p)
  return (
    <div className="grid gap-1" title={detail(value)}>
      <div className="flex justify-between text-xs">
        <span className="text-muted-foreground">{label}</span>
        <span className={`font-medium tabular-nums ${levelText[l]}`}>{p}%</span>
      </div>
      <div className="bg-muted h-1.5 overflow-hidden rounded-full">
        <div className={`h-full rounded-full ${levelBar[l]}`} style={{ width: `${Math.min(p, 100)}%` }} />
      </div>
    </div>
  )
}

// health is the worst of what the card shows, for the dot beside the name.
function health(c: Cluster): Level | null {
  if (!c.connected) return null
  const u = c.usage
  if (!u) return "ok"
  const worst = Math.max(
    pct(u.cpuRequested, u.cpuAllocatable), pct(u.memoryRequested, u.memoryAllocatable),
    pct(u.cpuUsed ?? 0, u.cpuAllocatable), pct(u.memoryUsed ?? 0, u.memoryAllocatable),
  )
  if (u.readyNodes < u.nodes) return worst >= 85 ? "bad" : "warn"
  return level(worst)
}

function DomainChips({ domains }: { domains: Cluster["domains"] }) {
  const all = [...(domains ?? [])].sort((a, b) => Number(b.isDefault) - Number(a.isDefault))
  if (all.length === 0) return <span className="text-muted-foreground text-xs">No domains</span>
  const rest = all.slice(2)
  return (
    <div className="flex min-w-0 flex-wrap items-center gap-1">
      {all.slice(0, 2).map((d) => <Badge key={d.id} variant="secondary" className="max-w-[12rem] truncate">{d.domain}</Badge>)}
      {rest.length > 0 && (
        <Tooltip>
          <TooltipTrigger asChild><Badge variant="outline" className="cursor-default">+{rest.length}</Badge></TooltipTrigger>
          <TooltipContent>{rest.map((d) => <div key={d.id}>{d.domain}</div>)}</TooltipContent>
        </Tooltip>
      )}
    </div>
  )
}

function ClusterCard({ c, manage, onEdit, onUpgrade }: { c: Cluster; manage: boolean; onEdit: () => void; onUpgrade: () => void }) {
  const u = c.usage
  const h = health(c)
  return (
    <Card className="gap-4">
      <CardHeader>
        <CardTitle className="flex min-w-0 items-center gap-2">
          {h && <span className={`size-2 shrink-0 rounded-full ${levelBar[h]}`} title={{ ok: "Healthy", warn: "Getting full", bad: "Nearly full or nodes down" }[h]} />}
          <span className="truncate">{c.name}</span>
          {c.production && <Badge variant="destructive">Production</Badge>}
        </CardTitle>
        <CardDescription className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs">
          {agentState(c)}
          {c.kubernetesVersion && <span>Kubernetes {c.kubernetesVersion}</span>}
          {c.agentVersion && <span>agent {c.agentVersion}</span>}
          {c.outdated && (manage
            ? <button type="button" onClick={onUpgrade}><Badge className="bg-amber-500 text-white hover:bg-amber-600">Update available</Badge></button>
            : <Badge className="bg-amber-500 text-white">Update available</Badge>)}
        </CardDescription>
        <CardAction>
          <Button variant="ghost" size="icon" aria-label={`${manage ? "Edit" : "View"} ${c.name}`} onClick={onEdit}><Pencil /></Button>
        </CardAction>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        <DomainChips domains={c.domains} />
        {u ? (
          <>
            <div className="flex gap-4 text-sm">
              <span><span className="font-medium tabular-nums">{u.nodes}</span> <span className="text-muted-foreground">nodes</span>
                {u.readyNodes < u.nodes && <span className="text-red-600 dark:text-red-400"> ({u.nodes - u.readyNodes} not ready)</span>}</span>
              <span><span className="font-medium tabular-nums">{u.pods}</span> <span className="text-muted-foreground">pods</span></span>
            </div>
            <div className="grid grid-cols-2 gap-x-4 gap-y-3">
              <Meter label="CPU requested" value={u.cpuRequested} whole={u.cpuAllocatable}
                detail={(v) => `${cores(v)} of ${cores(u.cpuAllocatable)} cores requested, ${cores(Math.max(u.cpuAllocatable - v, 0))} free`} />
              <Meter label="Memory requested" value={u.memoryRequested} whole={u.memoryAllocatable}
                detail={(v) => `${gib(v)} of ${gib(u.memoryAllocatable)} requested, ${gib(Math.max(u.memoryAllocatable - v, 0))} free`} />
              <Meter label="CPU used" value={u.cpuUsed} whole={u.cpuAllocatable} detail={(v) => `${cores(v)} of ${cores(u.cpuAllocatable)} cores in use`} />
              <Meter label="Memory used" value={u.memoryUsed} whole={u.memoryAllocatable} detail={(v) => `${gib(v)} of ${gib(u.memoryAllocatable)} in use`} />
              {c.storage && (
                <Meter label="Storage used" value={c.storage.usedBytes} whole={c.storage.capacityBytes}
                  detail={(v) => `${gib(v)} of ${gib(c.storage!.capacityBytes)} of app volumes in use`} />
              )}
            </div>
          </>
        ) : (
          <p className="text-muted-foreground text-xs">
            {!c.connected ? "No capacity while the agent is offline." : c.outdated ? "Update the agent to see capacity." : "Waiting for the first capacity report."}
          </p>
        )}
      </CardContent>
    </Card>
  )
}

function EditSheet({ c, all, me, registry, onClose, onManifest }: {
  c: Cluster | undefined; all: Cluster[]; me: Me; registry?: Registry; onClose: () => void; onManifest: (m: string) => void
}) {
  const queryClient = useQueryClient()
  const manage = can(me, "cluster:manage")
  const refresh = () => queryClient.invalidateQueries({ queryKey: ["clusters"] })
  return (
    <Sheet open={!!c} onOpenChange={(v) => { if (!v) onClose() }}>
      <SheetContent className="w-full overflow-y-auto sm:max-w-lg">
        {c && (
          <>
            <SheetHeader>
              <SheetTitle className="flex items-center gap-2">{c.name} {c.production && <Badge variant="destructive">Production</Badge>} {agentState(c)}</SheetTitle>
              <SheetDescription>
                {c.kubernetesVersion ? `Kubernetes ${c.kubernetesVersion}, agent ${c.agentVersion}` : `Gateway class ${c.gatewayClass}`}
              </SheetDescription>
            </SheetHeader>
            <div className="flex flex-col gap-6 px-4 pb-6">
              {c.connected && (!c.hasGatewayApi || !c.hasCertManager) && (
                <Alert variant="destructive">
                  <AlertDescription>
                    This cluster needs {[!c.hasGatewayApi && "the Gateway API", !c.hasCertManager && "cert-manager"].filter(Boolean).join(" and ")} before apps can have public addresses.
                  </AlertDescription>
                </Alert>
              )}
              <section className="grid gap-2">
                <h3 className="text-sm font-medium">Production</h3>
                <ProductionSetting key={c.id} cluster={c} manage={manage} />
              </section>
              <section className="grid gap-2">
                <h3 className="text-sm font-medium">Domains</h3>
                <Domains cluster={c} manage={manage} />
              </section>
              <section className="grid gap-2">
                <h3 className="text-sm font-medium">Gateway</h3>
                <GatewaySetting key={c.id} cluster={c} manage={manage} />
              </section>
              <section className="grid gap-2">
                <h3 className="text-sm font-medium">Builds</h3>
                <BuildSettings key={c.id} cluster={c} all={all} manage={manage} canRegistry={can(me, "registry:manage")} registry={registry} />
              </section>
              {manage && (
                <section className="flex flex-wrap gap-2 border-t pt-4">
                  {c.outdated && (
                    <Button variant="outline" onClick={() => api.get<{ manifest: string }>(`/clusters/${c.id}/upgrade`).then((r) => onManifest(r.manifest))}>
                      Update agent
                    </Button>
                  )}
                  <ConfirmDialog
                    trigger={<Button variant="outline"><RefreshCw /> Re-enroll</Button>}
                    title={`Re-enroll ${c.name}?`}
                    description="This disconnects the current agent straight away and creates a new install file. Running apps aren't affected."
                    confirmLabel="Re-enroll"
                    onConfirm={() => api.post<{ installManifest: string }>(`/clusters/${c.id}/reenroll`).then((r) => { onManifest(r.installManifest); return refresh() })}
                  />
                  <ConfirmDialog
                    trigger={<Button variant="outline" className="text-destructive"><Trash2 /> Delete</Button>}
                    title={`Delete ${c.name}?`}
                    description="aduana forgets this cluster. Nothing on the cluster is removed."
                    confirmLabel="Delete cluster"
                    onConfirm={() => api.delete(`/clusters/${c.id}`).then(() => { onClose(); return refresh() })}
                  />
                </section>
              )}
            </div>
          </>
        )}
      </SheetContent>
    </Sheet>
  )
}

export function ClustersPage({ me }: { me: Me }) {
  const manage = can(me, "cluster:manage")
  const [manifest, setManifest] = useState<string | null>(null)
  const [editing, setEditing] = useState<string | null>(null)
  const clusters = useQuery({
    queryKey: ["clusters"],
    queryFn: () => api.get<{ clusters: Cluster[] }>("/clusters").then((r) => r.clusters),
    refetchInterval: 5000,
  })
  const registries = useQuery({
    queryKey: ["registries"],
    queryFn: () => api.get<{ registries: Registry[] }>("/registries").then((r) => r.registries),
  })
  const upgrade = (id: string) => api.get<{ manifest: string }>(`/clusters/${id}/upgrade`).then((r) => setManifest(r.manifest))
  const register = manage ? <RegisterDialog onManifest={setManifest} /> : undefined
  const current = clusters.data?.find((c) => c.id === editing)
  return (
    <Page title="Clusters" description="Existing clusters that apps can run on." action={register}>
      {clusters.isPending && <Skeleton className="h-40" />}
      {clusters.isError && <ErrorNotice error={clusters.error} />}
      {clusters.data?.length === 0 && (
        <EmptyState title="No clusters yet" body="Register an existing cluster, then install the agent with one command." action={register} />
      )}
      <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-3">
        {clusters.data?.map((c) => (
          <ClusterCard key={c.id} c={c} manage={manage} onEdit={() => setEditing(c.id)} onUpgrade={() => upgrade(c.id)} />
        ))}
      </div>
      <EditSheet c={current} all={clusters.data ?? []} me={me} onClose={() => setEditing(null)} onManifest={setManifest}
        registry={current && registries.data?.find((r) => r.clusterId === current.id)} />
      <InstallDialog manifest={manifest} onClose={() => setManifest(null)} />
    </Page>
  )
}
