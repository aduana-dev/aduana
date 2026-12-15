import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Ban, Boxes, HardDrive, Pencil, Plus, Search, Tag, Trash2, TriangleAlert } from "lucide-react"
import { cn } from "cn"
import { useState, type FormEvent, type ReactNode } from "react"
import { Link, useSearchParams } from "react-router-dom"

import { CopyButton } from "@/components/copy-button"
import { Facts } from "@/components/facts"
import { ConfirmDialog } from "@/components/name-dialog"
import { EmptyState, ErrorNotice, h2, Page } from "@/components/page"
import { count, Figure, Ranked, tally } from "@/components/ranked"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardAction, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue, SelectGroup } from "@/components/ui/select"
import { Combobox } from "@/components/ui/combobox"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { api, type ImageUse, type RegistryAnalytics, type RegistrySource } from "@/lib/api"
import { tech } from "@/lib/utils"

// What each registry type expects. Only ECR behaves differently: it takes an AWS access
// key, and aduana gets short-lived tokens itself. The rest sign in with a username and a
// password or token, so the type only sets defaults and hints.
interface Provider {
  label: string
  address: string // Default address; empty when each company has its own
  addressHint: string
  user: string
  secret: string
  hint: string
}

const registryProviders: Record<string, Provider> = {
  dockerhub: { label: "Docker Hub", address: "docker.io", addressHint: "docker.io, or docker.io/your-org for one organization", user: "Username", secret: "Access token", hint: "Create a read-only access token in Docker Hub's account settings." },
  ghcr: { label: "GitHub Container Registry", address: "ghcr.io", addressHint: "ghcr.io, or ghcr.io/your-org for one organization", user: "Username", secret: "Personal access token", hint: "A token with the read:packages scope, ideally from a machine user." },
  ecr: { label: "Amazon ECR", address: "", addressHint: "123456789012.dkr.ecr.eu-west-1.amazonaws.com", user: "Access key ID", secret: "Secret access key", hint: "An IAM user's access key with ecr:GetAuthorizationToken and read access to the repositories. aduana gets fresh registry tokens itself, and renews pull secrets every 6 hours." },
  gcr: { label: "Google Container Registry", address: "gcr.io", addressHint: "gcr.io, or gcr.io/your-project for one project", user: "Username", secret: "Service account key (JSON)", hint: "Use _json_key as the username and paste the whole key file as the secret." },
  gar: { label: "Google Artifact Registry", address: "", addressHint: "europe-docker.pkg.dev/your-project", user: "Username", secret: "Service account key (JSON)", hint: "Use _json_key as the username and paste the whole key file as the secret." },
  mcr: { label: "Microsoft Artifact Registry", address: "mcr.microsoft.com", addressHint: "mcr.microsoft.com", user: "Username", secret: "Password or token", hint: "Microsoft's public images need no sign-in." },
  acr: { label: "Azure Container Registry", address: "", addressHint: "yourregistry.azurecr.io", user: "Service principal ID", secret: "Service principal password", hint: "A service principal or token with the AcrPull role." },
  gitlab: { label: "GitLab Container Registry", address: "registry.gitlab.com", addressHint: "registry.gitlab.com/your-group, or your own GitLab's registry host", user: "Username", secret: "Deploy token", hint: "A deploy token with read_registry." },
  quay: { label: "Quay", address: "quay.io", addressHint: "quay.io/your-org", user: "Robot account", secret: "Robot token", hint: "A robot account with read access." },
  nexus: { label: "Sonatype Nexus", address: "", addressHint: "nexus.example.com:8443, the host and port of the Docker connector", user: "Username", secret: "Password", hint: "A Nexus user with read access to the Docker repository." },
  harbor: { label: "Harbor", address: "", addressHint: "harbor.example.com/your-project", user: "Robot account", secret: "Robot secret", hint: "A robot account with pull permission, such as robot$ci." },
  artifactory: { label: "JFrog Artifactory", address: "", addressHint: "yourcompany.jfrog.io", user: "Username", secret: "Identity token", hint: "A user or access token with read permission." },
  generic: { label: "Other registry", address: "", addressHint: "registry.example.com", user: "Username", secret: "Password or token", hint: "Any registry that accepts a username and password." },
}

