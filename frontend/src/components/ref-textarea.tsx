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

// defaultCharset is what a generated value is made of unless people say otherwise: every
// letter, upper and lower case, and every digit. The backend uses the same.
export const defaultCharset = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

// functions are what ${{ … }} can call besides references. Each is inserted whole, with
// its first argument selected so it can be typed over.
const functions = [
  { name: "secret", insert: `secret(32, "${defaultCharset}")`, args: "length, characters", detail: "random value, made once when saved" },
]

type Suggestion = { kind: "ref"; ref: string } | { kind: "fn"; fn: (typeof functions)[number] }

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
  const matches: Suggestion[] = open && dismissed !== open.start ? [
    ...functions.filter((f) => f.name.startsWith(open.typed.toLowerCase())).map((fn) => ({ kind: "fn" as const, fn })),
    ...rank(references, open.typed).map((ref) => ({ kind: "ref" as const, ref })),
  ] : []
  const showing = matches.length > 0

  function pick(s: Suggestion) {
    if (!open) return
    // Replace what was typed, and a closing }} right after the caret if there is one.
    const after = value.slice(caret)
    const rest = after.replace(/^[^\s}]*\s*\}\}/, "")
    const body = s.kind === "ref" ? s.ref : s.fn.insert
    const inserted = `\${{ ${body} }}`
    const next = value.slice(0, open.start) + inserted + rest
    onValueChange(next)
    const end = open.start + inserted.length
    // A function's first argument is selected, ready to be typed over.
    const argAt = s.kind === "fn" ? open.start + 4 + body.indexOf("(") + 1 : end
    const argEnd = s.kind === "fn" ? argAt + body.slice(body.indexOf("(") + 1).search(/[,)]/) : end
    setCaret(argEnd)
    setActive(0)
    requestAnimationFrame(() => {
      box.current?.focus()
      box.current?.setSelectionRange(argAt, argEnd)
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
          {matches.map((s, i) => {
            const m = s.kind === "ref" ? s.ref : `${s.fn.name}(${s.fn.args})`
            const [app, name] = s.kind === "ref" ? [m.slice(0, m.indexOf(".")), m.slice(m.indexOf(".") + 1)] : [s.fn.detail, m]
            return (
              <li key={m} role="option" aria-selected={i === active}
                className={cn("flex cursor-pointer items-center justify-between gap-3 rounded-sm px-2 py-1 font-mono text-xs", i === active && "bg-accent text-accent-foreground")}
                onMouseDown={(e) => { e.preventDefault(); pick(s) }}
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
