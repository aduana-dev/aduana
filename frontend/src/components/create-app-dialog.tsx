import { useMutation, useQuery } from "@tanstack/react-query"
import { Container, GitBranch, LayoutTemplate, Package } from "lucide-react"
import { useEffect, useState, type FormEvent, type ReactNode } from "react"

import { Alert, AlertDescription } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Field, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Switch } from "@/components/ui/switch"
import { AutoDeployFields } from "@/components/auto-deploy-settings"
import { BuildMethodFields, defaultBuildSettings, type BuildSettings } from "@/components/build-method"
import { InfoTip } from "@/components/info-tip"
import { RegistryMatch } from "@/components/registry-match"
import { RepoPicker } from "@/components/repo-picker"
import { useDebounced } from "@/hooks/use-debounced"
import { api, defaultAutoDeploy, type AutoDeployPolicy, type Environment } from "@/lib/api"
import { emptyRepoPick, type RepoPick } from "@/lib/repo-pick"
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

// FormSection groups related fields under a titled card, so settings such as the
// advanced build ones read as part of the section they belong to.
function FormSection({ icon: Icon, title, children }: { icon: typeof Package; title: string; children: ReactNode }) {
  return (
    <section className="rounded-lg border">
      <h3 className="bg-muted/40 flex items-center gap-2 rounded-t-lg border-b px-3 py-2 text-sm font-medium">
        <Icon className="text-muted-foreground size-4" />{title}
      </h3>
      <div className="grid gap-4 p-3">{children}</div>
    </section>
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
  const [repo, setRepo] = useState<RepoPick>(emptyRepoPick)
  const [branch, setBranch] = useState("")
  const [build, setBuild] = useState<BuildSettings>(defaultBuildSettings)
  const [methodPicked, setMethodPicked] = useState(false) // Chosen by hand, so it's left alone
  // Whether the branch has a Dockerfile, to start with the build method that fits.
  const typed = `${repo.connectionId}|${repo.repo}|${branch.trim()}`
  const lookAt = useDebounced(typed, 400) // Once the branch is typed, not at every key
  const hasDockerfile = useQuery({
    queryKey: ["repo-dockerfile", projectId, env.id, lookAt],
    queryFn: () => {
      const [connection, path, on] = lookAt.split("|")
      return api.get<{ dockerfile: boolean }>(`/projects/${projectId}/environments/${env.id}/git-sources/${connection}/dockerfile?${new URLSearchParams({ repo: path, branch: on })}`).then((r) => r.dockerfile)
    },
    enabled: open && step === "repo" && !!repo.connectionId && !!repo.repo && lookAt === typed,
    retry: false, // A half-typed branch isn't there; the choice then stays with the person
  })
  const found = hasDockerfile.data
  useEffect(() => {
    if (found !== undefined && !methodPicked) setBuild((b) => ({ ...b, builder: found ? "dockerfile" : "buildpacks" }))
  }, [found, methodPicked])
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
    setBuild(defaultBuildSettings)
    setMethodPicked(false)
    setRepo(emptyRepoPick)
    setBranch("")
    create.reset()
  }
  // Networking starts off. Ports and routes are set up later in the app's settings.
  const create = useMutation({
    mutationFn: () => api.post<{ id: string }>(`/projects/${projectId}/environments/${env.id}/apps`, {
      name,
      spec: { image, port: 0, routes: [] },
      ...(step === "repo" ? { repo: { connectionId: repo.connectionId, repo: repo.repo, branch, waitForCi, ...build } } : {}),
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

  const nameField = (
    <Field>
      <FieldLabel htmlFor="app-name">Name</FieldLabel>
      <Input id="app-name" autoFocus required maxLength={40} placeholder="checkout" value={name} onChange={(e) => setName(e.target.value)} />
    </Field>
  )

  return (
    <Dialog open={open} onOpenChange={(v) => { onOpenChange(v); if (!v) reset() }}>
      {/* The heading and the buttons stay put; only the fields scroll, on screens too short for them. */}
      <DialogContent className={cn("max-h-[90dvh] overflow-hidden", step === "source" ? "sm:max-w-xl" : step === "repo" ? "sm:max-w-4xl" : "sm:max-w-3xl")}>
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
          <form onSubmit={submit} className="flex min-h-0 max-h-[calc(90dvh-2rem)] flex-col gap-4">
            <DialogHeader>
              <DialogTitle>{step === "repo" ? "New app from a repo" : "New app from an image"}</DialogTitle>
              <DialogDescription>You can change everything here later.</DialogDescription>
            </DialogHeader>
            <div className="-mx-4 grid min-h-0 content-start gap-4 overflow-y-auto px-4 py-1">
              {create.error && <Alert variant="destructive"><AlertDescription>{create.error.message}</AlertDescription></Alert>}
              {step === "image" ? (
                <>
                  <div className="grid items-start gap-4 sm:grid-cols-[1fr_2fr]">
                    {nameField}
                    <Field>
                      <div className="flex items-center gap-1.5">
                        <FieldLabel htmlFor="app-image" className="w-auto">Image</FieldLabel>
                        <InfoTip>Must run as a normal user, not root, and come from a registry your Platform team allows.</InfoTip>
                      </div>
                      <Input id="app-image" required placeholder="ghcr.io/acme/checkout:1.4.2" value={image} onChange={(e) => setImage(e.target.value)} />
                      <RegistryMatch image={image} />
                    </Field>
                  </div>
                  <div className="grid gap-4 rounded-lg border p-3">
                    <Field orientation="horizontal">
                      <Switch id="app-auto-deploy" checked={autoDeploy} onCheckedChange={setAutoDeploy} />
                      <div className="flex flex-auto items-center gap-1.5">
                        <FieldLabel htmlFor="app-auto-deploy" className="w-auto flex-none">Follow new image versions</FieldLabel>
                        <InfoTip>When a newer tag is published, update the app to it. It starts once the app is deployed.</InfoTip>
                      </div>
                    </Field>
                    {autoDeploy && <AutoDeployFields value={policy} onChange={setPolicy} canDeploy={canDeploy} />}
                  </div>
                </>
              ) : (
                <div className="grid items-start gap-4 md:grid-cols-2">
                  <div className="grid gap-4">
                    {nameField}
                    <FormSection icon={GitBranch} title="Repository">
                      <RepoPicker base={`/projects/${projectId}/environments/${env.id}/git-sources`} value={repo} onChange={setRepo} />
                      <div className="grid items-end gap-3 sm:grid-cols-2">
                        <Field>
                          <FieldLabel htmlFor="app-branch">Branch</FieldLabel>
                          <Input id="app-branch" placeholder={repo.defaultBranch ? `${repo.defaultBranch} (default)` : "Default branch"}
                            value={branch} onChange={(e) => setBranch(e.target.value)} />
                        </Field>
                        <Field orientation="horizontal" className="h-8">
                          <Switch id="app-wait-for-ci" checked={waitForCi} onCheckedChange={setWaitForCi} />
                          <div className="flex flex-auto items-center gap-1.5">
                            <FieldLabel htmlFor="app-wait-for-ci" className="w-auto flex-none">Wait for CI</FieldLabel>
                            <InfoTip>Build a commit only after its CI checks pass. Commits that fail are skipped.</InfoTip>
                          </div>
                        </Field>
                      </div>
                    </FormSection>
                  </div>
                  <FormSection icon={Container} title="Build">
                    <BuildMethodFields value={build} note={found === false && !methodPicked ? "This branch has no Dockerfile, so Buildpacks is selected." : undefined}
                      onChange={(next) => { if (next.builder !== build.builder) setMethodPicked(true); setBuild(next) }} />
                  </FormSection>
                </div>
              )}
            </div>
            <DialogFooter>
              <Button type="button" variant="outline" onClick={() => setStep("source")}>Back</Button>
              <Button type="submit" disabled={create.isPending || (step === "repo" && (!repo.connectionId || !repo.repo))}>Add to canvas</Button>
            </DialogFooter>
          </form>
        )}
      </DialogContent>
    </Dialog>
  )
}
