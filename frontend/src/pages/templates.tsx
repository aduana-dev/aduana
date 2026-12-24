import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Archive, LayoutTemplate, Plus, Search } from "lucide-react"
import { useMemo, useState, type FormEvent } from "react"
import { Link, useNavigate } from "react-router-dom"
import { toast } from "@yusufceng1z/ding-react"

import { AppMark } from "@/components/app-mark"
import { EmptyState, ErrorNotice, Page } from "@/components/page"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Skeleton } from "@/components/ui/skeleton"
import { Textarea } from "@/components/ui/textarea"
import { api, type Me, type Template } from "@/lib/api"
import { appKind } from "@/lib/app-kind"
import { can } from "@/lib/auth"
import { cn } from "@/lib/utils"

// TemplateIcon is the template's own image, or a generic one.
export function TemplateIcon({ template, className }: { template: Pick<Template, "iconUrl" | "name">; className?: string }) {
  const [broken, setBroken] = useState(false)
  return (
    <span className={cn("bg-muted flex size-11 shrink-0 items-center justify-center overflow-hidden rounded-xl border", className)}>
      {template.iconUrl && !broken
        ? <img src={template.iconUrl} alt="" className="size-3/5 object-contain" onError={() => setBroken(true)} />
        : <LayoutTemplate className="text-muted-foreground size-1/2" />}
    </span>
  )
}

// TemplateYard shows the apps a template sets down: its services, told apart by name since
// the list doesn't carry their images.
function TemplateYard({ services }: { services: string[] }) {
  return (
    <span aria-hidden className="yard flex h-24 flex-wrap content-center items-center justify-center gap-2 rounded-lg">
      {services.slice(0, 5).map((s) => (
        <AppMark key={s} kind={appKind({ image: s })} className="size-10 rounded-lg [&>svg]:size-4.5" />
      ))}
    </span>
  )
}

export function useTemplates() {
  return useQuery({ queryKey: ["templates"], queryFn: () => api.get<{ templates: Template[] }>("/templates").then((r) => r.templates) })
}

