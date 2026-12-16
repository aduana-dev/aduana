import type { ClusterTelemetry, TelemetryDestination } from "@/lib/api"

export const maxDestinations = 5
export const maxHeaders = 10

// DestinationForm is a destination as it is being edited: header values as typed (blank
// keeps a saved one) and drop rules as text, so blank lines survive while someone types.
export interface DestinationForm extends Omit<TelemetryDestination, "headers"> {
  key: string // Tells rows apart before the platform gives a new one an ID
  headers: { name: string; value: string; saved: boolean }[]
  dropText: string
}

let nextKey = 0
export const newKey = () => `d${++nextKey}`

export function destinationForms(saved: TelemetryDestination[]): DestinationForm[] {
  return saved.map((d) => ({
    ...d,
    key: d.id || newKey(),
    headers: d.headers.map((name) => ({ name, value: "", saved: true })),
    dropText: d.metrics?.drop.join("\n") ?? "",
  }))
}

const dropRules = (text: string) => text.split("\n").map((l) => l.trim()).filter(Boolean)

export type Signals = Pick<ClusterTelemetry, "traces" | "logs" | "metrics">

// settingsOf leaves out a signal the cluster has turned off, which it can't send.
function settingsOf(d: DestinationForm, t: Signals): TelemetryDestination {
  return {
    id: d.id, name: d.name.trim(), endpoint: d.endpoint.trim(), protocol: d.protocol,
    headers: d.headers.map((h) => h.name.trim()),
    traces: d.traces && t.traces.on,
    logs: t.logs.on ? d.logs : null,
    metrics: t.metrics.on && d.metrics ? { ...d.metrics, drop: dropRules(d.dropText) } : null,
  }
}

// destinationSettings is what the form would save, to compare with what is saved.
export const destinationSettings = (ds: DestinationForm[], t: Signals) => ds.map((d) => settingsOf(d, t))

// destinationRequests is what the save sends: settings, with the header values typed.
export function destinationRequests(ds: DestinationForm[], t: Signals) {
  return ds.map((d) => ({ ...settingsOf(d, t), headers: d.headers.map((h) => ({ name: h.name.trim(), value: h.value })) }))
}

export const headerValuesTyped = (ds: DestinationForm[]) => ds.some((d) => d.headers.some((h) => h.value !== ""))