function refreshRegistries(queryClient: ReturnType<typeof useQueryClient>) {
  return Promise.all([
    queryClient.invalidateQueries({ queryKey: ["registry-sources"] }),
    queryClient.invalidateQueries({ queryKey: ["registry-analytics"] }),
    queryClient.invalidateQueries({ queryKey: ["registry-match"] }),
    queryClient.invalidateQueries({ queryKey: ["registries"] }), // Clusters' build registries show their address
  ])
}

const blank = { name: "", provider: "dockerhub", address: "docker.io", username: "", secret: "", insecure: false, anonymous: false }

// One dialog for adding and editing. Editing never shows the saved secret; leaving the
// field empty keeps it.
function SourceDialog({ existing, trigger }: { existing?: RegistrySource; trigger: ReactNode }) {
  const queryClient = useQueryClient()
  const [open, setOpen] = useState(false)
  const initial = () => (existing ? { ...blank, ...existing, secret: "" } : blank)
  const [form, setForm] = useState(initial)
  const [testImage, setTestImage] = useState("")
  const p = registryProviders[form.provider] ?? registryProviders.generic
  const hasSecret = !!existing && !existing.anonymous // An edit may keep the saved secret
  const testBlocked = !form.address ? "Enter the registry address to test." : !form.anonymous && !form.username ? `Enter the ${p.user.toLowerCase()} to test.` : ""
  const body = () => ({
    name: form.name, provider: form.provider, address: form.address, insecure: form.insecure, anonymous: form.anonymous,
    username: form.anonymous ? "" : form.username, secret: form.anonymous ? "" : form.secret,
  })
  const test = useMutation({
    mutationFn: () => api.post<{ ok: boolean; message: string }>("/registry-sources/test", {
      ...body(), name: form.name || "test", image: testImage, ...(existing ? { sourceId: existing.id } : {}),
    }),
  })
  const save = useMutation({
    mutationFn: () => existing ? api.put(`/registry-sources/${existing.id}`, body()) : api.post("/registry-sources", body()),
    onSuccess: () => {
      setOpen(false)
      return refreshRegistries(queryClient)
    },
  })
  // Picking a type fills in its usual address, unless someone already typed their own.
  const pickProvider = (provider: string) => {
    const keep = form.address && form.address !== p.address
    setForm({ ...form, provider, address: keep ? form.address : registryProviders[provider].address, anonymous: provider === "ecr" ? false : form.anonymous })
    test.reset()
  }
  function submit(e: FormEvent) {
    e.preventDefault()
    save.mutate()
  }
  return (
    <Dialog open={open} onOpenChange={(v) => { setOpen(v); save.reset(); if (v) { setForm(initial()); setTestImage(""); test.reset() } }}>
      <DialogTrigger asChild>{trigger}</DialogTrigger>
      <DialogContent className="max-h-[90svh] overflow-y-auto">
        <form onSubmit={submit} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>{existing ? `Edit ${existing.name}` : "Add a registry"}</DialogTitle>
            <DialogDescription>
              Apps may run images under this address. With a sign-in, they also pull its private images, without developers entering credentials.
            </DialogDescription>
          </DialogHeader>
          {save.error && <Alert variant="destructive"><AlertDescription>{save.error.message}</AlertDescription></Alert>}
          <div className="grid gap-2">
            <Label htmlFor="reg-name">Name</Label>
            <Input id="reg-name" required placeholder="Nexus production" value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} />
          </div>
          <div className="grid gap-2">
            <Label htmlFor="reg-type">Type</Label>
            <Select value={form.provider} onValueChange={pickProvider}>
              <SelectTrigger id="reg-type"><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectGroup>
                  {Object.entries(registryProviders).map(([k, v]) => <SelectItem key={k} value={k}>{v.label}</SelectItem>)}
                </SelectGroup>
              </SelectContent>
            </Select>
          </div>
          <div className="grid gap-2">
            <Label htmlFor="reg-address">Registry address</Label>
            <Input id="reg-address" required {...tech} className="font-mono text-xs" placeholder={p.address || "registry.example.com"} value={form.address}
              onChange={(e) => setForm({ ...form, address: e.target.value })} />
            <p className="text-muted-foreground text-xs leading-relaxed">
              Images starting with this address are allowed, such as {p.addressHint}. Add a path to allow only part of the registry. When two registries match, the longer address wins.
            </p>
          </div>
          {form.provider !== "ecr" && (
            <div className="flex items-start gap-3 rounded-lg border p-3">
              <Switch id="reg-sign-in" className="mt-0.5" checked={!form.anonymous} onCheckedChange={(on) => { setForm({ ...form, anonymous: !on }); test.reset() }} />
              <Label htmlFor="reg-sign-in" className="grid gap-1 font-normal">
                <span>Sign in to this registry</span>
                <span className="text-muted-foreground text-xs">
                  {form.anonymous
                    ? "Off: only its public images can be pulled. No credentials are stored."
                    : "Needed for private images. Turn it off to allow only the registry's public images."}
                </span>
              </Label>
            </div>
          )}
          {!form.anonymous && (
            <>
              <div className="grid gap-2">
                <Label htmlFor="reg-user">{p.user}</Label>
                <Input id="reg-user" required {...tech} value={form.username} onChange={(e) => setForm({ ...form, username: e.target.value })} />
              </div>
              <div className="grid gap-2">
                <Label htmlFor="reg-secret">{p.secret}</Label>
                <Input id="reg-secret" type="password" {...tech} autoComplete="new-password" required={!hasSecret} value={form.secret}
                  placeholder={hasSecret ? "Leave empty to keep the saved one" : undefined}
                  onChange={(e) => setForm({ ...form, secret: e.target.value })} />
                <p className="text-muted-foreground text-xs leading-relaxed">{p.hint} It's stored encrypted and never shown again.</p>
              </div>
            </>
          )}
          {form.provider !== "ecr" && (
            <div className="flex items-start gap-3 rounded-lg border p-3">
              <Switch id="reg-insecure" className="mt-0.5" checked={form.insecure} onCheckedChange={(insecure) => setForm({ ...form, insecure })} />
              <Label htmlFor="reg-insecure" className="grid gap-1 font-normal">
                <span>Plain HTTP or untrusted certificate</span>
                <span className="text-muted-foreground text-xs">
                  Lets aduana list tags from this registry. The cluster's nodes must also be set up to trust it, or they can't pull.
                </span>
              </Label>
            </div>
          )}
          <div className="grid gap-2 rounded-lg border p-3">
            <Label htmlFor="reg-test-image">Test these settings</Label>
            <div className="flex gap-2">
              <Input id="reg-test-image" aria-label="Image to test" {...tech} className="font-mono text-xs" aria-describedby={testBlocked ? "reg-test-why" : undefined} placeholder="Optional image to check it can be read"
                value={testImage} onChange={(e) => setTestImage(e.target.value)} />
              <Button type="button" variant="outline" disabled={test.isPending || !!testBlocked} onClick={() => test.mutate()}>
                {test.isPending ? "Testing…" : "Test"}
              </Button>
            </div>
            {testBlocked && <p id="reg-test-why" className="text-muted-foreground text-xs">{testBlocked}</p>}
            {test.error && <p className="text-destructive text-xs">{test.error.message}</p>}
            {test.data && (
              <p role="status" className={test.data.ok ? "text-xs text-success" : "text-destructive text-xs break-words"}>{test.data.message}</p>
            )}
          </div>
          <DialogFooter><Button type="submit" disabled={save.isPending}>{existing ? "Save" : "Add registry"}</Button></DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function RegistriesTab({ add }: { add: ReactNode }) {
  const queryClient = useQueryClient()
  const sources = useQuery({
    queryKey: ["registry-sources"],
    queryFn: () => api.get<{ sources: RegistrySource[] }>("/registry-sources").then((r) => r.sources),
  })
  return (
    <div className="grid gap-4">
      {sources.isPending && <Skeleton className="h-24" />}
      {sources.isError && <ErrorNotice error={sources.error} onRetry={() => sources.refetch()} />}
      {sources.data?.length === 0 && (
        <EmptyState title="No registries are allowed" body="Until one is added, only apps built from a repo can be deployed." action={add} />
      )}
      {sources.data?.map((s) => (
        <Card key={s.id}>
          <CardHeader>
            <CardTitle className="flex flex-wrap items-center gap-2" {...h2}>
              {s.name}
              {s.anonymous && <Badge variant="outline">Public images only</Badge>}
              {s.insecure && <Badge variant="destructive">Certificate not checked</Badge>}
            </CardTitle>
            <CardDescription>{registryProviders[s.provider]?.label ?? s.provider}</CardDescription>
            <CardAction className="flex gap-1">
              <SourceDialog existing={s} trigger={<Button variant="ghost" size="icon" aria-label={`Edit ${s.name}`}><Pencil /></Button>} />
              <ConfirmDialog
                trigger={<Button variant="ghost" size="icon" aria-label={`Delete ${s.name}`}><Trash2 /></Button>}
                title={`Delete ${s.name}?`}
                description={`Unless another registry covers them, images under ${s.address} can no longer be deployed. Apps already running them keep running, but can't be deployed or rolled back until their image moves.${s.anonymous ? "" : " New instances also lose the credentials to pull them."}`}
                confirmLabel="Delete"
                onConfirm={() => api.delete(`/registry-sources/${s.id}`).then(() => refreshRegistries(queryClient))}
              />
            </CardAction>
          </CardHeader>
          <CardContent>
            <Facts items={[
              { label: "Address", value: <code className="font-mono text-xs">{s.address}</code> },
              { label: "Sign-in", value: s.anonymous ? "None, public images only" : `As ${s.username}` },
              { label: "Images", value: <Link className="underline underline-offset-4" to={`/registries?tab=analytics&registry=${s.id}`}>See which images apps run from it</Link> },
            ]} />
          </CardContent>
        </Card>
      ))}
    </div>
  )
}

const ALL = "all"
const PAGE = 25

// formatBytes writes a size the way registries do, in decimal units.
function formatBytes(n: number) {
  if (n < 1000) return `${n} B`
  const units = ["kB", "MB", "GB", "TB"]
  let v = n, i = -1
  do { v /= 1000; i++ } while (v >= 1000 && i < units.length - 1)
  return `${v >= 100 ? Math.round(v) : v.toFixed(1)} ${units[i]}`
}

const BUILT = "built"
// registryKey groups a use under the listed registry that covers it. Images aduana built
// share one group, and each registry that isn't allowed gets its own.
const registryKey = (u: ImageUse) => (u.built ? BUILT : u.sourceId || `host:${u.registry}`)
const registryLabel = (u: ImageUse) => (u.built ? "Built by aduana" : u.sourceName || u.registry || "Unknown")
const imageName = (u: ImageUse) => (u.repository ? `${u.repository}${u.tag ? `:${u.tag}` : ""}` : u.image)
// A tag named latest, or no tag at all, can change under a running app.
const floating = (u: ImageUse) => !u.built && u.tag === "latest"
const canvasLink = (u: ImageUse) => `/projects/${u.projectId}?env=${u.environmentId}&app=${u.appId}`

const useStates: Record<ImageUse["state"], { label: string; dot: string }> = {
  running: { label: "Running", dot: "bg-success" },
  stopped: { label: "Stopped", dot: "bg-muted-foreground/50" },
  not_deployed: { label: "Not deployed", dot: "border border-muted-foreground/60" },
}

const shows: Record<string, { label: string; keep: (u: ImageUse) => boolean }> = {
  blocked: { label: "Not allowed", keep: (u) => !u.allowed },
  latest: { label: "On the latest tag", keep: floating },
  unmeasured: { label: "Size unknown", keep: (u) => u.sizeBytes === null },
}

// distinct keeps one use per image, so a size shared by many apps counts once.
function distinct(uses: ImageUse[]) {
  const seen = new Map<string, ImageUse>()
  for (const u of uses) {
    const had = seen.get(u.image)
    if (!had || (had.sizeBytes === null && u.sizeBytes !== null)) seen.set(u.image, u)
  }
  return [...seen.values()]
}

// The four cells of an image row, shared by the table and the stacked layout narrow screens get.
type ImageRow = ImageUse & { uses: ImageUse[] }

function ImageCell({ row }: { row: ImageRow }) {
  return (
    <>
      <span className="flex items-start gap-1">
        <span className="font-mono text-sm break-all" title={row.image}>{imageName(row)}</span>
        <CopyButton text={row.image} label="image reference" className="shrink-0" />
      </span>
      <div className="text-muted-foreground flex flex-wrap items-center gap-1.5 text-xs">
        {row.digest && (
          <span className="flex items-center gap-0.5">
            <span className="font-mono" title={row.digest}>{row.digest.replace("sha256:", "").slice(0, 12)}</span>
            <CopyButton text={row.digest} label="digest" />
          </span>
        )}
        {floating(row) && (
          <Badge variant="outline" className="border-warning/60">
            <TriangleAlert className="text-warning" aria-hidden="true" />Floating tag
          </Badge>
        )}
      </div>
    </>
  )
}

function RegistryCell({ row }: { row: ImageRow }) {
  return (
    <>
      {registryLabel(row)}
      <div className="text-muted-foreground flex flex-wrap items-center gap-1.5 text-xs">
        {!row.built && <span className="font-mono">{row.registry}</span>}
        {!row.allowed && <Badge variant="destructive">Not allowed</Badge>}
      </div>
    </>
  )
}

function SizeCell({ row }: { row: ImageRow }) {
  return (
    <>
      {row.sizeBytes !== null
        ? <span className="tabular-nums">{formatBytes(row.sizeBytes)}</span>
        : <span className="text-muted-foreground text-sm">{row.sizeError ? "Couldn't be read" : "Not measured yet"}</span>}
      {row.sizeBytes !== null && <div className="text-muted-foreground text-xs">{count(row.layers, "layer")}{row.platform && ` · ${row.platform}`}</div>}
      {row.sizeBytes === null && row.sizeError && <div className="text-muted-foreground line-clamp-2 text-xs break-words" title={row.sizeError}>{row.sizeError}</div>}
    </>
  )
}

function UsedByCell({ row }: { row: ImageRow }) {
  return (
    <>
      <ul className="grid gap-1">
        {row.uses.slice(0, 3).map((u) => (
          <li key={`${u.appId}${u.state}`} className="flex items-baseline gap-2">
            <span aria-hidden className={cn("size-2 shrink-0 rounded-full", useStates[u.state].dot)} />
            <span className="min-w-0">
              <Link to={canvasLink(u)} className="font-medium underline-offset-4 hover:underline">{u.appName}</Link>
              <span className="text-muted-foreground text-xs"> {u.projectName} · {u.environmentName} · {useStates[u.state].label.toLowerCase()}</span>
            </span>
          </li>
        ))}
      </ul>
      {row.uses.length > 3 && <p className="text-muted-foreground mt-1 text-xs">and {row.uses.length - 3} more</p>}
    </>
  )
}

// AnalyticsTab shows which images apps run, from where, and what they weigh. Every figure
// follows the filters, which live in the URL so a view can be shared.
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
    queryKey: ["registry-analytics"],
    queryFn: () => api.get<RegistryAnalytics>("/registry-sources/analytics"),
    refetchInterval: 60_000,
  })
  if (analytics.isPending) {
    return (
      <div className="grid gap-6" aria-busy="true">
        <span className="sr-only" role="status">Loading images…</span>
        <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4"><Skeleton className="h-24" /><Skeleton className="h-24" /><Skeleton className="h-24" /><Skeleton className="h-24" /></div>
        <Skeleton className="h-64" />
      </div>
    )
  }
  if (analytics.isError) return <ErrorNotice error={analytics.error} onRetry={() => analytics.refetch()} />
  const { registries, images } = analytics.data
  const registry = get("registry"), project = get("project"), state = get("state"), show = get("show")
  const needle = search.trim().toLowerCase()
  const matches = (u: ImageUse, skip?: string) =>
    (skip === "registry" || registry === ALL || registryKey(u) === registry)
    && (skip === "project" || project === ALL || u.projectId === project)
    && (state === ALL || u.state === state)
    && (show === ALL || (shows[show]?.keep(u) ?? true))
    && (!needle || `${u.image} ${u.registry} ${u.digest} ${registryLabel(u)} ${u.appName} ${u.projectName} ${u.environmentName} ${u.clusterName}`.toLowerCase().includes(needle))
  const shown = images.filter((u) => matches(u))
  const filtered = registry !== ALL || project !== ALL || state !== ALL || show !== ALL || !!needle
  const size = (u: ImageUse) => u.sizeBytes ?? 0

  // Each list keeps its own filter out, so the other choices stay visible beside the picked one.
  const forRegistry = images.filter((u) => matches(u, "registry"))
  const byRegistry = tally(forRegistry, registryKey, registryLabel)
  const sizeByRegistry = tally(distinct(forRegistry), registryKey, registryLabel, size).filter((r) => r.value > 0)
  if (!filtered) for (const r of registries) if (!byRegistry.some((row) => row.key === r.id)) byRegistry.push({ key: r.id, label: r.name, value: 0 })
  // A project's weight is the distinct images its own apps use.
  const forProject = images.filter((u) => matches(u, "project"))
  const sizeByProject = [...new Set(forProject.map((u) => u.projectId))].map((id) => {
    const own = forProject.filter((u) => u.projectId === id)
    return { key: id, label: own[0].projectName, value: distinct(own).reduce((n, u) => n + size(u), 0) }
  }).filter((r) => r.value > 0)
  const projects = tally(images, (u) => u.projectId, (u) => u.projectName).sort((a, b) => a.label.localeCompare(b.label))
  const registryOptions = tally(images, registryKey, registryLabel).sort((a, b) => a.label.localeCompare(b.label))
  for (const r of registries) if (!registryOptions.some((o) => o.key === r.id)) registryOptions.push({ key: r.id, label: r.name, value: 0 })

  const unique = distinct(shown)
  const measured = unique.filter((u) => u.sizeBytes !== null)
  const total = measured.reduce((n, u) => n + size(u), 0)
  const largest = measured.reduce<ImageUse | null>((top, u) => (!top || size(u) > size(top) ? u : top), null)
  const blocked = shown.filter((u) => !u.allowed)
  const onLatest = shown.filter(floating)
  const pinned = unique.filter((u) => u.image.includes("@sha256:")).length
  const rows = unique
    .map((u) => ({ ...u, uses: shown.filter((x) => x.image === u.image) }))
    .sort((a, b) => (b.sizeBytes ?? -1) - (a.sizeBytes ?? -1) || a.image.localeCompare(b.image))
  const option = (v: string, text: string) => <SelectItem key={v} value={v}>{text}</SelectItem>
  return (
    <div className="grid gap-6">
      <div className="flex flex-wrap items-center gap-2">
        <div className="relative min-w-48 flex-1">
          <Search className="text-muted-foreground absolute top-2.5 left-2.5 size-4" aria-hidden="true" />
          <Input aria-label="Search images" {...tech} className="pl-8" placeholder="Search images, registries, apps, projects" value={search} onChange={(e) => { setSearch(e.target.value); setLimit(PAGE) }} />
        </div>
        <Combobox value={registry} onValueChange={(v) => set("registry", v)} aria-label="Registry" className="w-48" searchPlaceholder="Search registries" emptyText="No registry matches."
          options={[{ value: ALL, label: "All registries" }, ...registryOptions.map((r) => ({ value: r.key, label: r.label }))]} />
        <Combobox value={project} onValueChange={(v) => set("project", v)} aria-label="Project" className="w-44" searchPlaceholder="Search projects" emptyText="No project matches."
          options={[{ value: ALL, label: "All projects" }, ...projects.map((p) => ({ value: p.key, label: p.label }))]} />
        <Select value={state} onValueChange={(v) => set("state", v)}>
          <SelectTrigger aria-label="State" className="w-36"><SelectValue /></SelectTrigger>
          <SelectContent>{option(ALL, "Any state")}{Object.entries(useStates).map(([k, v]) => option(k, v.label))}</SelectContent>
        </Select>
        <Select value={show} onValueChange={(v) => set("show", v)}>
          <SelectTrigger aria-label="Show" className="w-44"><SelectValue /></SelectTrigger>
          <SelectContent>{option(ALL, "Every image")}{Object.entries(shows).map(([k, v]) => option(k, v.label))}</SelectContent>
        </Select>
        {filtered && (
          <Button variant="ghost" size="sm" onClick={() => { setSearch(""); setParams((p) => { for (const k of ["registry", "project", "state", "show"]) p.delete(k); return p }, { replace: true }) }}>
            Clear filters
          </Button>
        )}
      </div>

      <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
        <Figure title="Images" icon={Boxes} value={unique.length}
          detail={unique.length ? `Used by ${count(new Set(shown.map((u) => u.appId)).size, "app")}, from ${count(new Set(shown.map(registryKey)).size, "registry", "registries")}` : "Nothing matches"} />
        <Figure title="Total size" icon={HardDrive} value={measured.length ? formatBytes(total) : "—"}
          detail={largest ? `Largest: ${formatBytes(size(largest))}. ${unique.length - measured.length ? `${unique.length - measured.length} not measured` : `About ${formatBytes(Math.round(total / measured.length))} each`}` : "No size is known yet"} />
        <Figure title="Not allowed" icon={Ban} value={blocked.length}
          detail={blocked.length ? `${count(blocked.length, "use")} of a registry that isn't listed. They can't be deployed` : "Every image is from an allowed registry"} />
        <Figure title="On the latest tag" icon={Tag} value={onLatest.length}
          detail={onLatest.length ? "Can change without a deploy" : pinned ? `None. ${count(pinned, "image")} pinned by digest` : "No image uses latest"} />
      </div>

      <div className="grid gap-4 lg:grid-cols-3">
        <Ranked title="By registry" description="Apps using images from each one" unit="app" rows={byRegistry}
          picked={registry} onPick={(k) => toggle("registry", k)} empty="No registries yet." />
        <Ranked title="Size by registry" description="What its images weigh, each counted once" unit="byte" format={formatBytes} rows={sizeByRegistry}
          picked={registry} onPick={(k) => toggle("registry", k)} empty="No size is known yet." />
        <Ranked title="Size by project" description="The images each project's apps use" unit="byte" format={formatBytes} rows={sizeByProject}
          picked={project} onPick={(k) => toggle("project", k)} empty="No size is known yet." />
      </div>

      <Card>
        <CardHeader>
          <CardTitle {...h2}>Images</CardTitle>
          <CardDescription>
            {count(rows.length, "image")}{filtered ? " matching the filters" : ""}, largest first. Sizes are compressed, as a node downloads them, and are read from the registry in the background.
          </CardDescription>
        </CardHeader>
        <CardContent>
          <p className="sr-only" role="status">{filtered ? `${count(rows.length, "image")} match the filters` : `${count(rows.length, "image")}`}</p>
          {rows.length === 0 && <p className="text-muted-foreground text-sm">{images.length ? "No image matches these filters." : "No app runs an image yet."}</p>}
          {rows.length > 0 && (
            <>
              <div className="hidden md:block">
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>Image</TableHead>
                      <TableHead>Registry</TableHead>
                      <TableHead className="text-right">Size</TableHead>
                      <TableHead>Used by</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {rows.slice(0, limit).map((row) => (
                      <TableRow key={row.image}>
                        <TableCell className="max-w-72 whitespace-normal"><ImageCell row={row} /></TableCell>
                        <TableCell className="whitespace-normal"><RegistryCell row={row} /></TableCell>
                        <TableCell className="text-right whitespace-nowrap"><SizeCell row={row} /></TableCell>
                        <TableCell className="whitespace-normal"><UsedByCell row={row} /></TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              </div>
              {/* Below md the four columns don't fit, so each image is a block of its own. */}
              <ul className="grid gap-3 md:hidden">
                {rows.slice(0, limit).map((row) => (
                  <li key={row.image} className="grid gap-3 rounded-lg border p-3">
                    <div><ImageCell row={row} /></div>
                    <dl className="grid gap-2 text-sm">
                      <div><dt className="text-muted-foreground text-xs">Registry</dt><dd><RegistryCell row={row} /></dd></div>
                      <div><dt className="text-muted-foreground text-xs">Size</dt><dd><SizeCell row={row} /></dd></div>
                      <div><dt className="text-muted-foreground text-xs">Used by</dt><dd><UsedByCell row={row} /></dd></div>
                    </dl>
                  </li>
                ))}
              </ul>
            </>
          )}
          {rows.length > limit && (
            <Button variant="outline" size="sm" className="mt-4" onClick={() => setLimit(limit + PAGE)}>Show {Math.min(PAGE, rows.length - limit)} more</Button>
          )}
        </CardContent>
      </Card>
    </div>
  )
}

export function RegistriesPage() {
  const [params, setParams] = useSearchParams()
  const tab = params.get("tab") ?? "registries"
  const setTab = (t: string) => setParams((p) => {
    if (t === "registries") p.delete("tab")
    else p.set("tab", t)
    return p
  }, { replace: true })
  const add = <SourceDialog trigger={<Button><Plus /> Add registry</Button>} />
  return (
    <Page title="Image registries" description="The registries apps may run images from, and the credentials for private ones. An image from anywhere else can't be deployed."
      action={tab === "registries" ? add : undefined}>
      <Tabs value={tab} onValueChange={setTab}>
        <TabsList>
          <TabsTrigger value="registries">Registries</TabsTrigger>
          <TabsTrigger value="analytics">Analytics</TabsTrigger>
        </TabsList>
        <TabsContent value="registries"><RegistriesTab add={add} /></TabsContent>
        <TabsContent value="analytics"><AnalyticsTab /></TabsContent>
      </Tabs>
    </Page>
  )
}
