import { useMutation, useQueries, useQuery, useQueryClient } from "@tanstack/react-query"
import { Box, Braces, Check, ChevronDown, CircleAlert, CircleCheck, CircleX, KeyRound, MoreVertical, Network, Settings2, TriangleAlert, Undo2, X } from "lucide-react"
import { Spinner } from "@/components/ui/spinner"
import { useEffect, useState, useSyncExternalStore } from "react"
import { toast } from "@yusufceng1z/ding-react"

import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger, DropdownMenuGroup } from "@/components/ui/dropdown-menu"
import { Input } from "@/components/ui/input"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { api, ApiError, type App, type DeployRequest, type Me } from "@/lib/api"
import { cn } from "@/lib/utils"

// A platform change comes from an admin, such as the default egress destinations. It can't be discarded.
export type ChangeItem = { key: string; kind: "variable" | "secret" | "setting" | "platform"; op: "add" | "change" | "remove"; name: string; from: string; to: string }
export type AppChanges = { appId: string; name: string; new: boolean; items: ChangeItem[] }
export type Changes = { apps: AppChanges[] }
type Requests = { requests: DeployRequest[]; requested: boolean; requireApproval: boolean; allowSelfApproval: boolean }

// useChanges follows the app list: whenever apps refresh, so does the list of changes.
export function useChanges(base: string | undefined, appsUpdatedAt: number) {
  return useQuery({
    queryKey: ["changes", base, appsUpdatedAt],
    enabled: !!base,
    // Older backends sent null for an app without visible differences.
    queryFn: () => api.get<Changes>(`${base}/changes`).then((c) => ({ apps: (c.apps ?? []).map((a) => ({ ...a, items: a.items ?? [] })) })),
    placeholderData: (prev) => prev,
  })
}

// countChanges counts what the bar reports: each item and each new app.
export function countChanges(c: Changes | undefined): { total: number; byApp: Record<string, number> } {
  const byApp: Record<string, number> = {}
  let total = 0
  for (const a of c?.apps ?? []) {
    const n = Math.max(a.items.length, 1)
    byApp[a.appId] = n
    total += n
  }
  return { total, byApp }
}

export type GateCheck = { state: "off" | "unchanged" | "passed" | "waiting" | "blocked"; message?: string; scan?: "queued" | "scanning" | "pending" | "matching" }

// Where the security gate stands on the images the pending changes would ship.
export type GateProgress = {
  scanning: { id: string; name: string }[] // Being scanned now: a deploy is refused until these finish
  passed: boolean // Every new image was scanned and may ship
}

// useGateProgress asks the server, so a reload or a teammate sees the same scan. Waiting
// without a scan means nobody deployed yet: Deploy has to stay, as it's what starts the scan.
export function useGateProgress(base: string | undefined, changes: Changes | undefined, apps: App[] | undefined): GateProgress {
  const checked = (changes?.apps ?? []).flatMap((c) => {
    const app = apps?.find((a) => a.id === c.appId)
    return app && (c.new || c.items.some((i) => i.key === "setting:image")) ? [app] : []
  })
  return useQueries({
    queries: checked.map((app) => ({
      queryKey: ["gate-check", `${base}/apps/${app.id}`, app.latestRevision],
      enabled: !!base,
      queryFn: () => api.get<GateCheck>(`${base}/apps/${app.id}/security/gate`),
      refetchInterval: (q: { state: { data?: GateCheck } }) => (q.state.data?.scan ? 4000 : false as const),
    })),
    combine: (results) => ({
      scanning: checked.filter((_, i) => results[i]?.data?.scan).map((a) => ({ id: a.id, name: a.name })),
      passed: results.some((r) => r.data?.state === "passed")
        && results.every((r) => r.data && r.data.state !== "waiting" && r.data.state !== "blocked"),
    }),
  })
}

// discardable tells whether an app has changes of its own, which Discard can undo. A new
// app is one change as a whole: discarding it removes the app, which never ran.
function discardable(a: AppChanges) {
  return a.new || a.items.some((i) => i.kind !== "platform")
}

function plural(n: number, word: string) {
  return `${n} ${word}${n === 1 ? "" : "s"}`
}

// Outcomes of Deploy and Discard show inside the floating bar, next to the button that caused
// them, rather than as toasts. The dialog writes here too, so its deploy reports in the bar once it closes.
type Status = { tone: "busy" | "ok" | "error"; text: string }
const statuses = new Map<string, Status & { id: number }>()
const listeners = new Set<() => void>()
let nextId = 0

