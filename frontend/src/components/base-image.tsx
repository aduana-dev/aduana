import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { toast } from "@yusufceng1z/ding-react"
import { ArrowUpCircle, Hammer, Layers, ShieldAlert } from "lucide-react"
import { useState, type ReactNode } from "react"

import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Spinner } from "@/components/ui/spinner"
import { api, type App, type AppBaseImage, type AppRuntime, type PatchUpdate } from "@/lib/api"
import { baseImageFixes, baseImageSchedule, rebuildSchedule, runtimeFindings } from "@/lib/base-image"

const underWay: Record<PatchUpdate["kind"], Record<PatchUpdate["state"], { title: string; text: string }>> = {
  rebase: {
    updating: { title: "Updating the base image", text: "This usually takes less than a minute." },
    scanning: { title: "Scanning the updated image", text: "It deploys by itself once the scan passes the security gate." },
    approval: { title: "Base image update waiting for approval", text: "It deploys once someone approves it." },
  },
  rebuild: {
    updating: { title: "Rebuilding to fix vulnerabilities", text: "aduana is building the commit that runs with newer build tools." },
    scanning: { title: "Scanning the rebuilt image", text: "It deploys by itself if it fixes vulnerabilities and passes the security gate." },
    approval: { title: "Rebuild waiting for approval", text: "It fixes vulnerabilities in the app's language runtime, and deploys once someone approves it." },
  },
}

// BaseImageNotice says when newer OS packages can go under an app that aduana built without a
// Dockerfile, and offers to put them there. It also says when the app's language runtime has
// vulnerabilities that a rebuild could fix. It shows nothing while there's nothing to do.
export function BaseImageNotice({ base, app, canDeploy, onChanged }: { base: string; app: App; canDeploy: boolean; onChanged: () => void }) {
  const queryClient = useQueryClient()
  const [confirming, setConfirming] = useState(false)
  const enabled = app.spec.imageBuilder === "buildpacks" && app.deployedRevision !== null
  const image = useQuery({
    queryKey: ["base-image", base],
    enabled,
    queryFn: () => api.get<AppBaseImage>(`${base}/base-update`),
    refetchInterval: (q) => (q.state.data?.baseImage?.update || q.state.data?.runtime?.update ? 3000 : 30000),
  })
  const done = (message: string) => {
    toast.success(message)
    setConfirming(false)
    for (const key of ["base-image", "deployments", "builds"]) void queryClient.invalidateQueries({ queryKey: [key, base] })
    onChanged()
  }
  const update = useMutation({
    mutationFn: () => api.post(`${base}/base-update`),
    onSuccess: () => done("Updating the base image."),
    onError: (e) => { setConfirming(false); toast.error(e.message) },
  })
  const rebuild = useMutation({
    mutationFn: (id: string) => api.post(`${base}/builds/${id}/restart`),
    onSuccess: () => done("Build started."),
    onError: (e) => toast.error(e.message),
  })
  const b = image.data?.baseImage
  const runtime = image.data?.runtime
  if (!enabled) return null

  const open = runtime?.update ?? b?.update
  if (open) {
    const u = underWay[open.kind][open.state]
    return <Notice icon={<Spinner className="text-primary size-4" aria-hidden="true" />} title={u.title}>{u.text}</Notice>
  }
  const inRuntime = runtime && runtime.fixes > 0 && <RuntimeNotice runtime={runtime} />
  if (!b) return inRuntime || null
  if (b.status === "rebuild") {
    const id = b.rebuildId
    return (
      <Notice icon={<Layers className="text-warning size-4" />} title="Needs a rebuild"
        action={canDeploy && id && <Button size="sm" variant="outline" disabled={rebuild.isPending} onClick={() => rebuild.mutate(id)}><Hammer />Rebuild</Button>}>
        The base image moved to another operating system version. Build this app again to keep getting its security fixes.
      </Notice>
    )
  }
  if (b.status !== "available") return inRuntime || null
  return (
    <>
      {inRuntime}
      <Notice icon={<ArrowUpCircle className="text-primary size-4" />} title="Base image update available"
        action={canDeploy && <Button size="sm" disabled={update.isPending || !!app.stoppedAt} title={app.stoppedAt ? "Start the app first" : undefined} onClick={() => setConfirming(true)}>Update base image</Button>}>
        {baseImageFixes(b)} {baseImageSchedule(b)}
        {b.failed && <span className="text-destructive mt-1 block break-words">The last try didn&apos;t go out. {b.failed}</span>}
      </Notice>
      <Dialog open={confirming} onOpenChange={setConfirming}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Update {app.name}&apos;s base image?</DialogTitle>
            <DialogDescription>
              The operating system packages under {app.name} are replaced by newer ones, and its instances restart on the new image. Your code isn&apos;t
              built again, and changes you haven&apos;t deployed stay pending.
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="outline" onClick={() => setConfirming(false)}>Cancel</Button>
            <Button disabled={update.isPending} onClick={() => update.mutate()}>Update base image</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}

function RuntimeNotice({ runtime }: { runtime: AppRuntime }) {
  return (
    <Notice icon={<ShieldAlert className="text-warning size-4" />} title="Vulnerabilities in the language runtime">
      {runtimeFindings(runtime)} {rebuildSchedule(runtime)}
      {runtime.failed && <span className="mt-1 block break-words">The last rebuild didn&apos;t go out. {runtime.failed}</span>}
    </Notice>
  )
}

function Notice({ icon, title, action, children }: { icon: ReactNode; title: string; action?: ReactNode; children: ReactNode }) {
  return (
    <section className="bg-card flex flex-wrap items-center gap-3 rounded-lg border p-4" aria-live="polite">
      <span className="shrink-0">{icon}</span>
      <div className="grid min-w-0 flex-1 basis-60 gap-1">
        <h3 className="text-sm font-medium">{title}</h3>
        <div className="text-muted-foreground text-xs leading-relaxed">{children}</div>
      </div>
      {action}
    </section>
  )
}
