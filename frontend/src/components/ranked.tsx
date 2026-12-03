import { useState, type ReactNode } from "react"
import type { LucideIcon } from "lucide-react"
import { cn } from "cn"

import { Button } from "@/components/ui/button"
import { h2 } from "@/components/page"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"

// Pieces the analytics tabs share: a figure, a ranked list of bars, and the sums behind them.

export const count = (n: number, one: string, many = `${one}s`) => `${n} ${n === 1 ? one : many}`

export function Figure({ title, icon: Icon, value, detail }: { title: string; icon: LucideIcon; value: ReactNode; detail: ReactNode }) {
  return (
    <div className="grid gap-1 rounded-lg border p-4">
      <p className="text-muted-foreground flex items-center gap-2 text-sm"><Icon className="size-4" />{title}</p>
      <p className="text-2xl font-semibold tabular-nums tracking-tight">{value}</p>
      <p className="text-muted-foreground min-h-5 text-sm">{detail}</p>
    </div>
  )
}

// Ranked is a list of bars, largest first, on one baseline and in one colour, with each
// figure at the end of its bar. Picking a row filters the page by it.
export function Ranked({ title, description, rows, unit, picked, onPick, empty, format }: {
  title: string; description: string; rows: { key: string; label: string; value: number }[]
  unit: string; picked?: string; onPick?: (key: string) => void; empty: string
  format?: (value: number) => string // How to write a value that isn't a count, such as a size
}) {
  const [all, setAll] = useState(false)
  const sorted = [...rows].sort((a, b) => b.value - a.value || a.label.localeCompare(b.label))
  const shown = all ? sorted : sorted.slice(0, 6)
  const max = Math.max(1, ...sorted.map((r) => r.value))
  return (
    <Card>
      <CardHeader>
        <CardTitle {...h2}>{title}</CardTitle>
        <CardDescription>{description}</CardDescription>
      </CardHeader>
      <CardContent className="grid gap-1">
        {sorted.length === 0 && <p className="text-muted-foreground text-sm">{empty}</p>}
        {shown.map((r) => {
          const body = (
            <>
              <span className="min-w-0 truncate text-sm">{r.label}</span>
              <span className="flex items-center gap-2">
                <span className="bg-primary h-2 min-w-0.5 rounded-r-sm" style={{ width: `calc((100% - ${format ? "4.5rem" : "3rem"}) * ${r.value / max})` }} />
                <span className="text-muted-foreground text-xs whitespace-nowrap tabular-nums">{format ? format(r.value) : r.value}</span>
              </span>
            </>
          )
          const label = `${r.label}: ${format ? format(r.value) : count(r.value, unit)}`
          const cls = "grid w-full grid-cols-[minmax(0,2fr)_minmax(0,3fr)] items-center gap-3 rounded-md px-2 py-1.5 text-left"
          return onPick
            ? <button key={r.key} type="button" title={label} aria-pressed={picked === r.key} onClick={() => onPick(r.key)}
                className={cn(cls, "hover:bg-muted/60 aria-pressed:bg-muted")}>{body}</button>
            : <div key={r.key} title={label} className={cls}>{body}</div>
        })}
        {sorted.length > 6 && (
          <Button variant="ghost" size="sm" className="justify-self-start" onClick={() => setAll(!all)}>{all ? "Show fewer" : `Show all ${sorted.length}`}</Button>
        )}
      </CardContent>
    </Card>
  )
}

// tally counts items by key, or adds up weight when given.
export function tally<T>(items: T[], key: (i: T) => string, label: (i: T) => string, weight: (i: T) => number = () => 1) {
  const out = new Map<string, { key: string; label: string; value: number }>()
  for (const i of items) {
    const k = key(i)
    const row = out.get(k) ?? { key: k, label: label(i), value: 0 }
    row.value += weight(i)
    out.set(k, row)
  }
  return [...out.values()]
}

