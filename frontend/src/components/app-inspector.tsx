import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Trash2, X } from "lucide-react"
import { useEffect, useRef, useState, type FormEvent } from "react"

import { VariablesTab } from "@/components/variables-tab"
import { toast } from "sonner"

import { ConfirmDialog } from "@/components/name-dialog"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { Switch } from "@/components/ui/switch"
import { api, type App, type AppSpec, type Build, type CustomDomain, type Deployment, type Environment, type Me, type Route, routeURL } from "@/lib/api"
import { can } from "@/lib/auth"

interface Props {
  me: Me
  projectId: string
  env: Environment
  app: App
  onClose: () => void
  onChanged: () => void
  references?: string[] // app.NAME pairs this app may reference
  tab?: string // Kept by the parent, so a new revision doesn't jump back to Settings
  onTabChange?: (tab: string) => void
}

// splitCommand reads a command line the way a shell would split words, honouring single
// and double quotes and backslashes. It runs no shell: the result is passed in exec form.
function splitCommand(line: string): string[] {
  const out: string[] = []
  let cur = "", has = false, quote: "'" | '"' | null = null
  for (let i = 0; i < line.length; i++) {
    const ch = line[i]
    if (quote) {
      if (ch === quote) quote = null
      else if (ch === "\\" && quote === '"' && i + 1 < line.length) cur += line[++i]
      else cur += ch
    } else if (ch === "'" || ch === '"') { quote = ch; has = true }
    else if (ch === "\\" && i + 1 < line.length) { cur += line[++i]; has = true }
    else if (/\s/.test(ch)) { if (has) { out.push(cur); cur = ""; has = false } }
    else { cur += ch; has = true }
  }
  if (has) out.push(cur)
  return out
}

