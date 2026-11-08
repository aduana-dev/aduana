import { useRef, useState, type ComponentProps, type KeyboardEvent } from "react"

import { Textarea } from "@/components/ui/textarea"
import { cn } from "@/lib/utils"

// openRef finds an unfinished ${{ … before the caret, and returns where it starts and
// what has been typed inside it so far.
export function openRef(text: string, caret: number): { start: number; typed: string } | null {
  const before = text.slice(0, caret)
  const start = before.lastIndexOf("${{")
  if (start < 0) return null
  const inside = before.slice(start + 3)
  if (!/^ *[A-Za-z0-9_.-]*$/.test(inside)) return null // Closed, or moved on
  return { start, typed: inside.trim() }
}

// rank puts names that start with what was typed first, then ones that contain it, and
// matches on either part, so "pass" finds db.PGPASSWORD.
export function rank(options: string[], typed: string, limit = 8): string[] {
  const t = typed.toLowerCase()
  const scored: [number, string][] = []
  for (const o of options) {
    const l = o.toLowerCase()
    const name = l.slice(l.indexOf(".") + 1)
    const score = !t ? 3 : l.startsWith(t) ? 0 : name.startsWith(t) ? 1 : l.includes(t) ? 2 : -1
    if (score >= 0) scored.push([score, o])
  }
  return scored.sort((a, b) => a[0] - b[0] || a[1].localeCompare(b[1])).slice(0, limit).map(([, o]) => o)
}

type Props = Omit<ComponentProps<typeof Textarea>, "value" | "onChange"> & {
  value: string
  onValueChange: (v: string) => void
  references: string[] // app.NAME pairs
}

// RefTextarea suggests app.NAME pairs while a ${{ … }} reference is being typed.
// Arrow keys move, Enter or Tab picks, Escape closes.
export function RefTextarea({ value, onValueChange, references, className, onKeyDown, ...props }: Props) {
  const box = useRef<HTMLTextAreaElement>(null)
  const [caret, setCaret] = useState(0)
  const [active, setActive] = useState(0)
  const [dismissed, setDismissed] = useState<number | null>(null)
  const open = openRef(value, caret)
  const matches = open && dismissed !== open.start ? rank(references, open.typed) : []
  const showing = matches.length > 0

  function pick(ref: string) {
    if (!open) return
    // Replace what was typed, and a closing }} right after the caret if there is one.
    const after = value.slice(caret)
    const rest = after.replace(/^[^\s}]*\s*\}\}/, "")
    const inserted = `\${{ ${ref} }}`
    const next = value.slice(0, open.start) + inserted + rest
    onValueChange(next)
    const pos = open.start + inserted.length
    setCaret(pos)
    setActive(0)
    requestAnimationFrame(() => {
      box.current?.focus()
      box.current?.setSelectionRange(pos, pos)
    })
  }

  function keyDown(e: KeyboardEvent<HTMLTextAreaElement>) {
    if (showing) {
      if (e.key === "ArrowDown" || e.key === "ArrowUp") {
        e.preventDefault()
        const step = e.key === "ArrowDown" ? 1 : -1
        setActive((a) => (a + step + matches.length) % matches.length)
        return
      }
      if (e.key === "Enter" || e.key === "Tab") {
        e.preventDefault()
        pick(matches[Math.min(active, matches.length - 1)])
        return
      }
      if (e.key === "Escape") {
        e.preventDefault()
        e.stopPropagation() // Close the list, not the dialog
        setDismissed(open!.start)
        return
      }
    }
    onKeyDown?.(e)
  }

  const track = () => setCaret(box.current?.selectionStart ?? 0)

  return (
    <div className="relative">
      <Textarea
        {...props}
        ref={box}
        value={value}
        className={className}
        role="combobox"
        aria-autocomplete="list"
        aria-expanded={showing}
        aria-controls="ref-suggestions"
        onChange={(e) => {
          onValueChange(e.target.value)
          setCaret(e.target.selectionStart)
          setActive(0)
          setDismissed(null)
        }}
        onKeyDown={keyDown}
        onKeyUp={(e) => { if (!["ArrowDown", "ArrowUp", "Enter", "Tab"].includes(e.key) || !showing) track() }}
        onClick={track}
        onBlur={() => setTimeout(() => setCaret(-1), 150)}
        onFocus={track}
      />
      {showing && (
        <ul id="ref-suggestions" role="listbox"
          className="bg-popover text-popover-foreground absolute inset-x-0 top-full z-50 mt-1 max-h-56 overflow-y-auto rounded-md border p-1 shadow-md">
          {matches.map((m, i) => {
            const [app, name] = [m.slice(0, m.indexOf(".")), m.slice(m.indexOf(".") + 1)]
            return (
              <li key={m} role="option" aria-selected={i === active}
                className={cn("flex cursor-pointer items-center justify-between gap-3 rounded-sm px-2 py-1 font-mono text-xs", i === active && "bg-accent text-accent-foreground")}
                onMouseDown={(e) => { e.preventDefault(); pick(m) }}
                onMouseEnter={() => setActive(i)}>
                <span className="truncate">{name}</span>
                <span className="text-muted-foreground shrink-0">{app}</span>
              </li>
            )
          })}
        </ul>
      )}
    </div>
  )
}
