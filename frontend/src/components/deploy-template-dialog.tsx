import { useMutation, useQuery } from "@tanstack/react-query"
import { ChevronRight, GitBranch, HardDrive, LayoutTemplate, Package, Search } from "lucide-react"
import { useEffect, useMemo, useState, type FormEvent } from "react"
import { toast } from "@yusufceng1z/ding-react"

import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Skeleton } from "@/components/ui/skeleton"
import { ApiError, api, type Template, type TemplateDetail, type TemplateService } from "@/lib/api"
import { cn } from "@/lib/utils"

export type ServiceInputs = { name: string; tag: string; branch: string; variables: Record<string, string> }
type InputProblems = { missing?: { service: string; name: string }[]; taken?: string[]; invalid?: { service: string; name: string }[] }

const namePattern = /^[a-z]([a-z0-9-]*[a-z0-9])?$/

export function imageTag(image = "") {
  if (image.includes("@")) return ""
  const last = image.slice(image.lastIndexOf("/") + 1)
  const i = last.lastIndexOf(":")
  return i >= 0 ? last.slice(i + 1) : ""
}

function isGenerated(v: string) { return /\$\{\{\s*secret\(/.test(v) }

// TemplatePicker lists the templates people may deploy, to start from one.
export function TemplatePicker({ open, onOpenChange, onPick }: { open: boolean; onOpenChange: (v: boolean) => void; onPick: (t: Template) => void }) {
  const templates = useQuery({ queryKey: ["templates"], enabled: open, queryFn: () => api.get<{ templates: Template[] }>("/templates").then((r) => r.templates) })
  const [query, setQuery] = useState("")
  useEffect(() => { if (open) setQuery("") }, [open])
  const q = query.trim().toLowerCase()
  const usable = (templates.data ?? []).filter((t) => t.latestVersion > 0 && !t.archivedAt
    && (!q || `${t.name} ${t.description} ${t.category} ${t.services.join(" ")}`.toLowerCase().includes(q)))
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>Deploy a template</DialogTitle>
          <DialogDescription>Its apps are added to this environment. Nothing goes live until you apply the changes.</DialogDescription>
        </DialogHeader>
        <div className="relative">
          <Search className="text-muted-foreground absolute top-1/2 left-2.5 size-4 -translate-y-1/2" />
          <Input autoFocus value={query} onChange={(e) => setQuery(e.target.value)} placeholder="Search templates" className="pl-8" />
        </div>
        <div className="-mx-2 grid max-h-96 gap-1 overflow-y-auto px-2">
          {templates.isPending && <Skeleton className="h-16" />}
          {templates.data && usable.length === 0 && <p className="text-muted-foreground py-6 text-center text-sm">No template to deploy{q ? " matches" : " yet"}.</p>}
          {usable.map((t) => (
            <button key={t.id} type="button" onClick={() => onPick(t)}
              className="hover:bg-muted flex items-center gap-3 rounded-lg px-3 py-2.5 text-left transition-colors">
              <span className="bg-muted flex size-9 shrink-0 items-center justify-center overflow-hidden rounded-lg border">
                {t.iconUrl ? <img src={t.iconUrl} alt="" className="size-3/5 object-contain" /> : <LayoutTemplate className="text-muted-foreground size-4" />}
              </span>
              <span className="grid min-w-0 flex-1">
                <span className="truncate text-sm font-medium">{t.name}</span>
                <span className="text-muted-foreground truncate text-xs">{t.services.join(", ")}</span>
              </span>
              {t.category && <Badge variant="secondary">{t.category}</Badge>}
              <ChevronRight className="text-muted-foreground size-4" />
            </button>
          ))}
        </div>
      </DialogContent>
    </Dialog>
  )
}

// DeployTemplateDialog asks what a template needs, names its apps, and adds them to an
// environment as changes to apply.
export function DeployTemplateDialog({ templateId, envBase, envLabel, position, onClose, onDeployed }: {
  templateId: string | null
  envBase: string // /projects/{p}/environments/{e}
  envLabel?: string
  position?: { x: number; y: number }
  onClose: () => void
  onDeployed: (apps: Record<string, string>) => void
}) {
  return (
    <Dialog open={!!templateId} onOpenChange={(v) => !v && onClose()}>
      <DialogContent className="flex max-h-[90vh] flex-col sm:max-w-2xl">
        {templateId && <DeployForm key={templateId} templateId={templateId} envBase={envBase} envLabel={envLabel} position={position} onClose={onClose} onDeployed={onDeployed} />}
      </DialogContent>
    </Dialog>
  )
}

function DeployForm({ templateId, envBase, envLabel, position, onClose, onDeployed }: {
  templateId: string; envBase: string; envLabel?: string; position?: { x: number; y: number }; onClose: () => void; onDeployed: (apps: Record<string, string>) => void
}) {
  const detail = useQuery({ queryKey: ["template", templateId], queryFn: () => api.get<TemplateDetail>(`/templates/${templateId}`) })
  const doc = detail.data?.published
  const [inputs, setInputs] = useState<Record<string, ServiceInputs>>({})
  const [problems, setProblems] = useState<InputProblems>({})
  useEffect(() => {
    if (!doc) return
    setInputs(Object.fromEntries(doc.services.map((s) => [s.key, { name: s.name, tag: imageTag(s.image), branch: s.repo?.branch ?? "", variables: {} }])))
  }, [doc])
  const set = (key: string, change: Partial<ServiceInputs>) => setInputs((cur) => ({ ...cur, [key]: { ...cur[key], ...change } }))

  const deploy = useMutation({
    mutationFn: () => api.post<{ instance: string; apps: Record<string, string> }>(`${envBase}/templates/${templateId}/deploy`, {
      services: Object.fromEntries(Object.entries(inputs).map(([k, v]) => [k, { ...v, variables: Object.fromEntries(Object.entries(v.variables).filter(([, x]) => x !== "")) }])),
      ...(position ? { position } : {}),
    }),
    onSuccess: (r) => {
      const n = Object.keys(r.apps).length
      toast.success(`Added ${n} ${n === 1 ? "app" : "apps"} from ${detail.data?.template.name}. Apply the changes to deploy them.`)
      onDeployed(r.apps)
      onClose()
    },
    onError: (e) => {
      if (e instanceof ApiError) {
        const found = e.body?.inputs as InputProblems | undefined
        if (found) setProblems(found)
      }
      toast.error(e.message)
    },
  })

  const missing = useMemo(() => {
    const out = new Set<string>()
    for (const s of doc?.services ?? []) {
      const i = inputs[s.key]
      if (!i) continue
      if (!namePattern.test(i.name)) out.add(`${s.key}:name`)
      if (s.tagInput && !i.tag.trim()) out.add(`${s.key}:tag`)
      if (s.source === "repo" && !i.branch.trim()) out.add(`${s.key}:branch`)
      for (const v of s.variables) if (!v.value.trim() && !v.optional && !(i.variables[v.name] ?? "").trim()) out.add(`${s.key}:${v.name}`)
    }
    return out
  }, [doc, inputs])
  const flagged = (key: string, name: string) =>
    problems.missing?.some((m) => m.service === key && m.name === name) || problems.invalid?.some((m) => m.service === key && m.name === name)
    || (name === "name" && problems.taken?.includes(key))

  const submit = (e: FormEvent) => { e.preventDefault(); if (missing.size === 0) deploy.mutate() }
  const t = detail.data?.template
  return (
    <form onSubmit={submit} className="flex min-h-0 flex-col gap-4">
      <DialogHeader>
        <DialogTitle>Deploy {t?.name ?? "template"}{t ? ` v${t.latestVersion}` : ""}</DialogTitle>
        <DialogDescription>
          {envLabel ? `Into ${envLabel}. ` : ""}The apps are added as changes to apply. Secrets are generated now and kept as secrets.
        </DialogDescription>
      </DialogHeader>
      <div className="-mx-6 grid min-h-0 gap-4 overflow-y-auto px-6">
        {detail.isPending && <Skeleton className="h-40" />}
        {doc?.services.map((s) => inputs[s.key] && (
          <ServiceForm key={s.key} service={s} inputs={inputs[s.key]} onChange={(c) => set(s.key, c)} flagged={(n) => !!flagged(s.key, n)}
            taken={!!problems.taken?.includes(s.key)} />
        ))}
      </div>
      <DialogFooter>
        <Button type="button" variant="outline" onClick={onClose}>Cancel</Button>
        <Button type="submit" disabled={!doc || missing.size > 0 || deploy.isPending}>
          {missing.size > 0 ? `${missing.size} to fill in` : `Add ${doc?.services.length ?? 0} ${doc?.services.length === 1 ? "app" : "apps"}`}
        </Button>
      </DialogFooter>
    </form>
  )
}

export function ServiceForm({ service: s, inputs, onChange, flagged, taken }: {
  service: TemplateService; inputs: ServiceInputs; onChange: (c: Partial<ServiceInputs>) => void; flagged: (name: string) => boolean; taken: boolean
}) {
  const [showAll, setShowAll] = useState(false)
  const required = s.variables.filter((v) => !v.value.trim() && !v.optional)
  const preset = s.variables.filter((v) => v.value.trim() || v.optional)
  const setVar = (name: string, value: string) => onChange({ variables: { ...inputs.variables, [name]: value } })
  const badName = !namePattern.test(inputs.name)
  return (
    <section className="grid gap-3 rounded-xl border p-4">
      <div className="flex items-center gap-2 text-sm">
        {s.source === "repo" ? <GitBranch className="text-muted-foreground size-4" /> : <Package className="text-muted-foreground size-4" />}
        <span className="text-muted-foreground truncate font-mono text-xs">{s.source === "repo" ? s.repo?.url : s.image}</span>
        {s.spec.volume && <Badge variant="outline" className="ml-auto"><HardDrive /> {s.spec.volume.sizeGi} Gi</Badge>}
      </div>
      <div className="grid gap-1.5">
        <Label htmlFor={`${s.key}-name`}>App name</Label>
        <Input id={`${s.key}-name`} value={inputs.name} onChange={(e) => onChange({ name: e.target.value.toLowerCase() })}
          aria-invalid={badName || flagged("name") || taken} />
        {(badName || taken) && <p className="text-destructive text-xs">{taken ? "An app in this environment already has this name" : "Use lowercase letters, numbers and dashes, starting with a letter"}</p>}
      </div>
      {s.tagInput && (
        <div className="grid gap-1.5">
          <Label htmlFor={`${s.key}-tag`}>Image tag</Label>
          <Input id={`${s.key}-tag`} value={inputs.tag} onChange={(e) => onChange({ tag: e.target.value.trim() })} aria-invalid={flagged("tag")} className="font-mono" />
          <p className="text-muted-foreground text-xs">The version of {s.image?.split(":")[0]} to run.</p>
        </div>
      )}
      {s.source === "repo" && !s.repo?.branch && (
        <div className="grid gap-1.5">
          <Label htmlFor={`${s.key}-branch`}>Branch</Label>
          <Input id={`${s.key}-branch`} value={inputs.branch} placeholder="main" onChange={(e) => onChange({ branch: e.target.value })} aria-invalid={flagged("branch")} />
        </div>
      )}
      {required.map((v) => (
        <div key={v.name} className="grid gap-1.5">
          <Label htmlFor={`${s.key}-${v.name}`} className="font-mono text-xs">{v.name}</Label>
          <Input id={`${s.key}-${v.name}`} type={v.secret ? "password" : "text"} autoComplete="off" value={inputs.variables[v.name] ?? ""}
            onChange={(e) => setVar(v.name, e.target.value)} aria-invalid={flagged(v.name)} />
          {v.description && <p className="text-muted-foreground text-xs">{v.description}</p>}
        </div>
      ))}
      {preset.length > 0 && (
        <div className="grid gap-2">
          <button type="button" onClick={() => setShowAll(!showAll)} aria-expanded={showAll}
            className="text-muted-foreground hover:text-foreground flex items-center gap-1.5 text-left text-sm">
            <ChevronRight className={cn("size-4 transition-transform", showAll && "rotate-90")} />
            {preset.length} {preset.length === 1 ? "variable" : "variables"} set by the template
          </button>
          {showAll && preset.map((v) => (
            <div key={v.name} className="grid grid-cols-[minmax(0,12rem)_minmax(0,1fr)] items-center gap-3">
              <span className="grid min-w-0">
                <span className="truncate font-mono text-xs" title={v.name}>{v.name}</span>
                {v.description && <span className="text-muted-foreground truncate text-xs" title={v.description}>{v.description}</span>}
              </span>
              <Input value={inputs.variables[v.name] ?? ""} onChange={(e) => setVar(v.name, e.target.value)} type={v.secret ? "password" : "text"} autoComplete="off"
                placeholder={isGenerated(v.value) ? "Generated" : v.value || "Left out"} className="font-mono text-xs" />
            </div>
          ))}
        </div>
      )}
    </section>
  )
}