// TemplatesPage is the marketplace: the templates people may deploy, and the ones they manage.
export function TemplatesPage({ me }: { me: Me }) {
  const templates = useTemplates()
  const [query, setQuery] = useState("")
  const [category, setCategory] = useState<string | null>(null)
  const [creating, setCreating] = useState(false)
  const all = templates.data ?? []
  const categories = useMemo(() => [...new Set(all.map((t) => t.category).filter(Boolean))].sort(), [all])
  const q = query.trim().toLowerCase()
  const shown = all.filter((t) => (!category || t.category === category)
    && (!q || `${t.name} ${t.description} ${t.category} ${t.services.join(" ")}`.toLowerCase().includes(q)))

  return (
    <Page title="Templates" description="Groups of apps, ready to deploy into an environment."
      action={can(me, "template:create") && <Button onClick={() => setCreating(true)}><Plus /> New template</Button>}>
      <div className="flex flex-wrap items-center gap-2">
        <div className="relative w-full max-w-xs">
          <Search className="text-muted-foreground absolute top-1/2 left-2.5 size-4 -translate-y-1/2" />
          <Input value={query} onChange={(e) => setQuery(e.target.value)} placeholder="Search templates" className="pl-8" />
        </div>
        {categories.length > 0 && (
          <div className="flex flex-wrap gap-1">
            <Button size="sm" variant={category === null ? "secondary" : "ghost"} onClick={() => setCategory(null)}>All</Button>
            {categories.map((c) => <Button key={c} size="sm" variant={category === c ? "secondary" : "ghost"} onClick={() => setCategory(c)}>{c}</Button>)}
          </div>
        )}
      </div>
      {templates.isPending && <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">{[0, 1, 2].map((i) => <Skeleton key={i} className="h-40" />)}</div>}
      {templates.isError && <ErrorNotice error={templates.error} />}
      {templates.data && all.length === 0 && (
        <EmptyState title="No templates yet"
          body={can(me, "template:create") ? "Make a template from the apps your teams deploy again and again, such as a database or a queue." : "Templates your Platform team shares with you will appear here."}
          action={can(me, "template:create") ? <Button onClick={() => setCreating(true)}><Plus /> New template</Button> : undefined} />
      )}
      {all.length > 0 && shown.length === 0 && <p className="text-muted-foreground text-sm">No template matches.</p>}
      <div className="grid gap-x-5 gap-y-6 sm:grid-cols-2 lg:grid-cols-3">
        {shown.map((t) => (
          <Link key={t.id} to={`/templates/${t.id}`}
            className="pressable grid grid-cols-[minmax(0,1fr)] content-start gap-3 rounded-xl p-2">
            <TemplateYard services={t.services} />
            <div className="flex items-start gap-3 px-2">
              {t.iconUrl && <TemplateIcon template={t} />}
              <div className="grid min-w-0 gap-0.5">
                <span className="truncate text-base font-semibold">{t.name}</span>
                <span className="text-muted-foreground truncate text-xs">{t.services.join(", ") || "No services yet"}</span>
              </div>
            </div>
            <p className="text-muted-foreground mx-2 line-clamp-2 min-h-10 text-sm">{t.description || "No description."}</p>
            <div className="flex flex-wrap items-center gap-1.5 px-2 pb-1.5 text-xs">
              {t.category && <Badge variant="secondary">{t.category}</Badge>}
              {t.latestVersion === 0 && <Badge variant="outline">Draft</Badge>}
              {t.archivedAt && <Badge variant="outline"><Archive /> Archived</Badge>}
              {t.visibility === "restricted" && t.canManage && <Badge variant="outline">Restricted</Badge>}
              <span className="text-muted-foreground ml-auto">
                {t.deploys} {t.deploys === 1 ? "deploy" : "deploys"}
                {t.succeeded + t.failed > 0 && ` · ${Math.round((t.succeeded / (t.succeeded + t.failed)) * 100)}% healthy`}
              </span>
            </div>
          </Link>
        ))}
      </div>
      <NewTemplateDialog open={creating} onOpenChange={setCreating} />
    </Page>
  )
}

function NewTemplateDialog({ open, onOpenChange }: { open: boolean; onOpenChange: (v: boolean) => void }) {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const [name, setName] = useState("")
  const [description, setDescription] = useState("")
  const [category, setCategory] = useState("")
  const create = useMutation({
    mutationFn: () => api.post<Template>("/templates", { name, description, category, iconUrl: "" }),
    onSuccess: async (t) => {
      await queryClient.invalidateQueries({ queryKey: ["templates"] })
      onOpenChange(false)
      navigate(`/templates/${t.id}/edit`)
    },
    onError: (e) => toast.error(e.message),
  })
  const submit = (e: FormEvent) => { e.preventDefault(); if (name.trim()) create.mutate() }
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-lg">
        <form onSubmit={submit} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>New template</DialogTitle>
            <DialogDescription>It starts as a private draft. Add its services, then publish it and choose who can use it.</DialogDescription>
          </DialogHeader>
          <div className="grid gap-2">
            <Label htmlFor="tpl-name">Name</Label>
            <Input id="tpl-name" autoFocus value={name} onChange={(e) => setName(e.target.value)} placeholder="RabbitMQ (HA)" maxLength={60} />
          </div>
          <div className="grid gap-2">
            <Label htmlFor="tpl-description">Description</Label>
            <Textarea id="tpl-description" value={description} onChange={(e) => setDescription(e.target.value)} placeholder="A three-node RabbitMQ cluster with persistent queues." />
          </div>
          <div className="grid gap-2">
            <Label htmlFor="tpl-category">Category</Label>
            <Input id="tpl-category" value={category} onChange={(e) => setCategory(e.target.value)} placeholder="Messaging" maxLength={40} />
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>Cancel</Button>
            <Button type="submit" disabled={!name.trim() || create.isPending}>Create and edit</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
