import { useQuery } from "@tanstack/react-query"
import type { ReactNode } from "react"

import { CopyButton } from "@/components/copy-button"
import { ErrorNotice } from "@/components/page"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Skeleton } from "@/components/ui/skeleton"
import { api } from "@/lib/api"
import { timeAgo } from "@/lib/utils"
import { toYaml } from "@/lib/yaml"

type Manifests = { revision?: number | null; deployedAt?: string | null; source?: string; objects: Record<string, unknown>[] }

// ManifestsDialog shows the Kubernetes objects aduana sent the cluster for an app in its
// latest deploy, for people whose role holds manifest:read.
export function ManifestsDialog({ app, base, onClose }: { app: { id: string; name: string } | null; base: string; onClose: () => void }) {
  return (
    <ManifestsView open={!!app} onClose={onClose} title={`Manifests of ${app?.name ?? ""}`} path={app ? `${base}/apps/${app.id}/manifests` : null}
      describe={(m) => m.revision != null
        ? <>What aduana sent the cluster for revision {m.revision}, deployed {timeAgo(m.deployedAt ?? "")}. Secrets are references, never values.</>
        : "The Kubernetes objects aduana sends the cluster for this app."}
      empty="Not deployed yet, so nothing has been sent." />
  )
}

// TemplateManifestsDialog shows what a template's services would become: its draft when
// draft is set, otherwise its latest published version.
export function TemplateManifestsDialog({ templateId, draft, open, onClose }: { templateId: string; draft?: boolean; open: boolean; onClose: () => void }) {
  return (
    <ManifestsView open={open} onClose={onClose} title="Template manifests" path={open ? `/templates/${templateId}/manifests${draft ? "?draft=1" : ""}` : null}
      describe={(m) => <>What the {m.source ?? "template"}&apos;s services become when deployed. Project, environment and repo images are placeholders, endpoints are left out, and secrets are references.</>}
      empty="The template has no services yet." />
  )
}

function ManifestsView({ open, onClose, title, path, describe, empty }: {
  open: boolean; onClose: () => void; title: string; path: string | null; describe: (m: Manifests) => ReactNode; empty: string
}) {
  const q = useQuery({ queryKey: ["manifests", path], enabled: !!path, queryFn: () => api.get<Manifests>(path ?? "") })
  const yaml = q.data?.objects.map((o) => toYaml(o).trimStart()).join("\n---\n") ?? ""
  return (
    <Dialog open={open} onOpenChange={(v) => !v && onClose()}>
      <DialogContent className="max-h-[90svh] overflow-hidden sm:max-w-3xl">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{q.data ? describe(q.data) : "The Kubernetes objects aduana generates."}</DialogDescription>
        </DialogHeader>
        {q.isPending && <Skeleton className="h-64" />}
        {q.isError && <ErrorNotice error={q.error} />}
        {q.data && q.data.objects.length === 0 && (
          <p className="text-muted-foreground rounded-lg border border-dashed px-4 py-6 text-center text-sm">{empty}</p>
        )}
        {q.data && q.data.objects.length > 0 && (
          <div className="relative min-h-0">
            <div className="absolute top-2 right-2"><CopyButton text={yaml} label="Copy manifests" /></div>
            <pre className="bg-muted max-h-[65svh] overflow-auto rounded-md p-3 font-mono text-xs leading-relaxed">{yaml}</pre>
          </div>
        )}
      </DialogContent>
    </Dialog>
  )
}
