import { FileText } from "lucide-react"
import { useState, type FormEvent, type KeyboardEvent } from "react"
import { toast } from "@yusufceng1z/ding-react"

import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue, SelectGroup } from "@/components/ui/select"
import { Textarea } from "@/components/ui/textarea"
import { api, maxConfigFileBytes, maxConfigFiles, type App, type ConfigFile } from "@/lib/api"
import { cn } from "@/lib/utils"

// Which file the editor shows: one of the list, or a new one.
export type ConfigFileAt = number | "new"

const bytes = (s: string) => new TextEncoder().encode(s).length

function formatKiB(n: number) {
  return n < 1024 ? `${n} B` : `${(n / 1024).toFixed(n < 10 * 1024 ? 1 : 0)} KiB`
}

// cleanPath writes a path the way the server keeps it: no doubled or trailing slashes.
export function cleanPath(p: string) {
  const t = p.trim().replace(/\/+/g, "/")
  return t.length > 1 ? t.replace(/\/$/, "") : t
}

// fileName is the last part of a path.
export const fileName = (p: string) => p.slice(p.lastIndexOf("/") + 1) || p

// configFileProblem is why a file can't be saved beside the others, or null.
function configFileProblem(path: string, content: string, others: ConfigFile[], volumePath?: string): string | null {
  const p = cleanPath(path)
  if (!p.startsWith("/")) return "Enter the file's full path, such as /etc/app/config.yaml"
  if (p === "/" || /[:\\]/.test(p)) return "Enter a file path, such as /etc/app/config.yaml"
  for (const r of ["/proc", "/sys", "/dev"]) {
    if (p === r || p.startsWith(`${r}/`)) return `A config file can't be placed under ${r}`
  }
  if (volumePath && (p === volumePath || p.startsWith(`${volumePath}/`))) return `That's inside the volume at ${volumePath}. Choose a path outside it`
  for (const o of others) {
    if (o.path === p) return "Another config file is already at this path"
    if (p.startsWith(`${o.path}/`) || o.path.startsWith(`${p}/`)) return `${o.path} is a config file, so this path can't be used`
  }
  const total = others.reduce((n, o) => n + bytes(o.content), 0) + bytes(content)
  if (total > maxConfigFileBytes) return `An app's config files can hold ${formatKiB(maxConfigFileBytes)} together`
  return null
}

// ConfigFileDialog edits one of an app's or a service's config files, or adds one. It
// hands the whole new list to onSave.
export function ConfigFileDialog({ owner, files, at, volumePath, canWrite, onSave, onSwitch, onClose }: {
  owner: string
  files: ConfigFile[]
  at: ConfigFileAt | null
  volumePath?: string
  canWrite: boolean
  onSave: (files: ConfigFile[], what: "added" | "saved" | "removed") => Promise<void> | void
  onSwitch: (at: ConfigFileAt) => void
  onClose: () => void
}) {
  const open = at !== null && (at === "new" || at < files.length)
  return (
    <Dialog open={open} onOpenChange={(v) => !v && onClose()}>
      <DialogContent className="sm:max-w-3xl">
        {open && <Editor key={String(at)} owner={owner} files={files} at={at} volumePath={volumePath} canWrite={canWrite}
          onSave={onSave} onSwitch={onSwitch} onClose={onClose} />}
      </DialogContent>
    </Dialog>
  )
}

