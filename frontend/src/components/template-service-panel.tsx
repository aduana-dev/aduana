import { Box, GitBranch, HardDrive, KeyRound, Package, Plus, Trash2, TriangleAlert, X } from "lucide-react"
import { useCallback, useEffect, useState, type FormEvent } from "react"

import { SettingsTab } from "@/components/app-inspector"
import { AdvancedBuildSettings } from "@/components/build-options"
import { AvailabilitySettings } from "@/components/availability-settings"
import { DeployStrategySettings } from "@/components/deploy-strategy-settings"
import { RefTextarea } from "@/components/ref-textarea"
import { RepoPicker } from "@/components/repo-picker"
import { SizeSlider, mountProblem } from "@/components/volume-dialog"
import { Empty, EmptyDescription, EmptyHeader } from "@/components/ui/empty"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { Switch } from "@/components/ui/switch"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import type { AppSpec, TemplateDoc, TemplateProblem, TemplateService, TemplateVariable } from "@/lib/api"
import { emptyRepoPick, type RepoPick } from "@/lib/repo-pick"
import { referencesFor } from "@/lib/templates"
import { cn } from "@/lib/utils"

const namePattern = /^[a-z]([a-z0-9-]*[a-z0-9])?$/

// TemplateServicePanel edits one service of a template draft: its variables and settings.
// Every edit goes to the draft, which saves itself.
// TemplateRepoField picks a template service's repo from the Git servers' lists, like the
// new app dialog. A template isn't tied to a connection, so it keeps the repo's clone URL,
// and the server is found from it when the template is deployed.
export function TemplateRepoField({ templateId, url, onUrl }: { templateId: string; url: string; onUrl: (url: string) => void }) {
  const [pick, setPick] = useState<RepoPick>(emptyRepoPick)
  const change = useCallback((p: RepoPick) => {
    setPick(p)
    if (p.url !== undefined && p.url !== url) onUrl(p.url)
  }, [url, onUrl])
  return (
    <div className="grid gap-3">
      <RepoPicker base={`/templates/${templateId}/git-sources`} value={pick} onChange={change} cloneUrl initialUrl={url} idPrefix="tpl" />
      {url && <p className="text-muted-foreground text-xs break-all">Clone URL: <code className="font-mono">{url}</code></p>}
    </div>
  )
}

export function TemplateServicePanel({ templateId, doc, service, problems, onChange, onRename, onDelete, onClose, onOpenVolume }: {
  templateId: string
  doc: TemplateDoc
  service: TemplateService | null
  problems: TemplateProblem[]
  onChange: (s: TemplateService) => void
  onRename: (name: string) => void
  onDelete: () => void
  onClose: () => void
  onOpenVolume: () => void
}) {
  return (
    <Sheet open={!!service} modal={false} onOpenChange={(v) => !v && onClose()}>
      <SheetContent showCloseButton={false}
        className="flex flex-col gap-0 overflow-hidden data-[side=right]:w-full data-[side=right]:max-w-none data-[side=right]:sm:max-w-none data-[side=right]:md:w-[60vw] data-[side=right]:md:min-w-[36rem]"
        style={{ pointerEvents: "auto" }} onInteractOutside={(e) => e.preventDefault()}>
        {service && <Panel templateId={templateId} key={service.key} doc={doc} service={service} problems={problems} onChange={onChange} onRename={onRename}
          onDelete={onDelete} onClose={onClose} onOpenVolume={onOpenVolume} />}
      </SheetContent>
    </Sheet>
  )
}

