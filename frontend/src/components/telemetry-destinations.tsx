import { Plus, Trash2, X } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Switch } from "@/components/ui/switch"
import { Textarea } from "@/components/ui/textarea"
import type { LogLevel } from "@/lib/api"
import { maxDestinations, maxHeaders, newKey, type DestinationForm, type Signals } from "@/lib/telemetry-destinations"

// DestinationsEditor lists the backends a cluster also sends telemetry to.
export function DestinationsEditor({ idPrefix, telemetry, destinations, disabled, onChange }: {
  idPrefix: string
  telemetry: Signals
  destinations: DestinationForm[]
  disabled: boolean
  onChange: (ds: DestinationForm[]) => void
}) {
  const set = (key: string, changes: Partial<DestinationForm>) => onChange(destinations.map((d) => (d.key === key ? { ...d, ...changes } : d)))
  const add = () => onChange([...destinations, {
    key: newKey(), id: "", name: "", endpoint: "", protocol: "http", headers: [{ name: "", value: "", saved: false }],
    traces: telemetry.traces.on, logs: telemetry.logs.on ? { minLevel: telemetry.logs.minLevel } : null,
    metrics: telemetry.metrics.on ? { drop: [], delta: false } : null, dropText: "",
  }])
  return (
    <div className="grid gap-3">
      <p className="text-muted-foreground text-xs">
        Send this cluster's telemetry to other backends as well, over OTLP, such as Datadog, Grafana Cloud, Honeycomb or your own collector. The cluster must be able to reach them.
        ClickHouse still gets everything aduana shows; a destination that is down or slow loses only its own copy.
        Apps are named by their name, project (<code>service.namespace</code>) and environment (<code>deployment.environment.name</code>), with their ID in <code>aduana.app_id</code>.
      </p>
      {destinations.map((d) => {
        const id = (name: string) => `${idPrefix}-${d.key}-${name}`
        const values = (h: DestinationForm["headers"]) => set(d.key, { headers: h })
        return (
          <fieldset key={d.key} className="grid gap-2 rounded-md border p-3" aria-label={d.name || "New destination"}>
            <div className="grid grid-cols-[1fr_auto] items-end gap-2">
              <div className="grid gap-1.5">
                <Label htmlFor={id("name")}>Name</Label>
                <Input id={id("name")} placeholder="Grafana Cloud" required disabled={disabled} maxLength={60} value={d.name} onChange={(e) => set(d.key, { name: e.target.value })} />
              </div>
              <Button type="button" variant="ghost" size="icon" aria-label={`Remove ${d.name || "this destination"}`} disabled={disabled}
                onClick={() => onChange(destinations.filter((x) => x.key !== d.key))}>
                <Trash2 />
              </Button>
            </div>
            <Label htmlFor={id("endpoint")}>Endpoint</Label>
            <div className="grid grid-cols-[1fr_auto] gap-2">
              <Input id={id("endpoint")} placeholder={d.protocol === "grpc" ? "https://otlp.example.com:4317" : "https://otlp.example.com/otlp"} required disabled={disabled}
                value={d.endpoint} onChange={(e) => set(d.key, { endpoint: e.target.value })} />
              <Select value={d.protocol} disabled={disabled} onValueChange={(v) => set(d.key, { protocol: v as DestinationForm["protocol"] })}>
                <SelectTrigger aria-label="Protocol" className="w-28"><SelectValue /></SelectTrigger>
                <SelectContent>
                  <SelectGroup>
                    <SelectItem value="http">HTTP</SelectItem>
                    <SelectItem value="grpc">gRPC</SelectItem>
                  </SelectGroup>
                </SelectContent>
              </Select>
            </div>
            <p className="text-muted-foreground text-xs">
              {d.protocol === "grpc"
                ? "The address and port, without a path. http:// sends without TLS."
                : "The base address: /v1/traces, /v1/logs and /v1/metrics are added to it."}
            </p>

            <Label>Headers</Label>
            {d.headers.map((h, i) => (
              <div key={i} className="grid grid-cols-[1fr_1fr_auto] gap-2">
                <Input aria-label="Header name" placeholder="Authorization" autoComplete="off" disabled={disabled || h.saved} required value={h.name}
                  onChange={(e) => values(d.headers.map((x, j) => (j === i ? { ...x, name: e.target.value } : x)))} />
                <Input aria-label={`Value of ${h.name || "the header"}`} type="password" autoComplete="new-password" disabled={disabled} required={!h.saved}
                  placeholder={h.saved ? "Saved. Enter to replace" : "Value"} value={h.value}
                  onChange={(e) => values(d.headers.map((x, j) => (j === i ? { ...x, value: e.target.value } : x)))} />
                <Button type="button" variant="ghost" size="icon" aria-label={`Remove the header ${h.name}`} disabled={disabled}
                  onClick={() => values(d.headers.filter((_, j) => j !== i))}>
                  <X />
                </Button>
              </div>
            ))}
            <div>
              <Button type="button" variant="link" size="sm" className="h-auto p-0 text-xs" disabled={disabled || d.headers.length >= maxHeaders}
                onClick={() => values([...d.headers, { name: "", value: "", saved: false }])}>
                Add a header
              </Button>
            </div>
            <p className="text-muted-foreground text-xs">Sent with every request, usually to carry an API key. Values are stored encrypted and never shown again.</p>

            <Label>Sends</Label>
            <div className="flex flex-wrap gap-4">
              <Signal id={id("traces")} label="Traces" on={telemetry.traces.on} checked={d.traces} disabled={disabled}
                onChange={(traces) => set(d.key, { traces })} />
              <Signal id={id("logs")} label="Logs" on={telemetry.logs.on} checked={d.logs !== null} disabled={disabled}
                onChange={(on) => set(d.key, { logs: on ? { minLevel: telemetry.logs.minLevel } : null })} />
              <Signal id={id("metrics")} label="Metrics" on={telemetry.metrics.on} checked={d.metrics !== null} disabled={disabled}
                onChange={(on) => set(d.key, { metrics: on ? { drop: [], delta: false } : null, dropText: "" })} />
            </div>
            {d.traces && <p className="text-muted-foreground text-xs">Traces: the same share of requests as ClickHouse gets.</p>}
            {d.logs && (
              <div className="grid gap-1.5">
                <Select value={d.logs.minLevel || "all"} disabled={disabled}
                  onValueChange={(v) => set(d.key, { logs: { minLevel: (v === "all" ? "" : v) as LogLevel } })}>
                  <SelectTrigger aria-label="Lowest log level sent" className="w-48"><SelectValue /></SelectTrigger>
                  <SelectContent>
                    <SelectGroup>
                      <SelectItem value="all">Every level</SelectItem>
                      <SelectItem value="debug">Debug and above</SelectItem>
                      <SelectItem value="info">Info and above</SelectItem>
                      <SelectItem value="warn">Warnings and errors</SelectItem>
                      <SelectItem value="error">Errors only</SelectItem>
                    </SelectGroup>
                  </SelectContent>
                </Select>
                <p className="text-muted-foreground text-xs">Logs: its own lowest level, whatever ClickHouse keeps. The lines dropped in the Logs tab are dropped here too.</p>
              </div>
            )}
            {d.metrics && (
              <div className="grid gap-1.5">
                <Label htmlFor={id("drop")} className="font-normal">Drop metrics matching</Label>
                <Textarea id={id("drop")} rows={2} spellCheck={false} className="font-mono text-xs" disabled={disabled}
                  placeholder={"^container\\.filesystem\\.\n^rpc\\."} value={d.dropText}
                  onChange={(e) => set(d.key, { dropText: e.target.value })} />
                <p className="text-muted-foreground text-xs">
                  Metrics: every metric the nodes gather, request metrics and app containers' usage, not only the ones aduana keeps.
                  Regular expressions, one a line, matched against the metric's name; leave it empty to send everything.
                </p>
                <div className="flex items-center gap-2">
                  <Switch id={id("delta")} checked={d.metrics.delta} disabled={disabled}
                    onCheckedChange={(delta) => set(d.key, { metrics: { ...d.metrics!, delta } })} />
                  <Label htmlFor={id("delta")} className="font-normal">Send as deltas</Label>
                </div>
                <p className="text-muted-foreground text-xs">For backends that want the change since the last report, such as Datadog. Leave off for Prometheus-style backends, which want running totals.</p>
              </div>
            )}
          </fieldset>
        )
      })}
      <div>
        <Button type="button" variant="outline" size="sm" disabled={disabled || destinations.length >= maxDestinations} onClick={add}>
          <Plus /> Add a destination
        </Button>
        {destinations.length >= maxDestinations && <span className="text-muted-foreground ml-2 text-xs">A cluster can send to at most {maxDestinations}.</span>}
      </div>
    </div>
  )
}

function Signal({ id, label, on, checked, disabled, onChange }: { id: string; label: string; on: boolean; checked: boolean; disabled: boolean; onChange: (v: boolean) => void }) {
  return (
    <div className="flex items-center gap-2" title={on ? undefined : `${label} are off for this cluster`}>
      <Checkbox id={id} checked={checked && on} disabled={disabled || !on} onCheckedChange={(v) => onChange(v === true)} />
      <Label htmlFor={id} className="font-normal">{label}{!on && <span className="text-muted-foreground"> (off for this cluster)</span>}</Label>
    </div>
  )
}
