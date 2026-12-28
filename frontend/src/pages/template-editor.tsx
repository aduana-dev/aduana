import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { ReactFlowProvider } from "@xyflow/react"
import { Check, ChevronRight, CircleAlert, Eye, Plus, Settings2, Trash2, TriangleAlert, Upload, Users } from "lucide-react"
import { Spinner } from "@/components/ui/spinner"
import { useCallback, useEffect, useRef, useState, type FormEvent } from "react"
import { Link, useParams } from "react-router-dom"
import { toast } from "@yusufceng1z/ding-react"
import { FileCode } from "lucide-react"
import { TemplateManifestsDialog } from "@/components/manifests-dialog"
import { can, useMe } from "@/lib/auth"

import { ErrorNotice } from "@/components/page"
import { RadioCards } from "@/components/deploy-strategy-settings"
import { TemplateCanvas, type NewServiceKind } from "@/components/template-canvas"
import { TemplateRepoField, TemplateServicePanel, TemplateVolumeDialog } from "@/components/template-service-panel"
import { ConfigFileDialog, type ConfigFileAt } from "@/components/config-file-dialog"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Combobox } from "@/components/ui/combobox"
import { SidebarTrigger } from "@/components/ui/sidebar"
import { Skeleton } from "@/components/ui/skeleton"
import { Textarea } from "@/components/ui/textarea"
import { api, type VersionImportance, type DirectoryUser, type Team, type Template, type TemplateDoc, type TemplateGrant, type TemplateProblem, type TemplateService } from "@/lib/api"
import { deleteService, nameFromSource, newService, renameService, uniqueName } from "@/lib/templates"
import { useTemplate } from "@/pages/template"

type SaveState = "saved" | "pending" | "saving" | "error"

// useDraft keeps the editor's copy of the draft and saves it a moment after each edit,
// and when the page closes. The server answers with what keeps it from being published.
function useDraftAutosave(id: string, initial: TemplateDoc, initialProblems: TemplateProblem[]) {
  const [doc, setDoc] = useState(initial)
  const [problems, setProblems] = useState(initialProblems)
  const [state, setState] = useState<SaveState>("saved")
  const saved = useRef(JSON.stringify(initial))
  const latest = useRef(doc)
  latest.current = doc
  const flush = useCallback(async () => {
    const body = JSON.stringify(latest.current)
    if (body === saved.current) return
    setState("saving")
    try {
      const r = await api.put<{ problems: TemplateProblem[] }>(`/templates/${id}/draft`, { doc: latest.current })
      saved.current = body
      setProblems(r.problems)
      setState(JSON.stringify(latest.current) === body ? "saved" : "pending")
    } catch (e) {
      setState("error")
      toast.error((e as Error).message)
    }
  }, [id])
  useEffect(() => {
    if (JSON.stringify(doc) === saved.current) return
    setState("pending")
    const t = setTimeout(() => void flush(), 800)
    return () => clearTimeout(t)
  }, [doc, flush])
  useEffect(() => () => { void flush() }, [flush])
  return { doc, setDoc, problems, state, flush }
}

export function TemplateEditorPage() {
  const { id = "" } = useParams()
  const detail = useTemplate(id)
  if (detail.isError) return <div className="p-8"><ErrorNotice error={detail.error} /></div>
  if (!detail.data) return <div className="p-8"><Skeleton className="h-96" /></div>
  if (!detail.data.template.canManage || !detail.data.draft) {
    return <div className="p-8"><ErrorNotice error={new Error("Only the template's owner and its managers can edit it.")} /></div>
  }
  return <Editor key={id} template={detail.data.template} draft={detail.data.draft} problems={detail.data.problems ?? []} />
}

