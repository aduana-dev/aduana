import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Box, Braces, Check, ChevronDown, CircleAlert, KeyRound, Link2, MoreVertical, Settings2, Undo2, X } from "lucide-react"
import { useEffect, useState } from "react"
import { toast } from "sonner"

import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { Input } from "@/components/ui/input"
import { api, type Connection, type DeployRequest, type Me } from "@/lib/api"
import { cn } from "@/lib/utils"

export type ChangeItem = { key: string; kind: "variable" | "secret" | "setting"; op: "add" | "change" | "remove"; name: string; from: string; to: string }
export type AppChanges = { appId: string; name: string; new: boolean; items: ChangeItem[] }
export type Changes = { apps: AppChanges[]; connections: Connection[] }
type Requests = { requests: DeployRequest[]; requested: boolean; requireApproval: boolean; allowSelfApproval: boolean }

// useChanges follows the app list: whenever apps refresh, so does the list of changes.
export function useChanges(base: string | undefined, appsUpdatedAt: number) {
  return useQuery({
    queryKey: ["changes", base, appsUpdatedAt],
    enabled: !!base,
    queryFn: () => api.get<Changes>(`${base}/changes`),
    placeholderData: (prev) => prev,
  })
}

// countChanges counts what the bar reports: each item, each new app, and each connection.
export function countChanges(c: Changes | undefined): { total: number; byApp: Record<string, number> } {
  const byApp: Record<string, number> = {}
  let total = c?.connections.length ?? 0
  for (const a of c?.apps ?? []) {
    const n = Math.max(a.items.length, 1)
    byApp[a.appId] = n
    total += n
  }
  return { total, byApp }
}

function plural(n: number, word: string) {
  return `${n} ${word}${n === 1 ? "" : "s"}`
}

// useDeploy stays pending until onDone's refresh finishes, so the button can't be pressed
// again before the bar knows the changes wait for approval.
function useDeploy(base: string, onDone: () => unknown) {
  return useMutation({
    mutationFn: (message: string) => api.post<{ status: string }>(`${base}/deploy`, message ? { message } : {}),
    onSuccess: (r) => { toast.success(r.status === "requested" ? "Sent for approval" : "Deploying"); return onDone() },
    onError: (e) => toast.error(e.message),
  })
}

// ChangesBar floats over the canvas while there are changes that aren't live.
export function ChangesBar({ base, changes, canDeploy, canWrite, requireApproval, requested, onDetails, onChanged }: {
  base: string
  changes: Changes | undefined
  canDeploy: boolean
  canWrite: boolean
  requireApproval: boolean
  requested: boolean // These exact changes already wait for approval
  onDetails: () => void
  onChanged: () => unknown
}) {
  const { total } = countChanges(changes)
  const deploy = useDeploy(base, onChanged)
  const discardAll = useMutation({
    mutationFn: async () => {
      for (const a of changes?.apps ?? []) if (!a.new) await api.post(`${base}/apps/${a.appId}/discard`)
      for (const c of changes?.connections ?? []) if (c.state === "added") await api.delete(`${base}/connections/${c.id}`)
    },
    onSuccess: () => { toast.success("Discarded"); onChanged() },
    onError: (e) => { toast.error(e.message); onChanged() },
  })

  // Shift+Enter deploys from anywhere on the canvas, except while typing.
  useEffect(() => {
    if (!canDeploy || total === 0 || requested) return
    function onKey(e: KeyboardEvent) {
      const t = e.target as HTMLElement
      if (e.key !== "Enter" || !e.shiftKey || t.closest("input, textarea, select, [contenteditable], [role=dialog]")) return
      e.preventDefault()
      if (!deploy.isPending) deploy.mutate("")
    }
    window.addEventListener("keydown", onKey)
    return () => window.removeEventListener("keydown", onKey)
  }, [canDeploy, total, requested, deploy])

  if (total === 0) return null
  const hasNew = changes?.apps.some((a) => a.new)
  return (
    <div role="region" aria-label="Changes to apply"
      className="bg-card/95 animate-in fade-in slide-in-from-top-2 absolute top-3 left-1/2 z-10 flex -translate-x-1/2 items-center gap-2 rounded-xl border border-violet-500/40 py-1.5 pr-1.5 pl-4 shadow-lg backdrop-blur">
      <span className="text-sm font-medium whitespace-nowrap text-violet-600 dark:text-violet-400">Apply {plural(total, "change")}</span>
      <Button variant="outline" size="sm" onClick={onDetails}>Details</Button>
      {canDeploy && (
        requested ? (
          <Button size="sm" className="bg-violet-600 text-white hover:bg-violet-700" disabled>Waiting for approval</Button>
        ) : (
          <Button size="sm" className="bg-violet-600 text-white hover:bg-violet-700" disabled={deploy.isPending} onClick={() => deploy.mutate("")}>
            {requireApproval ? "Request deploy" : "Deploy"} <kbd className="ml-1 text-[10px] opacity-75">⇧+Enter</kbd>
          </Button>
        )
      )}
      {canWrite && (
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button variant="ghost" size="icon" className="size-8" aria-label="More change actions"><MoreVertical /></Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            <DropdownMenuItem variant="destructive" disabled={discardAll.isPending} onSelect={() => discardAll.mutate()}>
              <Undo2 /> Discard all changes
            </DropdownMenuItem>
            {hasNew && <p className="text-muted-foreground max-w-56 px-2 py-1 text-xs">New apps stay. Delete them to remove them.</p>}
          </DropdownMenuContent>
        </DropdownMenu>
      )}
    </div>
  )
}

