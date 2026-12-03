import { Filter, X } from "lucide-react"
import { useState, type FormEvent } from "react"

import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"

// FieldFilter matches log lines by one of their properties: a JSON field, nested with dots
// (http.status), or a key=value pair of a logfmt line. not keeps the lines that don't match.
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

// FieldFilterForm adds a filter on a property, suggesting the keys seen in the lines.
export function FieldFilterForm({ fields, onAdd }: { fields: string[]; onAdd: (f: FieldFilter) => void }) {
  const [open, setOpen] = useState(false)
  const [key, setKey] = useState("")
  const [value, setValue] = useState("")
  const [not, setNot] = useState(false)
  function submit(e: FormEvent) {
    e.preventDefault()
    if (!key.trim()) return
    onAdd({ key: key.trim(), value, not })
    setKey(""); setValue(""); setNot(false); setOpen(false)
  }
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild><Button variant="outline" size="sm"><Filter /> Add filter</Button></PopoverTrigger>
      <PopoverContent align="end" className="w-80">
        <form onSubmit={submit} className="grid gap-3">
          <p className="text-muted-foreground text-xs">Match a property of the line: a JSON field (nested with dots, like <code>http.status</code>) or a <code>key=value</code> pair.</p>
          <div className="grid gap-1.5">
            <Label htmlFor="field-key">Property</Label>
            <Input id="field-key" list="field-keys" autoFocus required value={key} onChange={(e) => setKey(e.target.value)} placeholder="user_id" />
            <datalist id="field-keys">{fields.map((f) => <option key={f} value={f} />)}</datalist>
          </div>
          <div className="grid grid-cols-[auto_1fr] items-end gap-2">
            <Select value={not ? "ne" : "eq"} onValueChange={(v) => setNot(v === "ne")}>
              <SelectTrigger aria-label="Comparison" className="w-20"><SelectValue /></SelectTrigger>
              <SelectContent><SelectGroup><SelectItem value="eq">is</SelectItem><SelectItem value="ne">isn't</SelectItem></SelectGroup></SelectContent>
            </Select>
            <Input aria-label="Value" value={value} onChange={(e) => setValue(e.target.value)} placeholder="Value" />
          </div>
          <Button type="submit" size="sm">Add filter</Button>
        </form>
      </PopoverContent>
    </Popover>
  )
}

// FieldFilterBadges shows the filters in use, each with a way to remove it.
export function FieldFilterBadges({ fields, onRemove }: { fields: FieldFilter[]; onRemove: (key: string) => void }) {
  return fields.map((f) => (
    <Badge key={f.key} variant="secondary" className="gap-1 font-mono">
      {f.key} {f.not ? "≠" : "="} {f.value || '""'}
      <button type="button" aria-label={`Remove the filter on ${f.key}`} className="hover:bg-muted rounded p-0.5" onClick={() => onRemove(f.key)}><X className="size-3" /></button>
    </Badge>
  ))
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