function Editor({ owner, files, at, volumePath, canWrite, onSave, onSwitch, onClose }: {
  owner: string; files: ConfigFile[]; at: ConfigFileAt; volumePath?: string; canWrite: boolean
  onSave: (files: ConfigFile[], what: "added" | "saved" | "removed") => Promise<void> | void
  onSwitch: (at: ConfigFileAt) => void
  onClose: () => void
}) {
  const current = at === "new" ? null : files[at]
  const [path, setPath] = useState(current?.path ?? "")
  const [content, setContent] = useState(current?.content ?? "")
  const [busy, setBusy] = useState(false)
  const others = files.filter((_, i) => i !== at)
  const problem = configFileProblem(path, content, others, volumePath)
  const dirty = !current || cleanPath(path) !== current.path || content !== current.content
  const full = at === "new" && files.length >= maxConfigFiles

  const save = async (next: ConfigFile[], what: "added" | "saved" | "removed") => {
    setBusy(true)
    try {
      await onSave(next, what)
      onClose()
    } catch (err) {
      toast.error((err as Error).message)
    } finally {
      setBusy(false)
    }
  }
  const submit = (e: FormEvent) => {
    e.preventDefault()
    if (problem || !dirty || full || !canWrite) return
    const file = { path: cleanPath(path), content }
    void save(at === "new" ? [...files, file] : files.map((f, i) => (i === at ? file : f)), at === "new" ? "added" : "saved")
  }
  // Tab indents, as config files often need, instead of leaving the field.
  const indent = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key !== "Tab" || e.shiftKey || e.metaKey || e.ctrlKey || e.altKey) return
    e.preventDefault()
    if (!document.execCommand("insertText", false, "  ")) {
      const t = e.currentTarget
      const { selectionStart: s, selectionEnd: end } = t
      setContent(content.slice(0, s) + "  " + content.slice(end))
      requestAnimationFrame(() => t.setSelectionRange(s + 2, s + 2))
    }
  }

  return (
    <form onSubmit={submit} className="grid min-w-0 gap-4">
      <DialogHeader>
        <DialogTitle className="flex items-center gap-2">
          <FileText className="text-muted-foreground size-4" />
          {current ? <>Config file · {owner}</> : <>Add a config file to {owner}</>}
        </DialogTitle>
        <DialogDescription>
          Mounted read-only in every instance. Applying an edit restarts {owner}, so every instance reads the new content.
        </DialogDescription>
      </DialogHeader>
      {current && files.length > 1 && (
        <Select value={String(at)} onValueChange={(v) => onSwitch(Number(v))} disabled={dirty && canWrite}>
          <SelectTrigger size="sm" className="w-full font-mono text-xs" title={dirty && canWrite ? "Save or cancel this file first" : "Open another config file"}>
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectGroup>
              {files.map((f, i) => <SelectItem key={i} value={String(i)} className="font-mono text-xs">{f.path}</SelectItem>)}
            </SelectGroup>
          </SelectContent>
        </Select>
      )}
      <div className="grid gap-2">
        <Label htmlFor="config-file-path">Path</Label>
        <Input id="config-file-path" autoFocus={!current} disabled={!canWrite} placeholder="/etc/app/config.yaml" className="font-mono"
          value={path} onChange={(e) => setPath(e.target.value)} />
        <p className="text-muted-foreground text-xs">Only this file is placed there; the rest of its folder stays as the image has it.</p>
      </div>
      <div className="grid min-w-0 gap-2">
        <div className="flex items-baseline justify-between gap-2">
          <Label htmlFor="config-file-content">Content</Label>
          <span className="text-muted-foreground text-xs tabular-nums">{formatKiB(bytes(content))}</span>
        </div>
        <Textarea id="config-file-content" autoFocus={!!current} readOnly={!canWrite} spellCheck={false} wrap="off"
          placeholder={"server:\n  port: 8080"} onKeyDown={indent}
          className="field-sizing-fixed h-[45vh] resize-none overflow-auto font-mono text-xs leading-relaxed md:text-xs"
          value={content} onChange={(e) => setContent(e.target.value)} />
      </div>
      {canWrite && (path || content) && problem && <p className="text-destructive text-xs">{problem}</p>}
      {full && <p className="text-destructive text-xs">An app can have at most {maxConfigFiles} config files.</p>}
      <DialogFooter className={cn(current && canWrite && "sm:justify-between")}>
        {current && canWrite && (
          <Button type="button" variant="ghost" className="text-destructive hover:text-destructive" disabled={busy}
            onClick={() => void save(files.filter((_, i) => i !== at), "removed")}>
            Remove file
          </Button>
        )}
        <div className="flex gap-2">
          <Button type="button" variant="outline" onClick={onClose}>{canWrite ? "Cancel" : "Close"}</Button>
          {canWrite && <Button type="submit" disabled={busy || !!problem || !dirty || full}>{current ? "Save" : "Add file"}</Button>}
        </div>
      </DialogFooter>
    </form>
  )
}

// AppConfigFileDialog saves an app's config files into its latest settings, as a change to apply.
export function AppConfigFileDialog({ app, at, base, canWrite, onSwitch, onClose, onSaved }: {
  app: App | null
  at: ConfigFileAt | null
  base: string
  canWrite: boolean
  onSwitch: (at: ConfigFileAt) => void
  onClose: () => void
  onSaved: () => void
}) {
  const save = async (files: ConfigFile[], what: "added" | "saved" | "removed") => {
    if (!app) return
    await api.put(`${base}/apps/${app.id}`, { spec: { ...app.spec, configFiles: files } })
    toast.success(`Config file ${what}. Apply the changes to ${app.deployedRevision === null ? "create" : "update"} ${app.name}.`)
    onSaved()
  }
  return (
    <ConfigFileDialog owner={app?.name ?? ""} files={app?.spec.configFiles ?? []} at={app ? at : null} volumePath={app?.spec.volume?.mountPath}
      canWrite={canWrite} onSave={save} onSwitch={onSwitch} onClose={onClose} />
  )
}

// ConfigFileRows lists config files at the bottom of a canvas card. A few show; the last
// row opens the rest.
export function ConfigFileRows({ files, onOpen, disabled }: { files: ConfigFile[]; onOpen: (at: number) => void; disabled?: boolean }) {
  const shown = files.length > 4 ? files.slice(0, 3) : files
  const row = "nodrag text-muted-foreground enabled:hover:bg-muted/60 enabled:hover:text-foreground flex w-full items-center gap-2 px-3 py-2 text-left font-mono text-xs transition-colors"
  return (
    <>
      {shown.map((f, i) => (
        <button key={i} type="button" disabled={disabled} title={`${f.path}. Open the config file`} className={row}
          onClick={(e) => { e.stopPropagation(); onOpen(i) }}>
          <FileText className="size-3.5 shrink-0" />
          <span className="truncate">{f.path}</span>
        </button>
      ))}
      {shown.length < files.length && (
        <button type="button" disabled={disabled} className={row} onClick={(e) => { e.stopPropagation(); onOpen(shown.length) }}>
          <FileText className="size-3.5 shrink-0 opacity-0" />
          <span className="font-sans">{files.length - shown.length} more config files</span>
        </button>
      )}
    </>
  )
}
