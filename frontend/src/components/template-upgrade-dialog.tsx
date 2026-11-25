import { useMutation, useQuery } from "@tanstack/react-query"
import { ArrowRight, Box, Plus, TriangleAlert } from "lucide-react"
import { useEffect, useMemo, useState, type FormEvent } from "react"
import { toast } from "@yusufceng1z/ding-react"

import { ServiceForm, imageTag, type ServiceInputs } from "@/components/deploy-template-dialog"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Skeleton } from "@/components/ui/skeleton"
import { ApiError, api, type UpgradeChange, type UpgradePlan, type VersionImportance } from "@/lib/api"
import { cn } from "@/lib/utils"

export const importanceStyle: Record<VersionImportance, string> = {
  normal: "border-border text-muted-foreground",
  recommended: "border-violet-500/50 bg-violet-500/10 text-violet-700 dark:text-violet-300",
  urgent: "border-destructive/50 bg-destructive/10 text-destructive",
}

// TemplateUpgradeDialog reviews what a newer version of a template changes on the apps one
// deploy made, and saves the chosen changes as changes to apply.
export function TemplateUpgradeDialog({ instanceId, envBase, onClose, onDone }: {
  instanceId: string | null; envBase: string; onClose: () => void; onDone: () => void
}) {
  return (
    <Dialog open={!!instanceId} onOpenChange={(v) => !v && onClose()}>
      <DialogContent className="flex max-h-[90vh] flex-col sm:max-w-3xl">
        {instanceId && <UpgradeForm key={instanceId} instanceId={instanceId} envBase={envBase} onClose={onClose} onDone={onDone} />}
      </DialogContent>
    </Dialog>
  )
}

function shown(c: UpgradeChange, side: "from" | "to") {
  if (side === "to" && c.generated) return "Generated"
  if (c.secret) return side === "from" ? "" : "Secret"
  const v = side === "from" ? c.from : c.to
  return v === "" ? "None" : v
}