function Panel({ templateId, doc, service: s, problems, onChange, onRename, onDelete, onClose, onOpenVolume }: {
  templateId: string; doc: TemplateDoc; service: TemplateService; problems: TemplateProblem[]
  onChange: (s: TemplateService) => void; onRename: (name: string) => void; onDelete: () => void; onClose: () => void; onOpenVolume: () => void
}) {
  const [name, setName] = useState(s.name)
  useEffect(() => setName(s.name), [s.name])
  const nameProblem = !namePattern.test(name) || name.length > 40 ? "Use lowercase letters, numbers and dashes, starting with a letter"
    : doc.services.some((o) => o.key !== s.key && o.name === name) ? "Another service has this name" : null
  const commitName = () => { if (!nameProblem && name !== s.name) onRename(name) }

  return (
    <Tabs defaultValue="variables" className="min-h-0 flex-1 gap-0">
      <div className="px-6 pt-16 sm:px-8">
        <SheetHeader className="flex-row items-center gap-4 p-0">
          <span className="bg-muted flex size-11 shrink-0 items-center justify-center rounded-xl border">
            {s.source === "repo" ? <GitBranch className="size-5" /> : <Package className="size-5" />}
          </span>
          <div className="grid min-w-0 flex-1 gap-1">
            <SheetTitle className="sr-only">{s.name}</SheetTitle>
            <Input value={name} onChange={(e) => setName(e.target.value)} onBlur={commitName} aria-label="Service name"
              onKeyDown={(e) => e.key === "Enter" && commitName()}
              className="h-9 max-w-sm border-transparent display px-1 text-2xl shadow-none md:text-2xl hover:border-input focus-visible:border-input" />
            <SheetDescription className="text-xs">
              {nameProblem ? <span className="text-destructive">{nameProblem}</span> : "The app's name when the template is deployed. People can change it then."}
            </SheetDescription>
          </div>
          <Button variant="ghost" size="icon" className="ml-auto self-start" aria-label="Close" onClick={onClose}><X /></Button>
        </SheetHeader>
        <TabsList variant="line" className="-mb-px mt-6 w-full group-data-horizontal/tabs:h-auto justify-start gap-6 p-0">
          {[["variables", "Variables"], ["settings", "Settings"]].map(([value, label]) => (
            <TabsTrigger key={value} value={value} className="flex-none rounded-none border-0 px-0 pt-0 pb-3 text-sm group-data-horizontal/tabs:after:bottom-0">{label}</TabsTrigger>
          ))}
        </TabsList>
      </div>
      <div className="min-h-0 flex-1 overflow-y-auto border-t px-6 py-6 sm:px-8">
        {problems.length > 0 && (
          <Alert className="mb-6 border-warning/40">
            <TriangleAlert className="text-warning" />
            <AlertDescription>
              <ul className="grid gap-1">{problems.map((p, i) => <li key={i}>{p.message}</li>)}</ul>
            </AlertDescription>
          </Alert>
        )}
        <TabsContent value="variables">
          <TemplateVariables variables={s.variables} references={referencesFor(doc, s.key)}
            onChange={(variables) => onChange({ ...s, variables })} />
        </TabsContent>
        <TabsContent value="settings">
          <ServiceSettings templateId={templateId} service={s} onChange={onChange} onDelete={onDelete} onOpenVolume={onOpenVolume} />
        </TabsContent>
      </div>
    </Tabs>
  )
}

