import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Pencil, Plus, Trash2 } from "lucide-react"
import { useEffect, useState, type FormEvent, type ReactNode } from "react"

import { ConfirmDialog } from "@/components/name-dialog"
import { EmptyState, ErrorNotice, Page } from "@/components/page"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardAction, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Skeleton } from "@/components/ui/skeleton"
import { Textarea } from "@/components/ui/textarea"
import { api } from "@/lib/api"

type LogMaskRule = { id: string; name: string; pattern: string; createdAt: string; updatedAt: string }
type BuiltinRule = { name: string; pattern: string; example: string; masked: string }
type LogMasking = { builtins: BuiltinRule[]; rules: LogMaskRule[]; maxRules: number }

const queryKey = ["log-masking"]

// useDebounced is value once it has stopped changing for a moment, so typing in the try-it
// box doesn't send a request per key.
function useDebounced<T>(value: T, ms = 300): T {
  const [settled, setSettled] = useState(value)
  useEffect(() => {
    const t = setTimeout(() => setSettled(value), ms)
    return () => clearTimeout(t)
  }, [value, ms])
  return settled
}

function RuleDialog({ existing, trigger }: { existing?: LogMaskRule; trigger: ReactNode }) {
  const queryClient = useQueryClient()
  const [open, setOpen] = useState(false)
  const initial = () => ({ name: existing?.name ?? "", pattern: existing?.pattern ?? "", sample: "" })
  const [form, setForm] = useState(initial)
  const save = useMutation({
    mutationFn: () => {
      const body = { name: form.name, pattern: form.pattern }
      return existing ? api.put(`/log-masking/rules/${existing.id}`, body) : api.post("/log-masking/rules", body)
    },
    onSuccess: () => { setOpen(false); return queryClient.invalidateQueries({ queryKey }) },
  })
  const draft = useDebounced({ pattern: form.pattern, sample: form.sample })
  const preview = useQuery({
    queryKey: ["log-masking-preview", draft],
    queryFn: () => api.post<{ masked: string }>("/log-masking/preview", draft).then((r) => r.masked),
    enabled: open && draft.sample !== "",
    retry: false,
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    save.mutate()
  }
  return (
    <Dialog open={open} onOpenChange={(v) => { setOpen(v); save.reset(); if (v) setForm(initial()) }}>
      <DialogTrigger asChild>{trigger}</DialogTrigger>
      <DialogContent className="sm:max-w-xl">
        <form onSubmit={submit} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>{existing ? `Edit ${existing.name}` : "Add a masking rule"}</DialogTitle>
            <DialogDescription>
              Text the pattern matches is masked in every app's logs: live logs, build logs, Observability and what clusters store or send on.
              Clusters mask new lines with it once they pick up the change, in a minute or so.
            </DialogDescription>
          </DialogHeader>
          {save.error && <Alert variant="destructive"><AlertDescription>{save.error.message}</AlertDescription></Alert>}
          <div className="grid gap-2">
            <Label htmlFor="mask-name">Name</Label>
            <Input id="mask-name" required maxLength={80} placeholder="Internal service tokens" value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} />
          </div>
          <div className="grid gap-2">
            <Label htmlFor="mask-pattern">Pattern</Label>
            <Input id="mask-pattern" required className="font-mono text-xs" placeholder={String.raw`svc_tok_[A-Za-z0-9]{16,}`}
              value={form.pattern} onChange={(e) => setForm({ ...form, pattern: e.target.value })} />
            <p className="text-muted-foreground text-xs">
              A regular expression in RE2 syntax. To keep the text around the secret, name the secret part:{" "}
              <code className="font-mono">{String.raw`ssn=(?P<secret>\d+)`}</code> shows as <code className="font-mono">ssn=***</code>.
              Secrets of 8 characters or more keep their first 4.
            </p>
          </div>
          <div className="grid gap-2">
            <Label htmlFor="mask-sample">Try it</Label>
            <Textarea id="mask-sample" rows={3} className="font-mono text-xs" placeholder="Paste a log line"
              value={form.sample} onChange={(e) => setForm({ ...form, sample: e.target.value })} />
            {form.sample !== "" && (
              <pre className="bg-muted min-h-9 rounded-md px-3 py-2 font-mono text-xs whitespace-pre-wrap break-all">
                {preview.isError ? <span className="text-destructive">{preview.error.message}</span> : (preview.data ?? " ")}
              </pre>
            )}
            <p className="text-muted-foreground text-xs">Shows the line with the built-in rules, the saved rules and this one applied.</p>
          </div>
          <DialogFooter>
            <Button type="submit" disabled={save.isPending}>{existing ? "Save" : "Add rule"}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

// LogMaskingPage lists the patterns that mask secrets in apps' logs: the built-in ones,
// which are always on, and the ones operators add.
export function LogMaskingPage() {
  const queryClient = useQueryClient()
  const masking = useQuery({ queryKey, queryFn: () => api.get<LogMasking>("/log-masking") })
  const rules = masking.data?.rules ?? []
  const full = !!masking.data && rules.length >= masking.data.maxRules
  const add = <RuleDialog trigger={<Button disabled={full} title={full ? "Remove a rule before adding another" : undefined}><Plus /> Add rule</Button>} />
  return (
    <Page title="Log masking" description="Secrets in apps' logs are masked before anyone sees them or a cluster stores them." action={add}>
      {masking.isPending && <Skeleton className="h-24" />}
      {masking.isError && <ErrorNotice error={masking.error} />}
      {masking.data && (
        <div className="grid gap-6">
          <section className="grid gap-3">
            <h2 className="text-sm font-medium">Your rules</h2>
            {rules.length === 0 && (
              <EmptyState title="No rules of your own yet" body="Add a pattern for secrets the built-in rules don't know, such as your own services' tokens." action={add} />
            )}
            {rules.map((r) => (
              <Card key={r.id}>
                <CardHeader>
                  <CardTitle>{r.name}</CardTitle>
                  <CardDescription><code className="font-mono text-xs break-all">{r.pattern}</code></CardDescription>
                  <CardAction className="flex gap-1">
                    <RuleDialog existing={r} trigger={<Button variant="ghost" size="icon" aria-label={`Edit ${r.name}`}><Pencil /></Button>} />
                    <ConfirmDialog
                      trigger={<Button variant="ghost" size="icon" aria-label={`Delete ${r.name}`}><Trash2 /></Button>}
                      title={`Delete ${r.name}?`}
                      description="New log lines are no longer masked by it. Lines clusters already stored keep their masking."
                      confirmLabel="Delete"
                      onConfirm={() => api.delete(`/log-masking/rules/${r.id}`).then(() => queryClient.invalidateQueries({ queryKey }))}
                    />
                  </CardAction>
                </CardHeader>
              </Card>
            ))}
          </section>
          <section className="grid gap-3">
            <h2 className="text-sm font-medium">Built-in rules</h2>
            <Card>
              <CardContent className="divide-y p-0">
                {masking.data.builtins.map((b) => (
                  <div key={b.name} className="grid gap-1 px-4 py-3">
                    <div className="flex items-center gap-2 text-sm font-medium">
                      {b.name}
                      <Badge variant="secondary">Always on</Badge>
                    </div>
                    <div className="text-muted-foreground grid gap-0.5 font-mono text-xs break-all">
                      <span title={b.pattern}>{b.example}</span>
                      <span>→ {b.masked}</span>
                    </div>
                  </div>
                ))}
              </CardContent>
            </Card>
          </section>
        </div>
      )}
    </Page>
  )
}