function UpgradeForm({ instanceId, envBase, onClose, onDone }: { instanceId: string; envBase: string; onClose: () => void; onDone: () => void }) {
  const path = `${envBase}/template-instances/${instanceId}/upgrade`
  const plan = useQuery({ queryKey: ["template-upgrade", instanceId], queryFn: () => api.get<UpgradePlan>(path) })
  const [take, setTake] = useState<Record<string, Set<string>>>({})
  const [values, setValues] = useState<Record<string, Record<string, string>>>({})
  const [newApps, setNewApps] = useState<Record<string, ServiceInputs>>({})
  const [flags, setFlags] = useState<{ service: string; name: string }[]>([])
  const p = plan.data
  useEffect(() => {
    if (!p) return
    setTake(Object.fromEntries(p.services.map((s) => [s.key, new Set(s.changes.filter((c) => c.proposed).map((c) => c.key))])))
    setNewApps(Object.fromEntries(p.services.filter((s) => s.status === "new" && s.service).map((s) => [s.key,
      { name: s.service!.name, tag: imageTag(s.service!.image), branch: s.service!.repo?.branch ?? "", variables: {} }])))
  }, [p])
  const toggle = (svc: string, key: string, on: boolean) => setTake((cur) => {
    const next = new Set(cur[svc]); if (on) next.add(key); else next.delete(key)
    return { ...cur, [svc]: next }
  })
  const counted = useMemo(() => Object.values(take).reduce((n, s) => n + s.size, 0) + Object.keys(newApps).length, [take, newApps])

  const submit = useMutation({
    mutationFn: () => api.post(path, {
      to: p!.to,
      take: Object.fromEntries(Object.entries(take).map(([k, v]) => [k, [...v]])),
      inputs: {
        ...Object.fromEntries(Object.entries(values).map(([k, v]) => [k, { variables: v }])),
        ...newApps,
      },
    }),
    onSuccess: () => {
      toast.success(`Saved the changes from ${p!.template} v${p!.to}. Apply them to deploy.`)
      onDone()
      onClose()
    },
    onError: (e) => {
      if (e instanceof ApiError && e.body?.inputs) setFlags(((e.body.inputs as { missing?: { service: string; name: string }[] }).missing) ?? [])
      toast.error(e.message)
    },
  })
  const onSubmit = (e: FormEvent) => { e.preventDefault(); submit.mutate() }

  return (
    <form onSubmit={onSubmit} className="flex min-h-0 flex-col gap-4">
      <DialogHeader>
        <DialogTitle className="flex items-center gap-2">
          {p ? <>Upgrade {p.template} from v{p.from} to v{p.to}</> : "Upgrade"}
          {p && p.importance !== "normal" && <Badge variant="outline" className={cn("capitalize", importanceStyle[p.importance])}>{p.importance}</Badge>}
        </DialogTitle>
        <DialogDescription>
          Changes the template made that your apps didn't are ticked. Where you changed a setting too, you choose. Nothing deploys until you apply the changes.
        </DialogDescription>
      </DialogHeader>
      <div className="-mx-6 grid min-h-0 gap-4 overflow-y-auto px-6">
        {plan.isPending && <Skeleton className="h-40" />}
        {p?.notes && <p className="bg-muted/50 rounded-md border px-3 py-2 text-sm whitespace-pre-line">{p.notes}</p>}
        {p?.services.map((s) => (
          <section key={s.key} className="grid gap-3 rounded-xl border p-4">
            <div className="flex items-center gap-2 text-sm">
              {s.status === "new" ? <Plus className="size-4 text-violet-500" /> : <Box className="text-muted-foreground size-4" />}
              <span className="font-medium">{s.name}</span>
              <span className="text-muted-foreground text-xs">
                {s.status === "new" ? "New in this version: added as a new app"
                  : s.status === "removed" ? "The template no longer has it. The app stays"
                  : s.status === "missing" ? "Its app was deleted, so it's left out"
                  : s.changes.length === 0 ? "Nothing to change" : `${s.changes.length} ${s.changes.length === 1 ? "change" : "changes"}`}
              </span>
            </div>
            {s.status === "new" && s.service && newApps[s.key] && (
              <ServiceForm service={s.service} inputs={newApps[s.key]} taken={false}
                onChange={(c) => setNewApps((cur) => ({ ...cur, [s.key]: { ...cur[s.key], ...c } }))}
                flagged={(n) => flags.some((f) => f.service === s.key && f.name === n)} />
            )}
            {s.changes.map((c) => (
              <div key={c.key} className={cn("grid gap-2 rounded-md border px-3 py-2", c.conflict && "border-amber-500/40")}>
                <label className="flex items-start gap-3">
                  <Checkbox className="mt-0.5" checked={!!take[s.key]?.has(c.key)} onCheckedChange={(v) => toggle(s.key, c.key, v === true)} />
                  <span className="grid min-w-0 flex-1 gap-1">
                    <span className="flex flex-wrap items-center gap-2 text-sm">
                      <span className={cn(c.kind !== "setting" && "font-mono text-xs")}>{c.label}</span>
                      {c.kind === "add" && <Badge variant="secondary">New variable</Badge>}
                      {c.kind === "remove" && <Badge variant="secondary">Removed from the template</Badge>}
                      {c.conflict && <Badge variant="outline" className="border-amber-500/50 text-amber-600 dark:text-amber-400"><TriangleAlert /> You changed it too</Badge>}
                    </span>
                    {c.kind !== "add" && c.kind !== "remove" && (
                      <span className="text-muted-foreground flex min-w-0 items-center gap-2 font-mono text-xs">
                        <span className="truncate" title={shown(c, "from")}>{shown(c, "from")}</span>
                        <ArrowRight className="size-3.5 shrink-0" />
                        <span className="text-foreground truncate" title={shown(c, "to")}>{shown(c, "to")}</span>
                      </span>
                    )}
                    {c.kind === "remove" && <span className="text-muted-foreground font-mono text-xs">Ticked, the app's variable is removed: {c.from}</span>}
                    {c.kind === "add" && !c.required && <span className="text-muted-foreground font-mono text-xs">{shown(c, "to")}</span>}
                    {c.description && <span className="text-muted-foreground text-xs">{c.description}</span>}
                  </span>
                </label>
                {c.kind === "add" && c.required && take[s.key]?.has(c.key) && (
                  <Input placeholder="Value" type={c.secret ? "password" : "text"} autoComplete="off" value={values[s.key]?.[c.key] ?? ""}
                    aria-invalid={flags.some((f) => f.service === s.key && f.name === c.key)}
                    onChange={(e) => setValues((cur) => ({ ...cur, [s.key]: { ...cur[s.key], [c.key]: e.target.value } }))} />
                )}
              </div>
            ))}
          </section>
        ))}
      </div>
      <DialogFooter>
        <Button type="button" variant="outline" onClick={onClose}>Cancel</Button>
        <Button type="submit" disabled={!p || submit.isPending}>
          {counted === 0 ? `Mark v${p?.to ?? ""} as taken` : `Save ${counted} ${counted === 1 ? "change" : "changes"}`}
        </Button>
      </DialogFooter>
    </form>
  )
}
