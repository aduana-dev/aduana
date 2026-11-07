import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Plus, Rocket, Trash2, X } from "lucide-react"
import { useState, type FormEvent } from "react"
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
import { api, type App, type AppSpec, type Build, type Deployment, type Environment, type Me, type SecretInfo } from "@/lib/api"
import { can } from "@/lib/auth"

interface Props {
  me: Me
  projectId: string
  env: Environment
  app: App
  onClose: () => void
  onChanged: () => void
}

function SettingsTab({ spec, setSpec, canWrite }: { spec: AppSpec; setSpec: (s: AppSpec) => void; canWrite: boolean }) {
  const autoscale = spec.instances.min !== spec.instances.max
  return (
    <fieldset disabled={!canWrite} className="grid gap-4">
      <div className="grid gap-2">
        <Label htmlFor="image">Image</Label>
        <Input id="image" value={spec.image} onChange={(e) => setSpec({ ...spec, image: e.target.value })} />
      </div>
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

function VariablesTab({ spec, setSpec, canWrite }: { spec: AppSpec; setSpec: (s: AppSpec) => void; canWrite: boolean }) {
  // Rows keep their order while being edited, including rows with no name yet.
  const [rows, setRows] = useState(() => Object.entries(spec.variables))
  function update(next: [string, string][]) {
    setRows(next)
    setSpec({ ...spec, variables: Object.fromEntries(next.filter(([k]) => k)) })
  }
  return (
    <div className="grid gap-2">
      {rows.map(([k, v], i) => (
        <div key={i} className="flex gap-2">
          <Input aria-label="Variable name" placeholder="NAME" disabled={!canWrite} value={k} className="font-mono text-xs"
            onChange={(e) => update(rows.map((r, j) => (j === i ? [e.target.value, r[1]] : r)))} />
          <Input aria-label="Variable value" placeholder="value" disabled={!canWrite} value={v} className="font-mono text-xs"
            onChange={(e) => update(rows.map((r, j) => (j === i ? [r[0], e.target.value] : r)))} />
          {canWrite && (
            <Button variant="ghost" size="icon" aria-label={`Remove ${k}`} onClick={() => update(rows.filter((_, j) => j !== i))}><X /></Button>
          )}
        </div>
      ))}
      {rows.length === 0 && <p className="text-muted-foreground text-sm">No variables yet.</p>}
      {canWrite && <div><Button variant="outline" size="sm" onClick={() => setRows([...rows, ["", ""]])}><Plus /> Add variable</Button></div>}
    </div>
  )
}

function URLsTab({ spec, setSpec, env, app, canWrite }: {
  spec: AppSpec; setSpec: (s: AppSpec) => void; env: Environment; app: App; canWrite: boolean
}) {
  const [label, setLabel] = useState(`${app.name}-${env.name}`)
  const [domain, setDomain] = useState(env.defaultDomain)
  function add(e: FormEvent) {
    e.preventDefault()
    const host = `${label}.${domain}`
    if (!spec.publicUrls.includes(host)) setSpec({ ...spec, publicUrls: [...spec.publicUrls, host] })
  }
  return (
    <div className="grid gap-3">
      {spec.publicUrls.length === 0 && <p className="text-muted-foreground text-sm">This app has no public address.</p>}
      {spec.publicUrls.map((u) => (
        <div key={u} className="flex items-center justify-between gap-2 rounded-md border px-3 py-2 text-sm">
          <span className="truncate">{u}</span>
          {canWrite && (
            <Button variant="ghost" size="icon" aria-label={`Remove ${u}`} onClick={() => setSpec({ ...spec, publicUrls: spec.publicUrls.filter((x) => x !== u) })}><X /></Button>
          )}
        </div>
      ))}
      {canWrite && (
        <form onSubmit={add} className="grid gap-2">
          <Label htmlFor="url-label">Add an address</Label>
          <div className="flex items-center gap-2">
            <Input id="url-label" required value={label} onChange={(e) => setLabel(e.target.value)} />
            <span className="text-muted-foreground">.</span>
            <Select value={domain} onValueChange={setDomain}>
              <SelectTrigger aria-label="Base domain"><SelectValue /></SelectTrigger>
              <SelectContent>{env.domains.map((d) => <SelectItem key={d} value={d}>{d}</SelectItem>)}</SelectContent>
            </Select>
          </div>
          <div><Button type="submit" variant="outline" size="sm">Add address</Button></div>
        </form>
      )}
    </div>
  )
}

function SecretsTab({ base, canWrite, onChanged }: { base: string; canWrite: boolean; onChanged: () => void }) {
  const queryClient = useQueryClient()
  const [name, setName] = useState("")
  const [value, setValue] = useState("")
  const secrets = useQuery({
    queryKey: ["secrets", base],
    queryFn: () => api.get<{ secrets: SecretInfo[] }>(`${base}/secrets`).then((r) => r.secrets),
  })
  function done() {
    onChanged()
    return queryClient.invalidateQueries({ queryKey: ["secrets", base] })
  }
  const save = useMutation({
    mutationFn: () => api.put(`${base}/secrets/${encodeURIComponent(name)}`, { value }),
    onSuccess: () => { setName(""); setValue(""); return done() },
    onError: (e) => toast.error(e.message),
  })
  const remove = useMutation({
    mutationFn: (n: string) => api.delete(`${base}/secrets/${encodeURIComponent(n)}`),
    onSuccess: done,
    onError: (e) => toast.error(e.message),
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    save.mutate()
  }
  return (
    <div className="grid gap-3">
      <p className="text-muted-foreground text-xs">Saved values can't be read back, only replaced. Your app receives them as environment variables.</p>
      {secrets.data?.map((s) => (
        <div key={s.id} className="flex items-center justify-between gap-2 rounded-md border px-3 py-2">
          <div className="min-w-0">
            <div className="truncate font-mono text-xs">{s.name}</div>
            <div className="text-muted-foreground truncate text-xs">Version {s.currentVersion}{s.updatedByEmail ? `, by ${s.updatedByEmail}` : ""}</div>
          </div>
          {canWrite && <Button variant="ghost" size="icon" aria-label={`Remove ${s.name}`} onClick={() => remove.mutate(s.name)}><X /></Button>}
        </div>
      ))}
      {canWrite && (
        <form onSubmit={submit} className="grid gap-2">
          <Input aria-label="Secret name" placeholder="API_KEY" required className="font-mono text-xs" value={name} onChange={(e) => setName(e.target.value)} />
          <Input aria-label="Secret value" type="password" autoComplete="off" placeholder="Value" required value={value} onChange={(e) => setValue(e.target.value)} />
          <div><Button type="submit" variant="outline" size="sm" disabled={save.isPending}>Save secret</Button></div>
        </form>
      )}
    </div>
  )
}

function DeploysTab({ base }: { base: string }) {
  const deployments = useQuery({
    queryKey: ["deployments", base],
    queryFn: () => api.get<{ deployments: Deployment[] }>(`${base}/deployments`).then((r) => r.deployments),
    refetchInterval: 3000,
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
          </div>
          {d.error && <p className="text-destructive mt-1 text-xs break-words">{d.error}</p>}
        </div>
      ))}
    </div>
  )
}

function BuildsTab({ base, canBuild }: { base: string; canBuild: boolean }) {
  const queryClient = useQueryClient()
  const builds = useQuery({
    queryKey: ["builds", base],
    queryFn: () => api.get<{ builds: Build[]; repo: { repo: string; branch: string } | null }>(`${base}/builds`),
    refetchInterval: 2000,
  })
  const rebuild = useMutation({
    mutationFn: () => api.post(`${base}/builds`),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["builds", base] }),
    onError: (e) => toast.error(e.message),
  })
  return (
    <div className="grid min-w-0 grid-cols-1 gap-3">
      <div className="flex items-center justify-between gap-2">
        <span className="text-muted-foreground truncate text-xs">{builds.data?.repo?.repo}, {builds.data?.repo?.branch}</span>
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

export function AppInspector({ me, projectId, env, app, onClose, onChanged }: Props) {
  const base = `/projects/${projectId}/environments/${env.id}/apps/${app.id}`
  const [spec, setSpec] = useState(app.spec)
  const canWrite = can(me, "app:write", projectId)
  const canSecrets = can(me, "secret:write", projectId)
  const dirty = JSON.stringify(spec) !== JSON.stringify(app.spec)
  const undeployed = app.deployedRevision !== app.latestRevision

  const save = useMutation({
    mutationFn: () => api.put(`${base}`, { spec }),
    onSuccess: () => { toast.success("Saved. Deploy to make it live."); onChanged() },
    onError: (e) => toast.error(e.message),
  })
  const deploy = useMutation({
    mutationFn: () => api.post(`${base}/deploy`),
    onSuccess: () => { toast.success("Deploying"); onChanged() },
    onError: (e) => toast.error(e.message),
  })

  return (
    <Sheet open modal={false} onOpenChange={(v) => !v && onClose()}>
      <SheetContent className="flex w-full flex-col gap-0 overflow-hidden sm:max-w-md" onInteractOutside={(e) => e.preventDefault()}>
        <SheetHeader>
          <SheetTitle>{app.name}</SheetTitle>
          <SheetDescription>
            {app.deployedRevision === null ? "Not deployed yet" : undeployed ? "Has changes that aren't live" : "Live"}
          </SheetDescription>
        </SheetHeader>
        <div className="min-h-0 flex-1 overflow-y-auto px-4 pb-4">
          {app.deployError && (
            <Alert variant="destructive" className="mb-3"><AlertDescription className="break-words">{app.deployError}</AlertDescription></Alert>
          )}
          {app.status?.message && (
            <Alert variant="destructive" className="mb-3"><AlertDescription>{app.status.message}</AlertDescription></Alert>
          )}
          <Tabs defaultValue={app.fromRepo && app.deployedRevision === null ? "builds" : "settings"}>
            <TabsList className="flex-wrap">
              <TabsTrigger value="settings">Settings</TabsTrigger>
              <TabsTrigger value="variables">Variables</TabsTrigger>
              <TabsTrigger value="secrets">Secrets</TabsTrigger>
              <TabsTrigger value="urls">URLs</TabsTrigger>
              <TabsTrigger value="deploys">Deploys</TabsTrigger>
              {app.fromRepo && <TabsTrigger value="builds">Builds</TabsTrigger>}
            </TabsList>
            <TabsContent value="settings" className="mt-4"><SettingsTab spec={spec} setSpec={setSpec} canWrite={canWrite} /></TabsContent>
            <TabsContent value="variables" className="mt-4"><VariablesTab spec={spec} setSpec={setSpec} canWrite={canWrite} /></TabsContent>
            <TabsContent value="secrets" className="mt-4"><SecretsTab base={base} canWrite={canSecrets} onChanged={onChanged} /></TabsContent>
            <TabsContent value="urls" className="mt-4"><URLsTab spec={spec} setSpec={setSpec} env={env} app={app} canWrite={canWrite} /></TabsContent>
            <TabsContent value="deploys" className="mt-4"><DeploysTab base={base} /></TabsContent>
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
            {can(me, "app:deploy", projectId) && (
              <Button disabled={dirty || deploy.isPending || (!undeployed && app.deployStatus !== "failed") || (app.fromRepo && app.deployedRevision === null)} onClick={() => deploy.mutate()}>
                <Rocket /> Deploy
              </Button>
            )}
          </div>
        </div>
      </SheetContent>
    </Sheet>
  )
}