function Editor({ template, draft, problems: initialProblems }: { template: Template; draft: TemplateDoc; problems: TemplateProblem[] }) {
  const queryClient = useQueryClient()
  const me = useMe()
  const [showManifests, setShowManifests] = useState(false)
  const { doc, setDoc, problems, state, flush } = useDraftAutosave(template.id, draft, initialProblems)
  const [selected, setSelected] = useState<string | null>(null)
  const [volumeFor, setVolumeFor] = useState<string | null>(null)
  const [fileFor, setFileFor] = useState<{ key: string; at: ConfigFileAt } | null>(null)
  const fileService = doc.services.find((s) => s.key === fileFor?.key) ?? null
  const [adding, setAdding] = useState<{ kind: NewServiceKind; at: { x: number; y: number } } | null>(null)
  const [info, setInfo] = useState(false)
  const [access, setAccess] = useState(false)
  const [publishing, setPublishing] = useState(false)
  const service = doc.services.find((s) => s.key === selected) ?? null
  const update = (s: TemplateService) => setDoc((d) => ({ services: d.services.map((x) => (x.key === s.key ? s : x)) }))
  const remove = (key: string) => { setDoc((d) => deleteService(d, key)); if (selected === key) setSelected(null) }

  useEffect(() => {
    const prev = document.title
    document.title = `${template.name} · Template | Aduana`
    return () => { document.title = prev }
  }, [template.name])

  return (
    <div className="bg-sidebar flex h-svh flex-col">
      <header className="flex flex-wrap items-center gap-1.5 px-3 py-2 md:pl-4">
        <SidebarTrigger className="md:hidden" />
        <span aria-hidden className="bg-border mx-1 h-4 w-px md:hidden" />
        <nav aria-label="Breadcrumb" className="flex min-w-0 items-center gap-1 text-sm">
          <Link to="/templates" className="text-muted-foreground hover:text-foreground transition-colors">Templates</Link>
          <ChevronRight aria-hidden className="text-muted-foreground size-3.5" />
          <h1 className="truncate font-semibold tracking-tight">{template.name}</h1>
        </nav>
        <Button variant="ghost" size="icon" className="size-8" aria-label="Template details" title="Name, description and icon" onClick={() => setInfo(true)}><Settings2 /></Button>
        <span className="text-muted-foreground ml-1 flex items-center gap-1.5 text-xs">
          {state === "saving" ? <><Spinner className="size-3.5" aria-hidden="true" /> Saving</>
            : state === "pending" ? "Unsaved changes"
            : state === "error" ? <span className="text-destructive">Not saved</span>
            : <><Check className="size-3.5" /> Draft saved</>}
        </span>
        <div className="ml-auto flex items-center gap-1">
          <Popover>
            <PopoverTrigger asChild>
              <Button variant="ghost" size="sm" className={problems.length ? "text-warning" : ""}>
                {problems.length ? <TriangleAlert /> : <Check />} {problems.length ? `${problems.length} to fix` : "Ready to publish"}
              </Button>
            </PopoverTrigger>
            <PopoverContent align="end" className="w-96">
              {problems.length === 0 ? (
                <p className="text-sm">Nothing keeps this draft from being published.</p>
              ) : (
                <ul className="grid gap-2 text-sm">
                  {problems.map((p, i) => (
                    <li key={i}>
                      <button type="button" className="hover:bg-muted flex w-full gap-2 rounded px-1 py-0.5 text-left" disabled={!p.service} onClick={() => p.service && setSelected(p.service)}>
                        <CircleAlert className="mt-0.5 size-4 shrink-0 text-warning" />{p.message}
                      </button>
                    </li>
                  ))}
                </ul>
              )}
            </PopoverContent>
          </Popover>
          <Button variant="ghost" size="sm" asChild><Link to={`/templates/${template.id}`}><Eye /> View</Link></Button>
          <Button variant="ghost" size="sm" onClick={() => setAccess(true)}><Users /> Access</Button>
          {can(me.data, "manifest:read") && (
            <Button variant="ghost" size="sm" onClick={async () => { await flush(); setShowManifests(true) }}><FileCode /> Manifests</Button>
          )}
          <TemplateManifestsDialog templateId={template.id} draft open={showManifests} onClose={() => setShowManifests(false)} />
          <Button size="sm" disabled={problems.length > 0 || state === "error"} onClick={async () => { await flush(); setPublishing(true) }}>
            <Upload /> Publish
          </Button>
        </div>
      </header>
      <div className="flex min-h-0 flex-1 px-2 pb-2">
        <main className="bg-background relative flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden rounded-xl border">
          <ReactFlowProvider>
            <TemplateCanvas doc={doc} problems={problems} selected={selected} onSelect={(k) => { setSelected(k); setVolumeFor(null) }}
              onChange={setDoc} onAdd={(kind, at) => setAdding({ kind, at })} onDelete={remove} onOpenVolume={setVolumeFor}
              onOpenConfigFile={(key, at) => setFileFor({ key, at })} />
          </ReactFlowProvider>
          {doc.services.length === 0 && (
            <div className="pointer-events-none absolute inset-0 flex items-center justify-center p-6">
              <div className="bg-card pointer-events-auto grid max-w-sm gap-3 rounded-xl border p-6 text-center shadow-sm">
                <p className="font-medium">Add the template's first service</p>
                <p className="text-muted-foreground text-sm">Right-click the canvas to add services from an image or a repo, then drag from one to another to connect them.</p>
                <div className="flex justify-center gap-2">
                  <Button size="sm" onClick={() => setAdding({ kind: "image", at: { x: 0, y: 0 } })}><Plus /> From an image</Button>
                  <Button size="sm" variant="outline" onClick={() => setAdding({ kind: "repo", at: { x: 0, y: 0 } })}><Plus /> From a repo</Button>
                </div>
              </div>
            </div>
          )}
        </main>
      </div>
      <TemplateServicePanel templateId={template.id} doc={doc} service={service} problems={problems.filter((p) => p.service === selected)}
        onChange={update} onRename={(name) => service && setDoc((d) => renameService(d, service.key, name))}
        onDelete={() => service && remove(service.key)} onClose={() => setSelected(null)} onOpenVolume={() => service && setVolumeFor(service.key)} />
      <TemplateVolumeDialog service={doc.services.find((s) => s.key === volumeFor) ?? null} onChange={update} onClose={() => setVolumeFor(null)} />
      <ConfigFileDialog owner={fileService?.name ?? ""} files={fileService?.spec.configFiles ?? []} at={fileService ? fileFor!.at : null}
        volumePath={fileService?.spec.volume?.mountPath} canWrite
        onSave={(configFiles) => { if (fileService) update({ ...fileService, spec: { ...fileService.spec, configFiles } }) }}
        onSwitch={(at) => setFileFor((f) => f && { ...f, at })} onClose={() => setFileFor(null)} />
      <AddServiceDialog templateId={template.id} adding={adding} onClose={() => setAdding(null)}
        onAdd={(s) => { setDoc((d) => ({ services: [...d.services, { ...s, name: uniqueName(d, s.name) }] })); setSelected(s.key) }} />
      <TemplateInfoDialog open={info} onOpenChange={setInfo} template={template}
        onSaved={() => Promise.all([queryClient.invalidateQueries({ queryKey: ["template", template.id] }), queryClient.invalidateQueries({ queryKey: ["templates"] })])} />
      <TemplateAccessDialog open={access} onOpenChange={setAccess} templateId={template.id} />
      <PublishDialog open={publishing} onOpenChange={setPublishing} template={template}
        onPublished={() => Promise.all([queryClient.invalidateQueries({ queryKey: ["template", template.id] }), queryClient.invalidateQueries({ queryKey: ["templates"] })])} />
    </div>
  )
}

