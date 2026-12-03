import { useQuery } from "@tanstack/react-query"

import { CopyButton } from "@/components/copy-button"
import { ErrorNotice } from "@/components/page"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Skeleton } from "@/components/ui/skeleton"
import { api } from "@/lib/api"
import { timeAgo } from "@/lib/utils"
import { toYaml } from "@/lib/yaml"

type Manifests = { revision: number | null; deployedAt: string | null; objects: Record<string, unknown>[] }

// ManifestsDialog shows the Kubernetes objects aduana sent the cluster for an app in its
// latest deploy, for people whose role holds manifest:read.
export function ManifestsDialog({ app, base, onClose }: { app: { id: string; name: string } | null; base: string; onClose: () => void }) {
  const q = useQuery({
    queryKey: ["manifests", app?.id], enabled: !!app,
    queryFn: () => api.get<Manifests>(`${base}/apps/${app?.id}/manifests`),
  })
  const yaml = q.data?.objects.map((o) => toYaml(o).trimStart()).join("\n---\n") ?? ""
  return (
    <Dialog open={!!app} onOpenChange={(v) => !v && onClose()}>
      <DialogContent className="max-h-[90svh] overflow-hidden sm:max-w-3xl">
        <DialogHeader>
          <DialogTitle>Manifests of {app?.name}</DialogTitle>
          <DialogDescription>
            {q.data?.revision != null
              ? <>What aduana sent the cluster for revision {q.data.revision}, deployed {timeAgo(q.data.deployedAt ?? "")}. Secrets are references, never values.</>
              : "The Kubernetes objects aduana sends the cluster for this app."}
          </DialogDescription>
        </DialogHeader>
        {q.isPending && <Skeleton className="h-64" />}
        {q.isError && <ErrorNotice error={q.error} />}
        {q.data && q.data.objects.length === 0 && (
          <p className="text-muted-foreground rounded-lg border border-dashed px-4 py-6 text-center text-sm">Not deployed yet, so nothing has been sent.</p>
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
