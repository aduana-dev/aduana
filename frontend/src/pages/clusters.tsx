import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Check, Copy, Download, Plus, RefreshCw, Trash2, X } from "lucide-react"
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
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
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

export function ClustersPage({ me }: { me: Me }) {
  const queryClient = useQueryClient()
  const manage = can(me, "cluster:manage")
  const [manifest, setManifest] = useState<string | null>(null)
  const clusters = useQuery({
    queryKey: ["clusters"],
    queryFn: () => api.get<{ clusters: Cluster[] }>("/clusters").then((r) => r.clusters),
    refetchInterval: 5000,
  })
  const refresh = () => queryClient.invalidateQueries({ queryKey: ["clusters"] })
  const registries = useQuery({
    queryKey: ["registries"],
    queryFn: () => api.get<{ registries: Registry[] }>("/registries").then((r) => r.registries),
  })
  const register = manage ? <RegisterDialog onManifest={setManifest} /> : undefined
  return (
    <Page title="Clusters" description="Existing clusters that apps can run on." action={register}>
      {clusters.isPending && <Skeleton className="h-40" />}
      {clusters.isError && <ErrorNotice error={clusters.error} />}
      {clusters.data?.length === 0 && (
        <EmptyState title="No clusters yet" body="Register an existing cluster, then install the agent with one command." action={register} />
      )}
      <div className="grid gap-4">
        {clusters.data?.map((c) => (
          <Card key={c.id}>
            <CardHeader>
              <CardTitle className="flex items-center gap-2">{c.name} {agentState(c)}</CardTitle>
              <CardDescription>
                {c.kubernetesVersion ? `Kubernetes ${c.kubernetesVersion}, agent ${c.agentVersion}` : `Gateway class ${c.gatewayClass}`}
              </CardDescription>
              {manage && (
                <CardAction className="flex gap-1">
                  {c.outdated && (
                    <Button variant="outline" size="sm" onClick={() => api.get<{ manifest: string }>(`/clusters/${c.id}/upgrade`).then((r) => setManifest(r.manifest))}>
                      Update agent
                    </Button>
                  )}
                  <ConfirmDialog
                    trigger={<Button variant="ghost" size="icon" aria-label={`Re-enroll ${c.name}`}><RefreshCw /></Button>}
                    title={`Re-enroll ${c.name}?`}
                    description="This disconnects the current agent straight away and creates a new install file. Running apps aren't affected."
                    confirmLabel="Re-enroll"
                    onConfirm={() => api.post<{ installManifest: string }>(`/clusters/${c.id}/reenroll`).then((r) => { setManifest(r.installManifest); return refresh() })}
                  />
                  <ConfirmDialog
                    trigger={<Button variant="ghost" size="icon" aria-label={`Delete ${c.name}`}><Trash2 /></Button>}
                    title={`Delete ${c.name}?`}
                    description="aduana forgets this cluster. Nothing on the cluster is removed."
                    confirmLabel="Delete cluster"
                    onConfirm={() => api.delete(`/clusters/${c.id}`).then(refresh)}
                  />
                </CardAction>
              )}
            </CardHeader>
            <CardContent className="flex flex-col gap-3">
              {c.connected && (!c.hasGatewayApi || !c.hasCertManager) && (
                <Alert variant="destructive">
                  <AlertDescription>
                    This cluster needs {[!c.hasGatewayApi && "the Gateway API", !c.hasCertManager && "cert-manager"].filter(Boolean).join(" and ")} before apps can have public addresses.
                  </AlertDescription>
                </Alert>
              )}
              <Domains cluster={c} manage={manage} />
              <GatewaySetting cluster={c} manage={manage} />
              {registries.data && (
                <BuildSettings cluster={c} all={clusters.data ?? []} manage={manage} canRegistry={can(me, "registry:manage")}
                  registry={registries.data.find((r) => r.clusterId === c.id)} />
              )}
            </CardContent>
          </Card>
        ))}
      </div>
      <InstallDialog manifest={manifest} onClose={() => setManifest(null)} />
    </Page>
  )
}
