import { useQuery } from "@tanstack/react-query"
import { Clock, HardDrive, Pause, Play, X } from "lucide-react"
import { useEffect, useMemo, useState, type FormEvent } from "react"
import { Area, AreaChart, CartesianGrid, ReferenceLine, XAxis, YAxis } from "recharts"
import { toast } from "@yusufceng1z/ding-react"

import { ConfirmDialog } from "@/components/name-dialog"
import { Button } from "@/components/ui/button"
import { ChartContainer, ChartTooltip, ChartTooltipContent, type ChartConfig } from "@/components/ui/chart"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue, SelectGroup } from "@/components/ui/select"
import { Slider } from "@/components/ui/slider"
import { Sheet, SheetClose, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { api, maxVolumeSize, minVolumeSize, type App, type AppSpec, type Volume, type VolumeUsage } from "@/lib/api"
import { cn } from "@/lib/utils"

// mountProblem is why a mount path can't be saved, or null.
export function mountProblem(path: string): string | null {
  const p = path.trim()
  if (!p.startsWith("/")) return "Enter an absolute path, such as /data"
  if (p === "/") return "Choose a folder such as /data, not /"
  return null
}

// saveVolume writes the app's volume into its latest settings, as a change to apply. A
// volume makes the app stateful, so each instance keeps its own data.
async function saveVolume(base: string, app: App, volume: Volume | undefined) {
  const spec: AppSpec = { ...app.spec, volume }
  if (volume) spec.deploy = { ...app.spec.deploy, workload: "stateful" }
  await api.put(`${base}/apps/${app.id}`, { spec })
}

function formatGi(bytes: number, digits = 1) {
  return `${(bytes / 2 ** 30).toFixed(digits)} Gi`
}

// VolumeDialog attaches a volume to an app that has none, in a small dialog, or opens the
// drawer of the volume an app has: how full it was over time, and its settings.
export function VolumeDialog({ app, base, canWrite, onClose, onSaved }: {
  app: App | null
  base: string
  canWrite: boolean
  onClose: () => void
  onSaved: () => void
}) {
  const volume = app?.spec.volume
  return (
    <>
      <Dialog open={app !== null && !volume} onOpenChange={(v) => !v && onClose()}>
        <DialogContent className="sm:max-w-lg">
          {app && !volume && <AttachVolume key={app.id} app={app} base={base} onClose={onClose} onSaved={onSaved} />}
        </DialogContent>
      </Dialog>
      <Sheet open={app !== null && !!volume} modal={false} onOpenChange={(v) => !v && onClose()}>
        <SheetContent showCloseButton={false}
          className="flex flex-col gap-0 overflow-hidden data-[side=right]:w-full data-[side=right]:max-w-none data-[side=right]:sm:max-w-none data-[side=right]:md:w-[60vw] data-[side=right]:md:min-w-[36rem]"
          style={{ pointerEvents: "auto" }} onInteractOutside={(e) => e.preventDefault()}>
          {app && volume && <VolumeDrawer key={app.id} app={app} volume={volume} base={base} canWrite={canWrite} onClose={onClose} onSaved={onSaved} />}
        </SheetContent>
      </Sheet>
    </>
  )
}

// SizeSlider picks a volume's size in GiB. floor is the size it can't go below: a
// deployed volume's current size, since claims never shrink.
export function SizeSlider({ value, onChange, floor = minVolumeSize, disabled }: { value: number; onChange: (n: number) => void; floor?: number; disabled?: boolean }) {
  return (
    <Field>
      <div className="flex items-baseline justify-between">
        <FieldLabel id="volume-size">Size</FieldLabel>
        <span className="text-sm font-medium tabular-nums">{value} Gi</span>
      </div>
      <Slider aria-labelledby="volume-size" min={minVolumeSize} max={maxVolumeSize} step={1} value={[value]} disabled={disabled}
        onValueChange={([n]) => onChange(Math.max(n, floor))} />
      <div className="text-muted-foreground flex justify-between text-xs tabular-nums">
        <span>{minVolumeSize} Gi</span>
        <span>{maxVolumeSize} Gi</span>
      </div>
    </Field>
  )
}

function AttachVolume({ app, base, onClose, onSaved }: { app: App; base: string; onClose: () => void; onSaved: () => void }) {
  const [mountPath, setMountPath] = useState("")
  const [sizeGi, setSizeGi] = useState(5)
  const [busy, setBusy] = useState(false)
  const problem = mountProblem(mountPath)
  const stateless = app.spec.deploy?.workload !== "stateful"
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (problem) return
    setBusy(true)
    try {
      await saveVolume(base, app, { mountPath: mountPath.trim(), sizeGi })
      toast.success(`Volume attached to ${app.name}. Apply the changes to create it.`)
      onSaved()
      onClose()
    } catch (err) {
      toast.error((err as Error).message)
    } finally {
      setBusy(false)
    }
  }
  return (
    <form onSubmit={submit} className="grid gap-4">
      <DialogHeader>
        <DialogTitle>Attach a volume to {app.name}</DialogTitle>
        <DialogDescription>Storage that keeps its data when the app restarts or is redeployed.</DialogDescription>
      </DialogHeader>
      <FieldGroup>
        <Field data-invalid={!!mountPath && !!problem}>
          <FieldLabel htmlFor="volume-path">Mount path</FieldLabel>
          <Input id="volume-path" autoFocus placeholder="/data" value={mountPath} aria-invalid={!!mountPath && !!problem}
            onChange={(e) => setMountPath(e.target.value)} />
          {mountPath && problem && <FieldError>{problem}</FieldError>}
        </Field>
        <Field>
          <SizeSlider value={sizeGi} onChange={setSizeGi} />
          <FieldDescription>Per instance. It can grow later, but not shrink.</FieldDescription>
        </Field>
      </FieldGroup>
      {stateless && (
        <p className="bg-muted text-muted-foreground rounded-md p-3 text-xs">
          {app.name} will run as stateful: each instance gets its own volume, and instances start and update one at a time.
          Attaching or detaching a volume restarts the app when it's applied.
        </p>
      )}
      <DialogFooter>
        <Button type="button" variant="outline" onClick={onClose}>Cancel</Button>
        <Button type="submit" disabled={busy || !!problem}>Attach volume</Button>
      </DialogFooter>
    </form>
  )
}

