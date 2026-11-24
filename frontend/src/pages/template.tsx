import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { ReactFlowProvider } from "@xyflow/react"
import { Activity, Archive, ArchiveRestore, CalendarDays, ChevronRight, Download, FolderOpen, History, Pencil, Rocket, UserRound } from "lucide-react"
import type { ReactNode } from "react"
import { Link, useParams } from "react-router-dom"
import { toast } from "@yusufceng1z/ding-react"

import { ErrorNotice } from "@/components/page"
import { TemplateCanvas } from "@/components/template-canvas"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { SidebarTrigger } from "@/components/ui/sidebar"
import { Skeleton } from "@/components/ui/skeleton"
import { api, type TemplateDetail } from "@/lib/api"
import { requiredCount } from "@/lib/templates"
import { TemplateIcon } from "@/pages/templates"

export function useTemplate(id: string) {
  return useQuery({ queryKey: ["template", id], queryFn: () => api.get<TemplateDetail>(`/templates/${id}`) })
}

function Fact({ icon, children }: { icon: ReactNode; children: ReactNode }) {
  return <li className="text-muted-foreground flex items-center gap-3 text-sm [&_svg]:size-4 [&_svg]:shrink-0">{icon}<span className="min-w-0">{children}</span></li>
}

// TemplatePage shows a template as people pick it: what it runs, and who made it.
export function TemplatePage() {
  const { id = "" } = useParams()
  const detail = useTemplate(id)
  const queryClient = useQueryClient()
  const archive = useMutation({
    mutationFn: (archived: boolean) => api.post(`/templates/${id}/${archived ? "archive" : "unarchive"}`),
    onSuccess: () => Promise.all([queryClient.invalidateQueries({ queryKey: ["template", id] }), queryClient.invalidateQueries({ queryKey: ["templates"] })]),
    onError: (e) => toast.error(e.message),
  })

  if (detail.isError) return <div className="p-8"><ErrorNotice error={detail.error} /></div>
  const d = detail.data
  const t = d?.template
  const doc = d?.published ?? d?.draft
  const inputs = doc?.services.reduce((n, s) => n + requiredCount(s), 0) ?? 0

  return (
    <div className="mx-auto flex w-full max-w-6xl flex-col gap-6 p-4 md:p-8">
      <nav aria-label="Breadcrumb" className="flex items-center gap-1.5 text-sm">
        <SidebarTrigger />
        <Link to="/templates" className="text-muted-foreground hover:text-foreground transition-colors">Templates</Link>
        {t?.category && <><ChevronRight className="text-muted-foreground size-3.5" /><span className="text-muted-foreground">{t.category}</span></>}
        <ChevronRight className="text-muted-foreground size-3.5" />
        <span className="truncate font-medium">{t?.name ?? "Template"}</span>
      </nav>
      {!t ? <Skeleton className="h-96" /> : (
        <div className="grid gap-8 lg:grid-cols-[minmax(0,1fr)_18rem]">
          <div className="grid min-w-0 content-start gap-6">
            <div className="flex items-start gap-4">
              <TemplateIcon template={t} className="size-16" />
              <div className="grid min-w-0 gap-1">
                <h1 className="text-3xl font-semibold tracking-tight">{t.name}</h1>
                <p className="text-muted-foreground">{t.description || "No description."}</p>
              </div>
            </div>
            <div className="bg-muted/30 h-[26rem] overflow-hidden rounded-xl border">
              {doc && doc.services.length > 0 ? (
                <ReactFlowProvider><TemplateCanvas doc={doc} /></ReactFlowProvider>
              ) : (
                <p className="text-muted-foreground flex h-full items-center justify-center text-sm">No services yet.</p>
              )}
            </div>
            {doc && doc.services.length > 0 && (
              <section className="grid gap-3">
                <h2 className="font-medium">What it deploys</h2>
                <ul className="grid gap-2">
                  {doc.services.map((s) => (
                    <li key={s.key} className="flex flex-wrap items-baseline gap-x-3 gap-y-1 rounded-lg border px-4 py-3 text-sm">
                      <span className="font-medium">{s.name}</span>
                      <span className="text-muted-foreground truncate font-mono text-xs">{s.source === "repo" ? s.repo?.url : s.image}</span>
                      {s.spec.volume && <Badge variant="outline">{s.spec.volume.sizeGi} Gi volume</Badge>}
                      {requiredCount(s) > 0 && <span className="text-muted-foreground ml-auto text-xs">{requiredCount(s)} to fill in</span>}
                    </li>
                  ))}
                </ul>
              </section>
            )}
          </div>
          <aside className="grid content-start gap-6">
            <div className="grid gap-2">
              <Button size="lg" disabled title="Deploying templates into an environment comes in the next step">
                <Rocket /> Deploy
              </Button>
              {t.canManage && (
                <Button size="lg" variant="outline" asChild><Link to={`/templates/${t.id}/edit`}><Pencil /> Edit template</Link></Button>
              )}
            </div>
            <ul className="grid gap-3 border-t pt-6">
              <Fact icon={<UserRound />}>{t.ownerEmail || "No owner"}</Fact>
              <Fact icon={<CalendarDays />}>Created on {new Date(t.createdAt).toLocaleDateString()}</Fact>
              <Fact icon={<Download />}>{t.deploys} {t.deploys === 1 ? "deploy" : "deploys"}</Fact>
              <Fact icon={<FolderOpen />}>{t.environments} {t.environments === 1 ? "environment" : "environments"}</Fact>
              <Fact icon={<Activity />}>{t.deploys === 0 ? "No deploys yet" : "Health shows once deploys are tracked"}</Fact>
              <Fact icon={<History />}>{t.latestVersion > 0 ? `Version ${t.latestVersion}` : "Not published yet"}</Fact>
              {inputs > 0 && <Fact icon={<Pencil />}>{inputs} {inputs === 1 ? "input" : "inputs"} to fill in when deploying</Fact>}
            </ul>
            {d.versions.length > 0 && (
              <div className="grid gap-3 border-t pt-6">
                <h2 className="text-sm font-medium">Versions</h2>
                <ol className="grid gap-3">
                  {d.versions.map((v) => (
                    <li key={v.version} className="grid gap-0.5 text-sm">
                      <span className="flex items-baseline justify-between gap-2">
                        <span className="font-medium">v{v.version}</span>
                        <span className="text-muted-foreground text-xs">{new Date(v.publishedAt).toLocaleDateString()}</span>
                      </span>
                      {v.notes && <span className="text-muted-foreground line-clamp-3">{v.notes}</span>}
                      {v.publishedBy && <span className="text-muted-foreground text-xs">{v.publishedBy}</span>}
                    </li>
                  ))}
                </ol>
              </div>
            )}
            {t.canManage && (
              <div className="border-t pt-6">
                {t.archivedAt ? (
                  <Button variant="outline" size="sm" disabled={archive.isPending} onClick={() => archive.mutate(false)}><ArchiveRestore /> Bring back to the marketplace</Button>
                ) : (
                  <Button variant="ghost" size="sm" className="text-muted-foreground" disabled={archive.isPending} onClick={() => archive.mutate(true)}><Archive /> Archive</Button>
                )}
                <p className="text-muted-foreground mt-2 text-xs">Archived templates leave the marketplace. Apps already deployed from them keep running.</p>
              </div>
            )}
          </aside>
        </div>
      )}
    </div>
  )
}