function ItemIcon({ kind }: { kind: ChangeItem["kind"] }) {
  if (kind === "secret") return <KeyRound className="size-3.5" />
  if (kind === "setting") return <Settings2 className="size-3.5" />
  return <Braces className="size-3.5" />
}

const opStyle = {
  add: { sign: "+", text: "text-emerald-600 dark:text-emerald-400", to: "bg-emerald-500/10" },
  change: { sign: "~", text: "text-amber-600 dark:text-amber-400", to: "bg-amber-500/10" },
  remove: { sign: "−", text: "text-red-600 dark:text-red-400", to: "" },
}

function Value({ text, kind, className }: { text: string; kind: ChangeItem["kind"]; className?: string }) {
  const masked = kind === "secret" && (text === "secret" || text === "new value")
  return (
    <div className={cn("bg-muted/50 min-h-8 truncate rounded px-2 py-1.5 font-mono text-xs", className)} title={masked ? undefined : text}>
      {masked ? <span className="text-muted-foreground tracking-widest">{text === "new value" ? "******* (new)" : "*******"}</span> : text}
    </div>
  )
}

function AppSection({ base, app, canWrite, onChanged }: { base: string; app: AppChanges; canWrite: boolean; onChanged: () => void }) {
  const [open, setOpen] = useState(true)
  const discard = useMutation({
    mutationFn: (keys: string[]) => api.post(`${base}/apps/${app.appId}/discard`, keys.length ? { keys } : {}),
    onSuccess: onChanged,
    onError: (e) => toast.error(e.message),
  })
  const counts = (["variable", "secret", "setting"] as const)
    .map((k) => [k, app.items.filter((i) => i.kind === k).length] as const)
    .filter(([, n]) => n > 0)
    .map(([k, n]) => plural(n, k === "setting" ? "Setting" : k === "secret" ? "Secret" : "Variable"))
  return (
    <section className="rounded-lg border">
      <header className="flex items-center gap-2 px-3 py-2.5">
        <Button variant="ghost" size="icon" className="size-7" aria-label={open ? `Collapse ${app.name}` : `Expand ${app.name}`} onClick={() => setOpen(!open)}>
          <ChevronDown className={cn("transition-transform", !open && "-rotate-90")} />
        </Button>
        <Box className="text-muted-foreground size-4" />
        <span className="min-w-0 truncate text-sm">
          <span className="font-medium text-violet-600 dark:text-violet-400">{app.name}</span>
          <span className="text-muted-foreground"> will be {app.new ? "created" : "updated"}</span>
        </span>
        <span className="text-muted-foreground ml-auto text-xs whitespace-nowrap">{counts.join(", ")}</span>
        {canWrite && !app.new && (
          <Button variant="outline" size="sm" disabled={discard.isPending} onClick={() => discard.mutate([])}>Discard</Button>
        )}
      </header>
      {open && app.items.length > 0 && (
        <div className="border-t px-3 pb-2">
          <div className="text-muted-foreground grid grid-cols-[minmax(0,1.1fr)_minmax(0,1fr)_minmax(0,1fr)_1.75rem] gap-2 py-2 text-xs">
            <span>Change</span><span>Current value</span><span>New value</span><span />
          </div>
          {app.items.map((it) => {
            const st = opStyle[it.op]
            return (
              <div key={it.key} className="grid grid-cols-[minmax(0,1.1fr)_minmax(0,1fr)_minmax(0,1fr)_1.75rem] items-center gap-2 py-1">
                <span className={cn("flex min-w-0 items-center gap-1.5 text-xs", st.text)}>
                  <span aria-hidden className="w-2 font-mono">{st.sign}</span>
                  <ItemIcon kind={it.kind} />
                  <span className="text-foreground truncate font-mono" title={it.name}>{it.name}</span>
                  <span className="text-muted-foreground hidden capitalize sm:inline">{it.kind}</span>
                </span>
                <Value text={it.from} kind={it.kind} className={it.op === "remove" ? "line-through decoration-red-500/60" : undefined} />
                {it.op === "remove" ? <div className="text-muted-foreground px-2 text-xs italic">removed</div> : <Value text={it.to} kind={it.kind} className={st.to} />}
                {canWrite && !app.new ? (
                  <Button variant="ghost" size="icon" className="size-7" aria-label={`Discard change to ${it.name}`} disabled={discard.isPending} onClick={() => discard.mutate([it.key])}>
                    <X />
                  </Button>
                ) : <span />}
              </div>
            )
          })}
        </div>
      )}
    </section>
  )
}