function setStatus(base: string, s: Status | null) {
  if (s) {
    const id = ++nextId
    statuses.set(base, { ...s, id })
    if (s.tone !== "busy") {
      setTimeout(() => { if (statuses.get(base)?.id === id) setStatus(base, null) }, s.tone === "error" ? 6000 : 2500)
    }
  } else statuses.delete(base)
  listeners.forEach((l) => l())
}

function useStatus(base: string) {
  return useSyncExternalStore(
    (l) => { listeners.add(l); return () => { listeners.delete(l) } },
    () => statuses.get(base),
  )
}

// What a deploy applied: apps rolling out now, and new repo apps whose first build started.
// Those deploy themselves once the build succeeds.
type DeployResult = { status: string; deploying?: string[] | null; building?: string[] | null }

function names(list: string[]) {
  return list.length <= 2 ? list.join(" and ") : `${list.slice(0, 2).join(", ")} and ${list.length - 2} more`
}

function appliedText(r: DeployResult) {
  const deploying = r.deploying ?? [], building = r.building ?? []
  const parts: string[] = []
  if (deploying.length) parts.push(`${names(deploying)} rolling out`)
  if (building.length) parts.push(`building ${names(building)}`)
  if (!parts.length) return "Applied · apps rolling out" // Older backends don't say what
  return `Applied · ${parts.join(" · ")}`
}

// useDeploy stays pending until onDone's refresh finishes, so the button can't be pressed
// again before the bar knows the changes wait for approval. Success means the API accepted the
// changes, not that apps are live, so the wording says so; each app's card shows its own rollout.
// A deploy the security gate holds while an app's new image is scanned, or refuses because of
// what the scan found, isn't a failure of the deploy: the bar steps aside and the app's drawer
// shows the gate's verdict (GateNotice in app-inspector).
function useDeploy(base: string, onDone: () => unknown, onStart?: () => void, onGated?: (appId: string) => void) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: (message: string) => api.post<DeployResult>(`${base}/deploy`, message ? { message } : {}),
    onMutate: () => { onStart?.(); setStatus(base, { tone: "busy", text: "Applying…" }) },
    onSuccess: (r) => { setStatus(base, { tone: "ok", text: r.status === "requested" ? "Sent for approval" : appliedText(r) }); return onDone() },
    onError: (e) => {
      const gated = gateVerdict(e)
      if (gated) {
        setStatus(base, null)
        setGateNotice(gated.appId, gated.notice)
        void queryClient.invalidateQueries({ queryKey: ["gate-check"] }) // The deploy queued the scans
        onGated?.(gated.appId)
        return
      }
      setStatus(base, { tone: "error", text: e.message })
    },
  })
}

export type GateNoticeValue = { reason: "scanning" | "blocked"; message: string }

function gateVerdict(e: unknown): { appId: string; notice: GateNoticeValue } | null {
  if (!(e instanceof ApiError) || e.code !== "security_gate" || !e.appId) return null
  return { appId: e.appId, notice: { reason: e.reason === "scanning" ? "scanning" : "blocked", message: e.message } }
}

// What the gate said about each app's last deploy, so its drawer shows it.
const gateNotices = new Map<string, GateNoticeValue>()
const noticeListeners = new Set<() => void>()

function setGateNotice(appId: string, notice: GateNoticeValue | null) {
  if (notice) gateNotices.set(appId, notice)
  else if (!gateNotices.delete(appId)) return
  noticeListeners.forEach((l) => l())
}

export function clearGateNotice(appId: string) {
  setGateNotice(appId, null)
}

export function useGateNotice(appId: string) {
  return useSyncExternalStore(
    (l) => { noticeListeners.add(l); return () => { noticeListeners.delete(l) } },
    () => gateNotices.get(appId),
  )
}

