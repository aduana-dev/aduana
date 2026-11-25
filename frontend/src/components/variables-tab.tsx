import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Braces, ChevronRight, Copy, Eye, EyeOff, FileCode, KeyRound, Lock, MoreVertical, Pencil, Plus, Search, Trash2 } from "lucide-react"
import { useMemo, useState, type FormEvent } from "react"
import { toast } from "@yusufceng1z/ding-react"

import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Switch } from "@/components/ui/switch"
import { RefTextarea } from "@/components/ref-textarea"
import { api, type AppSpec, type SecretInfo, type SystemVariable } from "@/lib/api"
import { cn } from "@/lib/utils"

type Kind = "variable" | "secret" | "sealed"
type Row = { name: string; kind: Kind; value?: string; updatedBy?: string | null }
type Change = { name: string; value: string; secret: boolean; sealed?: boolean }

const refPattern = /\$\{\{\s*[a-z]([a-z0-9-]*[a-z0-9])?\.[A-Za-z_][A-Za-z0-9_]*\s*\}\}/

// parseEnv reads a .env file: KEY=value lines, optional "export", # comments, and
// single- or double-quoted values (double quotes understand \n and \").
export function parseEnv(text: string): { values: [string, string][]; errors: string[] } {
  const values: [string, string][] = []
  const errors: string[] = []
  text.split(/\r?\n/).forEach((raw, i) => {
    const line = raw.trim()
    if (!line || line.startsWith("#")) return
    const m = /^(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.*)$/.exec(line)
    if (!m) {
      errors.push(`Line ${i + 1} isn't NAME=value`)
      return
    }
    let v = m[2]
    if (v.startsWith('"') && v.endsWith('"') && v.length >= 2) {
      v = v.slice(1, -1).replace(/\\n/g, "\n").replace(/\\"/g, '"').replace(/\\\\/g, "\\")
    } else if (v.startsWith("'") && v.endsWith("'") && v.length >= 2) {
      v = v.slice(1, -1)
    } else {
      v = v.replace(/\s+#.*$/, "")
    }
    values.push([m[1], v])
  })
  return { values, errors }
}

function formatEnv(entries: [string, string][]): string {
  return entries.map(([k, v]) => (/^[\w@%+=:,./${}\s-]*$/.test(v) && !/^\s|\s$/.test(v) && !v.includes("\n") ? `${k}=${v}` : `${k}="${v.replace(/\\/g, "\\\\").replace(/"/g, '\\"').replace(/\n/g, "\\n")}"`)).join("\n")
}

function KindIcon({ kind }: { kind: Kind }) {
  if (kind === "sealed") return <Lock aria-label="Sealed secret" className="size-3.5 shrink-0 text-amber-600 dark:text-amber-400" />
  if (kind === "secret") return <KeyRound aria-label="Secret" className="text-muted-foreground size-3.5 shrink-0" />
  return <Braces aria-label="Variable" className="text-muted-foreground size-3.5 shrink-0" />
}

function EditDialog({ open, onOpenChange, initial, canSecrets, references, onSave, pending }: {
  open: boolean
  onOpenChange: (v: boolean) => void
  initial: { name: string; value: string; kind: Kind } | null // null creates a new one
  canSecrets: boolean
  references: string[]
  onSave: (c: Change) => void
  pending: boolean
}) {
  const [name, setName] = useState(initial?.name ?? "")
  const [value, setValue] = useState(initial?.value ?? "")
  const [secret, setSecret] = useState(initial ? initial.kind !== "variable" : false)
  const [sealed, setSealed] = useState(initial?.kind === "sealed")
  const hasRef = refPattern.test(value)
  const lockedKind = initial !== null && initial.kind !== "variable" // A secret stays a secret
  function submit(e: FormEvent) {
    e.preventDefault()
    onSave({ name: name.trim(), value, secret, sealed: secret && sealed })
  }
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent>
        <form onSubmit={submit} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>{initial ? `Edit ${initial.name}` : "New variable"}</DialogTitle>
            <DialogDescription>Changes are saved as a new revision. Deploy to make them live.</DialogDescription>
          </DialogHeader>
          <div className="grid gap-2">
            <Label htmlFor="var-name">Name</Label>
            <Input id="var-name" required autoFocus={!initial} disabled={!!initial} className="font-mono" placeholder="DATABASE_URL"
              value={name} onChange={(e) => setName(e.target.value.toUpperCase().replace(/[^A-Z0-9_]/g, "_"))} />
          </div>
          <div className="grid gap-2">
            <Label htmlFor="var-value">Value</Label>
            <RefTextarea id="var-value" rows={3} required={secret} className="font-mono text-xs" autoFocus={!!initial} references={references}
              placeholder={initial?.kind === "sealed" ? "Sealed. Enter a new value to replace it" : "value, or ${{ app.NAME }}"}
              value={value} onValueChange={setValue} />
            <p className="text-muted-foreground text-xs">
              Type <code>{"${{"}</code> for suggestions. <code>{"${{ app.NAME }}"}</code> reads another app's variable or secret in this environment, so credentials aren't copied. <code>{"${{ secret(32) }}"}</code> is replaced by a random value when you save, the same for every instance.
            </p>
          </div>
          {canSecrets && (
            <div className="grid gap-3 rounded-lg border p-3">
              <div className="flex items-start gap-3">
                <Switch id="var-secret" className="mt-0.5" checked={secret} disabled={lockedKind || hasRef} onCheckedChange={(v) => { setSecret(v); if (!v) setSealed(false) }} />
                <Label htmlFor="var-secret" className="grid gap-1 font-normal">
                  <span>Secret</span>
                  <span className="text-muted-foreground text-xs">
                    {hasRef ? "Values with references stay plain; the referenced value stays secret." : "Encrypted at rest, and showing it is recorded in the audit log."}
                  </span>
                </Label>
              </div>
              {secret && (
                <div className="flex items-start gap-3">
                  <Switch id="var-sealed" className="mt-0.5" checked={sealed} disabled={initial?.kind === "sealed"} onCheckedChange={setSealed} />
                  <Label htmlFor="var-sealed" className="grid gap-1 font-normal">
                    <span>Sealed</span>
                    <span className="text-muted-foreground text-xs">Nobody can see the value again, only replace it. This can't be undone.</span>
                  </Label>
                </div>
              )}
            </div>
          )}
          <DialogFooter><Button type="submit" disabled={pending || !name}>{initial ? "Save" : "Add"}</Button></DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function RawEditor({ open, onOpenChange, rows, revealed, canSecrets, references, onSave, pending }: {
  open: boolean
  onOpenChange: (v: boolean) => void
  rows: Row[]
  revealed: Record<string, string>
  canSecrets: boolean
  references: string[]
  onSave: (set: Change[], del: string[]) => void
  pending: boolean
}) {
  // Sealed secrets, and secrets for people who can't read them, aren't in the text and
  // aren't touched by it.
  const editable = rows.filter((r) => r.kind === "variable" || (r.kind === "secret" && canSecrets))
  const original = useMemo(() => new Map(editable.map((r) => [r.name, r.kind === "variable" ? r.value ?? "" : revealed[r.name] ?? ""])), [editable, revealed])
  const [text, setText] = useState(() => formatEnv([...original.entries()]))
  const [newAsSecrets, setNewAsSecrets] = useState(false)
  const hidden = rows.length - editable.length
  function save() {
    const { values, errors } = parseEnv(text)
    if (errors.length) {
      toast.error(errors.slice(0, 3).join(". "))
      return
    }
    const kinds = new Map(rows.map((r) => [r.name, r.kind]))
    const set: Change[] = []
    const seen = new Set<string>()
    for (const [k, v] of values) {
      seen.add(k)
      const kind = kinds.get(k)
      if (kind === "sealed" || (kind === "secret" && !canSecrets)) {
        toast.error(`${k} can't be changed here. Edit it from the list`)
        return
      }
      if (original.get(k) === v) continue
      const secret = kind ? kind !== "variable" : newAsSecrets && canSecrets && !refPattern.test(v)
      set.push({ name: k, value: v, secret })
    }
    const del = [...original.keys()].filter((k) => !seen.has(k))
    if (!set.length && !del.length) {
      onOpenChange(false)
      return
    }
    onSave(set, del)
  }
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>Raw editor</DialogTitle>
          <DialogDescription>
            Paste or edit an env file. Lines you remove are deleted.{hidden > 0 ? ` ${hidden} sealed or hidden ${hidden === 1 ? "secret isn't" : "secrets aren't"} shown and won't change.` : ""}
          </DialogDescription>
        </DialogHeader>
        <RefTextarea aria-label="Env file" rows={16} spellCheck={false} className="font-mono text-xs h-80 max-h-[50vh] resize-none overflow-y-auto field-sizing-fixed" references={references} value={text} onValueChange={setText} placeholder={"API_URL=https://api.example.com\nDATABASE_URL=${{ db.DATABASE_URL }}"} />
        {canSecrets && (
          <label className="flex items-center gap-2 text-sm">
            <Checkbox checked={newAsSecrets} onCheckedChange={(v) => setNewAsSecrets(v === true)} />
            Save new names as secrets
          </label>
        )}
        <DialogFooter>
          <Button variant="outline" onClick={() => onOpenChange(false)}>Cancel</Button>
          <Button disabled={pending} onClick={save}>Save changes</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

async function copyText(label: string, value: string) {
  try {
    await navigator.clipboard.writeText(value)
    toast.success(`Copied ${label}`)
  } catch {
    toast.error("Couldn't copy")
  }
}

// SystemVariables lists what the platform sets on every instance by itself. They can't
// be changed, only read in the app or referenced from other apps.
function SystemVariables({ vars, appName }: { vars: SystemVariable[]; appName: string }) {
  const [open, setOpen] = useState(false)
  if (vars.length === 0) return null
  return (
    <div className="grid gap-2 border-t pt-3">
      <button type="button" aria-expanded={open} onClick={() => setOpen(!open)}
        className="text-muted-foreground hover:text-foreground flex items-center gap-1.5 text-left text-sm">
        <ChevronRight className={cn("size-4 transition-transform", open && "rotate-90")} />
        {vars.length} variables added automatically
      </button>
      {open && (
        <>
          <p className="text-muted-foreground px-2 text-xs">
            Set on every instance from the app's settings, as of its latest changes. Reference them from other apps with <code>{`\${{ ${appName}.NAME }}`}</code>.
          </p>
          <div className="grid">
            {vars.map((v) => (
              <div key={v.name} className="group hover:bg-muted/60 grid grid-cols-[minmax(0,1fr)_minmax(0,1fr)_auto] items-center gap-3 rounded-md px-2 py-2">
                <span className="grid min-w-0">
                  <span className="truncate font-mono text-xs" title={v.name}>{v.name}</span>
                  <span className="text-muted-foreground truncate text-xs" title={v.description}>{v.description}</span>
                </span>
                <span className="flex min-w-0 items-center gap-1">
                  <span className="truncate font-mono text-xs" title={v.value}>{v.value}</span>
                  <Button variant="ghost" size="icon" className="size-6 opacity-0 transition-opacity group-hover:opacity-100 focus-visible:opacity-100"
                    aria-label={`Copy ${v.name}`} onClick={() => copyText(v.name, v.value)}><Copy className="size-3.5" /></Button>
                </span>
                <Button variant="ghost" size="sm" className="h-7 text-xs" title="Copy a reference other apps can use"
                  onClick={() => copyText(`a reference to ${v.name}`, `\${{ ${appName}.${v.name} }}`)}>Reference</Button>
              </div>
            ))}
          </div>
        </>
      )}
    </div>
  )
}

export function VariablesTab({ base, spec, systemVariables, appName, canWrite, canSecrets, references, onChanged }: {
  base: string
  spec: AppSpec
  systemVariables: SystemVariable[]
  appName: string
  canWrite: boolean
  canSecrets: boolean
  references: string[] // app.NAME pairs from other apps in this environment
  onChanged: () => void
}) {
  const queryClient = useQueryClient()
  const [query, setQuery] = useState("")
  const [searching, setSearching] = useState(false)
  const [shown, setShown] = useState<Record<string, string>>({})
  const [editing, setEditing] = useState<{ name: string; value: string; kind: Kind } | null | undefined>(undefined)
  const [raw, setRaw] = useState<Record<string, string> | null>(null)
  const [sealing, setSealing] = useState<Row | null>(null)
  const secrets = useQuery({
    queryKey: ["secrets", base],
    queryFn: () => api.get<{ secrets: (SecretInfo & { sealed: boolean })[] }>(`${base}/secrets`).then((r) => r.secrets),
  })
  const rows: Row[] = useMemo(() => {
    const out: Row[] = Object.entries(spec.variables).map(([name, value]) => ({ name, value, kind: "variable" as Kind }))
    for (const s of secrets.data ?? []) out.push({ name: s.name, kind: s.sealed ? "sealed" : "secret", updatedBy: s.updatedByEmail })
    return out.sort((a, b) => a.name.localeCompare(b.name))
  }, [spec.variables, secrets.data])
  const visible = rows.filter((r) => r.name.toLowerCase().includes(query.toLowerCase()))

  function done() {
    onChanged()
    return queryClient.invalidateQueries({ queryKey: ["secrets", base] })
  }
  const change = useMutation({
    mutationFn: (body: { set?: Change[]; delete?: string[] }) => api.patch(`${base}/variables`, body),
    onSuccess: () => { setEditing(undefined); setRaw(null); toast.success("Saved. Apply it with the other changes from the canvas."); return done() },
    onError: (e) => toast.error(e.message),
  })
  const seal = useMutation({
    mutationFn: (name: string) => api.post(`${base}/secrets/${encodeURIComponent(name)}/seal`),
    onSuccess: () => { setSealing(null); toast.success("Sealed"); return done() },
    onError: (e) => toast.error(e.message),
  })
  async function reveal(r: Row): Promise<string | undefined> {
    if (r.kind === "variable") return r.value
    if (r.kind === "sealed") return undefined
    try {
      const res = await api.get<{ values: Record<string, string> }>(`${base}/secrets/values?name=${encodeURIComponent(r.name)}`)
      return res.values[r.name]
    } catch (e) {
      toast.error((e as Error).message)
    }
  }
  async function toggle(r: Row) {
    if (r.name in shown) {
      const { [r.name]: _, ...rest } = shown
      setShown(rest)
      return
    }
    const v = await reveal(r)
    if (v !== undefined) setShown({ ...shown, [r.name]: v })
  }
  async function copy(r: Row) {
    const v = shown[r.name] ?? (await reveal(r))
    if (v === undefined) return
    try {
      await navigator.clipboard.writeText(v)
      toast.success(`Copied ${r.name}`)
    } catch {
      toast.error("Couldn't copy")
    }
  }
  async function edit(r: Row) {
    const v = r.kind === "sealed" ? "" : (shown[r.name] ?? (await reveal(r)) ?? "")
    setEditing({ name: r.name, value: v, kind: r.kind })
  }
  async function openRaw() {
    if (canSecrets && rows.some((r) => r.kind === "secret")) {
      try {
        const res = await api.get<{ values: Record<string, string> }>(`${base}/secrets/values`)
        setRaw(res.values)
      } catch (e) {
        toast.error((e as Error).message)
      }
      return
    }
    setRaw({})
  }
  const canChange = (r: Row) => (r.kind === "variable" ? canWrite : canSecrets)

  return (
    <div className="grid min-w-0 gap-4">
      <div className="flex flex-wrap items-center gap-2">
        {searching ? (
          <Input autoFocus aria-label="Search variables" placeholder="Search" className="h-8 w-40" value={query}
            onChange={(e) => setQuery(e.target.value)} onBlur={() => !query && setSearching(false)} />
        ) : (
          <>
            <span className="text-sm font-medium">{rows.length} {rows.length === 1 ? "Variable" : "Variables"}</span>
            <Button variant="ghost" size="icon" className="size-7" aria-label="Search variables" onClick={() => setSearching(true)}><Search /></Button>
          </>
        )}
        <div className="ml-auto flex gap-1">
          {canWrite && <Button variant="ghost" size="sm" onClick={openRaw}><FileCode /> Raw editor</Button>}
          {canWrite && <Button variant="outline" size="sm" onClick={() => setEditing(null)}><Plus /> New</Button>}
        </div>
      </div>

      {rows.length === 0 && !secrets.isPending && (
        <p className="text-muted-foreground text-sm">No variables yet. Add one, or paste an env file in the raw editor.</p>
      )}
      <div className="grid">
        {visible.map((r) => {
          const value = shown[r.name]
          const isRef = r.kind === "variable" && refPattern.test(r.value ?? "")
          return (
            <div key={r.name} className="group hover:bg-muted/60 grid grid-cols-[auto_minmax(0,1fr)_minmax(0,1fr)_auto] items-center gap-3 rounded-md px-2 py-2">
              <KindIcon kind={r.kind} />
              <span className="truncate font-mono text-xs" title={r.name}>{r.name}</span>
              <span className="flex min-w-0 items-center gap-1">
                {r.kind === "sealed" ? (
                  <span className="text-muted-foreground text-xs">sealed</span>
                ) : value !== undefined ? (
                  <span className="truncate font-mono text-xs" title={value}>{value || <em className="text-muted-foreground">empty</em>}</span>
                ) : (
                  <span className="text-muted-foreground font-mono text-xs tracking-widest">*******</span>
                )}
                {isRef && <Badge variant="secondary" className="px-1 py-0 text-[10px]">ref</Badge>}
                {r.kind !== "sealed" && (r.kind === "variable" || canSecrets) && (
                  <span className="flex opacity-0 transition-opacity group-hover:opacity-100 focus-within:opacity-100">
                    <Button variant="ghost" size="icon" className="size-6" aria-label={value !== undefined ? `Hide ${r.name}` : `Show ${r.name}`} onClick={() => toggle(r)}>
                      {value !== undefined ? <EyeOff className="size-3.5" /> : <Eye className="size-3.5" />}
                    </Button>
                    <Button variant="ghost" size="icon" className="size-6" aria-label={`Copy ${r.name}`} onClick={() => copy(r)}><Copy className="size-3.5" /></Button>
                  </span>
                )}
              </span>
              {canChange(r) ? (
                <DropdownMenu>
                  <DropdownMenuTrigger asChild>
                    <Button variant="ghost" size="icon" className="size-7" aria-label={`Actions for ${r.name}`}><MoreVertical /></Button>
                  </DropdownMenuTrigger>
                  <DropdownMenuContent align="end">
                    <DropdownMenuItem onSelect={() => void edit(r)}><Pencil /> Edit</DropdownMenuItem>
                    {r.kind !== "sealed" && canSecrets && !isRef && (
                      <DropdownMenuItem onSelect={() => setSealing(r)}><Lock /> Seal</DropdownMenuItem>
                    )}
                    <DropdownMenuSeparator />
                    <DropdownMenuItem variant="destructive" onSelect={() => change.mutate({ delete: [r.name] })}><Trash2 /> Delete</DropdownMenuItem>
                  </DropdownMenuContent>
                </DropdownMenu>
              ) : <span className="size-7" />}
            </div>
          )
        })}
      </div>

      <SystemVariables vars={systemVariables} appName={appName} />

      {editing !== undefined && (
        <EditDialog key={editing?.name ?? "new"} open onOpenChange={(v) => !v && setEditing(undefined)} initial={editing}
          canSecrets={canSecrets} references={references} pending={change.isPending}
          onSave={(c) => change.mutate({ set: [c] })} />
      )}
      {raw !== null && (
        <RawEditor open onOpenChange={(v) => !v && setRaw(null)} rows={rows} revealed={raw} canSecrets={canSecrets} references={references}
          pending={change.isPending} onSave={(set, del) => change.mutate({ set, delete: del })} />
      )}
      <Dialog open={sealing !== null} onOpenChange={(v) => !v && setSealing(null)}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Seal {sealing?.name}?</DialogTitle>
            <DialogDescription>
              Nobody, including you, will be able to see this value again. It can still be replaced or deleted, and apps keep receiving it. This can't be undone.
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="outline" onClick={() => setSealing(null)}>Cancel</Button>
            <Button disabled={seal.isPending || change.isPending} onClick={() => {
              if (!sealing) return
              // A plain variable becomes a sealed secret with the same value.
              if (sealing.kind === "variable") change.mutate({ set: [{ name: sealing.name, value: sealing.value ?? "", secret: true, sealed: true }] }, { onSuccess: () => setSealing(null) })
              else seal.mutate(sealing.name)
            }}>Seal</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}
