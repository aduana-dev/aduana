import { ArrowDownToLine, ArrowRight, ArrowUpFromLine, Box } from "lucide-react"
import { useEffect, useState, type FormEvent, type ReactNode } from "react"
import { useMutation } from "@tanstack/react-query"
import { toast } from "@yusufceng1z/ding-react"

import { formatPorts, parsePorts } from "@/components/network-policies"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { api, type App, type Link, type NetworkSpec, type Peer, type PolicyPort } from "@/lib/api"
import { cn } from "@/lib/utils"

// appPorts is what an app listens on: its main port, then any others it declares.
function appPorts(app: App): PolicyPort[] {
  if (!app.spec.port) return []
  const out: PolicyPort[] = [{ protocol: "TCP", port: app.spec.port }]
  for (const p of app.spec.ports ?? []) {
    if (!out.some((o) => o.port === p.port && o.protocol === p.protocol)) out.push({ protocol: p.protocol, port: p.port })
  }
  return out
}

const portKey = (p: PolicyPort) => `${p.protocol}/${p.port}-${p.endPort ?? p.port}`

// addPeer allows the other app in one direction of an app's rules. A peer that already
// names that app gets the new ports added, so repeated links don't pile up rules; one
// that allows every port already covers them.
function addPeer(net: NetworkSpec, direction: "ingress" | "egress", envId: string, other: string, ports: PolicyPort[]): NetworkSpec {
  const rules = net[direction]
  const names = (p: Peer) => (p.kind === "workload" && p.environment === envId && p.app === other) || (p.kind === "app" && p.app === other)
  for (const [ri, r] of rules.entries()) {
    const pi = r.peers.findIndex(names)
    if (pi < 0) continue
    const have = r.peers[pi].ports ?? []
    if (have.length === 0) return net
    const merged = ports.length === 0 ? [] : [...have, ...ports.filter((p) => !have.some((h) => portKey(h) === portKey(p)))]
    const peers = r.peers.map((p, j) => (j === pi ? { ...p, ports: merged } : p))
    return { ...net, [direction]: rules.map((x, j) => (j === ri ? { ...x, peers } : x)) }
  }
  return { ...net, [direction]: [...rules, { peers: [{ kind: "workload", environment: envId, app: other, ports }] }] }
}

