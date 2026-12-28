import { useMutation } from "@tanstack/react-query"
import { toast } from "@yusufceng1z/ding-react"
import { useEffect, useState, type FormEvent } from "react"

import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { api } from "@/lib/api"

// restoreApp undoes a deletion. Exported for the canvas' list of recently deleted apps.
export async function restoreApp(envBase: string, app: { id: string; name: string }, onRestored: () => void) {
  try {
    await api.post(`${envBase}/deleted-apps/${app.id}/restore`)
    toast.success(`Restored ${app.name}`)
    onRestored()
  } catch (e) {
    toast.error(`Couldn't restore ${app.name}`, { description: (e as Error).message })
  }
}

// restoreApps undoes the deletion of several apps at once. Apps that use each other can
// only come back together.
export async function restoreApps(envBase: string, appIds: string[], onRestored: () => void) {
  try {
    await api.post(`${envBase}/restore-apps`, { appIds })
    toast.success(`Restored ${appIds.length} apps`)
    onRestored()
  } catch (e) {
    toast.error("Couldn't restore the apps", { description: (e as Error).message })
  }
}

// DeleteAppDialog asks for the app's name to be typed before deleting it, and offers to
// undo the deletion right after. envBase is the Environment's API path.
export function DeleteAppDialog({ app, envBase, open, onOpenChange, onDeleted, onRestored }: {
  app: { id: string; name: string } | null
  envBase: string
  open: boolean
  onOpenChange: (open: boolean) => void
  onDeleted: () => void
  onRestored: () => void
}) {
  const [typed, setTyped] = useState("")
  useEffect(() => { if (open) setTyped("") }, [open])
  const phrase = app ? `delete ${app.name}` : ""
  const run = useMutation({
    mutationFn: () => api.delete(`${envBase}/apps/${app!.id}`),
    onSuccess: () => {
      const gone = app!
      onOpenChange(false)
      onDeleted()
      toast.success(`Deleted ${gone.name}`, {
        description: "App removed, 20 seconds to undo.",
        duration: 20000,
        action: { label: "Undo", onClick: () => { void restoreApp(envBase, gone, onRestored) } },
      })
    },
  })
  const submit = (e: FormEvent) => {
    e.preventDefault()
    if (typed.trim() === phrase) run.mutate()
  }
  return (
    <Dialog open={open} onOpenChange={(v) => { onOpenChange(v); run.reset() }}>
      <DialogContent>
        <form onSubmit={submit} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>Delete {app?.name}?</DialogTitle>
            <DialogDescription>
              It stops running and is removed from the cluster. Its settings, secrets and history are kept for 7 days, so you can restore it until then.
            </DialogDescription>
          </DialogHeader>
          {run.error && <Alert variant="destructive"><AlertDescription>{run.error.message}</AlertDescription></Alert>}
          <div className="grid gap-2">
            <Label htmlFor="delete-confirm">Type <span className="font-mono">{phrase}</span> to confirm</Label>
            <Input id="delete-confirm" autoFocus autoComplete="off" spellCheck={false} value={typed}
              onChange={(e) => setTyped(e.target.value)} placeholder={phrase} />
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>Cancel</Button>
            <Button type="submit" variant="destructive" disabled={typed.trim() !== phrase || run.isPending}>Delete app</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

// DeleteAppsDialog deletes several apps in one go. Apps that use each other's variables or
// secrets go together, so no order has to be worked out. One undo brings them all back.
export function DeleteAppsDialog({ apps, envBase, onClose, onDeleted, onRestored }: {
  apps: { id: string; name: string }[] | null
  envBase: string
  onClose: () => void
  onDeleted: () => void
  onRestored: () => void
}) {
  const [typed, setTyped] = useState("")
  useEffect(() => { if (apps) setTyped("") }, [apps])
  const count = apps?.length ?? 0
  const phrase = `delete ${count} apps`
  const run = useMutation({
    mutationFn: (appIds: string[]) => api.post(`${envBase}/delete-apps`, { appIds }),
    onSuccess: (_, appIds) => {
      onClose()
      onDeleted()
      toast.success(`Deleted ${appIds.length} apps`, {
        description: "Apps removed, 20 seconds to undo.",
        duration: 20000,
        action: { label: "Undo", onClick: () => { void restoreApps(envBase, appIds, onRestored) } },
      })
    },
  })
  const submit = (e: FormEvent) => {
    e.preventDefault()
    if (apps && typed.trim() === phrase) run.mutate(apps.map((a) => a.id))
  }
  return (
    <Dialog open={apps !== null} onOpenChange={(v) => { if (!v) { onClose(); run.reset() } }}>
      <DialogContent>
        <form onSubmit={submit} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>Delete {count} apps?</DialogTitle>
            <DialogDescription>
              They stop running and are removed. Their settings, secrets and history are kept for 7 days, so you can restore them until then.
            </DialogDescription>
          </DialogHeader>
          <ul className="bg-muted max-h-48 overflow-y-auto rounded-md px-3 py-2 font-mono text-sm">
            {apps?.map((a) => <li key={a.id} className="truncate">{a.name}</li>)}
          </ul>
          {run.error && <Alert variant="destructive"><AlertDescription>{run.error.message}</AlertDescription></Alert>}
          <div className="grid gap-2">
            <Label htmlFor="delete-apps-confirm">Type <span className="font-mono">{phrase}</span> to confirm</Label>
            <Input id="delete-apps-confirm" autoFocus autoComplete="off" spellCheck={false} value={typed}
              onChange={(e) => setTyped(e.target.value)} placeholder={phrase} />
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose}>Cancel</Button>
            <Button type="submit" variant="destructive" disabled={typed.trim() !== phrase || run.isPending}>Delete apps</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
