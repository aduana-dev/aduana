import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { ExternalLink, GitPullRequest } from "lucide-react"
import { useEffect, useState } from "react"

import { InfoTip } from "@/components/info-tip"
import { Badge } from "@/components/ui/badge"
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
  const [max, setMax] = useState("1")
  const [comment, setComment] = useState(true)
  const [ignored, setIgnored] = useState("")
  const ruleKey = JSON.stringify(v?.rule ?? null) + (v?.branches.join(",") ?? "")
  useEffect(() => {
    if (!v) return
    const r = v.rule
    setEnabled(r?.enabled ?? false)
    setBranch(r?.targetBranch ?? (v.branches.includes("main") ? "main" : v.branches[0] ?? ""))
    setMax(String(r?.maxEnvironments ?? 1))
    setComment(r?.commentOnPr ?? true)
    setIgnored(r?.ignoredAuthors.join(", ") ?? "")
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [ruleKey])
  type Draft = { enabled: boolean; branch: string; max: string; comment: boolean; ignored: string }
  const draft: Draft = { enabled, branch, max, comment, ignored }
  const authors = (list: string) => list.split(",").map((a) => a.trim()).filter(Boolean)
  const save = useMutation({
    mutationFn: (d: Draft) => api.put<PRRuleView>(`${base}/pr-environments`, {
      enabled: d.enabled, targetBranch: d.branch.trim(), maxEnvironments: Number(d.max) || 1, commentOnPr: d.comment,
      ignoredAuthors: authors(d.ignored),
    }),
    onSuccess: async (next) => {
      queryClient.setQueryData(["pr-rule", base], next)
      await queryClient.invalidateQueries({ queryKey: ["environments", projectId] })
    },
  })
  // Switches save as they're flipped; text fields save when focus leaves them or on Enter,
  // and only when they differ from what's saved. A rule needs a branch to save.
  const commit = (patch: Partial<Draft> = {}) => {
    const d = { ...draft, ...patch }
    const r = v?.rule
    const same = r && r.enabled === d.enabled && r.targetBranch === d.branch.trim() && r.maxEnvironments === (Number(d.max) || 1) &&
      r.commentOnPr === d.comment && r.ignoredAuthors.join(",") === authors(d.ignored).join(",")
    if (!canManage || same || !d.branch.trim()) return
    save.mutate(d)
  }
  const onKeyDown = (e: React.KeyboardEvent) => { if (e.key === "Enter") { e.preventDefault(); commit() } }
  const open = v?.pullRequests.filter((p) => p.status !== "closed") ?? []
  return (
    <div className="grid gap-3 border-t pt-4">
      <div className="flex items-center gap-2">
        <h3 className="flex items-center gap-2 text-sm font-medium"><GitPullRequest className="size-4" />PR environments</h3>
        <InfoTip>
          Each open pull request into the branch gets its own copy of this environment, removed when the PR is merged or closed. Apps
          that build from the branch build the PR instead. Drafts, forks and bots get none. The Git webhook should send pull request
          events so changes show up at once.
        </InfoTip>
      </div>
      {view.isPending && <Skeleton className="h-24" />}
      {view.isError && <p className="text-destructive text-xs">{view.error.message}</p>}
      {v && v.branches.length === 0 && !v.rule && (
        <p className="text-muted-foreground rounded-md border border-dashed px-3 py-2 text-xs">
          None of this environment&apos;s apps build from a repo, so there&apos;s nothing a pull request could change.
        </p>
      )}
      {v && (v.branches.length > 0 || v.rule) && (
        <div className="grid gap-3">
          <fieldset disabled={!canManage} className="grid gap-3">
            <div className="flex items-center gap-3">
              <Switch id="pr-enabled" checked={enabled} onCheckedChange={(on) => { setEnabled(on); commit({ enabled: on }) }} />
              <Label htmlFor="pr-enabled">Preview environments</Label>
            </div>
            <div className="grid items-end gap-3 sm:grid-cols-[minmax(0,1fr)_6rem_auto]">
              <div className="grid gap-1.5">
                <Label htmlFor="pr-branch" className="text-xs">For pull requests into</Label>
                <Input id="pr-branch" list="pr-branches" required value={branch} onChange={(e) => setBranch(e.target.value)} onBlur={() => commit()} onKeyDown={onKeyDown} placeholder="main" />
                <datalist id="pr-branches">{v.branches.map((b) => <option key={b} value={b} />)}</datalist>
              </div>
              <div className="grid gap-1.5">
                <Label htmlFor="pr-max" className="text-xs">At most</Label>
                <Input id="pr-max" type="number" min={1} max={50} value={max} onChange={(e) => setMax(e.target.value)} onBlur={() => commit()} onKeyDown={onKeyDown} />
              </div>
              <div className="flex h-8 items-center gap-2">
                <Switch id="pr-comment" checked={comment} onCheckedChange={(on) => { setComment(on); commit({ comment: on }) }} />
                <Label htmlFor="pr-comment">Allow comments</Label>
                <InfoTip>Comment on each pull request with its preview environment&apos;s URLs.</InfoTip>
              </div>
            </div>
            <div className="grid gap-1.5">
              <div className="flex items-center gap-1.5">
                <Label htmlFor="pr-ignored" className="text-xs">Ignore pull requests by</Label>
                <InfoTip>Bots the Git server marks as such are always ignored.</InfoTip>
              </div>
              <Input id="pr-ignored" value={ignored} onChange={(e) => setIgnored(e.target.value)} onBlur={() => commit()} onKeyDown={onKeyDown} placeholder="Logins, separated by commas" />
            </div>
          </fieldset>
          {v.rule && v.triggerApps.length > 0 && (
            <p className="text-muted-foreground text-xs">
              Built from the PR: {v.triggerApps.map((a) => `${a.name} (${a.repo})${a.deployed ? "" : ", not running here so left out"}`).join(", ")}.
            </p>
          )}
          {v.rule?.lastError && <p className="text-destructive text-xs">{v.rule.lastError}</p>}
          {save.error && <p className="text-destructive text-xs">{save.error.message}</p>}
          {save.isPending && <p className="text-muted-foreground text-xs">Saving…</p>}
          {!canManage && <p className="text-muted-foreground text-xs">Changing this needs the environment:manage permission.</p>}
        </div>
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