// LinkAppsDialog opens when an app is dragged onto another on the canvas. It lets the first
// app call the second: an egress rule on the caller and an ingress rule on the target. Both
// save like any other edit and go live with Apply.
export function LinkAppsDialog({ open: wanted, from, to, link, base, envId, onClose, onDone }: {
  open: boolean; from: App | null; to: App | null; link?: Link; base: string; envId: string; onClose: () => void; onDone: () => void
}) {
  const open = wanted && !!from && !!to
  // What the latest settings already allow, so those sides start unchecked.
  const state = link?.state ?? ""
  const egressAllowed = state === "open" || state === "egress-only"
  const ingressAllowed = state === "open" || state === "ingress-only"
  const [egress, setEgress] = useState(true)
  const [ingress, setIngress] = useState(true)
  const [text, setText] = useState("")
  useEffect(() => {
    if (!open) return
    setEgress(!egressAllowed)
    setIngress(!ingressAllowed)
    setText(formatPorts(appPorts(to!)))
    // Only when a new pair is picked.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, from?.id, to?.id])

  const parsed = parsePorts(text)
  const problem = typeof parsed === "string" ? parsed : null
  const save = useMutation({
    mutationFn: async () => {
      if (!from || !to || typeof parsed === "string") return
      const spec = (a: App): NetworkSpec => ({ ingress: [], egress: [], ...a.spec.network, egressRestricted: true })
      if (egress) await api.put(`${base}/apps/${from.id}/network`, addPeer(spec(from), "egress", envId, to.name, parsed))
      if (ingress) await api.put(`${base}/apps/${to.id}/network`, addPeer(spec(to), "ingress", envId, from.name, parsed))
    },
    onSuccess: () => {
      const both = (egress || egressAllowed) && (ingress || ingressAllowed)
      toast.success(both ? `${from!.name} can call ${to!.name}. Apply to deploy it.` : `Saved. Apply to deploy it.`)
      onClose()
    },
    onSettled: onDone,
  })
  const submit = (e: FormEvent) => { e.preventDefault(); save.mutate() }
  const close = (v: boolean) => { if (!v) { onClose(); save.reset() } }
  const portsLabel = typeof parsed === "string" || parsed.length === 0 ? "every port" : formatPorts(parsed)

  return (
    <Dialog open={open} onOpenChange={close}>
      <DialogContent className="sm:max-w-lg">
        <form onSubmit={submit} className="grid gap-5">
          <DialogHeader>
            <DialogTitle>Let {from?.name} call {to?.name}</DialogTitle>
            <DialogDescription>
              Traffic between apps needs both sides to agree: {from?.name}'s egress rules let it out, and {to?.name}'s ingress rules let it in.
            </DialogDescription>
          </DialogHeader>
          {save.error && <Alert variant="destructive"><AlertDescription>{save.error.message}</AlertDescription></Alert>}

          <div className="flex items-center gap-2 text-sm" aria-hidden>
            <span className="bg-card flex min-w-0 flex-1 items-center gap-2 rounded-lg border px-3 py-2">
              <Box className="text-muted-foreground size-4 shrink-0" /><span className="truncate font-medium">{from?.name}</span>
            </span>
            <ArrowRight className="size-4 shrink-0 text-violet-500" />
            <span className="bg-card flex min-w-0 flex-1 items-center gap-2 rounded-lg border px-3 py-2">
              <Box className="text-muted-foreground size-4 shrink-0" /><span className="truncate font-medium">{to?.name}</span>
            </span>
          </div>

          <div className="grid gap-2">
            <Label htmlFor="link-ports">Ports on {to?.name}</Label>
            <Input id="link-ports" className="font-mono" placeholder="All ports" value={text} autoComplete="off"
              aria-invalid={!!problem} onChange={(e) => setText(e.target.value)} />
            {problem
              ? <span className="text-destructive text-xs">{problem}</span>
              : <span className="text-muted-foreground text-xs">
                  {to && appPorts(to).length
                    ? <>Starts with what {to?.name} listens on. One port, several, or a range: 8080, 9000-9100, 53/UDP. Empty means every port.</>
                    : <>{to?.name} has no ports of its own. One port, several, or a range: 8080, 9000-9100, 53/UDP. Empty means every port.</>}
                </span>}
          </div>

          <div className="grid gap-2">
            <Side id="link-egress" checked={egress} onChange={setEgress} allowed={egressAllowed}
              icon={<ArrowUpFromLine className="size-4" />} title={`Egress on ${from?.name}`}
              body={`${from?.name} may call ${to?.name} on ${portsLabel}.`} />
            <Side id="link-ingress" checked={ingress} onChange={setIngress} allowed={ingressAllowed}
              icon={<ArrowDownToLine className="size-4" />} title={`Ingress on ${to?.name}`}
              body={`${to?.name} accepts calls from ${from?.name} on ${portsLabel}.`} />
          </div>

          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose}>Cancel</Button>
            <Button type="submit" disabled={save.isPending || !!problem || (!egress && !ingress)}>
              {egressAllowed && ingressAllowed && !egress && !ingress ? "Already allowed" : "Allow traffic"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

// Side is one app's half of the link: its rule, and whether it's already there.
function Side({ id, checked, onChange, allowed, icon, title, body }: {
  id: string; checked: boolean; onChange: (v: boolean) => void; allowed: boolean; icon: ReactNode; title: string; body: string
}) {
  return (
    <label htmlFor={id} className={cn("flex cursor-pointer items-start gap-3 rounded-lg border px-3 py-2.5 transition-colors", checked && "border-violet-500/50 bg-violet-500/5")}>
      <Checkbox id={id} className="mt-0.5" checked={checked} onCheckedChange={(v) => onChange(v === true)} />
      <span className="grid min-w-0 flex-1 gap-0.5">
        <span className="flex items-center gap-1.5 text-sm font-medium">
          <span className="text-muted-foreground">{icon}</span>{title}
          {allowed && <span className="ml-auto rounded border border-emerald-500/40 px-1.5 py-px text-[10px] font-normal text-emerald-700 dark:text-emerald-400">Already allowed</span>}
        </span>
        <span className="text-muted-foreground text-xs">
          {allowed ? `Its rules already allow this. Check it to add these ports too.` : body}
        </span>
      </span>
    </label>
  )
}
