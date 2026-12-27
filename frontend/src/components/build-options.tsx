import { ChevronRight, Plus, Trash2 } from "lucide-react"
import { useId, useState } from "react"
import { InfoTip } from "@/components/info-tip"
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

// BuildArgRows edits the named values a build gets. The GIT_* ones every build passes are
// listed in the info tip.
export function BuildArgRows({ value, onChange, disabled, onRowRemoved, noun, title, tip }: {
  value: Record<string, string>
  onChange: (v: Record<string, string>) => void
  disabled?: boolean
  onRowRemoved?: () => void // The removed row's button had focus, so no blur follows
  noun: string // What one is called, such as build arg
  title: string
  tip: string
}) {
  // Rows keep half-typed and repeated names while editing; only named rows are saved.
  const [rows, setRows] = useState<Row[]>(() => toRows(value))
  const setArgs = (next: Row[]) => {
    setRows(next)
    onChange(fromRows(next))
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
  return (
    <div className="grid gap-2">
      <div className="flex items-center gap-1.5">
        <Label>{title}</Label>
        <InfoTip label={`${title} every build gets`}>
          <span className="mb-1 block">{tip}</span>
          {gitBuildArgs.map((a) => <span key={a.name} className="block"><code>{a.name}</code> · {a.about}</span>)}
        </InfoTip>
        <Button type="button" variant="outline" size="sm" className="ml-auto" disabled={disabled} onClick={() => setRows([...rows, { id: nextRow++, name: "", value: "" }])}>
          <Plus />Add {noun}
        </Button>
      </div>
      {rows.length > 0 && <div className="grid gap-1.5">
        {rows.map((r, i) => {
          const error = rowError(r)
          return (
            <div key={r.id} className="grid grid-cols-[1fr_1fr_1.75rem] items-start gap-2">
              <div className="grid gap-1">
                <Input aria-label={`Name of the ${noun}`} placeholder="NAME" className="font-mono text-xs md:text-xs" value={r.name} disabled={disabled} aria-invalid={!!error}
                  onChange={(e) => setArgs(rows.map((x, j) => (j === i ? { ...x, name: e.target.value } : x)))} />
                {error && <span className="text-destructive text-xs">{error}</span>}
              </div>
              <Input aria-label={`Value of the ${noun}`} placeholder="value" className="font-mono text-xs md:text-xs" value={r.value} disabled={disabled}
                onChange={(e) => setArgs(rows.map((x, j) => (j === i ? { ...x, value: e.target.value } : x)))} />
              <Button type="button" variant="ghost" size="icon-sm" aria-label={`Remove ${r.name || `the ${noun}`}`} disabled={disabled}
                onClick={() => { setArgs(rows.filter((_, j) => j !== i)); onRowRemoved?.() }}>
                <Trash2 />
              </Button>
            </div>
          )
        })}
      </div>}
    </div>
  )
}

// AdvancedBuildSettings is a collapsed section with a Dockerfile build's context, build args
// and target.
export function AdvancedBuildSettings({ value, onChange, disabled, onRowRemoved }: {
  value: BuildOptions
  onChange: (v: BuildOptions) => void
  disabled?: boolean
  onRowRemoved?: () => void
}) {
  const id = useId()
  const [open, setOpen] = useState(false)
  const info = summary(value)
  const { context, target, buildArgs } = value
  const options = { context, target, buildArgs }
  return (
    <div className="rounded-md border">
      <button type="button" className="hover:bg-muted/50 flex w-full items-center gap-2 rounded-md px-3 py-2 text-left text-sm" aria-expanded={open} onClick={() => setOpen(!open)}>
        <ChevronRight className={cn("text-muted-foreground size-4 shrink-0 transition-transform", open && "rotate-90")} />
        <span className="font-medium">Advanced build settings</span>
        {!open && info && <span className="text-muted-foreground min-w-0 truncate font-mono text-xs">{info}</span>}
      </button>
      {open && (
        <div className="grid gap-4 border-t p-3">
          <div className="grid grid-cols-2 gap-3">
            <div className="grid gap-2">
              <div className="flex items-center gap-1.5">
                <Label htmlFor={`${id}-context`}>Context</Label>
                <InfoTip>A folder relative to the repo root, such as services/api. The Dockerfile path stays relative to the root.</InfoTip>
              </div>
              <Input id={`${id}-context`} placeholder="." value={context} disabled={disabled} onChange={(e) => onChange({ ...options, context: e.target.value })} />
            </div>
            <div className="grid gap-2">
              <div className="flex items-center gap-1.5">
                <Label htmlFor={`${id}-target`}>Target</Label>
                <InfoTip>The Dockerfile stage to build.</InfoTip>
              </div>
              <Input id={`${id}-target`} placeholder="Last stage" value={target} disabled={disabled} onChange={(e) => onChange({ ...options, target: e.target.value })} />
            </div>
          </div>
          <BuildArgRows value={buildArgs} onChange={(next) => onChange({ ...options, buildArgs: next })} disabled={disabled} onRowRemoved={onRowRemoved}
            noun="build arg" title="Build args" tip="Read them with ARG in the Dockerfile. The app's E_* variables are passed too, and every build gets:" />
        </div>
      )}
    </div>
  )
}
