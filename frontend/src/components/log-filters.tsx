import { Search, X } from "lucide-react"
import { useMemo, useRef, useState, type KeyboardEvent, type ReactNode } from "react"

import { cn } from "@/lib/utils"

// FieldFilter matches log lines by one of their properties: a JSON field, nested with dots
// (http.status), or a key=value pair of a logfmt line. not keeps the lines that don't match.
// In the search bar a few keys mean something else: see searchKeys.
export type FieldFilter = { key: string; value: string; not: boolean }

// MaxFieldFilters is how many property filters a search keeps.
export const maxFieldFilters = 8

// jsonFields flattens a JSON line into its properties, nested keys joined with dots.
export function jsonFields(value: unknown, prefix = "", out: [string, string][] = []): [string, string][] {
  if (value && typeof value === "object" && !Array.isArray(value)) {
    for (const [k, v] of Object.entries(value as Record<string, unknown>)) {
      const path = prefix ? `${prefix}.${k}` : k
      if (!/^[A-Za-z0-9_@$-]+$/.test(k) || path.split(".").length > 4) continue
      if (v && typeof v === "object" && !Array.isArray(v)) jsonFields(v, path, out)
      else if (v === null || typeof v !== "object") out.push([path, v === null ? "null" : String(v)])
    }
  }
  return out
}

// logfmtFields are a plain line's key=value pairs.
export function logfmtFields(raw: string): [string, string][] {
  return [...raw.matchAll(/(?:^|\s)([A-Za-z_][A-Za-z0-9_.-]*)=("([^"]*)"|[^\s"]+)/g)].slice(0, 30).map((m) => [m[1], m[3] ?? m[2]])
}

// lineFields are a line's properties, from its JSON or its key=value pairs.
export const lineFields = (line: { json: Record<string, unknown> | null; raw: string }) => (line.json ? jsonFields(line.json) : logfmtFields(line.raw))

// matchesFields says whether a line passes every filter, the way the stored-log search
// does: a JSON line by the value at the key's path, any other line by its key=value pairs.
export function matchesFields(line: { json: Record<string, unknown> | null; raw: string }, filters: FieldFilter[]) {
  if (filters.length === 0) return true
  const props = lineFields(line)
  return filters.every((f) => props.some(([k, v]) => k === f.key && v === f.value) !== f.not)
}

// ---- The search bar

// searchKeys are the keys the logs' search bar reads as something other than a line's
// property. A panel offers the ones it supports, with what each means.
export const searchKeys = {
  level: "The line's level",
  instance: "The instance that wrote it",
  slot: "The blue/green slot",
  trace: "The request it was part of",
} as const
export type SearchKey = keyof typeof searchKeys
const isSearchKey = (k: string): k is SearchKey => k in searchKeys
export const pickKeys = (...keys: SearchKey[]): Record<string, string> => Object.fromEntries(keys.map((k) => [k, searchKeys[k]]))

// SearchFilters is what a search bar's pills ask for.
export type SearchFilters = {
  fields: FieldFilter[]
  levels: string[] // Lines at any of these levels
  notLevels: string[] // Lines at none of these
  instance?: string
  slot?: string
  trace?: string
}

// splitFilters sorts the pills into what each panel filters by.
export function splitFilters(filters: FieldFilter[]): SearchFilters {
  const out: SearchFilters = { fields: [], levels: [], notLevels: [] }
  for (const f of filters) {
    if (f.key === "level") (f.not ? out.notLevels : out.levels).push(f.value)
    else if (f.key === "instance" || f.key === "slot" || f.key === "trace") out[f.key] = f.value
    else out.fields.push(f)
  }
  return out
}

// addFilter adds a pill. Levels may be listed several times; any other key replaces its
// earlier pill, and at most maxFieldFilters properties are kept.
export function addFilter(cur: FieldFilter[], f: FieldFilter): FieldFilter[] {
  if (f.key === "level") f = { ...f, value: f.value.toLowerCase() }
  const next = f.key === "level"
    ? [...cur.filter((x) => !(x.key === "level" && x.value === f.value)), f]
    : [...cur.filter((x) => x.key !== f.key), f]
  const fields = next.filter((x) => !isSearchKey(x.key))
  const drop = new Set(fields.slice(0, Math.max(0, fields.length - maxFieldFilters)))
  return next.filter((x) => !drop.has(x))
}

