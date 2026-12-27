import { useQuery } from "@tanstack/react-query"
import { Info, TriangleAlert } from "lucide-react"
import type { ReactNode } from "react"

import { Group } from "@/components/availability-settings"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Switch } from "@/components/ui/switch"
import {
  api, type AppSpec, type DeploySpec, type DeployStrategy, type PreviewMode, type WorkloadType,
  defaultBlueGreenDelay, defaultPreviewHeader, defaultPreviewSuffix, defaultPreviewValue, defaultSurge, defaultUnavailable,
  previewHost, routeURL,
} from "@/lib/api"
import { cn } from "@/lib/utils"

interface Props {
  spec: AppSpec
  setSpec: (s: AppSpec) => void
  canWrite: boolean
  base: string // The app's API path
  savedWorkload?: WorkloadType // What the app runs as now, to warn when that changes
  savedStartOrder?: DeploySpec["startOrder"] // What the app has saved, to say when it changes
}

const workloads: { value: WorkloadType; title: string; description: string }[] = [
  { value: "stateless", title: "Stateless", description: "Instances are interchangeable and get new names on each deploy. Suits web apps and APIs that keep their data in a database or another service." },
  { value: "stateful", title: "Stateful", description: "Each instance keeps a stable name and address (app-0, app-1…) across restarts and deploys, and starts and updates in order. Suits databases, queues and clustered apps." },
]

const strategies: { value: DeployStrategy; title: string; description: string }[] = [
  { value: "rolling", title: "Rolling update", description: "Replaces instances a few at a time, so the app keeps serving. Old and new run side by side for a moment." },
  { value: "recreate", title: "Recreate", description: "Stops every instance, then starts the new ones. The app is down in between, but two versions never run at once." },
  { value: "blueGreen", title: "Blue/Green", description: "Starts the new revision beside the live one, then moves all traffic at once when it's promoted. Rolling back is instant." },
]

// DeployStrategySettings is the Deployment section of Settings: how a new revision
// replaces the running one.
export function DeployStrategySettings({ spec, setSpec, canWrite, base, savedWorkload, savedStartOrder }: Props) {
  const d = spec.deploy ?? {}
  const workload = d.workload ?? "stateless"
  const stateful = workload === "stateful"
  const strategy = stateful ? "rolling" : d.strategy ?? "rolling"
  const set = (next: DeploySpec) => setSpec({ ...spec, deploy: next })
  const pickWorkload = (value: WorkloadType) => {
    if (value === workload) return
    if (value === "stateful") set({ workload: value, strategy: "rolling" })
    else set({ workload: value, strategy: "rolling", rolling: { maxSurge: defaultSurge, maxUnavailable: defaultUnavailable } })
  }
  const pick = (value: DeployStrategy) => {
    if (value === strategy || stateful) return
    if (value === "rolling") set({ strategy: value, rolling: { maxSurge: defaultSurge, maxUnavailable: defaultUnavailable } })
    else if (value === "recreate") set({ strategy: value })
    else set({ strategy: value, blueGreen: { scaleDownDelaySeconds: defaultBlueGreenDelay, preview: { mode: "none" } } })
  }

  return (
    <fieldset disabled={!canWrite} className="@container grid gap-8">
      <Group title="Workload type" description="Whether instances are interchangeable or each keeps its own identity. It applies from the next deploy.">
        <RadioCards label="Workload type" value={workload} onChange={pickWorkload}
          options={workloads.map((w) => w.value === "stateless" && spec.volume
            ? { ...w, description: "Not available while the app has a volume. Detach it first.", disabled: true }
            : { ...w, badge: w.value === "stateless" ? "Default" : undefined })} />
        {workload !== (savedWorkload ?? "stateless") && (
          <p className="text-muted-foreground flex gap-2 text-xs leading-relaxed">
            <Info className="mt-px size-3.5 shrink-0" />
            Changing the type replaces the running instances on the next deploy. Stateful apps need the cluster agent installed from a recent install manifest.
          </p>
        )}
      </Group>
      {stateful && (
        <Group title="Start order" description="How instances start, stop and scale. Updates still replace one instance at a time.">
          <RadioCards label="Start order" value={d.startOrder === "parallel" ? "parallel" : "ordered"}
            onChange={(v) => set({ ...d, startOrder: v === "parallel" ? "parallel" : undefined })}
            options={[
              { value: "ordered", title: "One at a time", badge: "Default",
                description: "Each instance starts once the one before it is ready, and they stop in reverse. Suits databases with a primary that starts first." },
              { value: "parallel", title: "All at once",
                description: "Every instance starts and stops together. Clusters such as RabbitMQ need it to come back after a full restart." },
            ]} />
          {(d.startOrder ?? "ordered") !== (savedStartOrder ?? "ordered") && savedWorkload === "stateful" && (
            <p className="text-muted-foreground flex gap-2 text-xs leading-relaxed">
              <Info className="mt-px size-3.5 shrink-0" />
              Changing it replaces the app's StatefulSet on the next deploy; the running instances keep running. It needs a recent cluster agent.
            </p>
          )}
        </Group>
      )}
      <Group title="Strategy" description="How a deploy replaces what's running. It applies from the next deploy.">
        <RadioCards label="Deployment strategy" value={strategy} onChange={pick}
          options={strategies.map((s) => stateful && s.value !== "rolling"
            ? { ...s, description: "Not available for stateful apps.", disabled: true }
            : { ...s, badge: s.value === "rolling" ? "Default" : undefined })} />
        {strategy === "rolling" && (stateful ? (
          <p className="text-muted-foreground flex gap-2 text-xs leading-relaxed">
            <Info className="mt-px size-3.5 shrink-0" />
            Instances update one at a time, from the highest number down, each waiting for the one before to be ready.
          </p>
        ) : <RollingFields d={d} set={set} />)}
        {strategy === "recreate" && (
          <Alert>
            <TriangleAlert />
            <AlertDescription>Every deploy and restart takes the app down until the new instances are ready.</AlertDescription>
          </Alert>
        )}
      </Group>
      {strategy === "blueGreen" && <BlueGreenFields spec={spec} d={d} set={set} base={base} />}
    </fieldset>
  )
}

