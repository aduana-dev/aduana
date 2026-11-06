import { useMutation } from "@tanstack/react-query"
import { GitBranch, LayoutTemplate, Package } from "lucide-react"
import { useState, type FormEvent } from "react"

import { Alert, AlertDescription } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Switch } from "@/components/ui/switch"
import { api, type Environment } from "@/lib/api"
import { cn } from "@/lib/utils"

function SourceCard({ icon: Icon, title, body, soon, onClick }: {
  icon: typeof Package; title: string; body: string; soon?: boolean; onClick?: () => void
}) {
  return (
    <button
      type="button" disabled={soon} onClick={onClick}
      className={cn(
        "flex flex-col gap-2 rounded-xl border p-4 text-left transition-colors duration-150",
        soon ? "cursor-not-allowed opacity-60" : "hover:border-primary hover:bg-accent",
      )}
    >
      <Icon className="text-muted-foreground size-5" />
      <span className="font-medium">{title}</span>
      <span className="text-muted-foreground text-xs">{body}</span>
      {soon && <Badge variant="outline" className="w-fit">Coming soon</Badge>}
    </button>
  )
}

export function CreateAppDialog({ open, onOpenChange, projectId, env, onCreated }: {
  open: boolean
  onOpenChange: (v: boolean) => void
  projectId: string
  env: Environment
  onCreated: (appId: string) => void
}) {
  const [step, setStep] = useState<"source" | "image">("source")
  const [name, setName] = useState("")
  const [image, setImage] = useState("")
  const [port, setPort] = useState("8080")
  const [isPublic, setIsPublic] = useState(true)
  const host = `${name || "my-app"}-${env.name}.${env.defaultDomain}`

  function reset() {
    setStep("source")
    setName("")
    setImage("")
    setPort("8080")
    setIsPublic(true)
    create.reset()
  }
  const create = useMutation({
    mutationFn: () => api.post<{ id: string }>(`/projects/${projectId}/environments/${env.id}/apps`, {
      name,
      spec: { image, port: Number(port), publicUrls: isPublic ? [host] : [] },
    }),
    onSuccess: (app) => {
      onCreated(app.id)
      onOpenChange(false)
      reset()
    },
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    create.mutate()
  }

  return (
    <Dialog open={open} onOpenChange={(v) => { onOpenChange(v); if (!v) reset() }}>
      <DialogContent className="sm:max-w-xl">
        {step === "source" ? (
          <>
            <DialogHeader>
              <DialogTitle>New app</DialogTitle>
              <DialogDescription>Where does this app come from?</DialogDescription>
            </DialogHeader>
            <div className="grid gap-3 sm:grid-cols-3">
              <SourceCard icon={Package} title="From an image" body="Run a Docker image you already have." onClick={() => setStep("image")} />
              <SourceCard icon={GitBranch} title="From a repo" body="Build and run your code." soon />
              <SourceCard icon={LayoutTemplate} title="From a template" body="Start from something shared." soon />
            </div>
          </>
        ) : (
          <form onSubmit={submit} className="grid gap-4">
            <DialogHeader>
              <DialogTitle>From an image</DialogTitle>
              <DialogDescription>You can change everything here later.</DialogDescription>
            </DialogHeader>
            {create.error && <Alert variant="destructive"><AlertDescription>{create.error.message}</AlertDescription></Alert>}
            <div className="grid gap-2">
              <Label htmlFor="app-name">Name</Label>
              <Input id="app-name" autoFocus required maxLength={40} placeholder="checkout" value={name} onChange={(e) => setName(e.target.value)} />
            </div>
            <div className="grid gap-2">
              <Label htmlFor="app-image">Image</Label>
              <Input id="app-image" required placeholder="ghcr.io/acme/checkout:1.4.2" value={image} onChange={(e) => setImage(e.target.value)} />
              <p className="text-muted-foreground text-xs">The image must be public and run as a normal user, not as root.</p>
            </div>
            <div className="grid gap-2">
              <Label htmlFor="app-port">Port your app listens on</Label>
              <Input id="app-port" type="number" min={1} max={65535} required className="w-32" value={port} onChange={(e) => setPort(e.target.value)} />
            </div>
            <div className="flex items-start gap-3 rounded-lg border p-3">
              <Switch id="app-public" checked={isPublic} onCheckedChange={setIsPublic} className="mt-0.5" />
              <Label htmlFor="app-public" className="grid gap-1 font-normal">
                <span>Give it a public address</span>
                {isPublic && <span className="text-muted-foreground text-xs break-all">{host}</span>}
              </Label>
            </div>
            <DialogFooter>
              <Button type="button" variant="outline" onClick={() => setStep("source")}>Back</Button>
              <Button type="submit" disabled={create.isPending}>Add to canvas</Button>
            </DialogFooter>
          </form>
        )}
      </DialogContent>
    </Dialog>
  )
}