function VolumeDrawer({ app, volume, base, canWrite, onClose, onSaved }: {
  app: App; volume: Volume; base: string; canWrite: boolean; onClose: () => void; onSaved: () => void
}) {
  return (
    <Tabs defaultValue="metrics" className="min-h-0 flex-1 gap-0">
      <div className="px-6 pt-16 sm:px-8">{/* Room for the floating Apply bar */}
        <SheetHeader className="flex-row items-center gap-4 p-0">
          <span className="bg-muted flex size-11 shrink-0 items-center justify-center rounded-xl border">
            <HardDrive className="size-5" />
          </span>
          <div className="grid min-w-0 gap-1">
            <SheetTitle className="truncate text-2xl leading-tight">{app.name} <span className="text-muted-foreground font-mono font-normal">{volume.mountPath}</span></SheetTitle>
            <SheetDescription className="text-xs">{volume.sizeGi} Gi per instance</SheetDescription>
          </div>
          <SheetClose asChild>
            <Button variant="ghost" size="icon" className="ml-auto self-start" aria-label="Close"><X /></Button>
          </SheetClose>
        </SheetHeader>
        <TabsList variant="line" className="-mb-px mt-6 w-full group-data-horizontal/tabs:h-auto justify-start gap-6 p-0">
          {[["metrics", "Metrics"], ["settings", "Settings"]].map(([value, label]) => (
            <TabsTrigger key={value} value={value} className="flex-none rounded-none border-0 px-0 pt-0 pb-3 text-sm group-data-horizontal/tabs:after:bottom-0">{label}</TabsTrigger>
          ))}
        </TabsList>
      </div>
      <div className="min-h-0 flex-1 overflow-y-auto border-t px-6 py-6 sm:px-8">
        <TabsContent value="metrics">
          <VolumeMetrics app={app} base={base} />
        </TabsContent>
        <TabsContent value="settings">
          <VolumeSettings app={app} volume={volume} base={base} canWrite={canWrite} onClose={onClose} onSaved={onSaved} />
        </TabsContent>
      </div>
    </Tabs>
  )
}

const ranges = [
  { value: "1h", label: "Last 1 hr" },
  { value: "3h", label: "Last 3 hr" },
  { value: "24h", label: "Last 24 hr" },
  { value: "7d", label: "Last 7 days" },
]

// Each instance gets its own line, since instances fill up apart.
// Catppuccin accents, so the lines follow the theme in light and dark.
const lineColors = ["var(--ctp-blue)", "var(--ctp-mauve)", "var(--ctp-green)", "var(--ctp-peach)", "var(--ctp-pink)", "var(--ctp-teal)"]

interface UsageHistory {
  since: string
  until: string
  series: { instance: string; capacityBytes: number; points: { at: string; usedBytes: number }[] }[]
}

// chartRows turns each instance's points into rows on shared times, holding each value
// until its next point, up to now.
function chartRows(h: UsageHistory) {
  const times = new Set<number>([Date.parse(h.until)])
  h.series.forEach((s) => s.points.forEach((p) => times.add(Date.parse(p.at))))
  const sorted = [...times].sort((a, b) => a - b)
  return sorted.map((t) => {
    const row: Record<string, number | null> = { t }
    h.series.forEach((s, i) => {
      let v: number | null = null
      for (const p of s.points) {
        if (Date.parse(p.at) <= t) v = p.usedBytes
        else break
      }
      row[`i${i}`] = v
    })
    return row
  })
}