// ChangesBar floats at the top of the canvas while there are changes that aren't live.
export function ChangesBar({ base, changes, gate, canDeploy, canWrite, requireApproval, requested, onDetails, onChanged, onAction, onGated, hidden, production }: {
  hidden?: boolean // While a dialog is open, so the bar doesn't float over it
  production?: boolean // Deploying here goes through the review first
  base: string
  changes: Changes | undefined
  gate: GateProgress
  canDeploy: boolean
  canWrite: boolean
  requireApproval: boolean
  requested: boolean // These exact changes already wait for approval
  onDetails: () => void
  onChanged: () => unknown
  onAction?: () => void // Apply or Discard was pressed: clear the way so the canvas shows each app's progress
  onGated?: (appId: string) => void // The security gate held or refused this app's image: open its drawer
}) {
  const { total } = countChanges(changes)
  const deploy = useDeploy(base, onChanged, onAction, onGated)
  const status = useStatus(base)
  const scanning = !requested && gate.scanning.length > 0
  const discardAll = useMutation({
    mutationFn: async () => {
      for (const a of changes?.apps ?? []) if (discardable(a)) await api.post(`${base}/apps/${a.appId}/discard`)
    },
    onMutate: () => { onAction?.(); setStatus(base, { tone: "busy", text: "Discarding…" }) },
    onSuccess: () => { setStatus(base, { tone: "ok", text: "Discarded" }); onChanged() },
    onError: (e) => { setStatus(base, { tone: "error", text: e.message }); onChanged() },
  })

  // Shift+Enter deploys from anywhere on the canvas, except while typing.
  useEffect(() => {
    if (!canDeploy || total === 0 || requested || scanning) return
    function onKey(e: KeyboardEvent) {
      const t = e.target as HTMLElement
      if (e.key !== "Enter" || !e.shiftKey || t.closest("input, textarea, select, [contenteditable], [role=dialog]")) return
      e.preventDefault()
      if (production) onDetails()
      else if (!deploy.isPending) deploy.mutate("")
    }
    window.addEventListener("keydown", onKey)
    return () => window.removeEventListener("keydown", onKey)
  }, [canDeploy, total, requested, scanning, deploy, production, onDetails])

  // The bar outlives the last change for a moment, so the outcome shows where the action happened.
  const visible = !((total === 0 && !status) || hidden)
  if (!visible) return null
  const hasNew = changes?.apps.some((a) => a.new)
  // Positioned inside the canvas, at its top center.
  return (
    <div role="region" aria-label="Changes to apply"
      className={cn(
        "bg-card/95 animate-in fade-in slide-in-from-top-2 absolute top-3 left-1/2 z-20 flex max-w-[calc(100%-2rem)] -translate-x-1/2 items-center gap-2 rounded-xl border py-1.5 pr-1.5 pl-4 shadow-lg backdrop-blur transition-colors",
        status?.tone === "ok" ? "border-success/40" : status?.tone === "error" ? "border-destructive/40" : "border-primary/40",
        total === 0 && "py-2.5 pr-4",
      )}>
      <span role="status" aria-live="polite" className="contents">
        {status ? <StatusLabel status={status} /> : scanning ? (
          <span className="flex min-w-0 items-center gap-1.5 text-sm font-medium text-primary">
            <Spinner className="shrink-0" aria-hidden="true" />
            <span className="truncate">Scanning {names(gate.scanning.map((a) => a.name))} · not deployed yet</span>
          </span>
        ) : (
          <span className="text-sm font-medium whitespace-nowrap text-primary">{gate.passed && !requested ? "Scan passed · apply" : "Apply"} {plural(total, "change")}</span>
        )}
      </span>
      {total > 0 && <>
      <Button variant="outline" size="sm" onClick={onDetails}>Details</Button>
      {canDeploy && !scanning && (
        requested ? (
          <Button size="sm" disabled>Waiting for approval</Button>
        ) : (
          <Button size="sm" className={production ? "bg-destructive text-destructive-foreground hover:bg-destructive/80" : undefined}
            disabled={deploy.isPending} onClick={() => (production ? onDetails() : deploy.mutate(""))}>
            {production ? "Review production deploy" : requireApproval ? "Request deploy" : "Deploy"} <kbd className="ml-1 text-[10px] opacity-75">⇧+Enter</kbd>
          </Button>
        )
      )}
      {canWrite && (
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button variant="ghost" size="icon" className="size-8" aria-label="More change actions"><MoreVertical /></Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            <DropdownMenuGroup>
              <DropdownMenuItem variant="destructive" disabled={discardAll.isPending} onSelect={() => discardAll.mutate()}>
                <Undo2 /> Discard all changes
              </DropdownMenuItem>
              {hasNew && <p className="text-muted-foreground max-w-56 px-2 py-1 text-xs">New apps stay. Delete them to remove them.</p>}
            </DropdownMenuGroup>
          </DropdownMenuContent>
        </DropdownMenu>
      )}
      </>}
    </div>
  )
}