export function RadioCards<T extends string>({ label, value, onChange, options, className }: {
  label: string; value: T; onChange: (v: T) => void
  className?: string // Such as the number of columns
  options: { value: T; title: string; description: ReactNode; badge?: string; disabled?: boolean }[]
}) {
  return (
    <div role="radiogroup" aria-label={label} className={cn("grid gap-2 @lg:grid-cols-3", className)}>
      {options.map((o) => {
        const selected = value === o.value
        return (
          <button key={o.value} type="button" role="radio" aria-checked={selected} disabled={o.disabled}
            onClick={() => onChange(o.value)}
            className={cn("grid content-start gap-1 rounded-md border px-3 py-2.5 text-left transition-colors disabled:cursor-not-allowed disabled:opacity-50",
              selected ? "border-primary bg-primary/5 ring-primary/30 ring-1" : "hover:bg-muted/50")}>
            <span className="flex items-center gap-2 text-sm font-medium">
              <span className={cn("flex size-3.5 shrink-0 items-center justify-center rounded-full border", selected && "border-primary")}>
                {selected && <span className="bg-primary size-1.5 rounded-full" />}
              </span>
              {o.title}
              {o.badge && <span className="text-muted-foreground text-xs font-normal">{o.badge}</span>}
            </span>
            <span className="text-muted-foreground text-xs leading-relaxed">{o.description}</span>
          </button>
        )
      })}
    </div>
  )
}

function Field({ id, label, hint, children }: { id: string; label: string; hint?: ReactNode; children: ReactNode }) {
  return (
    <div className="grid content-start gap-2">
      <Label htmlFor={id} className="text-muted-foreground text-xs">{label}</Label>
      {children}
      {hint && <p className="text-muted-foreground text-xs leading-relaxed">{hint}</p>}
    </div>
  )
}

function RollingFields({ d, set }: { d: DeploySpec; set: (d: DeploySpec) => void }) {
  const r = { maxSurge: d.rolling?.maxSurge ?? defaultSurge, maxUnavailable: d.rolling?.maxUnavailable ?? defaultUnavailable }
  return (
    <div className="grid gap-4 @md:grid-cols-2">
      <Field id="rolling-surge" label="Extra instances during the update" hint="A number, or a share of the instances such as 25%.">
        <Input id="rolling-surge" value={r.maxSurge} onChange={(e) => set({ ...d, rolling: { ...r, maxSurge: e.target.value } })} />
      </Field>
      <Field id="rolling-unavailable" label="Instances that may be unavailable" hint="0 keeps every instance serving until its replacement is ready.">
        <Input id="rolling-unavailable" value={r.maxUnavailable} onChange={(e) => set({ ...d, rolling: { ...r, maxUnavailable: e.target.value } })} />
      </Field>
    </div>
  )
}

const previewModes: { value: PreviewMode; title: string; description: string }[] = [
  { value: "none", title: "No external preview", description: "Only other apps in the environment reach the new revision, at its preview address." },
  { value: "header", title: "Same URL with a header", description: "Requests to the app's URLs that carry a header go to the new revision." },
  { value: "subdomain", title: "Preview subdomain", description: "Each route gets a preview host, such as shop-preview.example.com." },
]

