import { useMutation, useQuery } from "@tanstack/react-query"
import { ArrowUpFromLine } from "lucide-react"
import { useEffect, useState, type FormEvent } from "react"
import { toast } from "@yusufceng1z/ding-react"

import { destinationPorts } from "@/components/link-apps-dialog"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Skeleton } from "@/components/ui/skeleton"
import { api, type App, type NetworkDestination, type PolicyPort } from "@/lib/api"
import { formatPorts, parsePorts } from "@/lib/ports"
import { cn } from "@/lib/utils"

// Most destinations are HTTPS, so rows start on 443. Clearing it means all ports.
const DEFAULT_PORTS = "443"

// AddDestinationDialog opens when an app's link is dropped on empty canvas. It lets the app
// call any of the named destinations an admin keeps, each on its own ports. Saved like any
// other edit, and live once deployed.
export function AddDestinationDialog({ app, base, onClose, onDone, preselect }: {
  app: App | null; base: string; onClose: () => void; onDone: () => void
  preselect?: string | null // A destination that starts ticked
}) {
  const destinations = useQuery({
    queryKey: ["network-destinations"],
    queryFn: () => api.get<{ destinations: NetworkDestination[] }>("/network-destinations").then((r) => r.destinations),
    staleTime: 60_000,
    enabled: !!app,
  })
  const [chosen, setChosen] = useState<Set<string>>(new Set())
  const [ports, setPorts] = useState<Record<string, string>>({})
  useEffect(() => { if (app) { setChosen(new Set(preselect ? [preselect] : [])); setPorts({}) } }, [app, preselect])
  // Destinations the app already reaches on every port are shown as done.
  const list = destinations.data ?? []
  const allowed = new Map(list.map((d) => [d.id, app ? destinationPorts(app, d.id) : null]))
  const reached = new Set(list.filter((d) => allowed.get(d.id)?.length === 0).map((d) => d.id))
  // One that's allowed on some ports starts with those, since saving sets exactly what's shown.
  const portsOf = (id: string) => ports[id] ?? (allowed.get(id) ? formatPorts(allowed.get(id)!) : DEFAULT_PORTS)
  const parsed = Object.fromEntries([...chosen].map((id) => [id, parsePorts(portsOf(id))])) as Record<string, PolicyPort[] | string>
  const problem = Object.values(parsed).find((p) => typeof p === "string") as string | undefined
  const toggle = (id: string, on: boolean) => setChosen((cur) => { const n = new Set(cur); if (on) n.add(id); else n.delete(id); return n })

  const save = useMutation({
    mutationFn: async () => {
      for (const id of chosen) await api.put(`${base}/connections`, { from: app!.id, destination: id, ports: parsed[id] })
    },
    onSuccess: () => {
      const names = list.filter((d) => chosen.has(d.id)).map((d) => d.name).join(", ")
      toast.success(`${app!.name} can call ${names}. Deploy to apply it.`)
      onClose()
    },
    onError: (e) => toast.error(e.message),
    onSettled: onDone,
  })
  const submit = (e: FormEvent) => { e.preventDefault(); if (chosen.size && !problem) save.mutate() }

  return (
    <Dialog open={!!app} onOpenChange={(v) => !v && onClose()}>
      <DialogContent className="sm:max-w-2xl">
        <form onSubmit={submit} className="grid gap-4">
          <DialogHeader>
            <DialogTitle className="flex items-center gap-2"><ArrowUpFromLine className="size-4" />Let {app?.name} call destinations</DialogTitle>
            <DialogDescription>Named destinations are addresses your platform team keeps. Tick the ones to allow, each on its own ports (443 unless you change it; empty means every port). Nothing changes until you deploy.</DialogDescription>
          </DialogHeader>
          <div className="grid max-h-96 divide-y overflow-y-auto rounded-md border">
            {destinations.isPending && <Skeleton className="m-3 h-24" />}
            {!destinations.isPending && list.length === 0 && (
              <p className="text-muted-foreground px-4 py-3 text-sm">No named destinations yet. Ask an admin to add one.</p>
            )}
            {list.map((d) => {
              const done = reached.has(d.id) || d.defaultEgress
              const on = chosen.has(d.id)
              const bad = on && typeof parsed[d.id] === "string"
              return (
                <div key={d.id} className={cn("flex items-center gap-3 px-3 py-2", on && "bg-primary/5", done && "opacity-60")}>
                  <Checkbox id={`dest-${d.id}`} checked={on} disabled={done} onCheckedChange={(v) => toggle(d.id, v === true)} aria-label={`Allow ${d.name}`} />
                  <label htmlFor={`dest-${d.id}`} className="grid min-w-0 flex-1 cursor-pointer gap-0.5 text-sm">
                    <span className="font-medium">{d.name}</span>
                    <span className="text-muted-foreground truncate font-mono text-xs" title={d.cidrs.join(", ")}>{d.cidrs.join(", ")}</span>
                    {d.description && <span className="text-muted-foreground truncate text-xs">{d.description}</span>}
                  </label>
                  {done ? (
                    <span className="text-muted-foreground w-44 shrink-0 text-right text-xs">{d.defaultEgress ? "Always allowed" : "Already allowed"}</span>
                  ) : (
                    <div className="grid w-44 shrink-0 gap-0.5">
                      <Input aria-label={`Ports for ${d.name}`} className="h-8 font-mono text-xs" placeholder="All ports" value={portsOf(d.id)}
                        aria-invalid={bad} title="One port, several, or a range: 443, 5432, 9000-9100, 53/UDP"
                        onChange={(e) => { setPorts((cur) => ({ ...cur, [d.id]: e.target.value })); if (e.target.value.trim()) toggle(d.id, true) }} />
                      {bad && <span className="text-destructive text-[11px]">{parsed[d.id] as string}</span>}
                    </div>
                  )}
                </div>
              )
            })}
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose}>Cancel</Button>
            <Button type="submit" disabled={!chosen.size || !!problem || save.isPending}>
              {chosen.size > 1 ? `Allow ${chosen.size} destinations` : "Allow"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
