import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { ArrowLeft, Check, Copy, Download, Minus, Plus, RefreshCw, Settings2, Trash2, X } from "lucide-react"
import { cn } from "cn"
import { useState, type FormEvent, type ReactNode } from "react"
import { Link, useLocation, useNavigate, useParams, useSearchParams } from "react-router-dom"
import { toast } from "@yusufceng1z/ding-react"

import { PausedBaseUpdates } from "@/components/base-update-settings"
import { CheckList } from "@/components/check-list"
import { ConfirmDialog } from "@/components/name-dialog"
import { DestinationsEditor } from "@/components/telemetry-destinations"
import { EmptyState, ErrorNotice, h2, Page } from "@/components/page"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardAction, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue, SelectGroup } from "@/components/ui/select"
import { Checkbox } from "@/components/ui/checkbox"
import { Combobox } from "@/components/ui/combobox"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { Textarea } from "@/components/ui/textarea"
import { api, type Cluster, type ClusterList, type ClusterTelemetry, type Me, type Registry, type RegistrySource, type TelemetryCheck, type TelemetryPodStatus } from "@/lib/api"
import { can } from "@/lib/auth"
import { destinationForms, destinationRequests, destinationSettings, headerValuesTyped, type DestinationForm } from "@/lib/telemetry-destinations"

// Technical values: no autofill, auto-capitalising or spell-checking.
const tech = { autoComplete: "off", autoCapitalize: "none", spellCheck: false } as const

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
      setTimeout(() => setCopied((c) => (c === what ? null : c)), 2000)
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
        <pre tabIndex={0} aria-label="Install command" className="bg-muted max-h-64 overflow-auto rounded-md p-3 text-xs">{command}</pre>
        <p role="status" className="sr-only">{copied ? "Copied to clipboard" : ""}</p>
        <p className="text-muted-foreground text-xs">Or download the YAML and run <code>kubectl apply -f aduana-agent.yaml</code>.</p>
        <DialogFooter>
          <Button variant="outline" onClick={download}><Download /> Download YAML</Button>
          <Button variant="outline" onClick={() => copy("yaml")}>{copied === "yaml" ? <Check /> : <Copy />} {copied === "yaml" ? "Copied" : "Copy YAML"}</Button>
          <Button onClick={() => copy("command")}>{copied === "command" ? <Check /> : <Copy />} {copied === "command" ? "Copied" : "Copy command"}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

// NewClusterPage registers a cluster. The install command for its agent is shown on the
// cluster's own page, where registering leads.
export function NewClusterPage() {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const [form, setForm] = useState({ name: "", baseDomain: "", gatewayClass: "", gatewayNamespace: "", clusterIssuer: "" })
  const save = useMutation({
    mutationFn: () => api.post<{ cluster: Cluster; installManifest: string }>("/clusters", form),
    onSuccess: async (r) => {
      await queryClient.invalidateQueries({ queryKey: ["clusters"] })
      navigate(`/clusters/${r.cluster.id}`, { replace: true, state: { manifest: r.installManifest } })
    },
  })
  const field = (key: keyof typeof form, label: string, hint?: string, required = true) => (
    <div className="grid gap-2">
      <Label htmlFor={key}>{label}{!required && <span className="text-muted-foreground font-normal"> (optional)</span>}</Label>
      <Input id={key} required={required} {...tech} aria-describedby={hint ? `${key}-hint` : undefined} value={form[key]} onChange={(e) => setForm({ ...form, [key]: e.target.value })} />
      {hint && <p id={`${key}-hint`} className="text-muted-foreground text-xs">{hint}</p>}
    </div>
  )
  function submit(e: FormEvent) {
    e.preventDefault()
    save.mutate()
  }
  return (
    <Page title="Register a cluster" description="aduana never connects to the cluster. You'll install an agent that connects out to aduana.">
      <Button variant="ghost" size="sm" className="-mt-4 w-fit" asChild>
        <Link to="/clusters"><ArrowLeft /> Clusters</Link>
      </Button>
      <form onSubmit={submit} className="grid max-w-xl gap-6">
        {save.error && <Alert variant="destructive"><AlertDescription>{save.error.message}</AlertDescription></Alert>}
        <Card>
          <CardHeader>
            <CardTitle {...h2}>Cluster</CardTitle>
            <CardDescription>How aduana and people will know it.</CardDescription>
          </CardHeader>
          <CardContent className="grid gap-4">
            {field("name", "Name")}
            {field("baseDomain", "Base domain", "Apps get addresses under this domain. Add more later.")}
          </CardContent>
        </Card>
        <Card>
          <CardHeader>
            <CardTitle {...h2}>Gateway and certificates</CardTitle>
            <CardDescription>What's already installed on the cluster for public addresses.</CardDescription>
          </CardHeader>
          <CardContent className="grid gap-4">
            {field("gatewayClass", "Gateway class")}
            {field("gatewayNamespace", "Gateway proxy namespace", "Where the gateway's proxy pods run. Envoy Gateway uses its own namespace, usually envoy-gateway-system.", false)}
            {field("clusterIssuer", "Certificate issuer", "The cert-manager ClusterIssuer to use.")}
          </CardContent>
        </Card>
        <p className="text-muted-foreground text-sm">Placement, builds and observability are set on the cluster's page once it's registered. A new cluster runs every environment but prod, for every project.</p>
        <div className="flex gap-2">
          <Button type="submit" disabled={save.isPending}>{save.isPending ? "Registering…" : "Register and get the install command"}</Button>
          <Button variant="ghost" asChild><Link to="/clusters">Cancel</Link></Button>
        </div>
      </form>
    </Page>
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
              <ConfirmDialog
                trigger={<button type="button" aria-label={`Remove ${d.domain}`} className="hover:bg-muted focus-visible:ring-ring/50 -my-1 -mr-1 inline-flex size-6 items-center justify-center rounded outline-none focus-visible:ring-3"><X aria-hidden="true" className="size-3.5" /></button>}
                title={`Remove ${d.domain}?`}
                description="Apps with an address under this domain lose it. Nothing on the cluster is deleted."
                confirmLabel="Remove domain"
                onConfirm={() => api.delete(`/clusters/${cluster.id}/domains/${d.id}`).then(refresh)}
              />
            )}
          </Badge>
        ))}
      </div>
      {manage && (
        <form onSubmit={submit} className="flex max-w-sm gap-2">
          <Input aria-label="New base domain" placeholder="internal.example.com" required {...tech} value={domain} onChange={(e) => setDomain(e.target.value)} />
          <Button type="submit" variant="outline" disabled={add.isPending}>Add</Button>
        </form>
      )}
    </div>
  )
}

