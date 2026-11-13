import { Info, TriangleAlert } from "lucide-react"
import type { ReactNode } from "react"

import { Alert, AlertDescription } from "@/components/ui/alert"
import { Checkbox } from "@/components/ui/checkbox"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Slider } from "@/components/ui/slider"
import { Switch } from "@/components/ui/switch"
import {
  type App, type AppSpec, type Availability, type AvailabilityMode, type Instances,
  defaultScaleDownDelay, defaultTargetCpu, defaultTargetMemory, effectiveAvailability, maxInstances,
} from "@/lib/api"
import { cn } from "@/lib/utils"

interface Props {
  spec: AppSpec
  setSpec: (s: AppSpec) => void
  canWrite: boolean
  status: App["status"]
  deployed: boolean
}

// AvailabilitySettings is the Availability section of Settings: how many instances run,
// whether that follows load, and how much of the app planned maintenance may stop at once.
export function AvailabilitySettings({ spec, setSpec, canWrite, status, deployed }: Props) {
  return (
    <fieldset disabled={!canWrite} className="@container grid gap-8">
      <InstancesSection spec={spec} setSpec={setSpec} noMetrics={deployed && !!status && status.usage === null} />
      <AvailabilitySection spec={spec} setSpec={setSpec} />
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

function NumberField({ id, label, hint, value, onChange, min = 1, max = maxInstances }: {
  id: string; label: string; hint?: string; value: number; onChange: (n: number) => void; min?: number; max?: number
}) {
  return (
    <div className="grid content-start gap-2">
      <Label htmlFor={id} className="text-muted-foreground text-xs">{label}</Label>
      <Input id={id} type="number" min={min} max={max} value={Number.isFinite(value) && value !== 0 ? value : ""}
        onChange={(e) => onChange(e.target.value === "" ? 0 : Number(e.target.value))} />
      {hint && <p className="text-muted-foreground text-xs">{hint}</p>}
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

const availabilityOptions: { mode: AvailabilityMode; title: string; description: string }[] = [
  { mode: "none", title: "No protection", description: "Maintenance may stop every instance at once. Fine for background work that can pause." },
  { mode: "one-at-a-time", title: "One at a time", description: "Stops one instance, then waits for its replacement to be ready before stopping the next." },
  { mode: "percent", title: "Keep a share running", description: "Always keeps at least a percentage of the instances serving." },
  { mode: "count", title: "Keep a minimum running", description: "Always keeps at least a set number of instances serving." },
]

// AvailabilitySection protects the app from planned interruptions, such as node upgrades
// or the cluster shrinking. It's a PodDisruptionBudget, described by what it does.
function AvailabilitySection({ spec, setSpec }: { spec: AppSpec; setSpec: (s: AppSpec) => void }) {
  const isDefault = !spec.availability?.mode
  const a = effectiveAvailability(spec.availability, spec.instances)
  const byDefault = effectiveAvailability(undefined, spec.instances).mode
  const set = (next: Availability) => setSpec({ ...spec, availability: next })
  const fewest = spec.instances.min
  const pick = (mode: AvailabilityMode) => {
    if (mode === a.mode && !isDefault) return
    if (mode === "percent") set({ mode, value: 50 })
    else if (mode === "count") set({ mode, value: Math.max(1, fewest - 1) })
    else set({ mode })
  }

  return (
    <Group title="During maintenance"
      description="How much of the app may be stopped at once for planned work, such as a node being upgraded or the cluster shrinking. It doesn't prevent crashes, and an instance that is already failing never holds up maintenance.">
      <div role="radiogroup" aria-label="Availability during maintenance" className="grid gap-2 @lg:grid-cols-2">
        {availabilityOptions.map((o) => {
          const blocked = o.mode === "count" && fewest < 2 && a.mode !== "count"
          const selected = a.mode === o.mode
          return (
            <button key={o.mode} type="button" role="radio" aria-checked={selected} disabled={blocked}
              onClick={() => pick(o.mode)}
              className={cn("grid gap-1 rounded-md border px-3 py-2.5 text-left transition-colors disabled:cursor-not-allowed disabled:opacity-50",
                selected ? "border-primary bg-primary/5 ring-primary/30 ring-1" : "hover:bg-muted/50")}>
              <span className="flex items-center gap-2 text-sm font-medium">
                <span className={cn("flex size-3.5 items-center justify-center rounded-full border", selected && "border-primary")}>
                  {selected && <span className="bg-primary size-1.5 rounded-full" />}
                </span>
                {o.title}
                {o.mode === byDefault && <span className="text-muted-foreground text-xs font-normal">Default</span>}
              </span>
              <span className="text-muted-foreground text-xs leading-relaxed">
                {blocked ? "Needs at least 2 instances, so maintenance can still move one." : o.description}
              </span>
            </button>
          )
        })}
      </div>

      {a.mode === "percent" && (
        <div className="grid gap-3">
          <div className="flex items-baseline justify-between gap-4">
            <Label id="avail-percent">Keep running at least</Label>
            <span className="font-mono text-sm tabular-nums">{a.value ?? 50}%</span>
          </div>
          <Slider aria-labelledby="avail-percent" min={10} max={90} step={10} value={[a.value ?? 50]}
            onValueChange={([v]) => set({ mode: "percent", value: v })} />
          <p className="text-muted-foreground text-xs">
            Maintenance can always move at least one instance, so it's never stuck, even with few instances.
          </p>
        </div>
      )}
      {a.mode === "count" && (
        <div className="grid max-w-56">
          <NumberField id="avail-count" label="Keep running at least" value={a.value ?? 1} max={Math.max(1, fewest - 1)}
            hint={`Up to ${Math.max(1, fewest - 1)}, one fewer than the ${spec.instances.autoscale ? "minimum" : "number of"} instances, so maintenance can still move one.`}
            onChange={(n) => set({ mode: "count", value: n })} />
        </div>
      )}
      {a.mode !== "none" && fewest === 1 && (
        <p className="text-muted-foreground flex gap-2 text-xs leading-relaxed">
          <Info className="mt-px size-3.5 shrink-0" />
          With one instance there's nothing left running while it moves, so the app is briefly down. Run two or more for this to keep it up.
        </p>
      )}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <Summary spec={spec} />
        {isDefault ? (
          <span className="text-muted-foreground text-xs">Follows the number of instances until you pick an option.</span>
        ) : (
          <button type="button" className="text-muted-foreground hover:text-foreground text-xs underline underline-offset-2"
            onClick={() => setSpec({ ...spec, availability: undefined })}>
            Use the default
          </button>
        )}
      </div>
    </Group>
  )
}

// Summary says in one sentence what maintenance will do with the current numbers.
function Summary({ spec }: { spec: AppSpec }) {
  const a = effectiveAvailability(spec.availability, spec.instances)
  const n = spec.instances.min
  const of = spec.instances.autoscale ? `at the minimum of ${n}` : `with ${n}`
  let text: string
  switch (a.mode) {
    case "one-at-a-time": text = `${of[0].toUpperCase()}${of.slice(1)} instances, maintenance stops at most 1 at a time.`; break
    case "percent": {
      const down = Math.max(1, Math.ceil((n * (100 - (a.value ?? 50))) / 100))
      text = `${of[0].toUpperCase()}${of.slice(1)} instances, maintenance stops at most ${Math.min(down, n)} at a time.`
      break
    }
    case "count": {
      const down = Math.max(0, n - (a.value ?? 1))
      text = `${of[0].toUpperCase()}${of.slice(1)} instances, maintenance stops at most ${down} at a time.`
      break
    }
    default: text = "Maintenance may stop all instances at once."
  }
  return <p className="bg-muted/50 rounded-md px-3 py-2 text-xs">{text}</p>
}
