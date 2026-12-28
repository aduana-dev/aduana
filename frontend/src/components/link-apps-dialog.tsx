import { ArrowRight, Box, Server, Trash2, TriangleAlert } from "lucide-react"
import { useEffect, useState, type FormEvent, type ReactNode } from "react"
import { useMutation } from "@tanstack/react-query"
import { toast } from "@yusufceng1z/ding-react"

import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { api, type App, type Link, type NetworkDestination, type PolicyPort } from "@/lib/api"
import { formatPorts, joinPorts, parsePorts } from "@/lib/ports"

// appPorts is what an app listens on: its main port, then any others it declares.
function appPorts(app: App): PolicyPort[] {
  if (!app.spec.port) return []
  const out: PolicyPort[] = [{ protocol: "TCP", port: app.spec.port }]
  for (const p of app.spec.ports ?? []) {
    if (!out.some((o) => o.port === p.port && o.protocol === p.protocol)) out.push({ protocol: p.protocol, port: p.port })
  }
  return out
}

// destinationPorts are the ports an app's own rules allow to a destination, or null when it
// has none: then it's either blocked, or allowed for every app by an admin.
export function destinationPorts(app: App, destination: string): PolicyPort[] | null {
  const peers = (app.spec.network?.egress ?? []).flatMap((r) => r.peers).filter((p) => p.kind === "destination" && p.destination === destination)
  return peers.length ? joinPorts(...peers.map((p) => p.ports ?? [])) : null
}

// removeConnection takes a connection away on both sides. to is an app's ID, or the node of
// something outside the environment.
export function removeConnection(base: string, from: string, to: { app: string } | { node: string; direction: "in" | "out" }) {
  const query: Record<string, string> = "app" in to ? { from, to: to.app } : { app: from, node: to.node, direction: to.direction }
  return api.delete(`${base}/connections?${new URLSearchParams(query)}`)
}

// LinkAppsDialog lets an app call another one, or a named destination, and edits or removes
// that later. It opens when an app is dragged onto another, and from a connection's menu.
// Traffic between apps needs a rule on each of them; both are saved together, so nobody has
// to know there are two. Like any other edit, it's live once deployed.
export function LinkAppsDialog({ open: wanted, from, to, destination, link, base, canEdit, onClose, onDone }: {
  open: boolean
  from: App | null
  to: App | null // The app it calls
  destination?: NetworkDestination | null // Or the named destination it calls
  link?: Link // What the two apps' rules allow now
  base: string // The environment's API path
  canEdit: boolean
  onClose: () => void
  onDone: () => void
}) {
  const target = to ?? destination ?? null
  const open = wanted && !!from && !!target
  const sides = to ? [link?.egress, link?.ingress] : [from && destination ? destinationPorts(from, destination.id) : null]
  const existing = sides.some((s) => !!s)
  const half = !!to && existing && link?.state !== "open"
  const [text, setText] = useState("")
  useEffect(() => {
    if (!open) return
    setText(formatPorts(existing ? joinPorts(...sides) : to ? appPorts(to) : [{ protocol: "TCP", port: 443 }]))
    // Only when another connection is opened, so a refresh doesn't undo what's typed.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, from?.id, target?.id])

  const parsed = parsePorts(text)
  const problem = typeof parsed === "string" ? parsed : null
  const done = (message: string) => { toast.success(message); onClose() }
  const save = useMutation({
    mutationFn: () => api.put(`${base}/connections`, { from: from!.id, ...(to ? { to: to.id } : { destination: destination!.id }), ports: parsed }),
    onSuccess: () => done(`${from!.name} can call ${target!.name}. Deploy to apply it.`),
    onSettled: onDone,
  })
  const remove = useMutation({
    mutationFn: () => removeConnection(base, from!.id, to ? { app: to.id } : { node: `dest:${destination!.id}`, direction: "out" }),
    onSuccess: () => done(`${from!.name} can't call ${target!.name} any more. Deploy to apply it.`),
    onSettled: onDone,
  })
  const busy = save.isPending || remove.isPending
  const error = save.error ?? remove.error
  const submit = (e: FormEvent) => { e.preventDefault(); if (canEdit && !problem && !busy) save.mutate() }
  const close = (v: boolean) => { if (!v) { onClose(); save.reset(); remove.reset() } }
  const listens = to ? appPorts(to) : []

  return (
    <Dialog open={open} onOpenChange={close}>
      <DialogContent className="sm:max-w-lg">
        <form onSubmit={submit} className="grid gap-5">
          <DialogHeader>
            <DialogTitle>{existing ? "Edit connection" : `Let ${from?.name} call ${target?.name}`}</DialogTitle>
            <DialogDescription>
              {to
                ? `${from?.name} may open connections to ${to.name} on these ports. ${to.name} can answer, but can't call ${from?.name} on its own.`
                : `${from?.name} may open connections to ${target?.name}, an address your platform team keeps.`}
            </DialogDescription>
          </DialogHeader>
          {error && <Alert variant="destructive"><AlertDescription>{error.message}</AlertDescription></Alert>}
          {half && (
            <Alert>
              <TriangleAlert />
              <AlertDescription>Only {link?.state === "ingress-only" ? to?.name : from?.name} allows this now, so it's blocked.{canEdit && " Saving allows it on both apps."}</AlertDescription>
            </Alert>
          )}

          <div className="flex items-center gap-2 text-sm" aria-hidden>
            <End icon={<Box />} name={from?.name} />
            <ArrowRight className="size-4 shrink-0 text-primary" />
            <End icon={to ? <Box /> : <Server />} name={target?.name} detail={destination?.cidrs.join(", ")} />
          </div>

          <div className="grid gap-2">
            <Label htmlFor="link-ports">Ports on {target?.name}</Label>
            <Input id="link-ports" className="font-mono" placeholder="Every port" value={text} autoComplete="off" disabled={!canEdit}
              aria-invalid={!!problem} aria-describedby="link-ports-hint" onChange={(e) => setText(e.target.value)} />
            <span id="link-ports-hint" className={problem ? "text-destructive text-xs" : "text-muted-foreground text-xs"}>
              {problem ?? <>
                {to && (listens.length ? `${to.name} listens on ${formatPorts(listens)}. ` : `${to.name} has no ports of its own. `)}
                One port, several, or a range: 8080, 9000-9100, 53/UDP. Empty means every port.
              </>}
            </span>
          </div>

          <DialogFooter className="sm:justify-between">
            {canEdit && existing
              ? <Button type="button" variant="ghost" className="text-destructive hover:text-destructive" disabled={busy} onClick={() => remove.mutate()}><Trash2 />Remove</Button>
              : <span />}
            <div className="flex flex-col-reverse gap-2 sm:flex-row">
              <Button type="button" variant="outline" onClick={() => close(false)}>{canEdit ? "Cancel" : "Close"}</Button>
              {canEdit && <Button type="submit" disabled={busy || !!problem}>{existing ? "Save" : "Allow"}</Button>}
            </div>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function End({ icon, name, detail }: { icon: ReactNode; name?: string; detail?: string }) {
  return (
    <span className="bg-card [&>svg]:text-muted-foreground flex min-w-0 flex-1 items-center gap-2 rounded-lg border px-3 py-2 [&>svg]:size-4 [&>svg]:shrink-0">
      {icon}
      <span className="grid min-w-0">
        <span className="truncate font-medium">{name}</span>
        {detail && <span className="text-muted-foreground truncate font-mono text-xs">{detail}</span>}
      </span>
    </span>
  )
}