function GatewaySetting({ cluster, manage }: { cluster: Cluster; manage: boolean }) {
  const queryClient = useQueryClient()
  const [form, setForm] = useState({ gatewayClass: cluster.gatewayClass, gatewayNamespace: cluster.gatewayNamespace })
  const [confirm, setConfirm] = useState(false)
  // Changing either moves public traffic, so saving asks first.
  const apply = () => api.patch(`/clusters/${cluster.id}`, form).then(() => {
    toast.success("Saved. Public URLs on this cluster are being updated.")
    return queryClient.invalidateQueries({ queryKey: ["clusters"] })
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    setConfirm(true)
  }
  const unchanged = form.gatewayClass === cluster.gatewayClass && form.gatewayNamespace === cluster.gatewayNamespace
  const gwc = `gwc-${cluster.id}`, gw = `gw-${cluster.id}`
  return (
    <form onSubmit={submit} className="grid max-w-sm gap-3">
      <div className="grid gap-2">
        <Label htmlFor={gwc}>Gateway class</Label>
        <Input id={gwc} required disabled={!manage} {...tech} aria-describedby={`${gwc}-hint`} value={form.gatewayClass} onChange={(e) => setForm({ ...form, gatewayClass: e.target.value })} />
        <p id={`${gwc}-hint`} className="text-muted-foreground text-xs">The GatewayClass that serves this cluster's Gateway. Changing it moves all public traffic to the new class.</p>
      </div>
      <div className="grid gap-2">
        <Label htmlFor={gw}>Gateway proxy namespace</Label>
        <Input id={gw} required disabled={!manage} {...tech} aria-describedby={`${gw}-hint`} value={form.gatewayNamespace} onChange={(e) => setForm({ ...form, gatewayNamespace: e.target.value })} />
        <p id={`${gw}-hint`} className="text-muted-foreground text-xs">Only traffic from this namespace can reach apps with a Public URL.</p>
      </div>
      {manage && <div><Button type="submit" variant="outline" disabled={unchanged}>Save</Button></div>}
      <ConfirmDialog open={confirm} onOpenChange={setConfirm} title="Change the gateway?"
        description="Public traffic to every app on this cluster moves to these settings. Addresses can be unreachable for a moment while it updates."
        confirmLabel="Change gateway" onConfirm={apply} />
    </form>
  )
}

const PROD = "prod" // Runs only on clusters that name it

// PlacementSetting limits the environments and projects the cluster runs. The server
// refuses a limit that leaves out an environment running there now.
function PlacementSetting({ cluster, manage, projects, environmentNames }: {
  cluster: Cluster; manage: boolean; projects: { id: string; name: string }[]; environmentNames: string[]
}) {
  const queryClient = useQueryClient()
  const initial = () => ({
    allEnvironments: cluster.allEnvironments,
    names: cluster.environments.filter((n) => cluster.allEnvironments ? n === PROD : true),
    allProjects: cluster.allProjects,
    projectIds: cluster.projectIds,
  })
  const [form, setForm] = useState(initial)
  const [typed, setTyped] = useState("")
  const runsProd = form.names.includes(PROD)
  const environments = form.allEnvironments ? (runsProd ? [PROD] : []) : form.names
  const unchanged = form.allEnvironments === cluster.allEnvironments && form.allProjects === cluster.allProjects
    && [...environments].sort().join() === [...cluster.environments].sort().join()
    && (form.allProjects || [...form.projectIds].sort().join() === [...cluster.projectIds].sort().join())
  const save = useMutation({
    mutationFn: () => api.patch(`/clusters/${cluster.id}`, {
      gatewayNamespace: cluster.gatewayNamespace,
      allEnvironments: form.allEnvironments, environments,
      allProjects: form.allProjects, projectIds: form.allProjects ? [] : form.projectIds,
    }),
    onSuccess: () => {
      toast.success(`Saved where ${cluster.name} runs environments`)
      return queryClient.invalidateQueries({ queryKey: ["clusters"] })
    },
  })
  function addName(e?: FormEvent) {
    e?.preventDefault()
    const n = typed.trim().toLowerCase()
    if (n && !form.names.includes(n)) setForm({ ...form, names: [...form.names, n] })
    setTyped("")
  }
  const setProd = (on: boolean) => setForm({ ...form, names: on ? [...form.names, PROD] : form.names.filter((n) => n !== PROD) })
  const suggestions = environmentNames.filter((n) => !form.names.includes(n))
  const nameList = `env-names-${cluster.id}`
  return (
    <div className="grid max-w-xl gap-6">
      {save.error && <Alert variant="destructive"><AlertDescription>{save.error.message}</AlertDescription></Alert>}
      <div className="grid gap-3">
        <div className="flex items-center gap-2">
          <Switch id={`all-envs-${cluster.id}`} checked={form.allEnvironments} disabled={!manage}
            onCheckedChange={(v) => setForm({ ...form, allEnvironments: v, names: v ? form.names.filter((n) => n === PROD) : form.names })} />
          <Label htmlFor={`all-envs-${cluster.id}`} className="font-normal">All environments</Label>
        </div>
        {form.allEnvironments ? (
          <label className="flex items-center gap-2 text-sm">
            <Checkbox checked={runsProd} disabled={!manage} onCheckedChange={(v) => setProd(!!v)} />
            Also run {PROD}
          </label>
        ) : (
          <div className="grid gap-2">
            <div className="flex flex-wrap gap-1.5" role="list" aria-label="Environments this cluster runs">
              {form.names.length === 0 && <span className="text-muted-foreground text-sm">No environments yet. Add at least one.</span>}
              {form.names.map((n) => (
                <Badge key={n} role="listitem" variant={n === PROD ? "destructive" : "secondary"} className="gap-1 font-mono">
                  {n}
                  {manage && (
                    <button type="button" aria-label={`Remove ${n}`} className="opacity-70 hover:opacity-100"
                      onClick={() => setForm({ ...form, names: form.names.filter((x) => x !== n) })}><X className="size-3" /></button>
                  )}
                </Badge>
              ))}
            </div>
            {manage && (
              <div className="flex gap-2">
                <Input aria-label="Environment name" placeholder="e.g. staging" maxLength={22} list={nameList} {...tech} value={typed}
                  onChange={(e) => setTyped(e.target.value)} onKeyDown={(e) => { if (e.key === "Enter") addName(e) }} />
                <datalist id={nameList}>{suggestions.map((n) => <option key={n} value={n} />)}</datalist>
                <Button type="button" variant="outline" disabled={!typed.trim()} onClick={() => addName()}><Plus /> Add</Button>
              </div>
            )}
          </div>
        )}
        <p className="text-muted-foreground text-xs">
          {form.allEnvironments
            ? `Every environment runs here except ${PROD}, unless you tick it. ${PROD} only runs on clusters that name it.`
            : "Only environments with these names run here. A PR environment counts as the environment it was made from."}
          {" "}A cluster that runs {PROD} is shown as a production cluster.
        </p>
      </div>
      <div className="grid gap-3">
        <div className="flex items-center gap-2">
          <Switch id={`all-projects-${cluster.id}`} checked={form.allProjects} disabled={!manage}
            onCheckedChange={(v) => setForm({ ...form, allProjects: v })} />
          <Label htmlFor={`all-projects-${cluster.id}`} className="font-normal">All projects</Label>
        </div>
        {!form.allProjects && (
          <CheckList label="Projects" items={projects} picked={form.projectIds} empty="There are no projects yet."
            onChange={(ids) => setForm({ ...form, projectIds: ids })} />
        )}
        <p className="text-muted-foreground text-xs">
          {form.allProjects ? "Every project, including new ones, can put environments here." : "Only the ticked projects can put environments here. New projects aren't added on their own."}
        </p>
      </div>
      {manage && (
        <div className="flex gap-2">
          <Button variant="outline" disabled={unchanged || save.isPending} onClick={() => save.mutate()}>{save.isPending ? "Saving…" : "Save"}</Button>
          {!unchanged && <Button variant="ghost" onClick={() => { setForm(initial()); save.reset() }}>Discard</Button>}
        </div>
      )}
    </div>
  )
}

// placementBadges show at a glance whether the cluster runs prod, and whether it's limited.
function PlacementBadges({ c }: { c: Cluster }) {
  return (
    <>
      {c.environments.includes(PROD) && <Badge variant="destructive">Production</Badge>}
      {(!c.allEnvironments || !c.allProjects) && (
        <Badge variant="outline" title={[
          !c.allEnvironments && `Runs ${c.environments.join(", ")}`,
          !c.allProjects && `Runs ${c.projectIds.length} ${c.projectIds.length === 1 ? "project" : "projects"}`,
        ].filter(Boolean).join(". ")}>Limited</Badge>
      )}
    </>
  )
}

function ago(at: string) {
  const s = Math.max(0, Math.round((Date.now() - new Date(at).getTime()) / 1000))
  if (s < 90) return "just now"
  if (s < 3600) return `${Math.round(s / 60)} minutes ago`
  if (s < 86400) return `${Math.round(s / 3600)} hours ago`
  return `${Math.round(s / 86400)} days ago`
}

function Share({ id, label, value, disabled, onChange }: { id: string; label: string; value: number; disabled: boolean; onChange: (v: number) => void }) {
  return (
    <div className="flex items-center gap-2">
      <Input id={id} aria-label={`Percent ${label}`} type="number" min={1} max={100} required disabled={disabled} className="w-20" value={value}
        onChange={(e) => onChange(Number(e.target.value))} />
      <span className="text-muted-foreground text-xs">% {label}</span>
    </div>
  )
}

function Keep({ id, value, disabled, onChange }: { id: string; value: number; disabled: boolean; onChange: (v: number) => void }) {
  return (
    <div className="flex items-center gap-2">
      <span className="text-muted-foreground text-xs">Keep for</span>
      <Input id={id} aria-label="Days kept" type="number" min={1} max={365} required disabled={disabled} className="w-20" value={value}
        onChange={(e) => onChange(Number(e.target.value))} />
      <span className="text-muted-foreground text-xs">days</span>
    </div>
  )
}

// setupSQL is what an operator runs in ClickHouse before turning a cluster's observability
// on: the cluster's own database, a login that can only write there and one that can only read.
function setupSQL(st: ClusterTelemetry["store"]) {
  const db = st.database || "aduana_<cluster>", writer = st.writeUser || `${db}_writer`, reader = st.readUser || `${db}_reader`
  return [
    `CREATE DATABASE IF NOT EXISTS ${db};`,
    `CREATE USER IF NOT EXISTS ${writer} IDENTIFIED BY '<write password>';`,
    `GRANT CREATE DATABASE, CREATE TABLE, CREATE VIEW, SHOW, SELECT, INSERT ON ${db}.* TO ${writer};`,
    `CREATE USER IF NOT EXISTS ${reader} IDENTIFIED BY '<read password>' SETTINGS readonly = 1;`,
    `GRANT SELECT ON ${db}.* TO ${reader};`,
  ].join("\n")
}

type TelemetryForm = ClusterTelemetry & { writePassword: string; readPassword: string }

// atLeast compares dotted versions. A version that isn't numbered, such as a development
// build, counts as recent.
function atLeast(version: string, min: string) {
  const parse = (v: string) => v.replace(/^v/, "").split(".").map(Number)
  const a = parse(version), b = parse(min)
  if (a.some(Number.isNaN)) return true
  for (let i = 0; i < 3; i++) if ((a[i] ?? 0) !== (b[i] ?? 0)) return (a[i] ?? 0) > (b[i] ?? 0)
  return true
}

const telemetryStatusAgent = "0.16.0"

// telemetryReadiness sums up the telemetry pod in one Readiness line: whether aduana's
// configuration for it was applied and whether its pods are ready, with the pods that
// aren't listed under it.
function telemetryReadiness(c: Cluster): { ok: boolean | null; note: string; pods: TelemetryPodStatus["pods"] } {
  const d = c.telemetryDeploy
  const p = c.telemetryPod
  const stale = p?.stale ? ` Last reported ${ago(p.reportedAt)}.` : ""
  if (!c.telemetry.enabled) return { ok: null, note: p?.found ? "Observability is off. The pod is being removed." : "Not deployed. Observability is off.", pods: [] }
  if (d?.error) return { ok: false, note: `Couldn't be deployed: ${d.error}`, pods: [] }
  if (!d?.appliedAt) return { ok: null, note: `Waiting for the agent to deploy it${c.connected ? "" : ", which isn't connected"}.`, pods: [] }
  if (!p) {
    const old = c.agentVersion && !atLeast(c.agentVersion, telemetryStatusAgent)
    return { ok: null, note: old ? `Deployed. Whether it's running shows with agent ${telemetryStatusAgent} or later.` : "Deployed. Whether it's running shows after the agent's next report.", pods: [] }
  }
  if (!p.found) return { ok: false, note: "Deployed, but the agent doesn't find it on the cluster." + stale, pods: [] }
  if (p.desired === 0) return { ok: false, note: "Deployed, but no node is set to run it." + stale, pods: [] }
  const updating = p.updated < p.desired ? ` Updating: ${p.updated} of ${p.desired} on the latest configuration.` : ""
  const nodes = `${p.ready} of ${p.desired} ${p.desired === 1 ? "node" : "nodes"}`
  return { ok: p.ready === p.desired, note: `Running on ${nodes}.${updating}${stale}`, pods: p.pods.filter((x) => !x.ready) }
}

type ObsSection = "store" | "traces" | "logs" | "metrics" | "destinations"

// sectionOf is the tab a refused save is about, so its field is in view.
function sectionOf(message: string): ObsSection | null {
  const m = message.toLowerCase()
  if (/destination|endpoint|header|drop rule|protocol|sending them to|choose what| of "/.test(m)) return "destinations"
  if (/clickhouse|database|login|password|store/.test(m)) return "store"
  if (/trace/.test(m)) return "traces"
  if (/log/.test(m)) return "logs"
  if (/metric/.test(m)) return "metrics"
  return null
}

// ObservabilitySetting turns the telemetry pod on for a cluster, and sets where the cluster
// stores what it observes and what each signal sends. Saving re-issues the cluster's
// bundle, so nothing needs kubectl.
function ObservabilitySetting({ cluster, manage, minAgent }: { cluster: Cluster; manage: boolean; minAgent: string }) {
  const queryClient = useQueryClient()
  const [form, setForm] = useState<TelemetryForm>({ ...cluster.telemetry, writePassword: "", readPassword: "" })
  const [showSQL, setShowSQL] = useState(false)
  const [section, setSection] = useState<ObsSection>("store")
  // The exclusions as typed, one a line, so blank lines survive while someone types.
  const [excludeText, setExcludeText] = useState(cluster.telemetry.logs.exclude.join("\n"))
  const [dests, setDests] = useState<DestinationForm[]>(() => destinationForms(cluster.telemetry.destinations))
  // Saved destinations come back with their IDs and without the values typed, so the
  // editor starts again from them whenever they change.
  const savedDests = JSON.stringify(cluster.telemetry.destinations)
  const [destsFrom, setDestsFrom] = useState(savedDests)
  if (destsFrom !== savedDests) {
    setDestsFrom(savedDests)
    setDests(destinationForms(cluster.telemetry.destinations))
  }
  const save = useMutation({
    mutationFn: () => api.put(`/clusters/${cluster.id}/telemetry`, { ...form, destinations: destinationRequests(dests, form) }),
    onSuccess: () => {
      toast.success(form.enabled ? `Observability is on for ${cluster.name}. Its nodes are being updated.` : `Saved. Observability is off for ${cluster.name}.`)
      setForm((f) => ({ ...f, writePassword: "", readPassword: "" }))
      setDests((ds) => ds.map((d) => ({ ...d, headers: d.headers.map((h) => ({ ...h, value: "" })) })))
      test.reset()
      return queryClient.invalidateQueries({ queryKey: ["clusters"] })
    },
    onError: (e) => {
      const at = sectionOf(e.message)
      if (at) setSection(at)
      toast.error(e.message)
    },
  })
  const test = useMutation({
    mutationFn: () => api.post<TelemetryCheck>(`/clusters/${cluster.id}/telemetry/test`),
    onError: (e) => toast.error(e.message),
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    save.mutate()
  }
  const off = !manage || !form.enabled
  const { writePassword, readPassword, ...settings } = form
  const unchanged = JSON.stringify({ ...settings, destinations: destinationSettings(dests, form) }) === JSON.stringify(cluster.telemetry) &&
    !writePassword && !readPassword && !headerValuesTyped(dests)
  const store = (changes: Partial<ClusterTelemetry["store"]>) => setForm({ ...form, store: { ...form.store, ...changes } })
  const saved = cluster.telemetryPasswords
  const row = "grid gap-2 rounded-md border p-3"
  const id = (name: string) => `obs-${name}-${cluster.id}`
  // The store has no switch of its own; each signal shows whether it is on.
  const sections: [ObsSection, string, boolean | null][] = [
    ["store", "Store", null],
    ["traces", "Traces", form.enabled && form.traces.on],
    ["logs", "Logs", form.enabled && form.logs.on],
    ["metrics", "Metrics", form.enabled && form.metrics.on],
    ["destinations", dests.length ? `Destinations (${dests.length})` : "Destinations", null],
  ]
  return (
    <form onSubmit={submit} className="grid gap-3">
      <div className="flex items-center gap-2">
        <Switch id={id("on")} checked={form.enabled} disabled={!manage} onCheckedChange={(enabled) => setForm({ ...form, enabled })} />
        <Label htmlFor={id("on")} className="font-normal">Observe apps on this cluster</Label>
      </div>
      <p className="text-muted-foreground text-xs">
        Runs a privileged pod on every node that watches apps' requests with eBPF and reads their logs. Apps need no changes.
        It needs agent {minAgent} or later, with the agent's install file applied again, and nodes on Linux 5.8 or later.
      </p>
      <Tabs value={section} onValueChange={(v) => setSection(v as ObsSection)} className="gap-3">
        <TabsList aria-label="Observability settings">
          {sections.map(([value, label, on]) => (
            <TabsTrigger key={value} value={value} className="gap-1.5 px-3">
              {label}
              {on !== null && <span aria-label={on ? "on" : "off"} className={cn("size-1.5 rounded-full", on ? "bg-success" : "bg-muted-foreground/40")} />}
            </TabsTrigger>
          ))}
        </TabsList>
        <TabsContent value="store" className={row}>
          <p className="text-muted-foreground text-xs">
            The ClickHouse this cluster writes to, in a database of its own. The cluster must be able to reach it; aduana reads it through the cluster's agent and never connects to it.
          </p>
          <Label htmlFor={id("addr")}>ClickHouse address</Label>
          <Input id={id("addr")} placeholder="https://clickhouse.example.com:8443" disabled={!manage} required={form.enabled} value={form.store.address} onChange={(e) => store({ address: e.target.value })} />
          <Label htmlFor={id("db")}>Database</Label>
          <Input id={id("db")} placeholder={`aduana_${cluster.name.replace(/[^a-z0-9]+/gi, "_").toLowerCase()}`} disabled={!manage} required={form.enabled} value={form.store.database} onChange={(e) => store({ database: e.target.value })} />
          <Label htmlFor={id("wu")}>Write login</Label>
          <div className="grid grid-cols-2 gap-2">
            <Input id={id("wu")} placeholder="Login" autoComplete="off" disabled={!manage} required={form.enabled} value={form.store.writeUser} onChange={(e) => store({ writeUser: e.target.value })} />
            <Input aria-label="Write login's password" type="password" autoComplete="new-password" disabled={!manage} required={form.enabled && !saved}
              placeholder={saved ? "Saved. Enter to replace" : "Password"} value={form.writePassword} onChange={(e) => setForm({ ...form, writePassword: e.target.value })} />
          </div>
          <p className="text-muted-foreground text-xs">The node pods use it to create their tables and insert.{saved && " A password is saved; leave it blank to keep it."}</p>
          <Label htmlFor={id("ru")}>Read login</Label>
          <div className="grid grid-cols-2 gap-2">
            <Input id={id("ru")} placeholder="Login" autoComplete="off" disabled={!manage} required={form.enabled} value={form.store.readUser} onChange={(e) => store({ readUser: e.target.value })} />
            <Input aria-label="Read login's password" type="password" autoComplete="new-password" disabled={!manage} required={form.enabled && !saved}
              placeholder={saved ? "Saved. Enter to replace" : "Password"} value={form.readPassword} onChange={(e) => setForm({ ...form, readPassword: e.target.value })} />
          </div>
          <p className="text-muted-foreground text-xs">The agent uses it to answer aduana's queries. It should only be able to read.{saved && " A password is saved; leave it blank to keep it."}</p>
          <p className="text-muted-foreground text-xs">How long each signal is kept is set in its own tab. It is fixed when that signal's tables are first created.</p>
          <div>
            <Button type="button" variant="link" size="sm" className="h-auto p-0 text-xs" onClick={() => setShowSQL((v) => !v)}>
              {showSQL ? "Hide" : "Show"} the SQL that creates the database and logins
            </Button>
          </div>
          {showSQL && <pre tabIndex={0} aria-label="Setup SQL" className="bg-muted overflow-auto rounded-md p-2 text-xs leading-5">{setupSQL(form.store)}</pre>}
        </TabsContent>
        <TabsContent value="traces" className={row}>
          <div className="flex items-center gap-2">
            <Switch id={id("tr")} checked={form.traces.on} disabled={off} onCheckedChange={(on) => setForm({ ...form, traces: { ...form.traces, on } })} />
            <Label htmlFor={id("tr")} className="font-normal">Traces</Label>
          </div>
          <Share id={id("trp")} label="of requests traced" value={form.traces.percent} disabled={off || !form.traces.on}
            onChange={(percent) => setForm({ ...form, traces: { ...form.traces, percent } })} />
          <Keep id={id("trk")} value={form.traces.retentionDays} disabled={off || !form.traces.on}
            onChange={(retentionDays) => setForm({ ...form, traces: { ...form.traces, retentionDays } })} />
        </TabsContent>
        <TabsContent value="logs" className={row}>
          <div className="flex items-center gap-2">
            <Switch id={id("lg")} checked={form.logs.on} disabled={off} onCheckedChange={(on) => setForm({ ...form, logs: { ...form.logs, on } })} />
            <Label htmlFor={id("lg")} className="font-normal">Logs</Label>
          </div>
          <div className="flex flex-wrap items-center gap-4">
            <Select value={form.logs.minLevel || "all"} disabled={off || !form.logs.on}
              onValueChange={(v) => setForm({ ...form, logs: { ...form.logs, minLevel: (v === "all" ? "" : v) as ClusterTelemetry["logs"]["minLevel"] } })}>
              <SelectTrigger aria-label="Lowest log level kept" className="w-48"><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectGroup>
                  <SelectItem value="all">Keep every level</SelectItem>
                  <SelectItem value="debug">Debug and above</SelectItem>
                  <SelectItem value="info">Info and above</SelectItem>
                  <SelectItem value="warn">Warnings and errors</SelectItem>
                  <SelectItem value="error">Errors only</SelectItem>
                </SelectGroup>
              </SelectContent>
            </Select>
            <Keep id={id("lgk")} value={form.logs.retentionDays} disabled={off || !form.logs.on}
              onChange={(retentionDays) => setForm({ ...form, logs: { ...form.logs, retentionDays } })} />
          </div>
          <Label htmlFor={id("lgx")} className="font-normal">Drop lines matching</Label>
          <Textarea id={id("lgx")} rows={3} spellCheck={false} className="font-mono text-xs" disabled={off || !form.logs.on}
            placeholder={"GET /healthz\n^\\s*$"} value={excludeText}
            onChange={(e) => {
              setExcludeText(e.target.value)
              setForm({ ...form, logs: { ...form.logs, exclude: e.target.value.split("\n").map((l) => l.trim()).filter(Boolean) } })
            }} />
          <p className="text-muted-foreground text-xs">
            Every line is kept unless it's under the lowest level or matches one of the regular expressions above, one a line, such as noisy health checks.
            Applied on the node, before anything is sent. Lines whose level can't be told are always kept.
            Matching lines are dropped for every destination too; the lowest level applies to ClickHouse only, as each destination sets its own.
          </p>
        </TabsContent>
        <TabsContent value="metrics" className={row}>
          <div className="flex items-center gap-2">
            <Switch id={id("mt")} checked={form.metrics.on} disabled={off} onCheckedChange={(on) => setForm({ ...form, metrics: { ...form.metrics, on } })} />
            <Label htmlFor={id("mt")} className="font-normal">Metrics</Label>
          </div>
          <Keep id={id("mtk")} value={form.metrics.retentionDays} disabled={off || !form.metrics.on}
            onChange={(retentionDays) => setForm({ ...form, metrics: { ...form.metrics, retentionDays } })} />
          <p className="text-muted-foreground text-xs">Metrics count every request, so they aren't sampled. They're sent every minute, with each route counted separately. Alerts are worked out from them.</p>
        </TabsContent>
        <TabsContent value="destinations" className={row}>
          <DestinationsEditor idPrefix={id("dest")} telemetry={form} destinations={dests} disabled={!manage} onChange={setDests} />
        </TabsContent>
      </Tabs>
      {manage && (
        <div className="flex flex-wrap items-center gap-2">
          <Button type="submit" variant="outline" disabled={save.isPending || unchanged}>Save</Button>
          {cluster.telemetry.enabled && (
            <Button type="button" variant="outline" disabled={test.isPending || !unchanged} title={unchanged ? undefined : "Save first"} onClick={() => test.mutate()}>
              {test.isPending ? "Testing…" : "Test the store"}
            </Button>
          )}
        </div>
      )}
      {test.data && (
        <div role="status" className="grid gap-1 text-xs">
          {([["Write login", test.data.write], ["Read login", test.data.read]] as const).map(([label, r]) => (
            <p key={label} className={r.ok ? "text-success" : "text-destructive"}>{label}: {r.ok ? "connected from the cluster" : r.error}</p>
          ))}
          <p className="text-muted-foreground">
            {test.data.lastDataAt ? `Newest data was written ${ago(test.data.lastDataAt)}.` : "No data in the last day. It shows up a minute or two after the nodes start their pod."}
            {" "}This tests what the cluster holds now; settings saved a moment ago take a few seconds to reach it.
          </p>
        </div>
      )}
    </form>
  )
}

const noCluster = "00000000-0000-0000-0000-000000000000"

function BuildSettings({ cluster, all, registry, manage, canRegistry }: {
  cluster: Cluster; all: Cluster[]; registry?: Registry; manage: boolean; canRegistry: boolean
}) {
  const queryClient = useQueryClient()
  const sources = useQuery({
    queryKey: ["registry-sources"],
    queryFn: () => api.get<{ sources: RegistrySource[] }>("/registry-sources").then((r) => r.sources),
    enabled: canRegistry,
  })
  const saveRegistry = useMutation({
    mutationFn: (sourceId: string) => api.put(`/clusters/${cluster.id}/registry`, { sourceId }),
    onSuccess: () => {
      toast.success("Build registry saved")
      return queryClient.invalidateQueries({ queryKey: ["registries"] })
    },
    onError: (e) => toast.error(e.message),
  })
  const setTarget = useMutation({
    mutationFn: (buildClusterId: string) => api.patch(`/clusters/${cluster.id}`, { gatewayNamespace: cluster.gatewayNamespace, buildClusterId }),
    onSuccess: () => {
      toast.success("Build target saved")
      return queryClient.invalidateQueries({ queryKey: ["clusters"] })
    },
    onError: (e) => toast.error(e.message),
  })
  // Builds push with the registry's login, so one listed without a login can't be used.
  const pushable = (sources.data ?? []).filter((s) => !s.anonymous)
  const regId = `reg-${cluster.id}`
  return (
    <div className="grid max-w-sm gap-3">
      <div className="grid gap-2">
        <Label htmlFor={`build-${cluster.id}`}>Run builds on</Label>
        <Combobox id={`build-${cluster.id}`} value={cluster.buildClusterId ?? noCluster} disabled={!manage} onValueChange={(v) => setTarget.mutate(v)}
          className="w-full" searchPlaceholder="Search clusters" emptyText="No cluster matches."
          options={[{ value: noCluster, label: "This cluster" }, ...all.filter((c) => c.id !== cluster.id).map((c) => ({ value: c.id, label: c.name }))]} />
      </div>
      <div className="grid gap-2">
        <Label htmlFor={regId}>Push images to</Label>
        {!canRegistry ? (
          <p id={regId} className="text-sm">{registry ? (registry.sourceName ?? registry.host) : <span className="text-muted-foreground">No registry yet</span>}</p>
        ) : sources.isPending ? (
          <Skeleton className="h-8 w-full" />
        ) : sources.isError ? (
          <ErrorNotice error={sources.error} />
        ) : pushable.length === 0 ? (
          <p id={regId} className="text-muted-foreground text-sm">
            No image registry with a login yet. <Link to="/registries" className="text-foreground underline underline-offset-4">Add one in Image registries</Link>, then choose it here.
          </p>
        ) : (
          <Combobox id={regId} value={registry?.sourceId ?? ""} disabled={saveRegistry.isPending} onValueChange={(v) => v && v !== registry?.sourceId && saveRegistry.mutate(v)}
            className="w-full" placeholder="Choose an image registry" searchPlaceholder="Search registries" emptyText="No registry matches."
            options={pushable.map((s) => ({ value: s.id, label: `${s.name} (${s.address})` }))} />
        )}
        {registry && !registry.sourceId && (
          <p className="text-warning text-xs">
            Builds push to {registry.host} with a login saved here before image registries existed. Choose an image registry to replace it.
          </p>
        )}
        <p className="text-muted-foreground text-xs">
          {registry ? <>Images are pushed as <span className="font-mono">{registry.host}/project/app</span>. </> : null}
          Its login must be allowed to push, not only pull. Logins are managed in <Link to="/registries" className="underline underline-offset-4">Image registries</Link>.
        </p>
      </div>
    </div>
  )
}

function agentState(c: Cluster) {
  if (c.connected) return <Badge variant="secondary" className="gap-1.5"><span className="size-2 rounded-full bg-success" /> Connected</Badge>
  if (c.enrolled) return <Badge variant="destructive">Unreachable</Badge>
  return <Badge variant="outline">Waiting for agent</Badge>
}

const pct = (part: number, whole: number) => (whole > 0 ? Math.round((part / whole) * 100) : 0)
const cores = (milli: number) => `${(milli / 1000).toFixed(milli < 10000 ? 1 : 0)}`
const gib = (bytes: number) => `${(bytes / 2 ** 30).toFixed(bytes < 10 * 2 ** 30 ? 1 : 0)} GiB`

// Above 85% a cluster can't fit much more; above 70% it's worth watching.
type Level = "ok" | "warn" | "bad"
const level = (p: number): Level => (p >= 85 ? "bad" : p >= 70 ? "warn" : "ok")
const levelText: Record<Level, string> = { ok: "text-success", warn: "text-warning", bad: "text-destructive" }
const levelBar: Record<Level, string> = { ok: "bg-success", warn: "bg-warning", bad: "bg-destructive" }

function Meter({ label, value, whole, detail }: { label: string; value: number | null; whole: number; detail: (v: number) => string }) {
  if (value == null) {
    return (
      <div className="grid gap-1">
        <div className="flex justify-between gap-2 text-xs"><span className="text-muted-foreground">{label}</span><span className="text-muted-foreground">Needs metrics-server</span></div>
        <div className="bg-muted h-1.5 rounded-full" />
      </div>
    )
  }
  const p = pct(value, whole)
  const l = level(p)
  return (
    <div className="grid gap-1" title={detail(value)}>
      <div className="flex justify-between text-xs">
        <span className="text-muted-foreground" aria-hidden="true">{label}</span>
        <span className={cn("font-medium tabular-nums", levelText[l])} aria-hidden="true">{p}%</span>
      </div>
      <div role="meter" aria-label={label} aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.min(p, 100)} aria-valuetext={`${p}%, ${detail(value)}`}
        className="bg-muted h-1.5 overflow-hidden rounded-full">
        <div className={cn("h-full rounded-full", levelBar[l])} style={{ width: `${Math.min(p, 100)}%` }} />
      </div>
    </div>
  )
}

const healthText: Record<Level, string> = { ok: "Healthy", warn: "Getting full", bad: "Nearly full or nodes down" }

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
      {all.slice(0, 2).map((d) => <Badge key={d.id} variant="secondary" className="max-w-[12rem] truncate" title={d.domain}>{d.domain}</Badge>)}
      {rest.length > 0 && (
        <Popover>
          <PopoverTrigger asChild>
            <button type="button" aria-label={`${rest.length} more ${rest.length === 1 ? "domain" : "domains"}`} className="focus-visible:ring-ring/50 rounded-full outline-none focus-visible:ring-3">
              <Badge variant="outline">+{rest.length}</Badge>
            </button>
          </PopoverTrigger>
          <PopoverContent className="w-auto text-sm">{rest.map((d) => <div key={d.id}>{d.domain}</div>)}</PopoverContent>
        </Popover>
      )}
    </div>
  )
}

