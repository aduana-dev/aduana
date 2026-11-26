import { ChevronRight, Lock, Plus, Trash2 } from "lucide-react"
import { useId, useState } from "react"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { cn } from "@/lib/utils"

// BuildOptions are a repo app's docker build settings besides its Dockerfile.
export interface BuildOptions {
  context: string // A folder relative to the repo root; "." is the root
  target: string // The Dockerfile stage to build; empty builds the last one
  buildArgs: Record<string, string> // On top of the GIT_* and E_* ones every build gets
}

export const defaultBuildOptions: BuildOptions = { context: ".", target: "", buildArgs: {} }

// The build args every build gets, about the commit it builds. They can't be overridden.
const gitBuildArgs: { name: string; about: string }[] = [
  { name: "GIT_COMMIT_SHA", about: "The commit being built" },
  { name: "GIT_BRANCH", about: "Its branch" },
  { name: "GIT_AUTHOR", about: "Its author" },
  { name: "GIT_COMMIT_MESSAGE", about: "Its message" },
  { name: "GIT_REPO_OWNER", about: "The repo's owner or project" },
  { name: "GIT_REPO_NAME", about: "The repo's name" },
]

type Row = { id: number; name: string; value: string }
let nextRow = 0
const toRows = (args: Record<string, string>): Row[] => Object.entries(args).map(([name, value]) => ({ id: nextRow++, name, value }))
const fromRows = (rows: Row[]): Record<string, string> => Object.fromEntries(rows.filter((r) => r.name.trim()).map((r) => [r.name.trim(), r.value]))

export function sameBuildOptions(a: BuildOptions, b: BuildOptions) {
  const ka = Object.keys(a.buildArgs), kb = Object.keys(b.buildArgs)
  return (a.context || ".") === (b.context || ".") && a.target === b.target && ka.length === kb.length && ka.every((k) => b.buildArgs[k] === a.buildArgs[k])
}

function summary(o: BuildOptions) {
  const parts: string[] = []
  if (o.context && o.context !== ".") parts.push(`context ${o.context}`)
  if (o.target) parts.push(`target ${o.target}`)
  const n = Object.keys(o.buildArgs).length
  if (n) parts.push(`${n} build ${n === 1 ? "arg" : "args"}`)
  return parts.join(" · ")
}

// AdvancedBuildSettings is a collapsed section with the build context, build args and
// target. The GIT_* build args are listed, locked, since every build passes them.
export function AdvancedBuildSettings({ value, onChange, disabled, onRowRemoved }: {
  value: BuildOptions
  onChange: (v: BuildOptions) => void
  disabled?: boolean
  onRowRemoved?: () => void // The removed row's button had focus, so no blur follows
}) {
  const id = useId()
  const [open, setOpen] = useState(false)
  // Rows keep half-typed and repeated names while editing; only named rows are saved.
  const [rows, setRows] = useState<Row[]>(() => toRows(value.buildArgs))
  const setArgs = (next: Row[]) => {
    setRows(next)
    onChange({ ...value, buildArgs: fromRows(next) })
  }
  const names = rows.map((r) => r.name.trim())
  const rowError = (r: Row) => {
    const n = r.name.trim()
    if (!n) return r.value ? "Name it" : ""
    if (/^GIT_/.test(n)) return "Set by each build"
    if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(n)) return "Letters, digits and _"
    if (names.filter((x) => x === n).length > 1) return "Already set"
    return ""
  }
  const info = summary(value)
  return (
    <div className="rounded-md border">
      <button type="button" className="hover:bg-muted/50 flex w-full items-center gap-2 rounded-md px-3 py-2 text-left text-sm" aria-expanded={open} onClick={() => setOpen(!open)}>
        <ChevronRight className={cn("text-muted-foreground size-4 shrink-0 transition-transform", open && "rotate-90")} />
        <span className="font-medium">Advanced settings</span>
        {!open && info && <span className="text-muted-foreground min-w-0 truncate font-mono text-xs">{info}</span>}
      </button>
      {open && (
        <div className="grid gap-4 border-t p-3">
          <div className="grid grid-cols-2 gap-3">
            <div className="grid gap-2">
              <Label htmlFor={`${id}-context`}>Context</Label>
              <Input id={`${id}-context`} placeholder="." value={value.context} disabled={disabled} onChange={(e) => onChange({ ...value, context: e.target.value })} />
            </div>
            <div className="grid gap-2">
              <Label htmlFor={`${id}-target`}>Target</Label>
              <Input id={`${id}-target`} placeholder="Last stage" value={value.target} disabled={disabled} onChange={(e) => onChange({ ...value, target: e.target.value })} />
            </div>
          </div>
          <p className="text-muted-foreground -mt-2 text-xs leading-relaxed">
            The context is a folder relative to the repo root, such as services/api. The Dockerfile path stays relative to the repo root. The target is the Dockerfile stage to build.
          </p>
          <div className="grid gap-2">
            <Label>Build args</Label>
            <div className="grid gap-1.5">
              {gitBuildArgs.map((a) => (
                <div key={a.name} className="grid grid-cols-[1fr_1fr_1.75rem] items-center gap-2">
                  <div className="bg-muted/50 text-muted-foreground flex h-8 items-center gap-1.5 truncate rounded-md border px-2.5 font-mono text-xs">
                    <Lock className="size-3 shrink-0" />{a.name}
                  </div>
                  <div className="text-muted-foreground truncate px-1 text-xs">{a.about}</div>
                  <span />
                </div>
              ))}
              {rows.map((r, i) => {
                const error = rowError(r)
                return (
                  <div key={r.id} className="grid grid-cols-[1fr_1fr_1.75rem] items-start gap-2">
                    <div className="grid gap-1">
                      <Input aria-label="Build arg name" placeholder="NAME" className="font-mono text-xs md:text-xs" value={r.name} disabled={disabled} aria-invalid={!!error}
                        onChange={(e) => setArgs(rows.map((x, j) => (j === i ? { ...x, name: e.target.value } : x)))} />
                      {error && <span className="text-destructive text-xs">{error}</span>}
                    </div>
                    <Input aria-label="Build arg value" placeholder="value" className="font-mono text-xs md:text-xs" value={r.value} disabled={disabled}
                      onChange={(e) => setArgs(rows.map((x, j) => (j === i ? { ...x, value: e.target.value } : x)))} />
                    <Button type="button" variant="ghost" size="icon-sm" aria-label={`Remove ${r.name || "build arg"}`} disabled={disabled}
                      onClick={() => { setArgs(rows.filter((_, j) => j !== i)); onRowRemoved?.() }}>
                      <Trash2 />
                    </Button>
                  </div>
                )
              })}
            </div>
            <div className="flex items-center justify-between gap-3">
              <p className="text-muted-foreground text-xs">Read them with ARG in the Dockerfile. The app's E_* variables are passed too.</p>
              <Button type="button" variant="outline" size="sm" disabled={disabled} onClick={() => setRows([...rows, { id: nextRow++, name: "", value: "" }])}>
                <Plus />Add build arg
              </Button>
            </div>
          </div>
        </div>
      )}
    </div>
  )
}
