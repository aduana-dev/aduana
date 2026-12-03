import { useInfiniteQuery, useQuery } from "@tanstack/react-query"
import { ShieldAlert, ShieldCheck } from "lucide-react"
import { useState } from "react"

import { ErrorNotice, Page } from "@/components/page"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue, SelectGroup } from "@/components/ui/select"
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { Skeleton } from "@/components/ui/skeleton"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { api, type AuditEvent, type Integrity } from "@/lib/api"

const PAGE = 50

function OutcomeBadge({ outcome }: { outcome: AuditEvent["outcome"] }) {
  const variant = outcome === "success" ? "secondary" : outcome === "denied" ? "destructive" : "outline"
  return <Badge variant={variant}>{outcome}</Badge>
}

function IntegrityBadge() {
  const q = useQuery({
    queryKey: ["audit-integrity"],
    queryFn: () => api.get<{ integrity: Integrity | null }>("/audit/integrity").then((r) => r.integrity),
    refetchInterval: 60_000,
  })
  if (!q.data || (q.data.ok && q.data.checked === 0)) return null
  return q.data.ok ? (
    <Badge variant="outline" className="gap-1" title={`Checked ${new Date(q.data.checkedAt).toLocaleString()}`}>
      <ShieldCheck className="size-3" /> {q.data.checked} {q.data.checked === 1 ? "record" : "records"} verified
    </Badge>
  ) : (
    <Badge variant="destructive" className="gap-1"><ShieldAlert className="size-3" /> History check failed</Badge>
  )
}

function Detail({ event, onClose }: { event: AuditEvent | null; onClose: () => void }) {
  return (
    <Sheet open={!!event} onOpenChange={(v) => !v && onClose()}>
      <SheetContent className="overflow-y-auto">
        {event && (
          <>
            <SheetHeader>
              <SheetTitle className="font-mono text-sm">{event.action}</SheetTitle>
              <SheetDescription>{new Date(event.occurredAt).toLocaleString()}</SheetDescription>
            </SheetHeader>
            <dl className="grid gap-3 px-4 pb-4 text-sm">
              {([
                ["Who", event.actorLabel],
                ["Outcome", event.outcome],
                ["Target", `${event.targetType} ${event.targetId}`],
                ["IP address", event.ip],
                ["Client", event.userAgent],
                ["Request", event.requestId],
              ] as const).map(([k, v]) => (
                <div key={k}>
                  <dt className="text-muted-foreground text-xs">{k}</dt>
                  <dd className="break-words">{v || "None"}</dd>
                </div>
              ))}
              <div>
                <dt className="text-muted-foreground text-xs">Changes</dt>
                <dd><pre className="bg-muted mt-1 overflow-x-auto rounded-md p-3 text-xs">{JSON.stringify(event.changes, null, 2)}</pre></dd>
              </div>
            </dl>
          </>
        )}
      </SheetContent>
    </Sheet>
  )
}

export function AuditPage() {
  const [action, setAction] = useState("")
  const [outcome, setOutcome] = useState("all")
  const [open, setOpen] = useState<AuditEvent | null>(null)
  const events = useInfiniteQuery({
    queryKey: ["audit", action, outcome],
    initialPageParam: undefined as number | undefined,
    queryFn: ({ pageParam }) => {
      const p = new URLSearchParams({ limit: String(PAGE) })
      if (action) p.set("action", action)
      if (outcome !== "all") p.set("outcome", outcome)
      if (pageParam) p.set("before", String(pageParam))
      return api.get<{ events: AuditEvent[] }>(`/audit?${p}`).then((r) => r.events)
    },
    getNextPageParam: (last) => (last.length === PAGE ? last[last.length - 1].seq : undefined),
  })
  const rows = events.data?.pages.flat() ?? []
  return (
    <Page title="Audit log" description="Every action, and who took it. Records are kept for one year." action={<IntegrityBadge />}>
      <div className="flex flex-wrap gap-2">
        <Input aria-label="Filter by action" placeholder="Filter by action, such as group." className="w-full sm:w-64"
          value={action} onChange={(e) => setAction(e.target.value)} />
        <Select value={outcome} onValueChange={setOutcome}>
          <SelectTrigger className="w-40" aria-label="Filter by outcome"><SelectValue /></SelectTrigger>
          <SelectContent>
            <SelectGroup>
              <SelectItem value="all">All outcomes</SelectItem>
              <SelectItem value="success">Success</SelectItem>
              <SelectItem value="denied">Denied</SelectItem>
              <SelectItem value="failed">Failed</SelectItem>
            </SelectGroup>
          </SelectContent>
        </Select>
      </div>
      {events.isPending && <Skeleton className="h-64" />}
      {events.isError && <ErrorNotice error={events.error} />}
      {events.data && (
        <div className="overflow-x-auto rounded-lg border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>When</TableHead>
                <TableHead>Who</TableHead>
                <TableHead>Action</TableHead>
                <TableHead>Outcome</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.length === 0 && (
                <TableRow><TableCell colSpan={4} className="text-muted-foreground text-sm">Nothing matches these filters.</TableCell></TableRow>
              )}
              {rows.map((e) => (
                <TableRow key={e.id} className="cursor-pointer" tabIndex={0} onClick={() => setOpen(e)}
                  onKeyDown={(k) => k.key === "Enter" && setOpen(e)}>
                  <TableCell className="text-muted-foreground text-sm whitespace-nowrap">{new Date(e.occurredAt).toLocaleString()}</TableCell>
                  <TableCell className="max-w-64 truncate text-sm">{e.actorLabel}</TableCell>
                  <TableCell className="font-mono text-xs">{e.action}</TableCell>
                  <TableCell><OutcomeBadge outcome={e.outcome} /></TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
      {events.hasNextPage && (
        <div><Button variant="outline" disabled={events.isFetchingNextPage} onClick={() => events.fetchNextPage()}>Load more</Button></div>
      )}
      <Detail event={open} onClose={() => setOpen(null)} />
    </Page>
  )
}