function StatusLabel({ status }: { status: Status }) {
  const Icon = status.tone === "ok" ? CircleCheck : CircleX
  return (
    <span title={status.text} className={cn(
      "flex min-w-0 items-center gap-1.5 text-sm font-medium animate-in fade-in",
      status.tone === "busy" && "text-primary",
      status.tone === "ok" && "text-success",
      status.tone === "error" && "text-destructive",
    )}>
      {status.tone === "busy" ? <Spinner className="shrink-0" aria-hidden="true" /> : <Icon className="size-4 shrink-0" />}
      <span className="max-w-72 truncate">{status.text}</span>
    </span>
  )
}

export function ItemIcon({ kind }: { kind: ChangeItem["kind"] }) {
  if (kind === "secret") return <KeyRound className="size-3.5" />
  if (kind === "setting") return <Settings2 className="size-3.5" />
  if (kind === "platform") return <Network className="size-3.5" />
  return <Braces className="size-3.5" />
}

export const opStyle = {
  add: { sign: "+", text: "text-success", to: "bg-success/10" },
  change: { sign: "~", text: "text-warning", to: "bg-warning/10" },
  remove: { sign: "−", text: "text-destructive", to: "" },
}

export function Value({ text, kind, className }: { text: string; kind: ChangeItem["kind"]; className?: string }) {
  const masked = kind === "secret" && (text === "secret" || text === "new value")
  const box = (
    <div className={cn("bg-muted/50 min-h-8 truncate rounded px-2 py-1.5 font-mono text-xs", className)}>
      {masked ? <span className="text-muted-foreground tracking-widest">{text === "new value" ? "******* (new)" : "*******"}</span> : text}
    </div>
  )
  if (masked || !text) return box
  return (
    <Tooltip>
      <TooltipTrigger asChild>{box}</TooltipTrigger>
      <TooltipContent side="bottom" className="max-h-80 max-w-[min(36rem,90vw)] overflow-auto font-mono break-all whitespace-pre-wrap select-text">
        {text}
      </TooltipContent>
    </Tooltip>
  )
}

