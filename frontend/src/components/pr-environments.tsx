import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { ExternalLink, GitPullRequest } from "lucide-react"
import { useEffect, useState, type FormEvent } from "react"

import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { api, type PRRuleView, type TrackedPullRequest } from "@/lib/api"

const statusLabel: Record<TrackedPullRequest["status"], string> = {
  active: "Running",
  skipped: "Waiting",
  dismissed: "Deleted",
  closed: "Closed",
}

// PREnvironmentSettings sets up PR environments for one environment: a copy of it for each
// open pull request against a branch its repo apps build from.
export function PREnvironmentSettings({ base, projectId, canManage }: { base: string; projectId: string; canManage: boolean }) {
  const queryClient = useQueryClient()
  const view = useQuery({ queryKey: ["pr-rule", base], queryFn: () => api.get<PRRuleView>(`${base}/pr-environments`), refetchInterval: 15_000 })
  const v = view.data
  const [enabled, setEnabled] = useState(false)
  const [branch, setBranch] = useState("")
  const [max, setMax] = useState("5")
  const [comment, setComment] = useState(true)
  const [ignored, setIgnored] = useState("")
  const ruleKey = JSON.stringify(v?.rule ?? null) + (v?.branches.join(",") ?? "")
  useEffect(() => {
    if (!v) return
    const r = v.rule
    setEnabled(r?.enabled ?? false)
    setBranch(r?.targetBranch ?? (v.branches.includes("main") ? "main" : v.branches[0] ?? ""))
    setMax(String(r?.maxEnvironments ?? 5))
    setComment(r?.commentOnPr ?? true)
    setIgnored(r?.ignoredAuthors.join(", ") ?? "")
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [ruleKey])
  const save = useMutation({
    mutationFn: () => api.put<PRRuleView>(`${base}/pr-environments`, {
      enabled, targetBranch: branch.trim(), maxEnvironments: Number(max) || 5, commentOnPr: comment,
      ignoredAuthors: ignored.split(",").map((a) => a.trim()).filter(Boolean),
    }),
    onSuccess: async (next) => {
      queryClient.setQueryData(["pr-rule", base], next)
      await queryClient.invalidateQueries({ queryKey: ["environments", projectId] })
    },
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    save.mutate()
  }
  const open = v?.pullRequests.filter((p) => p.status !== "closed") ?? []
  return (
    <div className="grid gap-3 border-t pt-4">
      <div className="grid gap-1">
        <h3 className="flex items-center gap-2 text-sm font-medium"><GitPullRequest className="size-4" />PR environments</h3>
        <p className="text-muted-foreground text-xs leading-relaxed">
          Each open pull request against the branch gets its own copy of this environment. Apps that build from that branch build the
          PR&apos;s branch instead; every other app runs what runs here. Drafts, forks and bots get none. A copy is removed when its PR is
          merged or closed.
        </p>
      </div>
      {view.isPending && <Skeleton className="h-24" />}
      {view.isError && <p className="text-destructive text-xs">{view.error.message}</p>}
      {v && v.branches.length === 0 && !v.rule && (
        <p className="text-muted-foreground rounded-md border border-dashed px-3 py-2 text-xs">
          None of this environment&apos;s apps build from a repo, so there&apos;s nothing a pull request could change.
        </p>
      )}
      {v && (v.branches.length > 0 || v.rule) && (
        <form onSubmit={submit} className="grid gap-3">
          <fieldset disabled={!canManage || save.isPending} className="grid gap-3">
            <div className="flex items-center gap-3">
              <Switch id="pr-enabled" checked={enabled} onCheckedChange={setEnabled} />
              <Label htmlFor="pr-enabled">Create PR environments</Label>
            </div>
            <div className="grid grid-cols-[1fr_6rem] gap-3">
              <div className="grid gap-1.5">
                <Label htmlFor="pr-branch" className="text-xs">For pull requests into</Label>
                <Input id="pr-branch" list="pr-branches" required value={branch} onChange={(e) => setBranch(e.target.value)} placeholder="main" />
                <datalist id="pr-branches">{v.branches.map((b) => <option key={b} value={b} />)}</datalist>
              </div>
              <div className="grid gap-1.5">
                <Label htmlFor="pr-max" className="text-xs">At most</Label>
                <Input id="pr-max" type="number" min={1} max={50} value={max} onChange={(e) => setMax(e.target.value)} />
              </div>
            </div>
            <div className="grid gap-1.5">
              <Label htmlFor="pr-ignored" className="text-xs">Ignore pull requests by</Label>
              <Input id="pr-ignored" value={ignored} onChange={(e) => setIgnored(e.target.value)} placeholder="Logins, separated by commas" />
              <p className="text-muted-foreground text-xs">Bots the Git server marks as such are always ignored.</p>
            </div>
            <div className="flex items-center gap-3">
              <Switch id="pr-comment" checked={comment} onCheckedChange={setComment} />
              <Label htmlFor="pr-comment">Comment on the pull request with its URLs</Label>
            </div>
          </fieldset>
          {v.rule && v.triggerApps.length > 0 && (
            <p className="text-muted-foreground text-xs">
              Built from the PR: {v.triggerApps.map((a) => `${a.name} (${a.repo})${a.deployed ? "" : ", not running here so left out"}`).join(", ")}.
            </p>
          )}
          {v.rule?.lastError && <p className="text-destructive text-xs">{v.rule.lastError}</p>}
          {save.error && <p className="text-destructive text-xs">{save.error.message}</p>}
          {canManage ? (
            <div className="flex items-center gap-3">
              <Button type="submit" size="sm" disabled={save.isPending || !branch.trim()}>Save</Button>
              <span className="text-muted-foreground text-xs">The Git connection&apos;s webhook should send pull request events, so changes show up at once.</span>
            </div>
          ) : (
            <p className="text-muted-foreground text-xs">Changing this needs the environment:manage permission.</p>
          )}
        </form>
      )}
      {open.length > 0 && (
        <ul className="grid gap-1.5">
          {open.map((p) => (
            <li key={p.id} className="flex items-start gap-2 rounded-md border px-3 py-2 text-xs">
              <Badge variant={p.status === "active" ? "secondary" : "outline"} className="shrink-0">{statusLabel[p.status]}</Badge>
              <div className="grid min-w-0 gap-0.5">
                <a href={p.url} target="_blank" rel="noreferrer" className="flex items-center gap-1 truncate font-medium hover:underline">
                  #{p.number} {p.title} <ExternalLink className="size-3 shrink-0" />
                </a>
                <span className="text-muted-foreground truncate">{p.repo} · {p.headBranch} · {p.author}</span>
                {p.status !== "active" && p.reason && <span className="text-muted-foreground">{p.reason}</span>}
                {p.commentError && <span className="text-destructive">{p.commentError}</span>}
              </div>
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}