function VolumeMetrics({ app, base }: { app: App; base: string }) {
  const [range, setRange] = useState("3h")
  const [paused, setPaused] = useState(false)
  const history = useQuery({
    queryKey: ["volume-usage", app.id, range],
    queryFn: () => api.get<UsageHistory>(`${base}/apps/${app.id}/volume/usage?range=${range}`),
    refetchInterval: paused ? false : 30_000,
  })
  const h = history.data
  const rows = useMemo(() => (h ? chartRows(h) : []), [h])
  const capacity = Math.max(0, ...(h?.series.map((s) => s.capacityBytes) ?? []))
  const config = useMemo(() => Object.fromEntries((h?.series ?? []).map((s, i) => [`i${i}`, { label: s.instance, color: lineColors[i % lineColors.length] }])) satisfies ChartConfig, [h])
  const span = h ? Date.parse(h.until) - Date.parse(h.since) : 0
  const tick = (t: number) => new Date(t).toLocaleString([], span > 86_400_000 ? { month: "short", day: "numeric" } : { hour: "2-digit", minute: "2-digit" })
  const current = app.status?.volumes ?? []

  return (
    <div className="grid gap-4">
      <div className="flex items-center justify-end gap-2">
        <Select value={range} onValueChange={setRange}>
          <SelectTrigger size="sm" className="w-auto gap-2"><Clock className="size-4" /><SelectValue /></SelectTrigger>
          <SelectContent align="end"><SelectGroup>{ranges.map((r) => <SelectItem key={r.value} value={r.value}>{r.label}</SelectItem>)}</SelectGroup></SelectContent>
        </Select>
        <Button variant="outline" size="icon" className="size-8" onClick={() => setPaused((p) => !p)}
          aria-label={paused ? "Resume live updates" : "Pause live updates"} title={paused ? "Resume live updates" : "Pause live updates"}>
          {paused ? <Play className="size-4" /> : <Pause className="size-4 text-success" />}
        </Button>
      </div>
      <div className="rounded-xl border p-4">
        <p className="mb-4 text-sm font-medium">Volume usage</p>
        {h && h.series.length > 0 ? (
          <ChartContainer config={config} className="aspect-auto h-72 w-full">
            <AreaChart data={rows} margin={{ left: 0, right: 8, top: 8 }}>
              <CartesianGrid vertical={false} />
              <XAxis dataKey="t" type="number" scale="time" domain={[Date.parse(h.since), Date.parse(h.until)]}
                tickLine={false} axisLine={false} tickMargin={8} minTickGap={32} tickFormatter={tick} />
              <YAxis domain={[0, capacity || "auto"]} tickLine={false} axisLine={false} width={56}
                tickFormatter={(b: number) => formatGi(b, b > 0 && b < 2 ** 30 ? 2 : 1)} />
              {capacity > 0 && <ReferenceLine y={capacity} stroke="var(--muted-foreground)" strokeOpacity={0.6} />}
              <ChartTooltip content={<ChartTooltipContent
                labelFormatter={(_, payload) => payload?.[0] ? new Date(payload[0].payload.t as number).toLocaleString() : ""}
                formatter={(value, name) => (
                  <span className="flex w-full justify-between gap-4">
                    <span className="text-muted-foreground">{config[name as string]?.label ?? name}</span>
                    <span className="font-mono tabular-nums">{formatGi(Number(value), 2)}</span>
                  </span>
                )} />} />
              {h.series.map((_, i) => (
                <Area key={i} dataKey={`i${i}`} type="stepAfter" stroke={`var(--color-i${i})`} fill={`var(--color-i${i})`}
                  fillOpacity={0.15} strokeWidth={2} connectNulls isAnimationActive={false} />
              ))}
            </AreaChart>
          </ChartContainer>
        ) : (
          <div className="text-muted-foreground flex h-72 flex-col items-center justify-center text-center text-sm">
            <p className="text-foreground font-medium">{history.isLoading ? "Loading…" : "No data yet"}</p>
            {!history.isLoading && (
              <p className="mt-1 max-w-sm text-xs">
                {app.deployedRevision === null
                  ? "Apply the changes to create the volume. Its usage shows up here afterwards."
                  : "Usage shows up about a minute after the volume is deployed, if the cluster's storage reports it."}
              </p>
            )}
          </div>
        )}
      </div>
      {current.length > 0 && <InstanceUsage usage={current} />}
    </div>
  )
}

