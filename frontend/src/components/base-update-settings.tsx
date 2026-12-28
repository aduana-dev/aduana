import { keepPreviousData, useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { toast } from "@yusufceng1z/ding-react"
import { TriangleAlert } from "lucide-react"

import { RadioCards } from "@/components/deploy-strategy-settings"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Label } from "@/components/ui/label"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { api, type AppBaseImage, type BaseImageStatus, type BaseUpdateMode } from "@/lib/api"
import { timeAgo } from "@/lib/utils"

const modes: { value: BaseUpdateMode; title: string; description: string }[] = [
  { value: "fixes", title: "When it fixes vulnerabilities", description: "The app restarts only for an update that takes known vulnerabilities away." },
  { value: "every", title: "Every update", description: "The app restarts for each new base image." },
  { value: "manual", title: "Manual", description: "Nothing happens until someone chooses Update base image." },
]

// BaseUpdateSettings choose when an app gets newer operating system packages by itself. Like
// the app's other settings, a choice applies once it's deployed.
export function BaseUpdateSettings({ base, canWrite, fromRepo, revision, onSaved }: {
  base: string; canWrite: boolean; fromRepo: boolean
  revision: number // The app's latest, so a discard shows here too
  onSaved: () => void
}) {
  const queryClient = useQueryClient()
  const key = ["base-image", base]
  const image = useQuery({ queryKey: [...key, revision], placeholderData: keepPreviousData, queryFn: () => api.get<AppBaseImage>(`${base}/base-update`) })
  const save = useMutation({
    mutationFn: (mode: BaseUpdateMode) => api.put(`${base}/base-update`, { mode }),
    onSuccess: () => { toast.success("Saved. Deploy to apply it."); onSaved() },
    onError: (e) => toast.error(e.message),
    onSettled: () => queryClient.invalidateQueries({ queryKey: key }),
  })
  const rebuild = useMutation({
    mutationFn: (enabled: boolean) => api.put(`${base}/automatic-rebuild`, { enabled }),
    onSuccess: () => { toast.success("Saved. Deploy to apply it."); onSaved() },
    onError: (e) => toast.error(e.message),
    onSettled: () => queryClient.invalidateQueries({ queryKey: key }),
  })
  if (image.isError) return <p className="text-destructive text-sm">{image.error.message}</p>
  if (!image.data) return <Skeleton className="h-24" />
  const mode = save.isPending ? save.variables : image.data.mode
  const manual = mode === "manual"
  const rebuilds = !manual && (rebuild.isPending ? rebuild.variables : image.data.rebuild)
  return (
    <div className="grid gap-3">
      <p className="text-muted-foreground text-xs leading-relaxed">
        The base image holds the operating system packages under this app. A newer one goes in without building your code again.
      </p>
      <RadioCards label="Base image updates" value={mode} onChange={(v) => v !== mode && save.mutate(v)}
        options={modes.map((m) => ({ ...m, disabled: !canWrite || save.isPending }))} />
      {fromRepo && <div className="flex items-start gap-3">
        <Switch id="automatic-rebuild" className="mt-0.5" checked={rebuilds} disabled={!canWrite || manual || rebuild.isPending} onCheckedChange={(v) => rebuild.mutate(v)} />
        <Label htmlFor="automatic-rebuild" className="grid gap-1 font-normal">
          <span className="font-medium">Rebuild to fix the language runtime</span>
          <span className="text-muted-foreground text-xs leading-relaxed">
            {manual
              ? "Off, because Manual means the app only restarts when someone says so."
              : "A base image update can't fix the runtime itself, such as Node.js or Java. When it has vulnerabilities and newer build tools are out, aduana builds the commit that runs again, and deploys it only if that fixes any."}
          </span>
        </Label>
      </div>}
      <p className="text-muted-foreground text-xs leading-relaxed">
        If the app becomes unhealthy after an update that came by itself, it goes back to the image it had. Where deploys need approval, updates can too.
      </p>
    </div>
  )
}

// PausedBaseUpdates warns the people who run the platform that a base image or a builder broke
// several apps, and lets them have the others move to it again.
export function PausedBaseUpdates() {
  const image = useQuery({
    queryKey: ["platform-base-image"],
    queryFn: () => api.get<{ baseImage: BaseImageStatus | null; builder: BaseImageStatus | null }>("/base-image"),
    refetchInterval: 30000,
  })
  return (
    <>
      <Paused what="base image updates" status={image.data?.baseImage} resumePath="/base-image/resume" newer="A newer base image ends the pause." />
      <Paused what="rebuilds" status={image.data?.builder} resumePath="/builder/resume" newer="A newer builder ends the pause." />
    </>
  )
}

function Paused({ what, status: b, resumePath, newer }: { what: string; status?: BaseImageStatus | null; resumePath: string; newer: string }) {
  const queryClient = useQueryClient()
  const resume = useMutation({
    mutationFn: () => api.post(resumePath),
    onSuccess: () => { toast.success(`Automatic ${what} resumed.`); void queryClient.invalidateQueries({ queryKey: ["platform-base-image"] }) },
    onError: (e) => toast.error(e.message),
  })
  if (!b?.pausedAt && !b?.stoppedProject) return null
  return (
    <Alert variant="destructive">
      <TriangleAlert />
      <AlertDescription className="flex flex-wrap items-center gap-3">
        <span className="grid min-w-0 flex-1 basis-80 gap-1">
          <span className="font-medium">{b.pausedAt ? `Automatic ${what} are paused on every cluster` : `Automatic ${what} are paused for ${b.stoppedProject}`}</span>
          <span className="text-muted-foreground text-xs leading-relaxed">
            {b.broken.length} {b.broken.length === 1 ? "app" : "apps"} became unhealthy on <code>{b.image}</code> ({b.digest}): {b.broken.map((a) => `${a.project} / ${a.environment} / ${a.app}`).join(", ")}.
            {b.pausedAt ? `Paused ${timeAgo(b.pausedAt)}. ` : "Other projects still get them. "}{newer} If you resume, these apps still skip this one.
          </span>
        </span>
        <Button size="sm" variant="outline" disabled={resume.isPending} onClick={() => resume.mutate()}>Resume</Button>
      </AlertDescription>
    </Alert>
  )
}
