import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { ArrowLeft, Copy, Eye, EyeOff, KeyRound, Pencil, Plus, RotateCw, Send, Trash2, Webhook as WebhookIcon, X } from "lucide-react"
import { useState, type FormEvent } from "react"
import { toast } from "@yusufceng1z/ding-react"

import { ErrorNotice } from "@/components/page"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger,
} from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue, SelectGroup } from "@/components/ui/select"
import { Switch } from "@/components/ui/switch"
import { Textarea } from "@/components/ui/textarea"
import {
  api, type Environment, type Webhook, type WebhookDelivery, type WebhookEvent, type WebhookHeader, type WebhookMethod, type WebhookParam,
} from "@/lib/api"
import { timeAgo } from "@/lib/utils"

const EVENTS: { id: WebhookEvent; label: string; help: string }[] = [
  { id: "pre_deploy", label: "Pre deploy", help: "When a deploy, rollback, restart or shutdown starts. For repo apps, when the build starts." },
  { id: "post_deploy", label: "Post deploy", help: "When it settles: the app is healthy, or the deploy failed, timed out or was replaced." },
]

const METHODS: WebhookMethod[] = ["POST", "PUT", "PATCH", "GET", "DELETE"]

const PLACEHOLDERS = [
  "app.name", "environment.name", "project.name", "deploy.kind", "deploy.status", "deploy.revision", "deploy.image",
  "deploy.commit.sha", "deploy.commit.message", "deploy.triggeredBy", "deploy.error", "deploy.durationSeconds", "event", "payload",
]

// settings is what saving a webhook sends. Secret headers go without a value, which keeps the saved one.
function settings(h: Webhook) {
  return { name: h.name, url: h.url, events: h.events, environmentIds: h.environmentIds, enabled: h.enabled,
    method: h.method, params: h.params, headers: h.headers, body: h.body }
}

type View = { mode: "list" } | { mode: "edit"; hook?: Webhook } | { mode: "deliveries"; hook: Webhook }

// ProjectWebhooksDialog manages the project's outbound webhooks, which hear about its deploys.
// Pass open and onOpenChange to control it from elsewhere, and triggerClassName to restyle or hide its button.
export function ProjectWebhooksDialog({ projectId, projectName, open: controlled, onOpenChange, triggerClassName }: {
  projectId: string; projectName?: string; open?: boolean; onOpenChange?: (v: boolean) => void; triggerClassName?: string
}) {
  const [own, setOwn] = useState(false)
  const open = controlled ?? own
  const setOpen = onOpenChange ?? setOwn
  const [view, setView] = useState<View>({ mode: "list" })
  const [secret, setSecret] = useState<{ name: string; value: string } | null>(null)
  const base = `/projects/${projectId}/webhooks`
  const hooks = useQuery({
    queryKey: ["webhooks", projectId], enabled: open,
    queryFn: () => api.get<{ webhooks: Webhook[] }>(base).then((r) => r.webhooks),
  })
  const envs = useQuery({
    queryKey: ["environments", projectId], enabled: open,
    queryFn: () => api.get<{ environments: Environment[] }>(`/projects/${projectId}/environments`).then((r) => r.environments),
  })
  function close(v: boolean) {
    setOpen(v)
    if (!v) {
      setView({ mode: "list" })
      setSecret(null)
    }
  }
  return (
    <Dialog open={open} onOpenChange={close}>
      <DialogTrigger asChild>
        <Button variant="ghost" size="sm" className={triggerClassName} aria-label="Webhooks"><WebhookIcon /> <span className="hidden sm:inline">Webhooks</span></Button>
      </DialogTrigger>
      <DialogContent className="sm:max-w-2xl">
        {view.mode === "list" && (
          <>
            <DialogHeader>
              <DialogTitle>Webhooks for {projectName ?? "this project"}</DialogTitle>
              <DialogDescription>
                Aduana calls these URLs when deploys start and when they settle. Each call is signed with the webhook's secret.
              </DialogDescription>
            </DialogHeader>
            {secret && <SecretNotice name={secret.name} value={secret.value} onDone={() => setSecret(null)} />}
            {hooks.isError && <ErrorNotice error={hooks.error} />}
            <WebhookList base={base} projectId={projectId} hooks={hooks.data} envs={envs.data ?? []}
              onEdit={(hook) => setView({ mode: "edit", hook })}
              onDeliveries={(hook) => setView({ mode: "deliveries", hook })}
              onSecret={setSecret} />
            <DialogFooter className="sm:justify-start">
              <Button size="sm" onClick={() => { setSecret(null); setView({ mode: "edit" }) }}><Plus /> Add webhook</Button>
            </DialogFooter>
          </>
        )}
        {view.mode === "edit" && (
          <WebhookForm base={base} projectId={projectId} hook={view.hook} envs={envs.data ?? []}
            onBack={() => setView({ mode: "list" })}
            onSaved={(saved) => {
              if (saved.secret) setSecret({ name: saved.name, value: saved.secret })
              setView({ mode: "list" })
            }} />
        )}
        {view.mode === "deliveries" && (
          <Deliveries base={base} hook={view.hook} onBack={() => setView({ mode: "list" })} />
        )}
      </DialogContent>
    </Dialog>
  )
}

