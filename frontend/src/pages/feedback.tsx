import { keepPreviousData, useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { toast } from "@yusufceng1z/ding-react"
import { EllipsisVertical, Plus, Search, ThumbsUp } from "lucide-react"
import { useState, type DragEvent, type FormEvent } from "react"
import { useSearchParams } from "react-router-dom"

import { RadioCards } from "@/components/deploy-strategy-settings"
import { ConfirmDialog } from "@/components/name-dialog"
import { EmptyState, ErrorNotice, Page } from "@/components/page"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuGroup, DropdownMenuItem, DropdownMenuLabel, DropdownMenuSeparator, DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Skeleton } from "@/components/ui/skeleton"
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { Textarea } from "@/components/ui/textarea"
import { useDebounced } from "@/hooks/use-debounced"
import { api, type Feedback, type FeedbackKind, type FeedbackStatus, type Me } from "@/lib/api"
import { can } from "@/lib/auth"
import { cn, timeAgo } from "@/lib/utils"

type FeedbackList = { feedback: Feedback[]; counts: Record<FeedbackStatus, number> }

const board: { status: FeedbackStatus; label: string; empty: string }[] = [
  { status: "open", label: "Open", empty: "Nothing is waiting for a decision." },
  { status: "planned", label: "Planned", empty: "Nothing is planned yet." },
  { status: "done", label: "Done", empty: "Nothing is done yet." },
]
const statusLabel: Record<FeedbackStatus, string> = { open: "Open", planned: "Planned", done: "Done", declined: "Declined" }
const takesVotes = (f: Feedback) => f.status === "open" || f.status === "planned"

const fetchFeedback = (search: string) => api.get<FeedbackList>(`/feedback?${new URLSearchParams({ search })}`)

// useFeedbackActions votes and moves items. Both show at once and go back if they fail.
function useFeedbackActions() {
  const queryClient = useQueryClient()
  async function change(id: number, to: (f: Feedback) => Feedback) {
    await queryClient.cancelQueries({ queryKey: ["feedback"] })
    const before = [
      ...queryClient.getQueriesData({ queryKey: ["feedback", "list"] }),
      ...queryClient.getQueriesData({ queryKey: ["feedback", "item", id] }),
    ]
    queryClient.setQueriesData<FeedbackList>({ queryKey: ["feedback", "list"] }, (l) => {
      const old = l?.feedback.find((f) => f.id === id)
      if (!l || !old) return l
      const now = to(old)
      const counts = { ...l.counts }
      counts[old.status]--
      counts[now.status]++
      return { feedback: l.feedback.map((f) => (f.id === id ? now : f)), counts }
    })
    queryClient.setQueriesData<Feedback>({ queryKey: ["feedback", "item", id] }, (f) => f && to(f))
    return { before }
  }
  const undo = (error: Error, _: unknown, context?: { before: [readonly unknown[], unknown][] }) => {
    for (const [key, data] of context?.before ?? []) queryClient.setQueryData(key, data)
    toast.error(error.message)
  }
  const refresh = () => queryClient.invalidateQueries({ queryKey: ["feedback"] })
  const vote = useMutation({
    mutationFn: (f: Feedback) => (f.voted ? api.delete(`/feedback/${f.id}/vote`) : api.put(`/feedback/${f.id}/vote`, {})),
    onMutate: ({ id, voted }: Feedback) => change(id, (f) => ({ ...f, voted: !voted, votes: f.votes + (voted ? -1 : 1) })),
    onError: undo,
    onSettled: refresh,
  })
  const move = useMutation({
    mutationFn: ({ id, status, reason = "" }: { id: number; status: FeedbackStatus; reason?: string }) => api.put(`/feedback/${id}/status`, { status, reason }),
    onMutate: ({ id, status, reason = "" }) => change(id, (f) => ({ ...f, status, reason, statusChangedAt: new Date().toISOString() })),
    onError: undo,
    onSettled: refresh,
  })
  return { vote, move }
}
type Actions = ReturnType<typeof useFeedbackActions>