// Capacity is a cluster's nodes, pods and how full it is, for the card and the details page.
function Capacity({ c }: { c: Cluster }) {
  const u = c.usage
  return (
    <>
      {u ? (
        <>
          <div className="flex gap-4 text-sm">
            <span><span className="font-medium tabular-nums">{u.nodes}</span> <span className="text-muted-foreground">nodes</span>
              {u.readyNodes < u.nodes && <span className="text-destructive"> ({u.nodes - u.readyNodes} not ready)</span>}</span>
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
    </>
  )
}

function ClusterCard({ c, manage, onUpgrade }: { c: Cluster; manage: boolean; onUpgrade: () => void }) {
  const h = health(c)
  return (
    <Card className="gap-4">
      <CardHeader>
        <CardTitle {...h2} className="flex min-w-0 items-center gap-2">
          {h && <span className={cn("size-2 shrink-0 rounded-full", levelBar[h])} title={healthText[h]}><span className="sr-only">{healthText[h]}: </span></span>}
          <Link to={`/clusters/${c.id}`} className="truncate hover:underline">{c.name}</Link>
          <PlacementBadges c={c} />
        </CardTitle>
        <CardDescription className="flex flex-col gap-1.5 text-xs">
          <div className="flex flex-wrap items-center gap-2">
            {agentState(c)}
            {c.telemetry.enabled && <Badge variant="secondary">Observed</Badge>}
          </div>
          {(c.kubernetesVersion || c.agentVersion) && (
            <div className="flex flex-wrap items-center gap-x-2">
              {c.kubernetesVersion && <span>Kubernetes {c.kubernetesVersion}</span>}
              {c.agentVersion && <span>agent {c.agentVersion}</span>}
            </div>
          )}
          {c.outdated && (
            <div>
              {manage
                ? <button type="button" onClick={onUpgrade} aria-label={`Update agent on ${c.name}`} className="focus-visible:ring-ring/50 rounded-full outline-none focus-visible:ring-3"><Badge className="bg-warning text-warning-foreground hover:bg-warning/80">Update available</Badge></button>
                : <Badge className="bg-warning text-warning-foreground">Update available</Badge>}
            </div>
          )}
        </CardDescription>
        <CardAction>
          <Button variant="ghost" size="icon" aria-label={`${manage ? "Settings of" : "View"} ${c.name}`} asChild>
            <Link to={`/clusters/${c.id}`}><Settings2 aria-hidden="true" /></Link>
          </Button>
        </CardAction>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        <DomainChips domains={c.domains} />
        <Capacity c={c} />
      </CardContent>
    </Card>
  )
}

// Readiness lists what a cluster needs before apps can run and be reached on it. Each
// line says its state in words, so none depends on color.
function Readiness({ c }: { c: Cluster }) {
  const off = !c.connected
  const items: { label: string; ok: boolean | null; note: string }[] = [
    { label: "Agent connected", ok: c.connected, note: c.connected ? "Connected now" : c.enrolled ? "Unreachable. Check that the agent's pod is running." : "Waiting for the install command to be applied." },
    { label: "Gateway API", ok: off ? null : c.hasGatewayApi, note: off ? "Unknown while the agent is offline" : c.hasGatewayApi ? "Installed" : "Missing. Apps can't get public addresses." },
    { label: "cert-manager", ok: off ? null : c.hasCertManager, note: off ? "Unknown while the agent is offline" : c.hasCertManager ? "Installed" : "Missing. Public addresses get no certificates." },
    { label: "metrics-server", ok: off || !c.usage ? null : c.usage.cpuUsed != null, note: off || !c.usage ? "Unknown until the agent reports" : c.usage.cpuUsed != null ? "Installed" : "Not found. Live CPU and memory use isn't shown." },
    { label: "Agent up to date", ok: c.agentVersion ? !c.outdated : null, note: c.agentVersion ? (c.outdated ? "An update is available" : `Version ${c.agentVersion}`) : "Unknown" },
  ]
  const telemetry = telemetryReadiness(c)
  items.push({ label: "Telemetry pod", ok: telemetry.ok, note: telemetry.note })
  return (
    <ul className="grid gap-2 text-sm">
      {items.map(({ label, ok, note }) => {
        const Icon = ok === null ? Minus : ok ? Check : X
        return (
          <li key={label} className="flex items-start gap-2">
            <Icon aria-hidden="true" className={cn("mt-0.5 size-4 shrink-0", ok === null ? "text-muted-foreground" : ok ? "text-success" : "text-destructive")} />
            <span className="grid min-w-0 gap-1">
              <span><span className="font-medium">{label}</span><span className="text-muted-foreground"> · {note}</span></span>
              {label === "Telemetry pod" && telemetry.pods.map((pod) => (
                <span key={pod.name} className="text-xs break-words">
                  <span className="font-mono">{pod.name}</span><span className="text-muted-foreground"> on {pod.node || "no node yet"} · {pod.restarts} {pod.restarts === 1 ? "restart" : "restarts"}</span>
                  {(pod.reason || pod.message) && <span className="text-destructive"> · {[pod.reason, pod.message].filter(Boolean).join(": ")}</span>}
                </span>
              ))}
            </span>
          </li>
        )
      })}
    </ul>
  )
}

function Section({ title, description, children, className }: { title: string; description?: string; children: ReactNode; className?: string }) {
  return (
    <Card className={className}>
      <CardHeader>
        <CardTitle {...h2}>{title}</CardTitle>
        {description && <CardDescription>{description}</CardDescription>}
      </CardHeader>
      <CardContent>{children}</CardContent>
    </Card>
  )
}

const tabs = [["overview", "Overview"], ["placement", "Placement"], ["connection", "Connection"], ["domains", "Domains"], ["builds", "Builds"], ["observability", "Observability"]] as const

// ClusterPage is one cluster's settings, a tab per concern. Each section saves by itself.
export function ClusterPage({ me }: { me: Me }) {
  const { clusterId = "" } = useParams()
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const location = useLocation()
  const manage = can(me, "cluster:manage")
  // Registering a cluster lands here with its install command, which exists only then.
  const [manifest, setManifest] = useState<string | null>(() => (location.state as { manifest?: string } | null)?.manifest ?? null)
  const list = useQuery({
    queryKey: ["clusters"],
    queryFn: () => api.get<ClusterList>("/clusters"),
    refetchInterval: 5000,
  })
  const registries = useQuery({
    queryKey: ["registries"],
    queryFn: () => api.get<{ registries: Registry[] }>("/registries").then((r) => r.registries),
    enabled: can(me, "registry:manage"),
  })
  const refresh = () => queryClient.invalidateQueries({ queryKey: ["clusters"] })
  // The tab lives in the URL, so a link or a refresh opens the same one.
  const [params, setParams] = useSearchParams()
  const tab = tabs.some(([v]) => v === params.get("tab")) ? params.get("tab")! : "overview"
  const setTab = (v: string) => setParams((p) => { if (v === "overview") p.delete("tab"); else p.set("tab", v); return p }, { replace: true })
  const c = list.data?.clusters.find((x) => x.id === clusterId)
  const back = (
    <Button variant="ghost" size="sm" className="-mt-4 w-fit" asChild>
      <Link to="/clusters"><ArrowLeft /> Clusters</Link>
    </Button>
  )
  if (!c) {
    return (
      <Page title="Cluster">
        {back}
        {list.isPending ? <Skeleton className="h-64" role="status" aria-busy="true" aria-label="Loading cluster" />
          : list.isError ? <ErrorNotice error={list.error} onRetry={() => list.refetch()} />
          : <EmptyState title="No such cluster" body="It may have been deleted." />}
      </Page>
    )
  }
  const actions = manage && c.outdated ? (
    <div className="flex flex-wrap gap-2">
      <Button variant="outline" onClick={() => api.get<{ manifest: string }>(`/clusters/${c.id}/upgrade`).then((r) => setManifest(r.manifest), (e) => toast.error(e.message))}>
        Update agent
      </Button>
    </div>
  ) : undefined
  return (
    <Page title={c.name} description={c.kubernetesVersion ? `Kubernetes ${c.kubernetesVersion}${c.agentVersion ? `, agent ${c.agentVersion}` : ""}` : `Gateway class ${c.gatewayClass}`} action={actions}>
      {back}
      <div className="flex flex-wrap items-center gap-2">
        {agentState(c)}
        <PlacementBadges c={c} />
        {c.telemetry.enabled && <Badge variant="secondary">Observed</Badge>}
        {c.outdated && <Badge className="bg-warning text-warning-foreground">Update available</Badge>}
      </div>
      {!c.enrolled && (
        <Alert>
          <AlertDescription>
            The agent hasn't connected yet. Install it on the cluster with the command you were given; Re-enroll gives a new one.
          </AlertDescription>
        </Alert>
      )}
      {c.connected && (!c.hasGatewayApi || !c.hasCertManager) && (
        <Alert variant="destructive">
          <AlertDescription>
            This cluster needs {[!c.hasGatewayApi && "the Gateway API", !c.hasCertManager && "cert-manager"].filter(Boolean).join(" and ")} before apps can have public addresses.
          </AlertDescription>
        </Alert>
      )}
      <Tabs value={tab} onValueChange={setTab}>
        {/* The active tab's underline sits just below the list, so the scroller needs room under it or it grows a vertical bar. */}
        <div className="overflow-x-auto pb-1.5">
          <TabsList variant="line" className="w-full min-w-max justify-start gap-4 border-b sm:gap-6">
            {tabs.map(([value, label]) => <TabsTrigger key={value} value={value} className="flex-none px-0">{label}</TabsTrigger>)}
          </TabsList>
        </div>
        <TabsContent value="overview" className="mt-4 grid max-w-2xl gap-4">
          <Section title="Capacity" description="Nodes and pods across the whole cluster, not only aduana's apps.">
            <div className="flex flex-col gap-4"><Capacity c={c} /></div>
          </Section>
          <Section title="Readiness" description="What the cluster needs before apps can run and be reached on it.">
            <Readiness c={c} />
          </Section>
        </TabsContent>
        <TabsContent value="placement" className="mt-4 grid max-w-2xl gap-4">
          <Section title="Placement" description="Which environments and projects this cluster runs. New environments can only be created where they fit.">
            <PlacementSetting key={`${c.id}-${c.allEnvironments}-${c.environments.join()}-${c.allProjects}-${c.projectIds.join()}`} cluster={c} manage={manage}
              projects={list.data?.projects ?? []} environmentNames={list.data?.environmentNames ?? []} />
          </Section>
        </TabsContent>
        <TabsContent value="connection" className="mt-4 grid max-w-2xl gap-4">
          <Section title="Agent" description="The agent runs in the cluster and connects out to aduana. aduana never calls the cluster.">
            <dl className="grid grid-cols-[auto_1fr] gap-x-6 gap-y-2 text-sm">
              <dt className="text-muted-foreground">Agent</dt><dd>{c.agentVersion || "—"}{c.outdated && <span className="text-warning"> (update available)</span>}</dd>
              <dt className="text-muted-foreground">Kubernetes</dt><dd>{c.kubernetesVersion || "—"}</dd>
              <dt className="text-muted-foreground">Gateway API</dt><dd>{c.connected ? (c.hasGatewayApi ? "Installed" : "Missing") : "—"}</dd>
              <dt className="text-muted-foreground">cert-manager</dt><dd>{c.connected ? (c.hasCertManager ? "Installed" : "Missing") : "—"}</dd>
            </dl>
          </Section>
          {manage && (
            <Section title="Danger zone" description="Re-enrolling replaces the agent's credentials. Deleting removes the cluster from aduana." className="ring-destructive/30">
              <div className="flex flex-wrap gap-2">
                <ConfirmDialog

                  trigger={<Button variant="outline"><RefreshCw /> Re-enroll</Button>}

                  title={`Re-enroll ${c.name}?`}

                  description="This disconnects the current agent straight away and creates a new install file. Running apps aren't affected."

                  confirmLabel="Re-enroll"

                  onConfirm={() => api.post<{ installManifest: string }>(`/clusters/${c.id}/reenroll`).then((r) => { setManifest(r.installManifest); return refresh() })}

                />

                <ConfirmDialog

                  trigger={<Button variant="outline" className="text-destructive"><Trash2 /> Delete</Button>}

                  title={`Delete ${c.name}?`}

                  description="aduana forgets this cluster. Nothing on the cluster is removed."

                  confirmLabel="Delete cluster"

                  onConfirm={() => api.delete(`/clusters/${c.id}`).then(async () => { await refresh(); navigate("/clusters") })}

                />

              </div>
            </Section>
          )}
        </TabsContent>
        <TabsContent value="domains" className="mt-4 max-w-2xl">
          <Section title="Domains" description="The base domains apps on this cluster get addresses under, and the gateway that serves them.">
            <div className="grid gap-6">
              <Domains cluster={c} manage={manage} />
              <div className="grid gap-3 border-t pt-4">
                <h3 className="text-sm font-medium">Gateway</h3>
                <GatewaySetting key={c.id} cluster={c} manage={manage} />
              </div>
            </div>
          </Section>
        </TabsContent>
        <TabsContent value="builds" className="mt-4 max-w-2xl">
          <Section title="Builds" description="Where repo apps are built and where their images are kept.">
            <BuildSettings key={`${c.id}-${registries.isSuccess}`} cluster={c} all={list.data?.clusters ?? []} manage={manage} canRegistry={can(me, "registry:manage")}
              registry={registries.data?.find((r) => r.clusterId === c.id)} />
          </Section>
        </TabsContent>
        <TabsContent value="observability" className="mt-4 max-w-2xl">
          <Section title="Observability" description="Logs, request metrics and traces of this cluster's apps, with nothing added to them.">
            <ObservabilitySetting key={c.id} cluster={c} manage={manage} minAgent={list.data?.telemetryAgent ?? ""} />
          </Section>
        </TabsContent>
      </Tabs>
      <InstallDialog manifest={manifest} onClose={() => setManifest(null)} />
    </Page>
  )
}

export function ClustersPage({ me }: { me: Me }) {
  const manage = can(me, "cluster:manage")
  const [manifest, setManifest] = useState<string | null>(null)
  const list = useQuery({
    queryKey: ["clusters"],
    queryFn: () => api.get<ClusterList>("/clusters"),
    refetchInterval: 5000,
  })
  const clusters = { ...list, data: list.data?.clusters }
  const upgrade = (id: string) => api.get<{ manifest: string }>(`/clusters/${id}/upgrade`).then((r) => setManifest(r.manifest))
  const register = manage ? <Button asChild><Link to="/clusters/new"><Plus /> Register cluster</Link></Button> : undefined
  return (
    <Page title="Clusters" description="Existing clusters that apps can run on." action={register}>
      {manage && <PausedBaseUpdates />}
      {clusters.isPending && <Skeleton className="h-40" role="status" aria-busy="true" aria-label="Loading clusters" />}
      {clusters.isError && <ErrorNotice error={clusters.error} onRetry={() => list.refetch()} />}
      {clusters.data?.length === 0 && (
        <EmptyState title="No clusters yet" body="Register an existing cluster, then install the agent with one command." action={register} />
      )}
      <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-3">
        {clusters.data?.map((c) => (
          <ClusterCard key={c.id} c={c} manage={manage} onUpgrade={() => upgrade(c.id)} />
        ))}
      </div>
      <InstallDialog manifest={manifest} onClose={() => setManifest(null)} />
    </Page>
  )
}
