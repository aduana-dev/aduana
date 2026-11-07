import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Plus, Trash2 } from "lucide-react"
import { useState, type FormEvent } from "react"

import { ConfirmDialog } from "@/components/name-dialog"
import { EmptyState, ErrorNotice, Page } from "@/components/page"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Card, CardAction, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Skeleton } from "@/components/ui/skeleton"
import { api, type GitConnection } from "@/lib/api"

const providers: Record<string, string> = { bitbucket_dc: "Bitbucket Data Center", github: "GitHub" }

function NewConnection({ onCreated }: { onCreated: (hook: { url: string; secret: string }) => void }) {
  const queryClient = useQueryClient()
  const [open, setOpen] = useState(false)
  const [form, setForm] = useState({ name: "", provider: "bitbucket_dc", baseUrl: "", token: "", pollSeconds: 300 })
  const save = useMutation({
    mutationFn: () => api.post<{ webhookUrl: string; webhookSecret: string }>("/git-connections", form),
    onSuccess: (r) => {
      setOpen(false)
      setForm({ ...form, name: "", baseUrl: "", token: "" })
      onCreated({ url: r.webhookUrl, secret: r.webhookSecret })
      return queryClient.invalidateQueries({ queryKey: ["git-connections"] })
    },
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    save.mutate()
  }
  return (
    <Dialog open={open} onOpenChange={(v) => { setOpen(v); save.reset() }}>
      <DialogTrigger asChild><Button><Plus /> Connect Git server</Button></DialogTrigger>
      <DialogContent>
        <form onSubmit={submit} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>Connect a Git server</DialogTitle>
            <DialogDescription>Use a project or repository access token, not one tied to a person.</DialogDescription>
          </DialogHeader>
          {save.error && <Alert variant="destructive"><AlertDescription>{save.error.message}</AlertDescription></Alert>}
          <div className="grid gap-2">
            <Label htmlFor="git-name">Name</Label>
            <Input id="git-name" required value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} />
          </div>
          <div className="grid gap-2">
            <Label>Provider</Label>
            <Select value={form.provider} onValueChange={(provider) => setForm({ ...form, provider })}>
              <SelectTrigger aria-label="Provider"><SelectValue /></SelectTrigger>
              <SelectContent>
                {Object.entries(providers).map(([k, v]) => <SelectItem key={k} value={k}>{v}</SelectItem>)}
              </SelectContent>
            </Select>
          </div>
          <div className="grid gap-2">
            <Label htmlFor="git-url">Server URL</Label>
            <Input id="git-url" required placeholder="https://bitbucket.example.com" value={form.baseUrl} onChange={(e) => setForm({ ...form, baseUrl: e.target.value })} />
          </div>
          <div className="grid gap-2">
            <Label htmlFor="git-token">Access token</Label>
            <Input id="git-token" type="password" autoComplete="off" required value={form.token} onChange={(e) => setForm({ ...form, token: e.target.value })} />
          </div>
          <div className="grid gap-2">
            <Label htmlFor="git-poll">Check for commits every (seconds)</Label>
            <Input id="git-poll" type="number" min={5} className="w-32" value={form.pollSeconds} onChange={(e) => setForm({ ...form, pollSeconds: Number(e.target.value) })} />
            <p className="text-muted-foreground text-xs">Webhooks are optional. Without them, ek8s checks on this schedule.</p>
          </div>
          <DialogFooter><Button type="submit" disabled={save.isPending}>Connect</Button></DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

export function GitPage() {
  const queryClient = useQueryClient()
  const [hook, setHook] = useState<{ url: string; secret: string } | null>(null)
  const connections = useQuery({
    queryKey: ["git-connections"],
    queryFn: () => api.get<{ connections: GitConnection[] }>("/git-connections").then((r) => r.connections),
  })
  const add = <NewConnection onCreated={setHook} />
  return (
    <Page title="Git" description="Servers that ek8s can build apps from." action={add}>
      {hook && (
        <Alert>
          <AlertDescription className="grid gap-1 break-all">
            <span>Optional: add this webhook for instant builds. The secret won't be shown again.</span>
            <code className="text-xs">{hook.url}</code>
            <code className="text-xs">{hook.secret}</code>
          </AlertDescription>
        </Alert>
      )}
      {connections.isPending && <Skeleton className="h-24" />}
      {connections.isError && <ErrorNotice error={connections.error} />}
      {connections.data?.length === 0 && <EmptyState title="No Git servers yet" body="Connect one so that apps can be built from a repo." action={add} />}
      <div className="grid gap-4">
        {connections.data?.map((c) => (
          <Card key={c.id}>
            <CardHeader>
              <CardTitle>{c.name}</CardTitle>
              <CardDescription>{providers[c.provider]}, {c.baseUrl}, checks every {c.pollSeconds} seconds</CardDescription>
              <CardAction>
                <ConfirmDialog
                  trigger={<Button variant="ghost" size="icon" aria-label={`Delete ${c.name}`}><Trash2 /></Button>}
                  title={`Disconnect ${c.name}?`}
                  description="This only works once no apps use it."
                  confirmLabel="Disconnect"
                  onConfirm={() => api.delete(`/git-connections/${c.id}`).then(() => queryClient.invalidateQueries({ queryKey: ["git-connections"] }))}
                />
              </CardAction>
            </CardHeader>
          </Card>
        ))}
      </div>
    </Page>
  )
}