// InstanceUsage lists how full each instance's volume is now, fullest first.
function InstanceUsage({ usage }: { usage: VolumeUsage[] }) {
  return (
    <div className="grid gap-3 rounded-xl border p-4">
      <p className="text-sm font-medium">Now</p>
      {usage.map((v) => {
        const share = v.capacityBytes > 0 ? v.usedBytes / v.capacityBytes : 0
        return (
          <div key={v.claim} className="grid gap-1.5" title={v.claim}>
            <div className="flex items-baseline justify-between gap-2 text-sm">
              <span className="truncate font-mono text-xs">{v.instance}</span>
              <span className="tabular-nums">
                {formatGi(v.usedBytes)} <span className="text-muted-foreground">of {v.capacityBytes > 0 ? formatGi(v.capacityBytes) : "?"}</span>
                <span className="text-muted-foreground ml-2 text-xs">{Math.round(share * 100)}%</span>
              </span>
            </div>
            <div className="bg-muted h-1.5 overflow-hidden rounded-full">
              <div className={cn("h-full rounded-full transition-[width] duration-500", share >= 0.9 ? "bg-destructive" : share >= 0.75 ? "bg-warning" : "bg-success")}
                style={{ width: `${Math.min(share, 1) * 100}%` }} />
            </div>
          </div>
        )
      })}
    </div>
  )
}

function VolumeSettings({ app, volume, base, canWrite, onClose, onSaved }: {
  app: App; volume: Volume; base: string; canWrite: boolean; onClose: () => void; onSaved: () => void
}) {
  const [mountPath, setMountPath] = useState(volume.mountPath)
  const [sizeGi, setSizeGi] = useState(volume.sizeGi)
  const [busy, setBusy] = useState(false)
  const [detaching, setDetaching] = useState(false)
  // Take a change saved elsewhere, such as a discard from the canvas.
  useEffect(() => { setMountPath(volume.mountPath); setSizeGi(volume.sizeGi) }, [volume.mountPath, volume.sizeGi])
  const deployed = app.deployedRevision !== null
  const problem = mountProblem(mountPath)
  const dirty = mountPath.trim() !== volume.mountPath || sizeGi !== volume.sizeGi
  const save = async (e: FormEvent) => {
    e.preventDefault()
    if (problem || !dirty) return
    setBusy(true)
    try {
      await saveVolume(base, app, { ...volume, mountPath: mountPath.trim(), sizeGi })
      toast.success("Volume saved. Apply the changes to update it.")
      onSaved()
    } catch (err) {
      toast.error((err as Error).message)
    } finally {
      setBusy(false)
    }
  }
  return (
    <form onSubmit={save} className="grid max-w-xl gap-6">
      <FieldGroup>
        <Field data-invalid={!!problem} data-disabled={!canWrite}>
          <FieldLabel htmlFor="volume-path">Mount path</FieldLabel>
          <Input id="volume-path" value={mountPath} disabled={!canWrite} aria-invalid={!!problem}
            onChange={(e) => setMountPath(e.target.value)} />
          {problem && <FieldError>{problem}</FieldError>}
        </Field>
        <Field data-disabled={!canWrite}>
          <SizeSlider value={sizeGi} onChange={setSizeGi} floor={deployed ? volume.sizeGi : minVolumeSize} disabled={!canWrite} />
          <FieldDescription>
            Per instance. {deployed ? "A volume can grow but not shrink. Growing it needs storage that allows it, and doesn't restart the app." : "It can grow later, but not shrink."}
          </FieldDescription>
        </Field>
      </FieldGroup>
      {canWrite && (
        <div className="flex justify-end">
          <Button type="submit" disabled={busy || !dirty || !!problem}>Save</Button>
        </div>
      )}
      {canWrite && (
        <div className="border-destructive/40 grid gap-2 rounded-md border p-4">
          <p className="text-sm font-medium">Detach volume</p>
          <p className="text-muted-foreground text-xs">
            {deployed
              ? "Once applied, the app restarts without it, and every instance's copy of this volume is deleted with its data."
              : "The volume hasn't been created yet, so nothing is lost."}
          </p>
          <Button type="button" variant="destructive" size="sm" className="justify-self-start" onClick={() => setDetaching(true)}>Detach volume</Button>
        </div>
      )}
      <ConfirmDialog open={detaching} onOpenChange={setDetaching}
        title={`Detach the volume from ${app.name}?`}
        description={deployed ? `When the changes are applied, the data in ${volume.mountPath} is deleted on every instance. This can't be undone.` : "The volume is removed from the changes to apply."}
        confirmLabel="Detach volume"
        onConfirm={async () => {
          await saveVolume(base, app, undefined)
          toast.success("Volume detached. Apply the changes to remove it.")
          onSaved()
          onClose()
        }} />
    </form>
  )
}
