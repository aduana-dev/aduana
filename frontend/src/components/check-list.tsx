import { Search } from "lucide-react"
import { useState } from "react"

import { Checkbox } from "@/components/ui/checkbox"
import { Input } from "@/components/ui/input"

// CheckList is a scrolling list of things to tick, with a filter once it gets long.
export function CheckList({ label, items, picked, onChange, locked = {}, empty }: {
  label: string; items: { id: string; name: string }[]; picked: string[]; onChange: (ids: string[]) => void
  locked?: Record<string, string> // Items that can't be unticked, and why
  empty: string
}) {
  const [filter, setFilter] = useState("")
  const shown = items.filter((i) => i.name.toLowerCase().includes(filter.trim().toLowerCase()))
  return (
    <div className="grid gap-2">
      {items.length > 8 && (
        <div className="relative">
          <Search className="text-muted-foreground absolute top-2.5 left-2.5 size-4" />
          <Input aria-label={`Filter ${label}`} className="pl-8" placeholder="Filter" value={filter} onChange={(e) => setFilter(e.target.value)} />
        </div>
      )}
      <div role="group" aria-label={label} className="max-h-44 overflow-y-auto rounded-md border">
        {items.length === 0 && <p className="text-muted-foreground px-3 py-2 text-sm">{empty}</p>}
        {shown.map((i) => {
          const on = picked.includes(i.id)
          return (
            <label key={i.id} className="hover:bg-muted/50 flex items-center gap-2.5 px-3 py-2 text-sm">
              <Checkbox checked={on} disabled={on && !!locked[i.id]}
                onCheckedChange={(v) => onChange(v ? [...picked, i.id] : picked.filter((x) => x !== i.id))} />
              <span className="min-w-0 flex-1 truncate">{i.name}</span>
              {on && locked[i.id] && <span className="text-muted-foreground shrink-0 text-xs">{locked[i.id]}</span>}
            </label>
          )
        })}
      </div>
    </div>
  )
}
