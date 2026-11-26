import { useMutation } from "@tanstack/react-query"
import { GitBranch, LayoutTemplate, Package } from "lucide-react"
import { useEffect, useState, type FormEvent } from "react"

import { Alert, AlertDescription } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Switch } from "@/components/ui/switch"
import { AutoDeployFields } from "@/components/auto-deploy-settings"
import { AdvancedBuildSettings, defaultBuildOptions, type BuildOptions } from "@/components/build-options"
import { RegistryMatch } from "@/components/registry-match"
import { api, defaultAutoDeploy, type AutoDeployPolicy, type Environment } from "@/lib/api"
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

export type CreateStep = "source" | "image" | "repo"

export function CreateAppDialog({ open, onOpenChange, projectId, env, onCreated, initialStep = "source", canDeploy = false, onTemplate }: {
  onTemplate?: () => void // Starts from a template instead
  initialStep?: CreateStep // Set when a source was already picked, such as from the canvas menu
  canDeploy?: boolean // Whether "deploy right away" may be chosen for auto-deploy
  open: boolean
  onOpenChange: (v: boolean) => void
  projectId: string
  env: Environment
  onCreated: (appId: string) => void
}) {
  const [step, setStep] = useState<CreateStep>(initialStep)
  useEffect(() => { if (open) setStep(initialStep) }, [open, initialStep])
  const [repo, setRepo] = useState("")
  const [branch, setBranch] = useState("")
  const [dockerfile, setDockerfile] = useState("Dockerfile")
  const [build, setBuild] = useState<BuildOptions>(defaultBuildOptions)
  const [name, setName] = useState("")
  const [image, setImage] = useState("")
  // Image apps only: repo apps deploy on every push already.
  const [autoDeploy, setAutoDeploy] = useState(false)
  const [policy, setPolicy] = useState<AutoDeployPolicy>(defaultAutoDeploy)
  // Repo apps only: build each commit once its CI checks pass.
  const [waitForCi, setWaitForCi] = useState(true)

  function reset() {
    setStep("source")
    setName("")
    setImage("")
    setAutoDeploy(false)
    setPolicy(defaultAutoDeploy)
    setWaitForCi(true)
    setBuild(defaultBuildOptions)
    create.reset()
  }
  // Networking starts off. Ports and routes are set up later in the app's settings.
  const create = useMutation({
    mutationFn: () => api.post<{ id: string }>(`/projects/${projectId}/environments/${env.id}/apps`, {
      name,
      spec: { image, port: 0, routes: [] },
      ...(step === "repo" ? { repo: { repo, branch, dockerfile, waitForCi, ...build } } : {}),
      ...(step === "image" && autoDeploy ? { autoDeploy: { enabled: true, ...policy } } : {}),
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
      <DialogContent className="max-h-[90dvh] overflow-y-auto sm:max-w-xl">
        {step === "source" ? (
          <>
            <DialogHeader>
              <DialogTitle>New app</DialogTitle>
              <DialogDescription>Where does this app come from?</DialogDescription>
            </DialogHeader>
            <div className="grid gap-3 sm:grid-cols-3">
              <SourceCard icon={Package} title="From an image" body="Run a Docker image you already have." onClick={() => setStep("image")} />
              <SourceCard icon={GitBranch} title="From a repo" body="Build and run your code on every push." onClick={() => setStep("repo")} />
              <SourceCard icon={LayoutTemplate} title="From a template" body="Start from something shared." soon={!onTemplate}
                onClick={() => { onOpenChange(false); onTemplate?.() }} />
            </div>
          </>
        ) : (
          <form onSubmit={submit} className="grid gap-4">
            <DialogHeader>
              <DialogTitle>{step === "repo" ? "From a repo" : "From an image"}</DialogTitle>
              <DialogDescription>You can change everything here later.</DialogDescription>
            </DialogHeader>
            {create.error && <Alert variant="destructive"><AlertDescription>{create.error.message}</AlertDescription></Alert>}
            <div className="grid gap-2">
              <Label htmlFor="app-name">Name</Label>
              <Input id="app-name" autoFocus required maxLength={40} placeholder="checkout" value={name} onChange={(e) => setName(e.target.value)} />
            </div>
            {step === "image" ? (
              <div className="grid gap-2">
                <Label htmlFor="app-image">Image</Label>
                <Input id="app-image" required placeholder="ghcr.io/acme/checkout:1.4.2" value={image} onChange={(e) => setImage(e.target.value)} />
                <RegistryMatch image={image} />
                <p className="text-muted-foreground text-xs">The image must run as a normal user, not as root. Private images work when your Platform team has added their registry.</p>
              </div>
            ) : (
              <>
                <div className="grid gap-2">
                  <div className="grid grid-cols-[1fr_9rem] gap-3">
                    <div className="grid gap-2">
                      <Label htmlFor="app-repo">Clone URL</Label>
                      <Input id="app-repo" required placeholder="https://bitbucket.example.com/scm/PROJECT/checkout.git" value={repo} onChange={(e) => setRepo(e.target.value)} />
                    </div>
                    <div className="grid gap-2">
                      <Label htmlFor="app-branch">Branch</Label>
                      <Input id="app-branch" placeholder="Default branch" value={branch} onChange={(e) => setBranch(e.target.value)} />
                    </div>
                  </div>
                  <p className="text-muted-foreground text-xs">Copy it from the repo's Clone button. HTTP and SSH both work. We find the matching Git server for you.</p>
                </div>
                <div className="grid gap-2">
                  <Label htmlFor="app-dockerfile">Dockerfile path</Label>
                  <Input id="app-dockerfile" required value={dockerfile} onChange={(e) => setDockerfile(e.target.value)} />
                  <p className="text-muted-foreground text-xs">Relative to the repo root. The built image must run as a normal user, not as root.</p>
                </div>
                <AdvancedBuildSettings value={build} onChange={setBuild} />
                <div className="flex items-start gap-3 rounded-lg border p-3">
                  <Switch id="app-wait-for-ci" checked={waitForCi} onCheckedChange={setWaitForCi} className="mt-0.5" />
                  <Label htmlFor="app-wait-for-ci" className="grid gap-1 font-normal">
                    <span>Wait for CI</span>
                    <span className="text-muted-foreground text-xs">Build a new commit only after its CI checks pass on the Git server. Commits whose checks fail are skipped.</span>
                  </Label>
                </div>
              </>
            )}
            {step === "image" && (
              <div className="grid gap-4 rounded-lg border p-3">
                <div className="flex items-start gap-3">
                  <Switch id="app-auto-deploy" checked={autoDeploy} onCheckedChange={setAutoDeploy} className="mt-0.5" />
                  <Label htmlFor="app-auto-deploy" className="grid gap-1 font-normal">
                    <span>Follow new image versions</span>
                    <span className="text-muted-foreground text-xs">When a newer tag of this image is published, update the app to it.</span>
                  </Label>
                </div>
                {autoDeploy && <AutoDeployFields value={policy} onChange={setPolicy} canDeploy={canDeploy} />}
              </div>
            )}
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