function SecretNotice({ name, value, onDone }: { name: string; value: string; onDone: () => void }) {
  return (
    <div className="grid gap-2 rounded-md border border-warning/40 bg-warning/10 p-3 text-sm">
      <p className="font-medium">Signing secret for {name}</p>
      <p className="text-muted-foreground text-xs">
        Copy it now: it won't be shown again. Verify each call by computing HMAC-SHA256 over
        <code className="mx-1">X-Aduana-Timestamp + "." + body</code> with this secret, and comparing it with
        <code className="mx-1">X-Aduana-Signature</code>.
      </p>
      <div className="flex items-center gap-2">
        <Input readOnly value={value} className="font-mono text-xs" onFocus={(e) => e.target.select()} />
        <Button variant="outline" size="icon" aria-label="Copy secret" onClick={() => {
          void navigator.clipboard.writeText(value).then(() => toast.success("Secret copied"))
        }}><Copy /></Button>
        <Button variant="ghost" size="sm" onClick={onDone}>Done</Button>
      </div>
    </div>
  )
}

function statusBadge(status: string) {
  switch (status) {
    case "delivered": return <Badge variant="secondary">Delivered</Badge>
    case "failed": return <Badge variant="destructive">Failed</Badge>
    case "pending": return <Badge variant="outline">Pending</Badge>
  }
  return null
}

function WebhookList({ base, projectId, hooks, envs, onEdit, onDeliveries, onSecret }: {
  base: string; projectId: string; hooks?: Webhook[]; envs: Environment[]
  onEdit: (h: Webhook) => void; onDeliveries: (h: Webhook) => void; onSecret: (s: { name: string; value: string }) => void
}) {
  const queryClient = useQueryClient()
  const refresh = () => queryClient.invalidateQueries({ queryKey: ["webhooks", projectId] })
  const toggle = useMutation({
    mutationFn: (h: Webhook) => api.patch<Webhook>(`${base}/${h.id}`, { ...settings(h), enabled: !h.enabled }),
    onSuccess: refresh, onError: (e) => toast.error(e.message),
  })
  const remove = useMutation({
    mutationFn: (h: Webhook) => api.delete(`${base}/${h.id}`),
    onSuccess: refresh, onError: (e) => toast.error(e.message),
  })
  const test = useMutation({
    mutationFn: (h: Webhook) => api.post(`${base}/${h.id}/test`),
    onSuccess: () => { toast.success("Test ping queued"); void refresh() }, onError: (e) => toast.error(e.message),
  })
  const rotate = useMutation({
    mutationFn: (h: Webhook) => api.post<Webhook>(`${base}/${h.id}/rotate-secret`),
    onSuccess: (h) => { if (h.secret) onSecret({ name: h.name, value: h.secret }) }, onError: (e) => toast.error(e.message),
  })
  const [confirming, setConfirming] = useState<string | null>(null)
  if (!hooks) return null
  if (hooks.length === 0) return <p className="text-muted-foreground text-sm">No webhooks yet.</p>
  const envName = (id: string) => envs.find((e) => e.id === id)?.name ?? "removed environment"
  return (
    <ul className="grid gap-2">
      {hooks.map((h) => (
        <li key={h.id} className="grid gap-1 rounded-md border px-3 py-2 text-sm">
          <div className="flex items-center gap-2">
            <Switch checked={h.enabled} aria-label={`${h.enabled ? "Disable" : "Enable"} ${h.name}`}
              disabled={toggle.isPending} onCheckedChange={() => toggle.mutate(h)} />
            <span className="font-medium">{h.name}</span>
            {statusBadge(h.lastStatus)}
            <div className="ml-auto flex items-center">
              <Button variant="ghost" size="icon" className="size-7" aria-label={`Send a test to ${h.name}`} title="Send test"
                disabled={test.isPending} onClick={() => test.mutate(h)}><Send /></Button>
              <Button variant="ghost" size="icon" className="size-7" aria-label={`Recent deliveries of ${h.name}`} title="Recent deliveries"
                onClick={() => onDeliveries(h)}><RotateCw /></Button>
              <Button variant="ghost" size="icon" className="size-7" aria-label={`New secret for ${h.name}`} title="New signing secret"
                disabled={rotate.isPending} onClick={() => rotate.mutate(h)}><KeyRound /></Button>
              <Button variant="ghost" size="icon" className="size-7" aria-label={`Edit ${h.name}`} title="Edit"
                onClick={() => onEdit(h)}><Pencil /></Button>
              {confirming === h.id ? (
                <Button variant="destructive" size="sm" disabled={remove.isPending} onClick={() => remove.mutate(h)}>Delete</Button>
              ) : (
                <Button variant="ghost" size="icon" className="size-7" aria-label={`Delete ${h.name}`} title="Delete"
                  onClick={() => setConfirming(h.id)}><Trash2 /></Button>
              )}
            </div>
          </div>
          <p className="text-muted-foreground truncate font-mono text-xs" title={h.url}><span className="font-semibold">{h.method}</span> {h.url}</p>
          <p className="text-muted-foreground text-xs">
            {h.events.map((e) => EVENTS.find((x) => x.id === e)?.label ?? e).join(", ")}
            {" · "}
            {h.environmentIds.length === 0 ? "every environment" : h.environmentIds.map(envName).join(", ")}
            {" · "}
            {h.method}{h.body ? ", custom body" : ""}{h.headers.length > 0 ? `, ${h.headers.length} ${h.headers.length === 1 ? "header" : "headers"}` : ""}
          </p>
        </li>
      ))}
    </ul>
  )
}