function AddServiceDialog({ templateId, adding, onClose, onAdd }: {
  templateId: string
  adding: { kind: NewServiceKind; at: { x: number; y: number } } | null; onClose: () => void; onAdd: (s: TemplateService) => void
}) {
  const [source, setSource] = useState("")
  const [branch, setBranch] = useState("")
  const [name, setName] = useState("")
  useEffect(() => { if (adding) { setSource(""); setBranch(""); setName("") } }, [adding])
  const repo = adding?.kind === "repo"
  const finalName = name.trim() || nameFromSource(source)
  const submit = (e: FormEvent) => {
    e.preventDefault()
    if (!adding || !source.trim()) return
    onAdd(newService(adding.kind, finalName, adding.at, repo ? { url: source.trim(), branch: branch.trim() } : { image: source.trim() }))
    onClose()
  }
  return (
    <Dialog open={!!adding} onOpenChange={(v) => !v && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <form onSubmit={submit} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>{repo ? "Add a service from a repo" : "Add a service from an image"}</DialogTitle>
            <DialogDescription>{repo ? "It's built in the cluster when the template is deployed." : "Any image that runs as a normal user."}</DialogDescription>
          </DialogHeader>
          {repo ? (
            <>
              <TemplateRepoField key={String(adding?.at.x) + String(adding?.at.y)} templateId={templateId} url={source} onUrl={setSource} />
              <div className="grid gap-2">
                <Label htmlFor="svc-branch">Branch</Label>
                <Input id="svc-branch" className="sm:w-1/2" value={branch} onChange={(e) => setBranch(e.target.value)} placeholder="Asked at deploy" />
              </div>
            </>
          ) : (
            <div className="grid gap-2">
              <Label htmlFor="svc-source">Image</Label>
              <Input id="svc-source" autoFocus value={source} onChange={(e) => setSource(e.target.value)} placeholder="rabbitmq:4-management" />
            </div>
          )}
          <div className="grid gap-2">
            <Label htmlFor="svc-name">Service name</Label>
            <Input id="svc-name" value={name} onChange={(e) => setName(e.target.value)} placeholder={source ? nameFromSource(source) : "rabbitmq"} />
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose}>Cancel</Button>
            <Button type="submit" disabled={!source.trim()}>Add service</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function TemplateInfoDialog({ open, onOpenChange, template, onSaved }: { open: boolean; onOpenChange: (v: boolean) => void; template: Template; onSaved: () => void }) {
  const [form, setForm] = useState({ name: template.name, description: template.description, category: template.category, iconUrl: template.iconUrl })
  useEffect(() => { if (open) setForm({ name: template.name, description: template.description, category: template.category, iconUrl: template.iconUrl }) }, [open, template])
  const save = useMutation({
    mutationFn: () => api.patch(`/templates/${template.id}`, form),
    onSuccess: () => { onSaved(); onOpenChange(false) },
    onError: (e) => toast.error(e.message),
  })
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-lg">
        <form onSubmit={(e) => { e.preventDefault(); save.mutate() }} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>Template details</DialogTitle>
            <DialogDescription>What people see in the marketplace. It changes at once, without publishing.</DialogDescription>
          </DialogHeader>
          <div className="grid gap-2"><Label htmlFor="ti-name">Name</Label><Input id="ti-name" value={form.name} maxLength={60} onChange={(e) => setForm({ ...form, name: e.target.value })} /></div>
          <div className="grid gap-2"><Label htmlFor="ti-desc">Description</Label><Textarea id="ti-desc" value={form.description} onChange={(e) => setForm({ ...form, description: e.target.value })} /></div>
          <div className="grid gap-2"><Label htmlFor="ti-cat">Category</Label><Input id="ti-cat" value={form.category} maxLength={40} onChange={(e) => setForm({ ...form, category: e.target.value })} /></div>
          <div className="grid gap-2">
            <Label htmlFor="ti-icon">Icon URL</Label>
            <Input id="ti-icon" value={form.iconUrl} placeholder="https://example.com/logo.svg" onChange={(e) => setForm({ ...form, iconUrl: e.target.value })} />
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>Cancel</Button>
            <Button type="submit" disabled={!form.name.trim() || save.isPending}>Save</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function PublishDialog({ open, onOpenChange, template, onPublished }: { open: boolean; onOpenChange: (v: boolean) => void; template: Template; onPublished: () => void }) {
  const [notes, setNotes] = useState("")
  const [importance, setImportance] = useState<VersionImportance>("normal")
  useEffect(() => { if (open) { setNotes(""); setImportance("normal") } }, [open])
  const publish = useMutation({
    mutationFn: () => api.post<{ version: number }>(`/templates/${template.id}/publish`, { notes, importance }),
    onSuccess: (r) => { toast.success(`Published version ${r.version} of ${template.name}`); onPublished(); onOpenChange(false) },
    onError: (e) => toast.error(e.message),
  })
  const next = template.latestVersion + 1
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-lg">
        <form onSubmit={(e) => { e.preventDefault(); publish.mutate() }} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>Publish version {next}</DialogTitle>
            <DialogDescription>
              {template.latestVersion === 0
                ? "People you give access to can deploy it from the marketplace."
                : "New deploys use this version. Apps already deployed from earlier versions keep running as they are."}
            </DialogDescription>
          </DialogHeader>
          <div className="grid gap-2">
            <Label htmlFor="pub-notes">What changed</Label>
            <Textarea id="pub-notes" autoFocus value={notes} onChange={(e) => setNotes(e.target.value)} placeholder={template.latestVersion === 0 ? "First version" : "Upgraded RabbitMQ to 4.1"} />
            {template.latestVersion > 0 && <p className="text-muted-foreground text-xs">Apps on older versions see these notes with the notice.</p>}
          </div>
          {template.latestVersion > 0 && (
            <RadioCards label="How strongly to suggest it" value={importance} onChange={setImportance} options={[
              { value: "normal", title: "Normal", description: "A quiet notice on older deploys." },
              { value: "recommended", title: "Recommended", description: "The notice stands out." },
              { value: "urgent", title: "Urgent", description: "Also on each environment's top bar until taken or dismissed." },
            ]} />
          )}
          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>Cancel</Button>
            <Button type="submit" disabled={publish.isPending}><Upload /> Publish</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

type GrantDraft = Pick<TemplateGrant, "kind" | "id" | "name" | "level"> & { email?: string }

// TemplateAccessDialog sets who sees the template and who may change it.
function TemplateAccessDialog({ open, onOpenChange, templateId }: { open: boolean; onOpenChange: (v: boolean) => void; templateId: string }) {
  const queryClient = useQueryClient()
  const current = useQuery({
    queryKey: ["template-access", templateId], enabled: open,
    queryFn: () => api.get<{ visibility: "everyone" | "restricted"; grants: TemplateGrant[] }>(`/templates/${templateId}/access`),
  })
  const teams = useQuery({ queryKey: ["teams"], enabled: open, queryFn: () => api.get<{ teams: Team[] }>("/teams").then((r) => r.teams) })
  const users = useQuery({ queryKey: ["user-directory"], enabled: open, queryFn: () => api.get<{ users: DirectoryUser[] }>("/user-directory").then((r) => r.users) })
  const [visibility, setVisibility] = useState<"everyone" | "restricted">("restricted")
  const [grants, setGrants] = useState<GrantDraft[]>([])
  const [adding, setAdding] = useState("")
  useEffect(() => {
    if (open && current.data) { setVisibility(current.data.visibility); setGrants(current.data.grants) }
  }, [open, current.data])
  const save = useMutation({
    mutationFn: () => api.put(`/templates/${templateId}/access`, { visibility, grants: grants.map(({ kind, id, level }) => ({ kind, id, level })) }),
    onSuccess: async () => {
      await Promise.all([queryClient.invalidateQueries({ queryKey: ["template-access", templateId] }), queryClient.invalidateQueries({ queryKey: ["template", templateId] })])
      toast.success("Access saved")
      onOpenChange(false)
    },
    onError: (e) => toast.error(e.message),
  })
  const has = (kind: string, id: string) => grants.some((g) => g.kind === kind && g.id === id)
  const add = (value: string) => {
    const [kind, id] = value.split(":") as ["team" | "user", string]
    const name = kind === "team" ? teams.data?.find((t) => t.id === id)?.name : users.data?.find((u) => u.id === id)?.displayName
    const email = kind === "user" ? users.data?.find((u) => u.id === id)?.email : undefined
    setGrants([...grants, { kind, id, name: name || email || id, email, level: "use" }])
    setAdding("")
  }
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>Who can use this template</DialogTitle>
          <DialogDescription>Its owner and admins can always change it. Using it also needs permission to create apps in the environment.</DialogDescription>
        </DialogHeader>
        <RadioCards label="Visibility" value={visibility} onChange={setVisibility} options={[
          { value: "everyone", title: "Everyone", description: "Anyone signed in can find and deploy it." },
          { value: "restricted", title: "Only those listed", description: "Only the teams and people below." },
        ]} />
        <div className="grid gap-2">
          <Label>Teams and people</Label>
          {grants.length === 0 && <p className="text-muted-foreground text-sm">Nobody yet.</p>}
          <ul className="grid gap-1">
            {grants.map((g, i) => (
              <li key={`${g.kind}:${g.id}`} className="flex items-center gap-2 rounded-md border px-3 py-1.5 text-sm">
                <span className="text-muted-foreground w-12 text-xs">{g.kind === "team" ? "Team" : "Person"}</span>
                <span className="min-w-0 flex-1 truncate" title={g.email}>{g.name}</span>
                <Select value={g.level} onValueChange={(level) => setGrants(grants.map((x, j) => (j === i ? { ...x, level: level as GrantDraft["level"] } : x)))}>
                  <SelectTrigger size="sm" className="w-32"><SelectValue /></SelectTrigger>
                  <SelectContent>
                    <SelectGroup>
                      <SelectItem value="use">Can use</SelectItem>
                      <SelectItem value="manage">Can manage</SelectItem>
                    </SelectGroup>
                  </SelectContent>
                </Select>
                <Button variant="ghost" size="icon" className="size-8" aria-label={`Remove ${g.name}`} onClick={() => setGrants(grants.filter((_, j) => j !== i))}><Trash2 /></Button>
              </li>
            ))}
          </ul>
          <Combobox value={adding} onValueChange={add} aria-label="Add a team or person" placeholder="Add a team or person" className="w-full"
            searchPlaceholder="Search teams and people" emptyText="No team or person matches."
            groups={[
              { heading: "Teams", options: (teams.data ?? []).filter((t) => !has("team", t.id)).map((t) => ({ value: `team:${t.id}`, label: t.name })) },
              { heading: "People", options: (users.data ?? []).filter((u) => !has("user", u.id)).map((u) => ({
                value: `user:${u.id}`, text: `${u.displayName ?? ""} ${u.email}`,
                label: <>{u.displayName || u.email} <span className="text-muted-foreground">{u.email}</span></>,
              })) },
            ]} />
          <p className="text-muted-foreground text-xs">You can add teams you're in. Platform people can add any team.</p>
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={() => onOpenChange(false)}>Cancel</Button>
          <Button disabled={save.isPending || !current.data} onClick={() => save.mutate()}>Save</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