function AppSection({ base, app, canWrite, onChanged }: { base: string; app: AppChanges; canWrite: boolean; onChanged: () => void }) {
  const [open, setOpen] = useState(true)
  const discard = useMutation({
    mutationFn: (keys: string[]) => api.post(`${base}/apps/${app.appId}/discard`, keys.length ? { keys } : {}),
    onSuccess: onChanged,
    onError: (e) => toast.error(e.message),
  })
  const counts = (["variable", "secret", "setting", "platform"] as const)
    .map((k) => [k, app.items.filter((i) => i.kind === k).length] as const)
    .filter(([, n]) => n > 0)
    .map(([k, n]) => plural(n, k === "platform" ? "Platform setting" : k === "setting" ? "Setting" : k === "secret" ? "Secret" : "Variable"))
  return (
    <section className="rounded-lg border">
      <header className="flex items-center gap-2 px-3 py-2.5">
        <Button variant="ghost" size="icon" className="size-7" aria-label={open ? `Collapse ${app.name}` : `Expand ${app.name}`} onClick={() => setOpen(!open)}>
          <ChevronDown className={cn("transition-transform", !open && "-rotate-90")} />
        </Button>
        <Box className="text-muted-foreground size-4" />
        <span className="min-w-0 truncate text-sm">
          <span className="font-medium text-primary">{app.name}</span>
          <span className="text-muted-foreground"> will be {app.new ? "created" : "updated"}</span>
        </span>
        <span className="text-muted-foreground ml-auto text-xs whitespace-nowrap">{counts.join(", ")}</span>
        {canWrite && discardable(app) && (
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
                <Value text={it.from} kind={it.kind} className={it.op === "remove" ? "line-through decoration-destructive/60" : undefined} />
                {it.op === "remove" ? <div className="text-muted-foreground px-2 text-xs italic">removed</div> : <Value text={it.to} kind={it.kind} className={st.to} />}
                {canWrite && !app.new && it.kind !== "platform" ? (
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
export function ChangesDialog({ open, onOpenChange, base, changes, gate, me, canDeploy, canWrite, canApprove, requests, onChanged, onAction, onGated, production }: {
  open: boolean
  production?: boolean // The environment is prod: say so before anything deploys
  onOpenChange: (v: boolean) => void
  base: string
  changes: Changes | undefined
  gate: GateProgress
  me: Me
  canDeploy: boolean
  canWrite: boolean
  canApprove: boolean
  requests?: Requests
  onChanged: () => void
  onAction?: () => void // Deploy was pressed
  onGated?: (appId: string) => void // The security gate held or refused this app's image
}) {
  const queryClient = useQueryClient()
  const [message, setMessage] = useState("")
  const { total } = countChanges(changes)
  const scanning = !requests?.requested && gate.scanning.length > 0
  const refresh = () => {
    onChanged()
    return queryClient.invalidateQueries({ queryKey: ["requests", base] })
  }
  const deploy = useDeploy(base, () => { setMessage(""); onOpenChange(false); void refresh() }, onAction,
    (appId) => { onOpenChange(false); onGated?.(appId) })
  const decide = useMutation({
    mutationFn: ({ id, verb }: { id: string; verb: "approve" | "reject" }) => api.post(`${base}/requests/${id}/${verb}`),
    onSuccess: refresh,
    onError: (e) => { toast.error(e.message); return refresh() },
  })
  const redeploy = [...new Set((changes?.apps ?? []).map((a) => a.name))]
  const initials = (me.user.displayName || me.user.email).slice(0, 2).toUpperCase()

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="flex max-h-[90svh] flex-col gap-0 p-0 sm:max-w-3xl">
        <DialogHeader className="border-b px-6 py-4">
          <DialogTitle>{total ? `${plural(total, "change")} to apply` : "No changes to apply"}</DialogTitle>
          <DialogDescription className="sr-only">Review changes, discard any of them, and deploy them together.</DialogDescription>
        </DialogHeader>
        {production && total > 0 && (
          <div role="note" className="flex items-center gap-2 border-b border-destructive/30 bg-destructive/10 px-6 py-2 text-sm text-destructive">
            <TriangleAlert className="size-4 shrink-0" />
            <span><span className="font-semibold">These changes deploy to production.</span> Check they were meant for prod and not another environment.</span>
          </div>
        )}
        {canDeploy && total > 0 && (
          <div className="flex items-center gap-3 border-b px-6 py-3">
            <span aria-hidden className="bg-muted flex size-8 shrink-0 items-center justify-center rounded-full text-xs font-medium">{initials}</span>
            <Input aria-label="Deploy message" placeholder="Deploy message (optional)" maxLength={500}
              className="border-0 bg-transparent px-0 shadow-none focus-visible:ring-0 dark:bg-transparent" value={message}
              onChange={(e) => setMessage(e.target.value)}
              onKeyDown={(e) => { if (e.key === "Enter" && e.shiftKey && !deploy.isPending && !requests?.requested && !scanning) { e.preventDefault(); deploy.mutate(message) } }} />
          </div>
        )}
        <div className="grid min-h-40 flex-1 content-start gap-3 overflow-y-auto px-6 py-4">
          {deploy.error && !gateVerdict(deploy.error) && <Alert variant="destructive"><AlertDescription>{deploy.error.message}</AlertDescription></Alert>}
          {total === 0 && <p className="text-muted-foreground text-sm">Everything is live.</p>}
          {changes?.apps.map((a) => <AppSection key={a.appId} base={base} app={a} canWrite={canWrite} onChanged={onChanged} />)}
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
              {scanning
                ? <span>Scanning <span className="text-foreground font-medium">{names(gate.scanning.map((a) => a.name))}</span>. You can deploy once the scan passes, usually within a few minutes.</span>
                : <span className="truncate"><span className="text-foreground font-medium">{redeploy.join(", ")}</span> will redeploy</span>}
            </span>
            {canDeploy && (
              <Button className={production ? "bg-destructive text-destructive-foreground hover:bg-destructive/80" : undefined}
                disabled={deploy.isPending || !!requests?.requested || scanning} onClick={() => deploy.mutate(message)}>
                <Check /> {requests?.requested ? "Waiting for approval" : scanning ? "Waiting for the scan" : requests?.requireApproval
                  ? (production ? "Request production deploy" : "Request deploy")
                  : (production ? "Deploy to production" : "Deploy changes")}
              </Button>
            )}
          </footer>
        )}
      </DialogContent>
    </Dialog>
  )
}