function VoteButton({ item, vote }: { item: Feedback; vote: Actions["vote"] }) {
  const open = takesVotes(item)
  return (
    <Button type="button" size="sm" variant={item.voted ? "secondary" : "outline"} className="shrink-0 tabular-nums" aria-pressed={item.voted} disabled={!open || vote.isPending}
      aria-label={`${item.voted ? "Take back your +1 from" : "Add a +1 to"} ${item.title} (${item.votes})`}
      title={!open ? `${statusLabel[item.status]} feedback takes no more votes` : item.voted ? "Take back your +1" : "I want this too"}
      onClick={() => vote.mutate(item)}>
      <ThumbsUp className={cn(item.voted && "fill-primary/25 text-primary")} /> {item.votes}
    </Button>
  )
}

function KindBadge({ kind }: { kind: FeedbackKind }) {
  return <Badge variant={kind === "problem" ? "destructive" : "secondary"}>{kind === "problem" ? "Problem" : "Idea"}</Badge>
}

// Byline says who sent it, and through what when an agent did it for them.
function Byline({ item }: { item: Feedback }) {
  return <>{item.author || "Someone who left"}{item.via && ` via ${item.via}`} · {timeAgo(item.createdAt)}</>
}

// MoveMenu does what dragging does, for keyboards and touch screens, and declines or deletes.
function MoveMenu({ item, onMove, onDecline, onDelete }: { item: Feedback; onMove: (status: FeedbackStatus) => void; onDecline: () => void; onDelete: () => void }) {
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button variant="ghost" size="icon-sm" className="-mt-1 -mr-1 shrink-0" aria-label={`Move or delete ${item.title}`}><EllipsisVertical /></Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end">
        <DropdownMenuGroup>
          <DropdownMenuLabel>Move to</DropdownMenuLabel>
          {board.filter((c) => c.status !== item.status).map((c) => (
            <DropdownMenuItem key={c.status} onSelect={() => onMove(c.status)}>{c.label}</DropdownMenuItem>
          ))}
        </DropdownMenuGroup>
        <DropdownMenuSeparator />
        <DropdownMenuGroup>
          {item.status !== "declined" && <DropdownMenuItem onSelect={onDecline}>Decline…</DropdownMenuItem>}
          <DropdownMenuItem variant="destructive" onSelect={onDelete}>Delete…</DropdownMenuItem>
        </DropdownMenuGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

function FeedbackCard({ item, manage, dragging, actions, onOpen, onDecline, onDelete, onDrag }: {
  item: Feedback; manage: boolean; dragging: boolean; actions: Actions
  onOpen: () => void; onDecline: () => void; onDelete: () => void; onDrag: (item: Feedback | null) => void
}) {
  return (
    <li draggable={manage}
      onDragStart={(e) => { e.dataTransfer.effectAllowed = "move"; e.dataTransfer.setData("text/plain", `#${item.id} ${item.title}`); onDrag(item) }}
      onDragEnd={() => onDrag(null)}
      className={cn("bg-card grid gap-2 rounded-lg border p-3 text-sm", manage && "cursor-grab active:cursor-grabbing", dragging && "opacity-50")}>
      <div className="flex items-start justify-between gap-2">
        <button type="button" onClick={onOpen} className="focus-visible:ring-ring min-w-0 rounded-sm text-left font-medium break-words hover:underline focus-visible:ring-2 focus-visible:outline-none">
          {item.title}
        </button>
        {manage && <MoveMenu item={item} onMove={(status) => actions.move.mutate({ id: item.id, status })} onDecline={onDecline} onDelete={onDelete} />}
      </div>
      {item.details && <p className="text-muted-foreground line-clamp-2 text-xs break-words">{item.details}</p>}
      {item.reason && <p className="text-xs break-words"><span className="font-medium">Declined:</span> {item.reason}</p>}
      <div className="flex items-end justify-between gap-2">
        <div className="text-muted-foreground grid min-w-0 gap-1.5 text-xs">
          <KindBadge kind={item.kind} />
          <span className="break-words"><Byline item={item} /></span>
        </div>
        <VoteButton item={item} vote={actions.vote} />
      </div>
    </li>
  )
}

// SendDialog sends new feedback. While you type a title it shows what's already there, so
// the same wish gathers votes in one place.
function SendDialog({ open, onOpenChange, actions, onShow }: { open: boolean; onOpenChange: (open: boolean) => void; actions: Actions; onShow: (id: number) => void }) {
  const queryClient = useQueryClient()
  const empty = { kind: "idea" as FeedbackKind, title: "", details: "" }
  const [form, setForm] = useState(empty)
  const search = useDebounced(form.title.trim())
  const similar = useQuery({
    queryKey: ["feedback", "list", search],
    queryFn: () => fetchFeedback(search),
    enabled: open && search.length > 3,
  })
  const matches = search.length > 3 ? (similar.data?.feedback ?? []).slice(0, 3) : []
  const close = (v: boolean) => { onOpenChange(v); send.reset() }
  const send = useMutation({
    mutationFn: () => api.post<Feedback>("/feedback", form),
    onSuccess: () => {
      onOpenChange(false)
      setForm(empty)
      toast.success("Thanks. Your feedback is on the board.")
      return queryClient.invalidateQueries({ queryKey: ["feedback"] })
    },
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    send.mutate()
  }
  return (
    <Dialog open={open} onOpenChange={close}>
      <DialogContent className="max-h-[90dvh] overflow-y-auto sm:max-w-lg">
        <form onSubmit={submit} className="grid min-w-0 gap-4">
          <DialogHeader>
            <DialogTitle>Send feedback</DialogTitle>
            <DialogDescription>Everyone who uses aduana can read this. Leave out passwords and customer data.</DialogDescription>
          </DialogHeader>
          {send.error && <Alert variant="destructive"><AlertDescription>{send.error.message}</AlertDescription></Alert>}
          <RadioCards label="Kind of feedback" value={form.kind} onChange={(kind) => setForm({ ...form, kind })} options={[
            { value: "idea", title: "Idea", description: "Something you'd like aduana to do." },
            { value: "problem", title: "Problem", description: "Something in aduana that doesn't work." },
          ]} />
          <div className="grid gap-2">
            <Label htmlFor="feedback-title">Title</Label>
            <Input id="feedback-title" required maxLength={120} placeholder={form.kind === "idea" ? "Run a job on a schedule" : "Deploying fails with an error"}
              value={form.title} onChange={(e) => setForm({ ...form, title: e.target.value })} />
          </div>
          {matches.length > 0 && (
            <section aria-label="Similar feedback" className="bg-muted/50 grid gap-2 rounded-md p-3 text-sm">
              <p className="text-muted-foreground text-xs">Already on the list? Add your +1 instead.</p>
              <ul className="grid gap-2">
                {matches.map((f) => (
                  <li key={f.id} className="flex items-center justify-between gap-2">
                    <button type="button" className="min-w-0 text-left break-words hover:underline" onClick={() => { close(false); onShow(f.id) }}>
                      {f.title} <span className="text-muted-foreground text-xs">{statusLabel[f.status]}</span>
                    </button>
                    <VoteButton item={f} vote={actions.vote} />
                  </li>
                ))}
              </ul>
            </section>
          )}
          <div className="grid gap-2">
            <Label htmlFor="feedback-details">Details <span className="text-muted-foreground font-normal">(optional)</span></Label>
            <Textarea id="feedback-details" rows={5} maxLength={4000}
              placeholder={form.kind === "idea" ? "What do you need it for?" : "What did you do, and what happened? Paste the error if there is one."}
              value={form.details} onChange={(e) => setForm({ ...form, details: e.target.value })} />
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => close(false)}>Cancel</Button>
            <Button type="submit" disabled={send.isPending || !form.title.trim()}>Send feedback</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function DeclineDialog({ item, move, onClose }: { item: Feedback; move: Actions["move"]; onClose: () => void }) {
  const [reason, setReason] = useState("")
  function submit(e: FormEvent) {
    e.preventDefault()
    move.mutate({ id: item.id, status: "declined", reason: reason.trim() })
    onClose()
  }
  return (
    <Dialog open onOpenChange={(v) => { if (!v) onClose() }}>
      <DialogContent>
        <form onSubmit={submit} className="grid min-w-0 gap-4">
          <DialogHeader>
            <DialogTitle>Decline this feedback?</DialogTitle>
            <DialogDescription className="break-words">"{item.title}" leaves the board. Everyone can still find it under Declined, with your reason.</DialogDescription>
          </DialogHeader>
          <div className="grid gap-2">
            <Label htmlFor="decline-reason">Reason</Label>
            <Textarea id="decline-reason" required rows={3} maxLength={500} value={reason} onChange={(e) => setReason(e.target.value)} />
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose}>Cancel</Button>
            <Button type="submit" disabled={!reason.trim()}>Decline</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

// ItemDialog shows one item in full. Links from agents open it with ?item=12.
function ItemDialog({ id, vote, onClose }: { id: string; vote: Actions["vote"]; onClose: () => void }) {
  const item = useQuery({ queryKey: ["feedback", "item", Number(id)], queryFn: () => api.get<Feedback>(`/feedback/${encodeURIComponent(id)}`), retry: false })
  const f = item.data
  return (
    <Dialog open onOpenChange={(v) => { if (!v) onClose() }}>
      <DialogContent className="max-h-[90dvh] overflow-y-auto sm:max-w-lg">
        <DialogHeader>
          <DialogTitle className="pr-6 break-words">{f ? f.title : item.isError ? "Feedback not found" : "Loading…"}</DialogTitle>
          <DialogDescription>{f ? <>#{f.id} · <Byline item={f} /></> : item.isError ? "It may have a different number." : ""}</DialogDescription>
        </DialogHeader>
        {f && (
          <>
            <div className="flex items-center gap-2"><KindBadge kind={f.kind} /><Badge variant="outline">{statusLabel[f.status]}</Badge></div>
            {f.reason && <Alert><AlertDescription className="break-words whitespace-pre-wrap">Declined: {f.reason}</AlertDescription></Alert>}
            <p className={cn("text-sm break-words whitespace-pre-wrap", !f.details && "text-muted-foreground")}>{f.details || "No details."}</p>
            <DialogFooter><VoteButton item={f} vote={vote} /></DialogFooter>
          </>
        )}
      </DialogContent>
    </Dialog>
  )
}

// FeedbackPage is what people and their agents said about aduana: a board everyone reads
// and votes on, and people with feedback:manage move items along or delete them.
export function FeedbackPage({ me }: { me: Me }) {
  const manage = can(me, "feedback:manage")
  const queryClient = useQueryClient()
  const [params, setParams] = useSearchParams()
  const [query, setQuery] = useState("")
  const [sending, setSending] = useState(false)
  const [declining, setDeclining] = useState<Feedback | null>(null)
  const [deleting, setDeleting] = useState<Feedback | null>(null)
  const [dragged, setDragged] = useState<Feedback | null>(null)
  const [over, setOver] = useState<FeedbackStatus | null>(null)
  const actions = useFeedbackActions()
  const search = useDebounced(query.trim())
  const list = useQuery({ queryKey: ["feedback", "list", search], queryFn: () => fetchFeedback(search), placeholderData: keepPreviousData, refetchInterval: 30_000 })
  const view = params.get("view") === "declined" ? "declined" : "board"
  const setParam = (key: string, value: string | null) => setParams((p) => {
    const next = new URLSearchParams(p)
    if (value === null) next.delete(key)
    else next.set(key, value)
    return next
  }, { replace: true })
  const counts = list.data?.counts
  const total = counts ? Object.values(counts).reduce((a, b) => a + b, 0) : 0
  const items = (status: FeedbackStatus) => (list.data?.feedback ?? []).filter((f) => f.status === status)
  const item = params.get("item")

  const cards = (status: FeedbackStatus) => items(status).map((f) => (
    <FeedbackCard key={f.id} item={f} manage={manage} dragging={dragged?.id === f.id} actions={actions}
      onOpen={() => setParam("item", String(f.id))} onDecline={() => setDeclining(f)} onDelete={() => setDeleting(f)} onDrag={(d) => { setDragged(d); setOver(null) }} />
  ))
  // The server returns the first 100 of each status.
  const more = (status: FeedbackStatus) => !search && counts && counts[status] > items(status).length && (
    <p className="text-muted-foreground text-xs">Showing {items(status).length} of {counts[status]}. Search to find the others.</p>
  )
  function drop(e: DragEvent, status: FeedbackStatus) {
    e.preventDefault()
    if (dragged && dragged.status !== status) actions.move.mutate({ id: dragged.id, status })
    setDragged(null)
    setOver(null)
  }
  const send = <Button onClick={() => setSending(true)}><Plus /> Send feedback</Button>

  return (
    <Page title="Feedback" description="Ideas and problems people report about aduana, and what happens with them." action={send}>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="relative w-full max-w-xs">
          <Search className="text-muted-foreground absolute top-1/2 left-2.5 size-4 -translate-y-1/2" />
          <Input value={query} maxLength={200} onChange={(e) => setQuery(e.target.value)} placeholder="Search feedback" aria-label="Search feedback" className="pl-8" />
        </div>
        <Tabs value={view} onValueChange={(v) => setParam("view", v === "declined" ? v : null)}>
          <TabsList aria-label="Which feedback to show">
            <TabsTrigger value="board" className="px-3">Board</TabsTrigger>
            <TabsTrigger value="declined" className="px-3">Declined{counts?.declined ? ` (${counts.declined})` : ""}</TabsTrigger>
          </TabsList>
        </Tabs>
      </div>
      {list.isPending && <div className="grid gap-4 md:grid-cols-3">{board.map((c) => <Skeleton key={c.status} className="h-48" />)}</div>}
      {list.isError && <ErrorNotice error={list.error} onRetry={() => list.refetch()} />}
      {list.data && total === 0 && (
        <EmptyState title="No feedback yet" body="Say what aduana should do, or what doesn't work. Claude Code can send it for you too, once it's connected." action={send} />
      )}
      {list.data && total > 0 && view === "board" && (
        <div className="grid items-start gap-4 md:grid-cols-3">
          {board.map((c) => (
            <section key={c.status} aria-label={c.label}
              onDragOver={(e) => { if (dragged) { e.preventDefault(); e.dataTransfer.dropEffect = "move"; if (over !== c.status) setOver(c.status) } }}
              onDrop={(e) => drop(e, c.status)}
              className={cn("bg-muted/40 grid min-w-0 gap-3 rounded-xl border border-transparent p-3 md:min-h-64 md:content-start",
                dragged && "border-border border-dashed", over === c.status && dragged?.status !== c.status && "border-primary bg-primary/5")}>
              <h2 className="flex items-center gap-2 text-sm font-medium">
                {c.label} <span className="text-muted-foreground font-normal tabular-nums">{search ? items(c.status).length : counts?.[c.status]}</span>
              </h2>
              {items(c.status).length > 0
                ? <ul className="grid gap-2">{cards(c.status)}</ul>
                : <p className="text-muted-foreground text-xs">{search ? "No matches." : c.empty}</p>}
              {more(c.status)}
            </section>
          ))}
        </div>
      )}
      {list.data && total > 0 && view === "declined" && (
        items("declined").length > 0
          ? <div className="grid gap-3"><ul className="grid gap-2">{cards("declined")}</ul>{more("declined")}</div>
          : <p className="text-muted-foreground text-sm">{search ? "No declined feedback matches." : "Nothing has been declined."}</p>
      )}
      <SendDialog open={sending} onOpenChange={setSending} actions={actions} onShow={(id) => setParam("item", String(id))} />
      {declining && <DeclineDialog item={declining} move={actions.move} onClose={() => setDeclining(null)} />}
      {deleting && (
        <ConfirmDialog open onOpenChange={(v) => { if (!v) setDeleting(null) }} title="Delete this feedback?" confirmLabel="Delete"
          description={`"${deleting.title}" and its votes are gone for good, and nobody sees why. To say no to an idea, decline it instead.`}
          onConfirm={() => api.delete(`/feedback/${deleting.id}`).then(() => queryClient.invalidateQueries({ queryKey: ["feedback"] }))} />
      )}
      {item && <ItemDialog key={item} id={item} vote={actions.vote} onClose={() => setParam("item", null)} />}
    </Page>
  )
}
