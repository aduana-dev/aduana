import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { toast } from "@yusufceng1z/ding-react"
import { TriangleAlert } from "lucide-react"

import { RadioCards } from "@/components/deploy-strategy-settings"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { api, type AppBaseImage, type BaseImageStatus, type BaseUpdateMode } from "@/lib/api"
import { timeAgo } from "@/lib/utils"

const modes: { value: BaseUpdateMode; title: string; description: string }[] = [
  { value: "fixes", title: "When it fixes vulnerabilities", description: "The app restarts only for an update that takes known vulnerabilities away." },
  { value: "every", title: "Every update", description: "The app restarts for each new base image." },
  { value: "manual", title: "Manual", description: "Nothing happens until someone chooses Update base image." },
]

// BaseUpdateSettings choose when an app gets newer operating system packages by itself. It
// saves at once: it isn't one of the app's settings that wait for a deploy.
export function BaseUpdateSettings({ base, canWrite }: { base: string; canWrite: boolean }) {
  const queryClient = useQueryClient()
  const key = ["base-image", base]
  const image = useQuery({ queryKey: key, queryFn: () => api.get<AppBaseImage>(`${base}/base-update`) })
  const save = useMutation({
    mutationFn: (mode: BaseUpdateMode) => api.put(`${base}/base-update`, { mode }),
    onSuccess: () => toast.success("Saved."),
    onError: (e) => toast.error(e.message),
    onSettled: () => queryClient.invalidateQueries({ queryKey: key }),
  })
  if (image.isError) return <p className="text-destructive text-sm">{image.error.message}</p>
  if (!image.data) return <Skeleton className="h-24" />
  const mode = save.isPending ? save.variables : image.data.mode
  return (
    <div className="grid gap-3">
      <p className="text-muted-foreground text-xs leading-relaxed">
        The base image holds the operating system packages under this app. A newer one goes in without building your code again. This setting saves right away.
      </p>
      <RadioCards label="Base image updates" value={mode} onChange={(v) => v !== mode && save.mutate(v)}
        options={modes.map((m) => ({ ...m, disabled: !canWrite || save.isPending }))} />
      <p className="text-muted-foreground text-xs leading-relaxed">
        If the app becomes unhealthy after an update that came by itself, it goes back to the image it had. Where deploys need approval, updates can too.
      </p>
    </div>
  )
}

// PausedBaseUpdates warns the people who run the platform that a base image broke several
// apps, and lets them have the others move to it again.
export function PausedBaseUpdates() {
  const queryClient = useQueryClient()
  const image = useQuery({ queryKey: ["platform-base-image"], queryFn: () => api.get<{ baseImage: BaseImageStatus | null }>("/base-image"), refetchInterval: 30000 })
  const resume = useMutation({
    mutationFn: () => api.post("/base-image/resume"),
    onSuccess: () => { toast.success("Automatic updates resumed."); void queryClient.invalidateQueries({ queryKey: ["platform-base-image"] }) },
    onError: (e) => toast.error(e.message),
  })
  const b = image.data?.baseImage
  if (!b?.pausedAt) return null
  return (
    <Alert variant="destructive">
      <TriangleAlert />
      <AlertDescription className="flex flex-wrap items-center gap-3">
        <span className="grid min-w-0 flex-1 basis-80 gap-1">
          <span className="font-medium">Automatic base image updates are paused on every cluster</span>
          <span className="text-muted-foreground text-xs leading-relaxed">
            {b.broken.length} {b.broken.length === 1 ? "app" : "apps"} became unhealthy on <code>{b.image}</code> ({b.digest}): {b.broken.map((a) => `${a.project} / ${a.environment} / ${a.app}`).join(", ")}.
            Paused {timeAgo(b.pausedAt)}. A newer base image ends the pause. If you resume, these apps still skip this one.
          </span>
        </span>
        <Button size="sm" variant="outline" disabled={resume.isPending} onClick={() => resume.mutate()}>Resume</Button>
      </AlertDescription>
    </Alert>
  )
}