// toggleLevel shows only a level's lines, or stops doing so.
export function toggleLevel(cur: FieldFilter[], level: string): FieldFilter[] {
  return cur.some((x) => x.key === "level" && x.value === level && !x.not)
    ? cur.filter((x) => !(x.key === "level" && x.value === level))
    : addFilter(cur, { key: "level", value: level, not: false })
}

// The same keys the stored-log search takes: words of letters, digits, _ @ $ -, joined with dots.
const keyPattern = /^[A-Za-z0-9_@$-]+(\.[A-Za-z0-9_@$-]+){0,3}$/
// A word is plain characters and quoted runs, which may hold spaces. Each character can
// only be read one way, so a long word can't make the match backtrack for ever.
const wordPattern = /(?:[^\s"]|"[^"]*(?:"|$))+/g

// isFilter says whether the search takes a filter.
export const isFilter = (f: FieldFilter) => keyPattern.test(f.key) && f.value.length <= 500

// parseToken reads a word typed in the search bar as a filter, or null when it's text to
// search for. A value with spaces is quoted: msg="disk full".
export function parseToken(word: string): FieldFilter | null {
  const m = /^([^=!\s"]+)(!?=)(.*)$/.exec(word)
  if (!m || !keyPattern.test(m[1])) return null
  let value = m[3]
  if (value.startsWith('"')) {
    if (value.length < 2 || !value.endsWith('"')) return null
    value = value.slice(1, -1)
  } else if (!value || value.includes('"')) return null
  if (value.length > 500) return null
  return { key: m[1], value, not: m[2] === "!=" }
}

// searchText is what's typed less any word that is a filter, finished or still being
// written (key=, key!=, key="disk), so a filter being typed isn't searched for as text.
export function searchText(typed: string) {
  return typed.replace(wordPattern, (w) => {
    const m = /^([^=!\s"]+)!?=/.exec(w)
    return m && keyPattern.test(m[1]) ? "" : w
  }).replace(/\s+/g, " ").trim()
}

// tokenText writes a filter the way it's typed.
export const tokenText = (f: FieldFilter) => `${f.key}${f.not ? "!=" : "="}${/[\s"]/.test(f.value) || !f.value ? `"${f.value}"` : f.value}`

// extractTokens moves every complete filter out of text, leaving the words to search for.
function extractTokens(text: string): { filters: FieldFilter[]; rest: string } {
  const filters: FieldFilter[] = []
  const rest = text.replace(wordPattern, (w) => {
    const f = parseToken(w)
    if (!f) return w
    filters.push(f)
    return ""
  })
  return { filters, rest: rest.replace(/\s+/g, " ").trimStart() }
}

// A Suggestion is a key or value offered while typing.
export type Suggestion = { value: string; hint?: ReactNode; icon?: ReactNode }

// LogSearchBar is the one place to search and filter logs or requests. Words are searched
// for; key=value and key!=value become pills that filter by a property, or by one of the
// panel's specialKeys.
export function LogSearchBar({ filters, onFiltersChange, text, onTextChange, keys, specialKeys, values, pillLabel, canFilter, label = "Search and filter logs", placeholder = "Search, or filter with key=value" }: {
  filters: FieldFilter[]
  onFiltersChange: (f: FieldFilter[]) => void
  text: string
  onTextChange: (t: string) => void
  keys: string[] // Properties seen in the lines, most useful first
  specialKeys: Record<string, string> // Keys with a meaning of their own here, and what each means
  values: (key: string) => Suggestion[] // Known values of a key
  pillLabel?: (f: FieldFilter) => string | undefined // A shorter way to show a value
  canFilter?: (f: FieldFilter) => boolean // False keeps a filter the panel can't apply as text, to fix
  label?: string
  placeholder?: string
}) {
  const input = useRef<HTMLInputElement>(null)
  const [focused, setFocused] = useState(false)
  const [active, setActive] = useState(-1)
  const [dismissed, setDismissed] = useState(false)

  // A log key is only a filter in the panels that support it; elsewhere it's a property.
  const accept = (f: FieldFilter) => (!isSearchKey(f.key) || f.key in specialKeys) && (canFilter?.(f) ?? true)
  function commit(found: FieldFilter[], rest: string) {
    let next = filters
    const kept: string[] = []
    for (const f of found) {
      if (accept(f)) next = addFilter(next, f)
      else kept.push(tokenText(f))
    }
    if (next !== filters) onFiltersChange(next)
    onTextChange([...kept, rest].filter(Boolean).join(" "))
  }

  // The word being typed: the last one, when the caret is right after it.
  const word = /(?:[^\s"]|"[^"]*(?:"|$))+$/.exec(text)?.[0] ?? ""
  const suggestions = useMemo((): { label: string; apply: string; hint?: ReactNode; icon?: ReactNode }[] => {
    const m = /^([^=!\s"]+)(!?=)(.*)$/.exec(word)
    if (m) {
      const typed = m[3].replace(/^"/, "").toLowerCase()
      return values(m[1])
        .filter((v) => v.value.toLowerCase().includes(typed) && v.value !== m[3])
        .slice(0, 8)
        .map((v) => ({ label: v.value, apply: tokenText({ key: m[1], value: v.value, not: m[2] === "!=" }), hint: v.hint, icon: v.icon }))
    }
    const typed = word.toLowerCase()
    const special = Object.entries(specialKeys).map(([k, hint]) => ({ label: `${k}=`, apply: `${k}=`, hint: hint as ReactNode }))
    const props = keys.filter((k) => !isSearchKey(k) && !(k in specialKeys)).map((k) => ({ label: `${k}=`, apply: `${k}=`, hint: undefined }))
    return [...special, ...props].filter((s) => s.label.toLowerCase().includes(typed) && s.label !== word).slice(0, 8)
  }, [word, keys, specialKeys, values])
  const open = focused && !dismissed && suggestions.length > 0

  function change(next: string) {
    setActive(-1)
    setDismissed(false)
    // A finished filter followed by a space becomes a pill.
    const m = /((?:[^\s"]|"[^"]*(?:"|$))+)\s+$/.exec(next)
    if (m && m.index + m[0].length === next.length) {
      const f = parseToken(m[1])
      if (f && accept(f)) return commit([f], next.slice(0, m.index).trimEnd())
    }
    onTextChange(next)
  }

  function pick(s: { apply: string }) {
    const before = text.slice(0, text.length - word.length)
    const f = parseToken(s.apply)
    if (f && accept(f)) commit([f], before.trimEnd())
    else onTextChange(before + s.apply)
    setActive(-1)
    input.current?.focus()
  }

  // edit takes a pill back into the text to change it.
  function edit(i: number) {
    const f = filters[i]
    onFiltersChange(filters.filter((_, j) => j !== i))
    onTextChange([text.trimEnd(), tokenText(f)].filter(Boolean).join(" "))
    input.current?.focus()
  }

  function onKeyDown(e: KeyboardEvent<HTMLInputElement>) {
    if (open && e.key === "ArrowDown") { e.preventDefault(); setActive((a) => (a + 1) % suggestions.length) }
    else if (open && e.key === "ArrowUp") { e.preventDefault(); setActive((a) => (a <= 0 ? suggestions.length : a) - 1) }
    else if (open && e.key === "Tab" && !e.shiftKey) { e.preventDefault(); pick(suggestions[Math.max(0, active)]) }
    else if (e.key === "Enter") {
      e.preventDefault()
      if (open && active >= 0) return pick(suggestions[active])
      const { filters: found, rest } = extractTokens(text)
      commit(found, rest.trimEnd())
      setDismissed(true)
    } else if (e.key === "Escape" && open) { e.preventDefault(); setDismissed(true) }
    else if (e.key === "Backspace" && filters.length > 0 && e.currentTarget.selectionStart === 0 && e.currentTarget.selectionEnd === 0) {
      e.preventDefault()
      const last = filters[filters.length - 1]
      onFiltersChange(filters.slice(0, -1))
      onTextChange(tokenText(last) + (text ? " " + text : ""))
    }
  }

  return (
    <div className="relative w-full min-w-48">
      <div onClick={(e) => { if (e.target === e.currentTarget) input.current?.focus() }}
        className={cn("border-input dark:bg-input/30 flex min-h-8 w-full flex-wrap items-center gap-1 rounded-lg border bg-transparent py-1 pr-8 pl-8 transition-colors",
          focused && "border-ring ring-ring/50 ring-3")}>
        <Search className="text-muted-foreground pointer-events-none absolute top-2 left-2.5 size-4" />
        {filters.map((f, i) => (
          <span key={`${f.key}${f.not}${f.value}`} className="bg-secondary text-secondary-foreground inline-flex h-6 max-w-full items-center overflow-hidden rounded-md font-mono text-xs">
            <button type="button" title={`${tokenText(f)}: click to change`} className="hover:bg-muted flex min-w-0 items-center gap-1 py-0.5 pr-1 pl-2" onClick={() => edit(i)}>
              <span className="text-muted-foreground">{f.key}</span>
              <span className={f.not ? "text-destructive" : "text-muted-foreground"}>{f.not ? "≠" : "="}</span>
              <span className="truncate">{pillLabel?.(f) ?? (f.value || '""')}</span>
            </button>
            <button type="button" aria-label={`Remove ${tokenText(f)}`} className="hover:bg-muted h-full px-1" onClick={() => onFiltersChange(filters.filter((_, j) => j !== i))}>
              <X className="size-3" />
            </button>
          </span>
        ))}
        <input ref={input} aria-label={label} role="combobox" aria-expanded={open} aria-autocomplete="list" aria-controls="log-search-suggestions"
          aria-activedescendant={open && active >= 0 ? `log-search-suggestion-${active}` : undefined}
          className="placeholder:text-muted-foreground h-6 min-w-32 flex-1 bg-transparent text-base outline-none md:text-sm"
          placeholder={filters.length ? "" : placeholder} value={text} spellCheck={false} autoComplete="off"
          onChange={(e) => change(e.target.value)} onKeyDown={onKeyDown}
          onFocus={() => setFocused(true)}
          onBlur={() => { setFocused(false); setActive(-1); setDismissed(false) }} />
        {(filters.length > 0 || text) && (
          <button type="button" aria-label="Clear the search" className="text-muted-foreground hover:text-foreground hover:bg-muted absolute top-1.5 right-1.5 rounded p-1"
            onClick={() => { onFiltersChange([]); onTextChange(""); input.current?.focus() }}>
            <X className="size-3.5" />
          </button>
        )}
      </div>
      {open && (
        <ul id="log-search-suggestions" role="listbox"
          className="bg-popover text-popover-foreground ring-foreground/10 absolute top-full left-0 z-50 mt-1 w-80 max-w-full overflow-hidden rounded-lg p-1 shadow-md ring-1">
          {suggestions.map((s, i) => (
            <li key={s.apply} id={`log-search-suggestion-${i}`} role="option" aria-selected={i === active}
              className={cn("flex cursor-default items-center gap-2 rounded-md px-2 py-1 text-sm", i === active && "bg-accent text-accent-foreground")}
              onMouseDown={(e) => e.preventDefault()} onMouseEnter={() => setActive(i)} onClick={() => pick(s)}>
              {s.icon}
              <span className="truncate font-mono text-xs">{s.label}</span>
              {s.hint && <span className="text-muted-foreground ml-auto truncate text-xs">{s.hint}</span>}
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}

// LineProperties lists an open line's properties, each one a filter in or out.
export function LineProperties({ props, onFilter }: { props: [string, string][]; onFilter: (f: FieldFilter) => void }) {
  if (props.length === 0) return null
  return (
    <div className="flex flex-wrap gap-1.5">
      {props.slice(0, 40).map(([k, v]) => (
        <span key={k} className="border-ctp-surface1 inline-flex max-w-full items-center overflow-hidden rounded border font-mono text-[11px]">
          <span className="text-ctp-sky bg-ctp-surface0/60 px-1.5 py-0.5">{k}</span>
          <span className="text-ctp-subtext1 max-w-64 truncate px-1.5 py-0.5" title={v}>{v}</span>
          <button type="button" title={`Only lines where ${k} is ${v}`} aria-label={`Filter ${k} is ${v}`} className="hover:bg-ctp-surface0 text-ctp-green px-1.5 py-0.5" onClick={() => onFilter({ key: k, value: v, not: false })}>=</button>
          <button type="button" title={`Leave out lines where ${k} is ${v}`} aria-label={`Filter ${k} isn't ${v}`} className="hover:bg-ctp-surface0 text-ctp-red px-1.5 py-0.5" onClick={() => onFilter({ key: k, value: v, not: true })}>≠</button>
        </span>
      ))}
    </div>
  )
}
