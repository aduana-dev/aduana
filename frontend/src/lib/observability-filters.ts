import { createContext, useCallback, useContext } from "react"
import { useSearchParams } from "react-router-dom"

// The Observability view's filters live in the URL, so a link opens the same view. The last
// ones a person picked are also kept in this browser, and fill in the URL when they open
// the view without any: see RememberFilters.

export const defaultRange = "15m"
export const defaultEnvs = "@production" // The view across projects starts on production

// What the view keeps in the URL. pill holds the pills Logs and Traces share; lq and lf are
// the words and pills of the search in Logs, tq and tf those in Traces.
export const viewKeys = ["section", "oapp", "range", "sort", "pill", "lq", "lf", "tq", "tf"]
export const globalKeys = ["project", "env", ...viewKeys]
// Following one trace is never remembered.
export const traceKeys = ["trace", "at", "tlog"]
// Log properties that apps commonly write a request's trace ID in.
export const traceIdKeys = new Set(["trace_id", "traceId", "traceID", "trace.id"])

const defaults: Record<string, string> = { range: defaultRange, env: defaultEnvs, sort: "newest" }

export type FilterChanges = Record<string, string | string[] | null>

// Memory is where a view's filters are remembered, and which parameters they are. place is
// the environment the view shows, when that isn't one of its filters. draft holds edits to
// the searches that are remembered already but not in the URL yet.
export type Memory = { storageKey: string; keys: string[]; place?: string; draft: { current: FilterChanges | null } }
export const MemoryContext = createContext<Memory | null>(null)

// A person's filters are their own on a shared browser, and each project has its own.
export const storageKeyFor = (userId: string, scope: string) => `aduana.observability.${userId}.${scope}`

// The stored parameter that says which place the filters were picked in.
const placeKey = "in"

// A pill is written key=value, or key!=value. It's read back up to its first "=", so any
// value survives.
const pillKey = (pill: string) => pill.split(/!?=/, 1)[0]

// recall reads the remembered filters. Instances belong to one environment, so one picked
// in another is left out.
export function recall({ storageKey, keys, place }: Memory): [string, string][] {
  try {
    const stored = new URLSearchParams(localStorage.getItem(storageKey) ?? "")
    if (stored.get(placeKey) !== (place ?? null)) dropInstance(stored)
    return [...stored].filter(([k]) => keys.includes(k))
  } catch {
    return []
  }
}

export function remember({ storageKey, keys, place }: Memory, entries: [string, string][]) {
  const kept = entries.filter(([k, v]) => keys.includes(k) && !(k === "pill" && traceIdKeys.has(pillKey(v))))
  if (place) kept.push([placeKey, place])
  try {
    localStorage.setItem(storageKey, new URLSearchParams(kept).toString())
  } catch { /* Storage blocked: the filters just aren't remembered */ }
}

// withChanges is the parameters with some of them changed.
export function withChanges(params: URLSearchParams, changes: FilterChanges) {
  const next = new URLSearchParams(params)
  for (const [k, v] of Object.entries(changes)) {
    next.delete(k)
    for (const one of Array.isArray(v) ? v : [v]) if (one) next.append(k, one)
  }
  // The range is always written, so a link to a view with nothing else picked still says
  // so, instead of opening with the filters of whoever follows it.
  if (!next.has("range")) next.set("range", defaultRange)
  return next
}

// useFilterParams reads the view's parameters and changes them. A change the person makes to
// a filter is remembered, with the rest of the view; opening someone's link isn't.
export function useFilterParams() {
  const memory = useContext(MemoryContext)
  const [params, setParams] = useSearchParams()
  const set = useCallback((changes: FilterChanges) => {
    const draft = memory?.draft.current
    const next = withChanges(params, { ...draft, ...changes })
    // An instance belongs to one app, so changing the app clears it.
    if ("oapp" in changes && !("pill" in changes)) dropInstance(next)
    if (memory) memory.draft.current = null
    setParams(next, { replace: true })

    const changed = Object.keys(changes)
    if (!memory || changed.some((k) => traceKeys.includes(k))) return
    // The section is where the person is, not a filter: moving around someone's link
    // leaves their own filters alone.
    if (!draft && changed.every((k) => k === "section")) {
      const section = next.get("section")
      remember(memory, [...recall(memory).filter(([k]) => k !== "section"), ...(section ? [["section", section] as [string, string]] : [])])
    } else remember(memory, [...next])
  }, [memory, params, setParams])

  // edit remembers a change to the searches at once, so leaving right after it doesn't lose
  // it. The URL gets it with the next set.
  const edit = useCallback((changes: FilterChanges) => {
    if (!memory) return
    memory.draft.current = { ...memory.draft.current, ...changes }
    remember(memory, [...withChanges(params, memory.draft.current)])
  }, [memory, params])

  // dropApp takes out an app that can't be shown here. It isn't the person's choice, so what
  // they picked stays remembered for the environment it belongs to.
  const dropApp = useCallback(() => {
    const next = withChanges(params, { oapp: null })
    dropInstance(next)
    setParams(next, { replace: true })
  }, [params, setParams])

  // Every filter back to its default, in the same section.
  const reset = useCallback(() => {
    const keys = [...(memory?.keys ?? viewKeys).filter((k) => k !== "section"), "tlog"]
    if (memory) remember(memory, [...params].filter(([k]) => k === "section"))
    set(Object.fromEntries(keys.map((k) => [k, null])))
  }, [memory, params, set])
  const filtered = [...(memory?.keys ?? viewKeys), "tlog"].some((k) => k !== "section" && params.has(k) && params.get(k) !== defaults[k])
  return { params, set, edit, draft: memory?.draft, reset, dropApp, filtered }
}

// dropInstance removes the instance pill, for when the app it belongs to changes.
export function dropInstance(p: URLSearchParams) {
  const pills = p.getAll("pill").filter((v) => pillKey(v) !== "instance")
  p.delete("pill")
  for (const v of pills) p.append("pill", v)
}