function WebhookForm({ base, projectId, hook, envs, onBack, onSaved }: {
  base: string; projectId: string; hook?: Webhook; envs: Environment[]; onBack: () => void; onSaved: (h: Webhook) => void
}) {
  const queryClient = useQueryClient()
  const [name, setName] = useState(hook?.name ?? "")
  const [url, setUrl] = useState(hook?.url ?? "")
  const [events, setEvents] = useState<WebhookEvent[]>(hook?.events ?? ["pre_deploy", "post_deploy"])
  const [envIds, setEnvIds] = useState<string[]>(hook?.environmentIds ?? [])
  const [method, setMethod] = useState<WebhookMethod>(hook?.method ?? "POST")
  const [params, setParams] = useState<WebhookParam[]>(hook?.params ?? [])
  // saved marks secret headers whose value stays on the server.
  const [headers, setHeaders] = useState<(WebhookHeader & { saved?: boolean })[]>(
    hook?.headers.map((h) => ({ ...h, saved: h.secret })) ?? [])
  const [body, setBody] = useState(hook?.body ?? "")
  const save = useMutation({
    mutationFn: () => {
      const payload = {
        name, url, events, environmentIds: envIds, enabled: hook?.enabled ?? true, method, body: method === "GET" ? "" : body,
        params: params.filter((p) => p.name || p.value),
        headers: headers.filter((h) => h.name || h.value).map(({ name, value, secret }) => ({ name, value, secret })),
      }
      return hook ? api.patch<Webhook>(`${base}/${hook.id}`, payload) : api.post<Webhook>(base, payload)
    },
    onSuccess: async (saved) => {
      await queryClient.invalidateQueries({ queryKey: ["webhooks", projectId] })
      onSaved(saved)
    },
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    save.mutate()
  }
  const toggle = <T,>(list: T[], v: T, on: boolean) => (on ? [...list, v] : list.filter((x) => x !== v))
  return (
    <form onSubmit={submit} className="grid gap-4">
      <DialogHeader>
        <DialogTitle className="flex items-center gap-2">
          <Button type="button" variant="ghost" size="icon" className="size-7" aria-label="Back" onClick={onBack}><ArrowLeft /></Button>
          {hook ? `Edit ${hook.name}` : "Add webhook"}
        </DialogTitle>
        <DialogDescription>Any 2xx answer counts as delivered; others are retried for about two hours.</DialogDescription>
      </DialogHeader>
      {save.error && <ErrorNotice error={save.error} />}
      <div className="grid gap-2">
        <Label htmlFor="webhook-name">Name</Label>
        <Input id="webhook-name" autoFocus required maxLength={64} value={name} onChange={(e) => setName(e.target.value)} />
      </div>
      <div className="grid gap-2">
        <Label htmlFor="webhook-url">URL</Label>
        <div className="flex gap-2">
          <Select value={method} onValueChange={(v) => setMethod(v as WebhookMethod)}>
            <SelectTrigger className="w-28" aria-label="Method"><SelectValue /></SelectTrigger>
            <SelectContent><SelectGroup>{METHODS.map((m) => <SelectItem key={m} value={m}>{m}</SelectItem>)}</SelectGroup></SelectContent>
          </Select>
          <Input id="webhook-url" required type="url" maxLength={2048} placeholder="https://ci.example.com/hooks/aduana"
            value={url} onChange={(e) => setUrl(e.target.value)} />
        </div>
      </div>
      <fieldset className="grid gap-2">
        <legend className="mb-2 text-sm font-medium">Events</legend>
        {EVENTS.map((ev) => (
          <label key={ev.id} className="flex items-start gap-2 text-sm">
            <Checkbox className="mt-0.5" checked={events.includes(ev.id)}
              onCheckedChange={(v) => setEvents(toggle(events, ev.id, v === true))} />
            <span><span className="font-medium">{ev.label}</span><span className="text-muted-foreground block text-xs">{ev.help}</span></span>
          </label>
        ))}
      </fieldset>
      <fieldset className="grid gap-2">
        <legend className="mb-2 text-sm font-medium">Environments</legend>
        <label className="flex items-center gap-2 text-sm">
          <Checkbox checked={envIds.length === 0} onCheckedChange={(v) => { if (v === true) setEnvIds([]) }} />
          Every environment, including ones added later
        </label>
        {envs.map((env) => (
          <label key={env.id} className="flex items-center gap-2 text-sm">
            <Checkbox checked={envIds.includes(env.id)} onCheckedChange={(v) => setEnvIds(toggle(envIds, env.id, v === true))} />
            {env.name}
          </label>
        ))}
      </fieldset>
      <fieldset className="grid gap-2">
        <legend className="mb-2 text-sm font-medium">Query parameters</legend>
        {params.map((p, i) => (
          <div key={i} className="flex gap-2">
            <Input aria-label="Parameter name" placeholder="name" value={p.name}
              onChange={(e) => setParams(params.map((x, j) => (j === i ? { ...x, name: e.target.value } : x)))} />
            <Input aria-label="Parameter value" placeholder="value or {{app.name}}" value={p.value}
              onChange={(e) => setParams(params.map((x, j) => (j === i ? { ...x, value: e.target.value } : x)))} />
            <Button type="button" variant="ghost" size="icon" aria-label="Remove parameter"
              onClick={() => setParams(params.filter((_, j) => j !== i))}><X /></Button>
          </div>
        ))}
        <Button type="button" variant="outline" size="sm" className="justify-self-start"
          onClick={() => setParams([...params, { name: "", value: "" }])}><Plus /> Add parameter</Button>
      </fieldset>
      <fieldset className="grid gap-2">
        <legend className="mb-2 text-sm font-medium">Headers</legend>
        {headers.length > 0 && (
          <p className="text-muted-foreground text-xs">Hide credentials such as Authorization or API keys: they're stored encrypted and never shown again.</p>
        )}
        {headers.map((h, i) => {
          const set = (patch: Partial<WebhookHeader>) => setHeaders(headers.map((x, j) => (j === i ? { ...x, ...patch } : x)))
          // Showing a saved secret would send it empty: it needs its value typed again first.
          const locked = h.secret && h.saved && h.value === ""
          return (
            <div key={i} className="flex gap-2">
              <Input aria-label="Header name" placeholder="Authorization" value={h.name} onChange={(e) => set({ name: e.target.value })} />
              <Input aria-label={`${h.name || "Header"} value`} type={h.secret ? "password" : "text"} autoComplete="off"
                placeholder={h.saved ? "Saved, leave empty to keep" : "value"} value={h.value} onChange={(e) => set({ value: e.target.value })} />
              <Button type="button" variant={h.secret ? "secondary" : "ghost"} size="icon" disabled={locked}
                aria-pressed={h.secret} aria-label={h.secret ? "Hidden value: show it" : "Hide this value"}
                title={locked ? "Enter the value again to stop hiding it" : h.secret ? "Hidden after saving" : "Hide after saving"}
                onClick={() => set({ secret: !h.secret })}>{h.secret ? <EyeOff /> : <Eye />}</Button>
              <Button type="button" variant="ghost" size="icon" aria-label="Remove header"
                onClick={() => setHeaders(headers.filter((_, j) => j !== i))}><X /></Button>
            </div>
          )
        })}
        <Button type="button" variant="outline" size="sm" className="justify-self-start"
          onClick={() => setHeaders([...headers, { name: "", value: "", secret: false }])}><Plus /> Add header</Button>
      </fieldset>
      {method !== "GET" && (
        <div className="grid gap-2">
          <Label htmlFor="webhook-body">Body</Label>
          <Textarea id="webhook-body" rows={5} className="font-mono text-xs" maxLength={16384}
            placeholder={'Leave empty to send the event as JSON. Or write your own, e.g.\n{"text": "{{app.name}} {{deploy.status}} in {{environment.name}}"}'}
            value={body} onChange={(e) => setBody(e.target.value)} />
          <p className="text-muted-foreground text-xs">
            Sent as JSON unless a Content-Type header says otherwise. In JSON, put text placeholders inside quotes; they're escaped for you.
            Placeholders: {PLACEHOLDERS.map((p) => <code key={p} className="mr-1">{`{{${p}}}`}</code>)}
          </p>
        </div>
      )}
      <DialogFooter>
        <Button type="button" variant="ghost" onClick={onBack}>Cancel</Button>
        <Button type="submit" disabled={save.isPending || events.length === 0}>{hook ? "Save" : "Add webhook"}</Button>
      </DialogFooter>
    </form>
  )
}

function describe(d: WebhookDelivery) {
  if (d.event === "ping") return "Test ping"
  const what = [d.payload.app?.name, d.payload.environment?.name].filter(Boolean).join(" in ")
  const kind = d.payload.deploy?.kind ?? "deploy"
  const label = d.event === "pre_deploy" ? `${kind} started` : `${kind} ${d.payload.deploy?.status ?? "finished"}`
  return `${label.charAt(0).toUpperCase()}${label.slice(1).replace("_", " ")}${what ? ` · ${what}` : ""}`
}

function Deliveries({ base, hook, onBack }: { base: string; hook: Webhook; onBack: () => void }) {
  const queryClient = useQueryClient()
  const key = ["webhook-deliveries", hook.id]
  const list = useQuery({
    queryKey: key, refetchInterval: 5000,
    queryFn: () => api.get<{ deliveries: WebhookDelivery[] }>(`${base}/${hook.id}/deliveries`).then((r) => r.deliveries),
  })
  const redeliver = useMutation({
    mutationFn: (d: WebhookDelivery) => api.post(`${base}/${hook.id}/deliveries/${d.id}/redeliver`),
    onSuccess: () => { toast.success("Queued again"); void queryClient.invalidateQueries({ queryKey: key }) },
    onError: (e) => toast.error(e.message),
  })
  return (
    <div className="grid gap-4">
      <DialogHeader>
        <DialogTitle className="flex items-center gap-2">
          <Button type="button" variant="ghost" size="icon" className="size-7" aria-label="Back" onClick={onBack}><ArrowLeft /></Button>
          Recent deliveries of {hook.name}
        </DialogTitle>
        <DialogDescription>The last 50 calls, newest first.</DialogDescription>
      </DialogHeader>
      {list.isError && <ErrorNotice error={list.error} />}
      {list.data?.length === 0 && <p className="text-muted-foreground text-sm">Nothing sent yet.</p>}
      <ul className="grid max-h-[60vh] gap-1 overflow-y-auto">
        {list.data?.map((d) => (
          <li key={d.id} className="flex items-center gap-2 rounded-md border px-3 py-2 text-sm">
            {statusBadge(d.status)}
            <div className="min-w-0 flex-1">
              <p className="truncate">{describe(d)}</p>
              <p className="text-muted-foreground truncate text-xs" title={d.lastError}>
                {timeAgo(d.createdAt)}
                {d.responseCode !== null && ` · HTTP ${d.responseCode}`}
                {d.attempts > 1 && ` · ${d.attempts} attempts`}
                {d.status === "pending" && d.nextAttemptAt && d.attempts > 0 && ` · retrying ${timeAgo(d.nextAttemptAt)}`}
                {d.status !== "delivered" && d.lastError && ` · ${d.lastError}`}
              </p>
            </div>
            {d.status !== "pending" && (
              <Button variant="ghost" size="sm" disabled={redeliver.isPending} onClick={() => redeliver.mutate(d)}>Redeliver</Button>
            )}
          </li>
        ))}
      </ul>
    </div>
  )
}