// TemplateVariables edits a service's variables, with what people see when they deploy.
function TemplateVariables({ variables, references, onChange }: {
  variables: TemplateVariable[]; references: string[]; onChange: (v: TemplateVariable[]) => void
}) {
  const set = (i: number, v: Partial<TemplateVariable>) => onChange(variables.map((x, j) => (j === i ? { ...x, ...v } : x)))
  const add = (v: TemplateVariable) => onChange([...variables, v])
  return (
    <div className="grid gap-4">
      <p className="text-muted-foreground text-sm leading-relaxed">
        Reference another service with <code className="text-xs">{"${{ service.NAME }}"}</code>, this one's own automatic variables with{" "}
        <code className="text-xs">{"${{ E_APP_NAME }}"}</code>, and generate a random value with{" "}
        <code className="text-xs">{"${{ secret(32) }}"}</code>. Leave a value empty to ask for it when the template is deployed, unless it's optional.
      </p>
      {variables.length === 0 && (
        <Empty className="rounded-md border px-4 py-6">
          <EmptyHeader>
            <EmptyDescription>No variables yet.</EmptyDescription>
          </EmptyHeader>
        </Empty>
      )}
      {variables.map((v, i) => {
        const required = !v.value.trim() && !v.optional
        const generated = /\$\{\{\s*secret\(/.test(v.value)
        return (
          <div key={i} className="grid gap-3 rounded-lg border p-3">
            <div className="flex items-start gap-2">
              <Input value={v.name} placeholder="NAME" aria-label="Variable name" className="font-mono text-xs"
                onChange={(e) => set(i, { name: e.target.value.toUpperCase().replace(/[^A-Z0-9_]/g, "_") })} />
              <Button variant="ghost" size="icon" className="shrink-0" aria-label={`Remove ${v.name || "variable"}`}
                onClick={() => onChange(variables.filter((_, j) => j !== i))}><Trash2 /></Button>
            </div>
            <RefTextarea value={v.value} onValueChange={(value) => set(i, { value })} references={references} rows={1}
              placeholder={v.optional ? "Optional: empty leaves it out" : "Empty: asked when deploying"} className="min-h-9 font-mono text-xs" aria-label="Value" />
            <Input value={v.description ?? ""} placeholder="Description people see when they deploy" aria-label="Description" className="text-xs"
              onChange={(e) => set(i, { description: e.target.value })} />
            <div className="flex flex-wrap items-center gap-x-5 gap-y-2 text-sm">
              <label className="flex items-center gap-2"><Checkbox checked={!!v.optional} onCheckedChange={(c) => set(i, { optional: c === true })} /> Optional</label>
              <label className="flex items-center gap-2"><Checkbox checked={!!v.secret} onCheckedChange={(c) => set(i, { secret: c === true })} /> Secret</label>
              <span className="text-muted-foreground ml-auto text-xs">
                {required ? <span className="text-primary">Asked at deploy</span> : generated ? "Generated at deploy" : v.optional && !v.value.trim() ? "Left out unless filled in" : ""}
              </span>
            </div>
          </div>
        )
      })}
      <div className="flex flex-wrap gap-2">
        <Button variant="outline" size="sm" onClick={() => add({ name: "", value: "" })}><Plus /> Add variable</Button>
        <Button variant="outline" size="sm" onClick={() => add({ name: "", value: "${{ secret(32) }}", secret: true })}><KeyRound /> Add generated secret</Button>
      </div>
    </div>
  )
}

// ServiceSettings reuses the app panel's settings. A template keeps the image apart from
// the settings, so it is put back in while they're edited.
function ServiceSettings({ templateId, service: s, onChange, onDelete, onOpenVolume }: {
  templateId: string; service: TemplateService; onChange: (s: TemplateService) => void; onDelete: () => void; onOpenVolume: () => void
}) {
  const spec: AppSpec = { ...s.spec, image: s.image ?? "", routes: [], variables: {} }
  const setSpec = (next: AppSpec) => {
    const { image, ...rest } = next
    onChange({ ...s, image: s.source === "image" ? image : s.image, spec: { ...rest, image: "", routes: [], variables: {} } })
  }
  const repo = s.repo ?? { url: "", branch: "", dockerfile: "Dockerfile" }
  const setRepo = (r: Partial<typeof repo>) => onChange({ ...s, repo: { ...repo, ...r } })
  return (
    <SettingsTab spec={spec} setSpec={setSpec} canWrite
      source={s.source === "repo" ? { url: repo.url || "No repository yet", branch: repo.branch, dockerfile: repo.dockerfile, waitForCi: false } : undefined}
      repoSettings={s.source === "repo" && (
        <div className="grid gap-4">
          <TemplateRepoField key={s.key} templateId={templateId} url={repo.url} onUrl={(url) => setRepo({ url })} />
          <div className="grid gap-2">
            <Label htmlFor="tpl-branch">Branch</Label>
            <Input id="tpl-branch" className="sm:w-1/2" value={repo.branch} placeholder="Asked at deploy" onChange={(e) => setRepo({ branch: e.target.value })} />
          </div>
          <div className="grid gap-2">
            <Label htmlFor="tpl-dockerfile">Dockerfile path</Label>
            <Input id="tpl-dockerfile" value={repo.dockerfile} onChange={(e) => setRepo({ dockerfile: e.target.value })} />
          </div>
          <AdvancedBuildSettings key={s.key} value={{ context: repo.context || ".", target: repo.target ?? "", buildArgs: repo.buildArgs ?? {} }} onChange={(b) => setRepo(b)} />
        </div>
      )}
      autoDeploy={s.source === "image" && (
        <label className="flex items-start justify-between gap-4">
          <span className="grid gap-1">
            <span className="text-sm">Ask for the tag when deploying</span>
            <span className="text-muted-foreground text-xs">People pick the version, with this image's tag as the default.</span>
          </span>
          <Switch checked={!!s.tagInput} onCheckedChange={(tagInput) => onChange({ ...s, tagInput })} />
        </label>
      )}
      deployment={<DeployStrategySettings spec={spec} setSpec={setSpec} canWrite base="" savedWorkload={s.spec.deploy?.workload} savedStartOrder={s.spec.deploy?.startOrder} />}
      availability={<AvailabilitySettings spec={spec} setSpec={setSpec} canWrite status={null} deployed={false} />}
      danger={
        <div className="grid gap-4">
          <div className="flex items-center justify-between gap-4">
            <span className="grid gap-1">
              <span className="text-sm font-medium">Volume</span>
              <span className="text-muted-foreground text-xs">{s.spec.volume ? `${s.spec.volume.mountPath}, ${s.spec.volume.sizeGi} Gi per instance` : "None. Attach one for data that must survive restarts."}</span>
            </span>
            <Button variant="outline" size="sm" onClick={onOpenVolume}><HardDrive /> {s.spec.volume ? "Edit volume" : "Attach volume"}</Button>
          </div>
          <div className="flex items-center justify-between gap-4">
            <span className="grid gap-1">
              <span className="text-sm font-medium">Delete service</span>
              <span className="text-muted-foreground text-xs">Removes it from the draft, with the connections to it.</span>
            </span>
            <Button variant="destructive" size="sm" onClick={onDelete}><Trash2 /> Delete</Button>
          </div>
        </div>
      } />
  )
}

// TemplateVolumeDialog attaches, changes or removes a service's volume in the draft.
export function TemplateVolumeDialog({ service, onChange, onClose }: {
  service: TemplateService | null; onChange: (s: TemplateService) => void; onClose: () => void
}) {
  return (
    <Dialog open={!!service} onOpenChange={(v) => !v && onClose()}>
      <DialogContent className="sm:max-w-lg">
        {service && <VolumeForm key={service.key} service={service} onChange={onChange} onClose={onClose} />}
      </DialogContent>
    </Dialog>
  )
}

function VolumeForm({ service: s, onChange, onClose }: { service: TemplateService; onChange: (s: TemplateService) => void; onClose: () => void }) {
  const [mountPath, setMountPath] = useState(s.spec.volume?.mountPath ?? "")
  const [sizeGi, setSizeGi] = useState(s.spec.volume?.sizeGi ?? 5)
  const problem = mountProblem(mountPath)
  const submit = (e: FormEvent) => {
    e.preventDefault()
    if (problem) return
    onChange({ ...s, spec: { ...s.spec, volume: { mountPath: mountPath.trim(), sizeGi }, deploy: { ...s.spec.deploy, workload: "stateful", strategy: "rolling" } } })
    onClose()
  }
  return (
    <form onSubmit={submit} className="grid gap-4">
      <DialogHeader>
        <DialogTitle className="flex items-center gap-2"><Box className="text-muted-foreground size-4" /> {s.spec.volume ? "Volume" : "Attach a volume"} · {s.name}</DialogTitle>
        <DialogDescription>Each instance gets its own volume, so {s.name} runs as stateful.</DialogDescription>
      </DialogHeader>
      <div className="grid gap-2">
        <Label htmlFor="tpl-volume-path">Mount path</Label>
        <Input id="tpl-volume-path" autoFocus placeholder="/data" value={mountPath} onChange={(e) => setMountPath(e.target.value)} />
        {mountPath && problem && <p className="text-destructive text-xs">{problem}</p>}
      </div>
      <SizeSlider value={sizeGi} onChange={setSizeGi} />
      <DialogFooter className={cn(s.spec.volume && "sm:justify-between")}>
        {s.spec.volume && (
          <Button type="button" variant="ghost" className="text-destructive"
            onClick={() => { onChange({ ...s, spec: { ...s.spec, volume: undefined } }); onClose() }}>Remove volume</Button>
        )}
        <div className="flex gap-2">
          <Button type="button" variant="outline" onClick={onClose}>Cancel</Button>
          <Button type="submit" disabled={!!problem}>{s.spec.volume ? "Save" : "Attach volume"}</Button>
        </div>
      </DialogFooter>
    </form>
  )
}
