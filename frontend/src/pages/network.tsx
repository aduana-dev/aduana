import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Pencil, Plus, Trash2 } from "lucide-react"
import { useState, type FormEvent, type ReactNode } from "react"

import { ConfirmDialog } from "@/components/name-dialog"
import { EmptyState, ErrorNotice, Page } from "@/components/page"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardAction, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { Textarea } from "@/components/ui/textarea"
import { api, type NetworkDestination } from "@/lib/api"

function DestinationDialog({ existing, trigger }: { existing?: NetworkDestination; trigger: ReactNode }) {
  const queryClient = useQueryClient()
  const [open, setOpen] = useState(false)
  const initial = () => ({ name: existing?.name ?? "", description: existing?.description ?? "", cidrs: existing?.cidrs.join("\n") ?? "", except: existing?.exceptCidrs?.join("\n") ?? "", defaultEgress: existing?.defaultEgress ?? false })
  const [form, setForm] = useState(initial)
  const save = useMutation({
    mutationFn: () => {
      const body = { name: form.name, description: form.description, cidrs: form.cidrs.split(/[\s,]+/).filter(Boolean), except: form.except.split(/[\s,]+/).filter(Boolean), defaultEgress: form.defaultEgress }
      return existing ? api.put(`/network-destinations/${existing.id}`, body) : api.post("/network-destinations", body)
    },
    onSuccess: () => { setOpen(false); return queryClient.invalidateQueries({ queryKey: ["network-destinations"] }) },
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    save.mutate()
  }
  return (
    <Dialog open={open} onOpenChange={(v) => { setOpen(v); save.reset(); if (v) setForm(initial()) }}>
      <DialogTrigger asChild>{trigger}</DialogTrigger>
      <DialogContent>
        <form onSubmit={submit} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>{existing ? `Edit ${existing.name}` : "Add a destination"}</DialogTitle>
            <DialogDescription>
              Developers can pick it in their apps' network rules. Network policies work on IP addresses, so list every address it uses.
              {existing && " Environments pick up new addresses on their next deploy."}
            </DialogDescription>
          </DialogHeader>
          {save.error && <Alert variant="destructive"><AlertDescription>{save.error.message}</AlertDescription></Alert>}
          <div className="grid gap-2">
            <Label htmlFor="dest-name">Name</Label>
            <Input id="dest-name" required placeholder="nexus.local" value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} />
          </div>
          <div className="grid gap-2">
            <Label htmlFor="dest-cidrs">IP addresses or CIDRs</Label>
            <Textarea id="dest-cidrs" required rows={4} className="font-mono text-xs" placeholder={"10.20.0.5\n10.21.0.0/24"}
              value={form.cidrs} onChange={(e) => setForm({ ...form, cidrs: e.target.value })} />
            <p className="text-muted-foreground text-xs">One per line. A single address becomes a /32.</p>
          </div>
          <div className="grid gap-2">
            <div className="flex items-center justify-between">
              <Label htmlFor="dest-except">Except</Label>
              <Button type="button" variant="outline" size="sm" className="h-7 text-xs"
                title={`Adds ${PRIVATE_RANGES.join(", ")}`}
                onClick={() => {
                  const have = form.except.split(/[\s,]+/).filter(Boolean)
                  setForm({ ...form, except: [...have, ...PRIVATE_RANGES.filter((r) => !have.includes(r))].join("\n") })
                }}>Private IPs</Button>
            </div>
            <Textarea id="dest-except" rows={3} className="font-mono text-xs" placeholder={"10.0.0.0/8\n172.16.0.0/12\n192.168.0.0/16"}
              value={form.except} onChange={(e) => setForm({ ...form, except: e.target.value })} />
            <p className="text-muted-foreground text-xs">Optional. Addresses inside the ones above that stay blocked, for example private ranges when the destination is 0.0.0.0/0.</p>
          </div>
          <div className="grid gap-2">
            <Label htmlFor="dest-description">Description</Label>
            <Input id="dest-description" placeholder="Optional" value={form.description} onChange={(e) => setForm({ ...form, description: e.target.value })} />
          </div>
          <div className="flex items-start gap-3 rounded-lg border p-3">
            <Switch id="dest-default" checked={form.defaultEgress} onCheckedChange={(v) => setForm({ ...form, defaultEgress: v })} className="mt-0.5" />
            <Label htmlFor="dest-default" className="grid gap-1 font-normal">
              <span>Allow by default in new apps</span>
              <span className="text-muted-foreground text-xs">
                Every app with restricted outbound traffic may reach it, from its next deploy or redeploy. New apps start restricted to DNS and the default destinations.
              </span>
            </Label>
          </div>
          <DialogFooter>
            <Button type="submit" disabled={save.isPending}>{existing ? "Save" : "Add destination"}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

// NetworkPage lists the named destinations, such as nexus.local, that developers can use
// in network rules.
// PRIVATE_RANGES are the IPv4 ranges that never route on the internet: RFC 1918, carrier-grade
// NAT, and link-local (where cloud metadata services live).
const PRIVATE_RANGES = ["10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "169.254.0.0/16"]

export function NetworkPage() {
  const queryClient = useQueryClient()
  const destinations = useQuery({
    queryKey: ["network-destinations"],
    queryFn: () => api.get<{ destinations: NetworkDestination[] }>("/network-destinations").then((r) => r.destinations),
  })
  const add = <DestinationDialog trigger={<Button><Plus /> Add destination</Button>} />
  return (
    <Page title="Network destinations" description="Named addresses that developers can allow in their apps' ingress and egress rules." action={add}>
      {destinations.isPending && <Skeleton className="h-24" />}
      {destinations.isError && <ErrorNotice error={destinations.error} />}
      {destinations.data?.length === 0 && (
        <EmptyState title="No destinations yet" body="Add services outside the cluster, such as nexus.local, so developers can pick them by name." action={add} />
      )}
      <div className="grid gap-3">
        {destinations.data?.map((d) => (
          <Card key={d.id}>
            <CardHeader>
              <CardTitle className="flex items-center gap-2">
                <span className="font-mono">{d.name}</span>
                {d.defaultEgress && <Badge variant="secondary">Default egress</Badge>}
              </CardTitle>
              <CardDescription className="grid gap-2">
                {d.description && <span>{d.description}</span>}
                <span className="flex flex-wrap gap-1">{d.cidrs.map((c) => <Badge key={c} variant="outline" className="font-mono">{c}</Badge>)}</span>
                {!!d.exceptCidrs?.length && (
                  <span className="flex flex-wrap items-center gap-1">
                    <span className="text-xs">except</span>
                    {d.exceptCidrs.map((c) => <Badge key={c} variant="outline" className="font-mono line-through decoration-destructive/60">{c}</Badge>)}
                  </span>
                )}
              </CardDescription>
              <CardAction className="flex gap-1">
                <DestinationDialog existing={d} trigger={<Button variant="ghost" size="icon" aria-label={`Edit ${d.name}`}><Pencil /></Button>} />
                <ConfirmDialog
                  trigger={<Button variant="ghost" size="icon" aria-label={`Delete ${d.name}`}><Trash2 /></Button>}
                  title={`Delete ${d.name}?`}
                  description="Apps can no longer pick it. It can't be deleted while an app's rules use it."
                  confirmLabel="Delete"
                  onConfirm={() => api.delete(`/network-destinations/${d.id}`).then(() => queryClient.invalidateQueries({ queryKey: ["network-destinations"] }))}
                />
              </CardAction>
            </CardHeader>
          </Card>
        ))}
      </div>
    </Page>
  )
}