function BlueGreenFields({ spec, d, set, base }: { spec: AppSpec; d: DeploySpec; set: (d: DeploySpec) => void; base: string }) {
  const bg = d.blueGreen ?? {}
  const p = bg.preview ?? {}
  const mode = p.mode ?? "none"
  const setBG = (next: NonNullable<DeploySpec["blueGreen"]>) => set({ ...d, blueGreen: next })
  const setPreview = (next: NonNullable<NonNullable<DeploySpec["blueGreen"]>["preview"]>) => setBG({ ...bg, preview: next })
  const pickMode = (m: PreviewMode) => {
    if (m === mode) return
    if (m === "header") setPreview({ mode: m, headerName: defaultPreviewHeader, headerValue: defaultPreviewValue })
    else if (m === "subdomain") setPreview({ mode: m, suffix: defaultPreviewSuffix })
    else setPreview({ mode: m })
  }
  const minutes = Math.round((bg.scaleDownDelaySeconds ?? 0) / 60)
  const routes = spec.routes
  const networking = !!spec.port

  return (
    <>
      <Group title="Promotion"
        description="The new revision starts in the slot that isn't serving. Promoting it moves all traffic, public and from other apps, at once."
        action={<Switch checked={!!bg.autoPromote} onCheckedChange={(on) => setBG({ ...bg, autoPromote: on })} aria-label="Promote automatically" />}>
        <p className="text-sm">
          {bg.autoPromote
            ? "Promotes on its own as soon as every new instance is healthy."
            : "Waits for someone to promote it from the Deployments tab, so you can check it first."}
        </p>
        <div className="grid max-w-64">
          <Field id="bg-delay" label="Keep the previous revision running for (minutes)"
            hint="Rolling back within this time only switches traffic back. 0 stops it right after promotion.">
            <Input id="bg-delay" type="number" min={0} max={60} value={minutes}
              onChange={(e) => setBG({ ...bg, scaleDownDelaySeconds: Math.max(0, Math.round(Number(e.target.value) || 0)) * 60 })} />
          </Field>
        </div>
        <p className="text-muted-foreground flex gap-2 text-xs leading-relaxed">
          <Info className="mt-px size-3.5 shrink-0" />
          Both revisions run at full size while a rollout is in progress, so the app needs room for twice its instances.
        </p>
      </Group>

      <Group title="Preview" description="How people reach the new revision before it's promoted.">
        {!networking ? (
          <p className="text-muted-foreground text-xs">Turn networking on to preview the new revision.</p>
        ) : (
          <>
            <RadioCards label="Preview" value={mode} onChange={pickMode} options={previewModes} />
            {mode === "header" && (
              <div className="grid gap-4 @md:grid-cols-2">
                <Field id="preview-header" label="Header">
                  <Input id="preview-header" value={p.headerName ?? ""} placeholder={defaultPreviewHeader}
                    onChange={(e) => setPreview({ ...p, headerName: e.target.value })} />
                </Field>
                <Field id="preview-value" label="Value">
                  <Input id="preview-value" value={p.headerValue ?? ""} placeholder={defaultPreviewValue}
                    onChange={(e) => setPreview({ ...p, headerValue: e.target.value })} />
                </Field>
              </div>
            )}
            {mode === "subdomain" && (
              <div className="grid max-w-64">
                <Field id="preview-suffix" label="Suffix" hint="Added to the first part of each route's host.">
                  <Input id="preview-suffix" value={p.suffix ?? ""} placeholder={defaultPreviewSuffix}
                    onChange={(e) => setPreview({ ...p, suffix: e.target.value.toLowerCase() })} />
                </Field>
              </div>
            )}
            {mode !== "none" && <PreviewExamples mode={mode} preview={p} routes={routes} base={base} />}
          </>
        )}
      </Group>
    </>
  )
}

function PreviewExamples({ mode, preview, routes, base }: {
  mode: PreviewMode; preview: NonNullable<NonNullable<DeploySpec["blueGreen"]>["preview"]>; routes: AppSpec["routes"]; base: string
}) {
  const domains = useQuery({
    queryKey: ["domains", base],
    queryFn: () => api.get<{ domains: { host: string; verified: boolean }[] }>(`${base}/domains`).then((r) => r.domains),
    enabled: mode === "subdomain",
  })
  const customHosts = (domains.data ?? []).some((x) => x.verified)
  if (!routes.length) {
    return <p className="text-muted-foreground text-xs">Add an external endpoint in Networking to preview the new revision from outside.</p>
  }
  const header = preview.headerName || defaultPreviewHeader
  const value = preview.headerValue ?? defaultPreviewValue
  const suffix = preview.suffix || defaultPreviewSuffix
  const lines = routes.slice(0, 3).map((r) => mode === "header"
    ? `curl -H '${header}: ${value}' https://${routeURL(r)}`
    : `https://${routeURL({ ...r, host: previewHost(r.host, suffix) })}`)
  return (
    <div className="grid gap-2">
      <p className="text-muted-foreground text-xs">While a new revision waits for promotion:</p>
      <pre className="bg-muted/50 overflow-x-auto rounded-md px-3 py-2 font-mono text-xs leading-relaxed">{lines.join("\n")}{routes.length > 3 ? `\n… and ${routes.length - 3} more` : ""}</pre>
      {mode === "header" && (
        <p className="text-muted-foreground text-xs leading-relaxed">A longer path from another app on the same host still wins over the header.</p>
      )}
      {mode === "subdomain" && customHosts && (
        <p className="text-muted-foreground text-xs leading-relaxed">Custom domains have no preview subdomain. Use a header to preview them.</p>
      )}
    </div>
  )
}