function joinCommand(parts: string[] | undefined): string {
  return (parts ?? []).map((p) => (p !== "" && /^[\w@%+=:,./-]+$/.test(p) ? p : `'${p.replace(/'/g, `'\\''`)}'`)).join(" ")
}

function StartCommand({ spec, setSpec }: { spec: AppSpec; setSpec: (s: AppSpec) => void }) {
  const [text, setText] = useState(() => joinCommand(spec.command))
  return (
    <div className="grid gap-2">
      <Label htmlFor="start-command">Start command</Label>
      <Input id="start-command" className="font-mono" placeholder="Use the image's default" value={text}
        onChange={(e) => {
          setText(e.target.value)
          const parts = splitCommand(e.target.value)
          setSpec({ ...spec, command: parts.length ? parts : undefined })
        }} />
      <p className="text-muted-foreground text-xs">
        Replaces the image's entrypoint and command. It runs without a shell; for pipes or <code>&amp;&amp;</code>, use <code>sh -c '…'</code>.
      </p>
    </div>
  )
}

function SettingsTab({ spec, setSpec, canWrite, source }: { spec: AppSpec; setSpec: (s: AppSpec) => void; canWrite: boolean; source?: App["source"] }) {
  const autoscale = spec.instances.min !== spec.instances.max
  return (
    <fieldset disabled={!canWrite} className="grid gap-4">
      {source ? (
        <div className="grid gap-1">
          <Label>Repository</Label>
          <p className="font-mono text-xs break-all">{source.url}</p>
        </div>
      ) : (
        <div className="grid gap-2">
          <Label htmlFor="image">Image</Label>
          <Input id="image" value={spec.image} onChange={(e) => setSpec({ ...spec, image: e.target.value })} />
        </div>
      )}
      <StartCommand spec={spec} setSpec={setSpec} />
      <div className="grid grid-cols-2 gap-3">
        <div className="grid gap-2">
          <Label htmlFor="port">Port</Label>
          <Input id="port" type="number" value={spec.port} onChange={(e) => setSpec({ ...spec, port: Number(e.target.value) })} />
        </div>
        <div className="grid gap-2">
          <Label>Size</Label>
          <Select value={spec.size} onValueChange={(v) => setSpec({ ...spec, size: v as AppSpec["size"] })} disabled={!canWrite}>
            <SelectTrigger aria-label="Size"><SelectValue /></SelectTrigger>
            <SelectContent>
              <SelectItem value="small">Small</SelectItem>
              <SelectItem value="medium">Medium</SelectItem>
              <SelectItem value="large">Large</SelectItem>
            </SelectContent>
          </Select>
        </div>
      </div>
      <div className="grid grid-cols-2 gap-3">
        <div className="grid gap-2">
          <Label htmlFor="min">Instances, at least</Label>
          <Input id="min" type="number" min={1} max={50} value={spec.instances.min}
            onChange={(e) => setSpec({ ...spec, instances: { ...spec.instances, min: Number(e.target.value) } })} />
        </div>
        <div className="grid gap-2">
          <Label htmlFor="max">At most</Label>
          <Input id="max" type="number" min={1} max={50} value={spec.instances.max}
            onChange={(e) => setSpec({ ...spec, instances: { ...spec.instances, max: Number(e.target.value) } })} />
        </div>
      </div>
      <p className="text-muted-foreground -mt-2 text-xs">
        {autoscale ? "Scales automatically with load." : "Keeps a fixed number of instances running."}
      </p>
      <div className="grid gap-2">
        <Label htmlFor="health">Health check path</Label>
        <Input id="health" placeholder="/healthz" value={spec.healthCheck} onChange={(e) => setSpec({ ...spec, healthCheck: e.target.value })} />
      </div>
    </fieldset>
  )
}

function normalizePath(p: string) {
  return "/" + p.split("/").filter(Boolean).join("/")
}

function RoutesTab({ spec, setSpec, env, app, canWrite }: {
  spec: AppSpec; setSpec: (s: AppSpec) => void; env: Environment; app: App; canWrite: boolean
}) {
  const [label, setLabel] = useState(`${app.name}-${env.name}`)
  const [domain, setDomain] = useState(env.defaultDomain)
  const [path, setPath] = useState("/")
  const [strip, setStrip] = useState(false)
  const clean = normalizePath(path)
  const host = `${label.trim().toLowerCase()}.${domain}`
  const sample = clean === "/" ? "/cart" : `${clean}/cart`
  function add(e: FormEvent) {
    e.preventDefault()
    const route = { host, path: clean, stripPrefix: clean !== "/" && strip }
    if (spec.routes.some((r) => r.host === route.host && r.path === route.path)) {
      toast.error(`${routeURL(route)} is already listed`)
      return
    }
    setSpec({ ...spec, routes: [...spec.routes, route] })
    setPath("/")
    setStrip(false)
  }
  function update(i: number, r: Route) {
    setSpec({ ...spec, routes: spec.routes.map((x, j) => (j === i ? r : x)) })
  }
  return (
    <div className="grid gap-3">
      <p className="text-muted-foreground text-xs">
        Requests for a host and path reach this app. Other apps, even in other projects, can use other paths on the same host. The longest matching path wins.
      </p>
      {spec.routes.length === 0 && <p className="text-muted-foreground text-sm">This app has no routes.</p>}
      {spec.routes.map((r, i) => (
        <div key={`${r.host}${r.path}`} className="grid gap-2 rounded-md border px-3 py-2 text-sm">
          <div className="flex items-center justify-between gap-2">
            <span className="min-w-0 truncate font-mono text-xs" title={routeURL(r)}>
              {r.host}<span className="text-violet-600 dark:text-violet-400">{r.path === "/" ? "/" : r.path + "/*"}</span>
            </span>
            {canWrite && (
              <Button variant="ghost" size="icon" className="size-7" aria-label={`Remove ${routeURL(r)}`}
                onClick={() => setSpec({ ...spec, routes: spec.routes.filter((_, j) => j !== i) })}><X /></Button>
            )}
          </div>
          {r.path !== "/" && (
            <label className="flex items-center gap-2 text-xs">
              <Switch checked={!!r.stripPrefix} disabled={!canWrite} onCheckedChange={(v) => update(i, { ...r, stripPrefix: v })} aria-label={`Remove ${r.path} before it reaches the app`} />
              <span className="text-muted-foreground">
                Remove <code>{r.path}</code>: the app receives <code>{r.stripPrefix ? "/cart" : `${r.path}/cart`}</code>
              </span>
            </label>
          )}
        </div>
      ))}
      {canWrite && (
        <form onSubmit={add} className="grid gap-2 rounded-md border border-dashed p-3">
          <Label htmlFor="route-label">Add a route</Label>
          <div className="flex items-center gap-1">
            <Input id="route-label" aria-label="Host name" required className="min-w-0" value={label} onChange={(e) => setLabel(e.target.value)} />
            <span className="text-muted-foreground">.</span>
            <Select value={domain} onValueChange={setDomain}>
              <SelectTrigger aria-label="Base domain" className="min-w-0"><SelectValue /></SelectTrigger>
              <SelectContent>{env.domains.map((d) => <SelectItem key={d} value={d}>{d}</SelectItem>)}</SelectContent>
            </Select>
          </div>
          <Input aria-label="Path" className="font-mono text-xs" placeholder="/ or /api" value={path} onChange={(e) => setPath(e.target.value)} />
          {clean !== "/" && (
            <label className="flex items-center gap-2 text-xs">
              <Switch checked={strip} onCheckedChange={setStrip} aria-label="Remove the path before it reaches the app" />
              <span className="text-muted-foreground">
                Remove <code>{clean}</code>: <code>{host}{sample}</code> arrives as <code>{strip ? "/cart" : sample}</code>
              </span>
            </label>
          )}
          <div><Button type="submit" variant="outline" size="sm">Add route</Button></div>
        </form>
      )}
    </div>
  )
}

function LogsTab({ base }: { base: string }) {
  const [lines, setLines] = useState<string[]>([])
  const [state, setState] = useState<"connecting" | "live" | "unavailable">("connecting")
  const box = useRef<HTMLPreElement>(null)
  useEffect(() => {
    const source = new EventSource(`/api/v1${base}/logs`)
    source.onopen = () => setState("live")
    source.onerror = () => { setState("unavailable"); source.close() }
    source.onmessage = (e) => {
      const m = JSON.parse(e.data) as { instance: string; text: string }
      setLines((l) => [...l, `${m.instance.slice(-5)}  ${m.text}`].slice(-1000))
    }
    return () => source.close()
  }, [base])
  useEffect(() => {
    const el = box.current
    if (el) el.scrollTop = el.scrollHeight
  }, [lines])
  return (
    <div className="grid min-w-0 gap-2">
      <p className="text-muted-foreground text-xs">
        {state === "unavailable" ? "Logs aren't available right now. The cluster may be unreachable." : state === "live" ? "Live" : "Connecting…"}
      </p>
      <pre ref={box} className="bg-muted h-96 overflow-y-auto rounded-md p-2 text-[11px] break-all whitespace-pre-wrap">
        {lines.length ? lines.join("") : "No output yet."}
      </pre>
    </div>
  )
}

function DomainsSection({ base, canEdit }: { base: string; canEdit: boolean }) {
  const queryClient = useQueryClient()
  const [host, setHost] = useState("")
  const domains = useQuery({
    queryKey: ["domains", base],
    queryFn: () => api.get<{ domains: CustomDomain[] }>(`${base}/domains`).then((r) => r.domains),
  })
  const refresh = () => queryClient.invalidateQueries({ queryKey: ["domains", base] })
  const add = useMutation({
    mutationFn: () => api.post(`${base}/domains`, { host }),
    onSuccess: () => { setHost(""); return refresh() },
    onError: (e) => toast.error(e.message),
  })
  const verify = useMutation({
    mutationFn: (id: string) => api.post(`${base}/domains/${id}/verify`),
    onSuccess: () => { toast.success("Domain verified"); return refresh() },
    onError: (e) => toast.error(e.message),
  })
  const remove = useMutation({
    mutationFn: (id: string) => api.delete(`${base}/domains/${id}`),
    onSuccess: refresh,
    onError: (e) => toast.error(e.message),
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    add.mutate()
  }
  return (
    <div className="grid gap-2 border-t pt-3">
      <h3 className="text-sm font-medium">Custom domains</h3>
      {domains.data?.map((d) => (
        <div key={d.id} className="grid gap-1 rounded-md border px-3 py-2 text-sm">
          <div className="flex items-center justify-between gap-2">
            <span className="truncate">{d.host}</span>
            <Badge variant={d.verified ? "secondary" : "outline"}>{d.verified ? "Live" : "Waiting for DNS"}</Badge>
          </div>
          {!d.verified && <p className="text-muted-foreground text-xs break-all">Add a CNAME record pointing at {d.target}</p>}
          {canEdit && (
            <div className="flex gap-2">
              {!d.verified && <Button variant="outline" size="sm" disabled={verify.isPending} onClick={() => verify.mutate(d.id)}>Check DNS</Button>}
              <Button variant="ghost" size="sm" onClick={() => remove.mutate(d.id)}>Remove</Button>
            </div>
          )}
        </div>
      ))}
      {canEdit && (
        <form onSubmit={submit} className="flex gap-2">
          <Input aria-label="Custom domain" placeholder="shop.example.com" required value={host} onChange={(e) => setHost(e.target.value)} />
          <Button type="submit" variant="outline" disabled={add.isPending}>Add</Button>
        </form>
      )}
    </div>
  )
}

function DeploysTab({ base, app, canDeploy, onChanged }: { base: string; app: App; canDeploy: boolean; onChanged: () => void }) {
  const deployments = useQuery({
    queryKey: ["deployments", base],
    queryFn: () => api.get<{ deployments: Deployment[] }>(`${base}/deployments`).then((r) => r.deployments),
    refetchInterval: 3000,
  })
  const rollback = useMutation({
    mutationFn: (revision: number) => api.post<{ status: string }>(`${base}/rollback`, { revision }),
    onSuccess: (r) => { toast.success(r.status === "requested" ? "Rollback sent for approval" : "Rolling back"); onChanged() },
    onError: (e) => toast.error(e.message),
  })
  if (deployments.data?.length === 0) return <p className="text-muted-foreground text-sm">No deploys yet.</p>
  return (
    <div className="grid gap-2">
      {deployments.data?.map((d) => (
        <div key={d.id} className="rounded-md border px-3 py-2 text-sm">
          <div className="flex items-center justify-between gap-2">
            <span>Revision {d.appRevision}</span>
            <Badge variant={d.status === "failed" ? "destructive" : "secondary"}>{d.status}</Badge>
          </div>
          <div className="text-muted-foreground mt-1 text-xs">
            {new Date(d.createdAt).toLocaleString()}{d.triggeredByEmail ? `, by ${d.triggeredByEmail}` : ""}
            {d.message && <span className="text-foreground block truncate" title={d.message}>“{d.message}”</span>}
          </div>
          {d.error && <p className="text-destructive mt-1 text-xs break-words">{d.error}</p>}
          {canDeploy && d.status === "applied" && d.appRevision !== app.deployedRevision && (
            <Button variant="outline" size="sm" className="mt-2" disabled={rollback.isPending} onClick={() => rollback.mutate(d.appRevision)}>
              Roll back to this
            </Button>
          )}
        </div>
      ))}
    </div>
  )
}

function RepoSettings({ base, repo, canEdit, onSaved }: { base: string; repo: { branch: string; dockerfile: string }; canEdit: boolean; onSaved: () => void }) {
  const [branch, setBranch] = useState(repo.branch)
  const [dockerfile, setDockerfile] = useState(repo.dockerfile)
  const dirty = branch !== repo.branch || dockerfile !== repo.dockerfile
  const save = useMutation({
    mutationFn: () => api.put(`${base}/repo`, { branch, dockerfile }),
    onSuccess: () => { toast.success("Saved. The next build uses these settings."); onSaved() },
    onError: (e) => toast.error(e.message),
  })
  return (
    <fieldset disabled={!canEdit} className="grid gap-3 rounded-md border p-3">
      <div className="grid grid-cols-2 gap-3">
        <div className="grid gap-1">
          <Label htmlFor="repo-branch">Branch</Label>
          <Input id="repo-branch" value={branch} onChange={(e) => setBranch(e.target.value)} />
        </div>
        <div className="grid gap-1">
          <Label htmlFor="repo-dockerfile">Dockerfile path</Label>
          <Input id="repo-dockerfile" placeholder="Dockerfile" value={dockerfile} onChange={(e) => setDockerfile(e.target.value)} />
        </div>
      </div>
      <p className="text-muted-foreground text-xs">Relative to the repo root, such as docker/api.Dockerfile. The build context stays the repo root.</p>
      {canEdit && dirty && <Button size="sm" className="justify-self-start" disabled={save.isPending} onClick={() => save.mutate()}>Save</Button>}
    </fieldset>
  )
}

function BuildsTab({ base, canBuild }: { base: string; canBuild: boolean }) {
  const queryClient = useQueryClient()
  const builds = useQuery({
    queryKey: ["builds", base],
    queryFn: () => api.get<{ builds: Build[]; repo: { repo: string; branch: string; dockerfile: string } | null }>(`${base}/builds`),
    refetchInterval: 2000,
  })
  const rebuild = useMutation({
    mutationFn: () => api.post(`${base}/builds`),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["builds", base] }),
    onError: (e) => toast.error(e.message),
  })
  return (
    <div className="grid min-w-0 grid-cols-1 gap-3">
      <div className="flex items-center justify-end gap-2">
        {canBuild && <Button variant="outline" size="sm" disabled={rebuild.isPending} onClick={() => rebuild.mutate()}>Build now</Button>}
      </div>
      {builds.data?.builds.length === 0 && <p className="text-muted-foreground text-sm">Waiting for the first commit check.</p>}
      {builds.data?.builds.map((b, i) => (
        <details key={b.id} open={i === 0} className="min-w-0 rounded-md border px-3 py-2 text-sm">
          <summary className="flex cursor-pointer items-center justify-between gap-2">
            <code className="text-xs">{b.commitSha.slice(0, 12)}</code>
            <Badge variant={b.status === "failed" ? "destructive" : "secondary"}>{b.status}</Badge>
          </summary>
          {b.message && <p className="text-destructive mt-2 text-xs">{b.message}</p>}
          {b.log && <pre className="bg-muted mt-2 max-h-56 overflow-y-auto rounded p-2 text-[11px] break-all whitespace-pre-wrap">{b.log.slice(-8000)}</pre>}
        </details>
      ))}
    </div>
  )
}

export function AppInspector({ me, projectId, env, app, onClose, onChanged, references = [], tab, onTabChange }: Props) {
  const base = `/projects/${projectId}/environments/${env.id}/apps/${app.id}`
  const [spec, setSpec] = useState(app.spec)
  const canWrite = can(me, "app:write", projectId)
  const canSecrets = can(me, "secret:write", projectId)
  const dirty = JSON.stringify({ ...spec, variables: null }) !== JSON.stringify({ ...app.spec, variables: null })
  const undeployed = app.deployedRevision !== app.latestRevision

  const save = useMutation({
    mutationFn: () => api.put(`${base}`, { spec: { ...spec, variables: app.spec.variables } }),
    onSuccess: () => { toast.success("Saved. Apply it with the other changes from the canvas."); onChanged() },
    onError: (e) => toast.error(e.message),
  })

  return (
    <Sheet open modal={false} onOpenChange={(v) => !v && onClose()}>
      <SheetContent className="flex w-full flex-col gap-0 overflow-hidden sm:max-w-md" onInteractOutside={(e) => e.preventDefault()}>
        <SheetHeader>
          <SheetTitle>{app.name}</SheetTitle>
          <SheetDescription>
            {app.deployedRevision === null ? "Not deployed yet" : undeployed ? "Has changes that aren't live" : app.status?.phase === "degraded" ? "Deployed, but not healthy" : "Live"}
          </SheetDescription>
        </SheetHeader>
        <div className="min-h-0 flex-1 overflow-y-auto px-4 pb-4">
          {app.deployError && (
            <Alert variant="destructive" className="mb-3"><AlertDescription className="break-words">{app.deployError}</AlertDescription></Alert>
          )}
          {app.status?.message && (
            <Alert variant="destructive" className="mb-3"><AlertDescription>{app.status.message}</AlertDescription></Alert>
          )}
          <Tabs value={tab ?? (app.fromRepo && app.deployedRevision === null ? "builds" : "settings")} onValueChange={onTabChange}>
            <TabsList className="flex-wrap">
              <TabsTrigger value="settings">Settings</TabsTrigger>
              <TabsTrigger value="variables">Variables</TabsTrigger>
              <TabsTrigger value="urls">Routes</TabsTrigger>
              <TabsTrigger value="deploys">Deploys</TabsTrigger>
              {can(me, "app:logs", projectId) && <TabsTrigger value="logs">Logs</TabsTrigger>}
              {app.fromRepo && <TabsTrigger value="builds">Builds</TabsTrigger>}
            </TabsList>
            <TabsContent value="settings" className="mt-4 grid gap-4">
              {app.source && <RepoSettings key={`${app.source.branch}|${app.source.dockerfile}`} base={base} repo={app.source} canEdit={canWrite} onSaved={onChanged} />}
              <SettingsTab spec={spec} setSpec={setSpec} canWrite={canWrite} source={app.source} /></TabsContent>
            <TabsContent value="variables" className="mt-4"><VariablesTab base={base} spec={app.spec} canWrite={canWrite} canSecrets={canSecrets} references={references} onChanged={onChanged} /></TabsContent>
            <TabsContent value="urls" className="mt-4"><div className="grid gap-4"><RoutesTab spec={spec} setSpec={setSpec} env={env} app={app} canWrite={canWrite} /><DomainsSection base={base} canEdit={can(me, "domain:custom", projectId)} /></div></TabsContent>
            <TabsContent value="deploys" className="mt-4"><DeploysTab base={base} app={app} canDeploy={can(me, "app:deploy", projectId)} onChanged={onChanged} /></TabsContent>
            <TabsContent value="logs" className="mt-4"><LogsTab base={base} /></TabsContent>
            {app.fromRepo && <TabsContent value="builds" className="mt-4"><BuildsTab base={base} canBuild={can(me, "app:deploy", projectId)} /></TabsContent>}
          </Tabs>
        </div>
        <div className="flex items-center gap-2 border-t p-4">
          {can(me, "app:delete", projectId) && (
            <ConfirmDialog
              trigger={<Button variant="ghost" size="icon" aria-label={`Delete ${app.name}`}><Trash2 /></Button>}
              title={`Delete ${app.name}?`}
              description="It stops running and its secrets are removed. This can't be undone."
              confirmLabel="Delete app"
              onConfirm={() => api.delete(base).then(() => { onClose(); onChanged() })}
            />
          )}
          <div className="ml-auto flex gap-2">
            {canWrite && <Button variant="outline" disabled={!dirty || save.isPending} onClick={() => save.mutate()}>Save</Button>}
          </div>
        </div>
      </SheetContent>
    </Sheet>
  )
}
