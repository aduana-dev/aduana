import { Info, TriangleAlert } from "lucide-react"
import type { ReactNode } from "react"

import { Alert, AlertDescription } from "@/components/ui/alert"
import { Checkbox } from "@/components/ui/checkbox"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Slider } from "@/components/ui/slider"
import { Switch } from "@/components/ui/switch"
import {
  type App, type AppSpec, type Instances,
  defaultScaleDownDelay, defaultTargetCpu, defaultTargetMemory, maxInstances,
} from "@/lib/api"
import { cn } from "@/lib/utils"

interface Props {
  spec: AppSpec
  setSpec: (s: AppSpec) => void
  canWrite: boolean
  status: App["status"]
  deployed: boolean
}

// AvailabilitySettings is the Availability section of Settings: how many instances run and
// whether that follows load. Planned maintenance isn't a setting: it follows the instances,
// stopping two or more one at a time and leaving a single one unprotected.
export function AvailabilitySettings({ spec, setSpec, canWrite, status, deployed }: Props) {
  return (
    <fieldset disabled={!canWrite} className="@container grid gap-8">
      <InstancesSection spec={spec} setSpec={setSpec} noMetrics={deployed && !!status && status.usage === null} />
    </fieldset>
  )
}

// Group is one titled setting inside the section, with an optional switch beside its title.
export function Group({ title, description, action, children }: {
  title: string; description: string; action?: ReactNode; children: ReactNode
}) {
  return (
    <div className="grid gap-3">
      <div className="grid gap-1">
        <div className="flex items-center gap-3">
          <h4 className="text-sm font-medium">{title}</h4>
          {action}
        </div>
        <p className="text-muted-foreground text-xs leading-relaxed">{description}</p>
      </div>
      <div className="grid gap-6 rounded-lg border p-4">{children}</div>
    </div>
  )
}

function NumberField({ id, label, value, onChange }: {
  id: string; label: string; value: number; onChange: (n: number) => void
}) {
  return (
    <div className="grid content-start gap-2">
      <Label htmlFor={id} className="text-muted-foreground text-xs">{label}</Label>
      <Input id={id} type="number" min={1} max={maxInstances} value={Number.isFinite(value) && value !== 0 ? value : ""}
        onChange={(e) => onChange(e.target.value === "" ? 0 : Number(e.target.value))} />
    </div>
  )
}

// InstancesSection switches between a fixed number of instances and automatic scaling.
// It keeps the spec in the shape the server stores, so a save doesn't come back different.
function InstancesSection({ spec, setSpec, noMetrics }: { spec: AppSpec; setSpec: (s: AppSpec) => void; noMetrics: boolean }) {
  const i = spec.instances
  const auto = !!i.autoscale
  const set = (next: Instances) => setSpec({ ...spec, instances: next })
  // A spec saved before memory could be chosen scales by CPU alone.
  const cpu = i.targetCpu || (i.targetMemory ? 0 : defaultTargetCpu)
  const memory = i.targetMemory || 0

  const turn = (on: boolean) => on
    ? set({ min: i.min, max: Math.min(maxInstances, Math.max(i.max, i.min * 2, i.min + 1)), autoscale: true, targetCpu: defaultTargetCpu, scaleDownDelaySeconds: defaultScaleDownDelay })
    : set({ min: i.min, max: i.min, autoscale: false })

  return (
    <Group title="Automatic scaling"
      description={auto ? "Adds instances when the app is busy and removes them when it's quiet." : "Runs a fixed number of instances."}
      action={<Switch checked={auto} onCheckedChange={turn} aria-label="Automatic scaling" />}>
      {auto ? (
        <>
          <div className="grid grid-cols-2 gap-4">
            <NumberField id="scale-min" label="At least" value={i.min} onChange={(min) => set({ ...i, min })} />
            <NumberField id="scale-max" label="At most" value={i.max} onChange={(max) => set({ ...i, max })} />
          </div>
          <div className="grid gap-3">
            <Label>Add instances when usage goes above</Label>
            <UsageTarget id="scale-cpu" label="CPU" value={cpu} fallback={defaultTargetCpu}
              onChange={(v) => set({ ...i, targetCpu: v || undefined, targetMemory: memory || undefined })} />
            <UsageTarget id="scale-memory" label="Memory" value={memory} fallback={defaultTargetMemory}
              onChange={(v) => set({ ...i, targetCpu: cpu || undefined, targetMemory: v || undefined })} />
            {!cpu && !memory && <p className="text-destructive text-xs">Choose CPU, memory, or both.</p>}
          </div>
          {noMetrics && (
            <Alert>
              <TriangleAlert />
              <AlertDescription>This cluster doesn't report usage yet, so the app stays at its minimum until it does.</AlertDescription>
            </Alert>
          )}
        </>
      ) : (
        <div className="grid max-w-56">
          <NumberField id="scale-fixed" label="Instances" value={i.min}
            onChange={(n) => set({ ...i, min: n, max: n })} />
        </div>
      )}
      {i.min === 1 && (
        <p className="text-muted-foreground flex gap-2 text-xs leading-relaxed">
          <Info className="mt-px size-3.5 shrink-0" />
          With a single instance the app is briefly unavailable whenever it restarts. Two or more keep it up.
        </p>
      )}
    </Group>
  )
}

// UsageTarget turns one resource on or off for scaling and sets its level. Zero is off.
function UsageTarget({ id, label, value, fallback, onChange }: {
  id: string; label: string; value: number; fallback: number; onChange: (v: number) => void
}) {
  const on = value > 0
  return (
    <div className="flex items-center gap-4">
      <label className="flex w-24 shrink-0 items-center gap-2 text-sm">
        <Checkbox id={id} checked={on} onCheckedChange={(c) => onChange(c === true ? fallback : 0)} />
        {label}
      </label>
      <Slider aria-label={`${label} level`} min={10} max={95} step={5} value={[on ? value : fallback]} disabled={!on}
        onValueChange={([v]) => onChange(v)} className="flex-1" />
      <span className={cn("w-12 shrink-0 text-right font-mono text-sm tabular-nums", !on && "text-muted-foreground")}>
        {on ? `${value}%` : "Off"}
      </span>
    </div>
  )
}