// ChangesDialog lists every change that isn't live, by app, for one deploy.
export function ChangesDialog({ open, onOpenChange, base, changes, me, canDeploy, canWrite, canApprove, requests, onChanged }: {
  open: boolean
  onOpenChange: (v: boolean) => void
  base: string
  changes: Changes | undefined
  me: Me
  canDeploy: boolean
  canWrite: boolean
  canApprove: boolean
  requests?: Requests
  onChanged: () => void
}) {
  const queryClient = useQueryClient()
  const [message, setMessage] = useState("")
  const { total } = countChanges(changes)
  const refresh = () => {
    onChanged()
    return queryClient.invalidateQueries({ queryKey: ["requests", base] })
  }
  const deploy = useDeploy(base, () => { setMessage(""); onOpenChange(false); void refresh() })
  const decide = useMutation({
    mutationFn: ({ id, verb }: { id: string; verb: "approve" | "reject" }) => api.post(`${base}/requests/${id}/${verb}`),
    onSuccess: refresh,
    onError: (e) => { toast.error(e.message); return refresh() },
  })
  const removeConnection = useMutation({
    mutationFn: (id: string) => api.delete(`${base}/connections/${id}`),
    onSuccess: onChanged,
    onError: (e) => toast.error(e.message),
  })
  const redeploy = [...new Set([...(changes?.apps ?? []).map((a) => a.name), ...(changes?.connections ?? []).map((c) => c.fromName)])]
  const initials = (me.user.displayName || me.user.email).slice(0, 2).toUpperCase()

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="flex max-h-[90svh] flex-col gap-0 p-0 sm:max-w-3xl">
        <DialogHeader className="border-b px-6 py-4">
          <DialogTitle>{total ? `${plural(total, "change")} to apply` : "No changes to apply"}</DialogTitle>
          <DialogDescription className="sr-only">Review changes, discard any of them, and deploy them together.</DialogDescription>
        </DialogHeader>
        {canDeploy && total > 0 && (
          <div className="flex items-center gap-3 border-b px-6 py-3">
            <span aria-hidden className="bg-muted flex size-8 shrink-0 items-center justify-center rounded-full text-xs font-medium">{initials}</span>
            <Input aria-label="Deploy message" placeholder="Deploy message (optional)" maxLength={500}
              className="border-0 bg-transparent px-0 shadow-none focus-visible:ring-0 dark:bg-transparent" value={message}
              onChange={(e) => setMessage(e.target.value)}
              onKeyDown={(e) => { if (e.key === "Enter" && e.shiftKey && !deploy.isPending && !requests?.requested) { e.preventDefault(); deploy.mutate(message) } }} />
          </div>
        )}
        <div className="grid min-h-40 flex-1 content-start gap-3 overflow-y-auto px-6 py-4">
          {deploy.error && <Alert variant="destructive"><AlertDescription>{deploy.error.message}</AlertDescription></Alert>}
          {total === 0 && <p className="text-muted-foreground text-sm">Everything is live.</p>}
          {changes?.apps.map((a) => <AppSection key={a.appId} base={base} app={a} canWrite={canWrite} onChanged={onChanged} />)}
          {!!changes?.connections.length && (
            <section className="rounded-lg border">
              <header className="flex items-center gap-2 px-3 py-2.5 text-sm">
                <Link2 className="text-muted-foreground size-4" /> <span className="font-medium">Connections</span>
              </header>
              <div className="border-t px-3 py-2">
                {changes.connections.map((c) => (
                  <div key={c.id} className="flex items-center gap-2 py-1 text-sm">
                    <span className={c.state === "added" ? opStyle.add.text : opStyle.remove.text}>{c.state === "added" ? "+" : "−"}</span>
                    <span className="min-w-0 flex-1 truncate">{c.fromName} {c.state === "added" ? "can call" : "can no longer call"} {c.toName}</span>
                    {canWrite && c.state === "added" && (
                      <Button variant="ghost" size="icon" className="size-7" aria-label={`Discard connection from ${c.fromName} to ${c.toName}`}
                        disabled={removeConnection.isPending} onClick={() => removeConnection.mutate(c.id)}><X /></Button>
                    )}
                  </div>
                ))}
              </div>
            </section>
          )}
          {!!requests?.requests.length && (
            <section className="grid gap-2">
              <h3 className="text-sm font-medium">Waiting for approval</h3>
              {requests.requests.map((r) => (
                <div key={r.id} className="grid gap-2 rounded-md border px-3 py-2 text-sm">
                  <div>{r.summary}</div>
                  <div className="text-muted-foreground text-xs">{r.requestedByEmail ? `Requested by ${r.requestedByEmail}` : "From a new commit"}</div>
                  {canApprove && (
                    <div className="flex gap-2">
                      <Button size="sm" disabled={decide.isPending || (r.requestedBy === me.user.id && !requests.allowSelfApproval)} onClick={() => decide.mutate({ id: r.id, verb: "approve" })}>Approve</Button>
                      <Button size="sm" variant="outline" disabled={decide.isPending} onClick={() => decide.mutate({ id: r.id, verb: "reject" })}>Reject</Button>
                    </div>
                  )}
                </div>
              ))}
            </section>
          )}
        </div>
        {total > 0 && (
          <footer className="bg-muted/50 flex flex-col gap-3 rounded-b-xl border-t px-6 py-3 sm:flex-row sm:items-center sm:justify-between">
            <span className="text-muted-foreground flex min-w-0 items-center gap-2 text-sm">
              <CircleAlert className="size-4 shrink-0" />
              <span className="truncate"><span className="text-foreground font-medium">{redeploy.join(", ")}</span> will redeploy</span>
            </span>
            {canDeploy && (
              <Button className="bg-violet-600 text-white hover:bg-violet-700" disabled={deploy.isPending || !!requests?.requested} onClick={() => deploy.mutate(message)}>
                <Check /> {requests?.requested ? "Waiting for approval" : requests?.requireApproval ? "Request deploy" : "Deploy changes"}
              </Button>
            )}
          </footer>
        )}
      </DialogContent>
    </Dialog>
  )
}
