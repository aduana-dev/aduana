import { useMutation, useQueryClient } from "@tanstack/react-query"
import { Lock, Trash2 } from "lucide-react"
import { toast } from "@yusufceng1z/ding-react"

import { ConfirmDialog } from "@/components/name-dialog"
import { SettingsBlock, SettingsPane } from "@/components/settings-pane"
import { Button } from "@/components/ui/button"
import { Label } from "@/components/ui/label"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { api, type Environment } from "@/lib/api"

export interface Approval {
  requireApproval: boolean
  allowSelfApproval: boolean
  approveBaseUpdates: boolean
}

// values are the settings alone: what's read also holds the waiting requests.
const values = (a: Approval): Approval => ({ requireApproval: a.requireApproval, allowSelfApproval: a.allowSelfApproval, approveBaseUpdates: a.approveBaseUpdates })

function Locked({ permission }: { permission: string }) {
  return (
    <p className="text-muted-foreground flex items-center gap-1.5 text-xs">
      <Lock className="size-3.5" />Changing this needs the <code>{permission}</code> permission.
    </p>
  )
}

// EnvironmentGeneral holds deploy approval and deleting the environment, for people who
// manage it. Others see how approval is set.
export function EnvironmentGeneral({ base, env, approval, canManage, appCount, onDelete }: {
  base: string; env: Environment; approval?: Approval
  canManage: boolean; appCount?: number; onDelete: () => Promise<unknown>
}) {
  const queryClient = useQueryClient()
  const save = useMutation({
    mutationFn: (v: Approval) => api.put(`${base}/approval`, v),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["requests", base] }),
    onError: (e) => toast.error(e.message),
  })
  const removal = env.pullRequest
    ? `Its apps, secrets and volumes are removed from the cluster. It comes back if PR #${env.pullRequest.number} gets a new commit.`
    : "Everything aduana created for this environment is removed from the cluster. This can't be undone."
  return (
    <SettingsPane title="General" description={<>How changes reach <span className="text-foreground font-medium">{env.name}</span>.</>}>
      {env.pullRequest && (
        <p className="text-muted-foreground rounded-lg border border-dashed px-4 py-3 text-sm">
          A PR environment of {env.pullRequest.baseName}: it has the same access as {env.pullRequest.baseName}, and {env.pullRequest.baseName}&apos;s
          webhooks hear about its deploys.
        </p>
      )}
      <SettingsBlock title="Deploy approval" description="Deploys wait until someone with the app:approve permission approves them.">
        {!approval && <Skeleton className="h-14" />}
        {approval && (
          <fieldset disabled={!canManage || save.isPending} className="grid gap-3">
            <div className="flex items-center gap-3">
              <Switch id="req-approval" checked={approval.requireApproval}
                onCheckedChange={(v) => save.mutate({ ...values(approval), requireApproval: v })} />
              <Label htmlFor="req-approval">Require deploy approval</Label>
            </div>
            <div className="flex items-center gap-3">
              <Switch id="self-approval" checked={approval.allowSelfApproval} disabled={!approval.requireApproval}
                onCheckedChange={(v) => save.mutate({ ...values(approval), allowSelfApproval: v })} />
              <Label htmlFor="self-approval">Let people approve their own deploys</Label>
            </div>
            {approval.requireApproval && (
              <div className="flex items-start gap-3">
                <Switch id="base-approval" className="mt-0.5" checked={approval.approveBaseUpdates}
                  onCheckedChange={(v) => save.mutate({ ...values(approval), approveBaseUpdates: v })} />
                <Label htmlFor="base-approval" className="grid gap-1 font-normal">
                  <span className="font-medium">Base image updates need approval</span>
                  <span className="text-muted-foreground text-xs">Turn it off to let newer operating system packages go out without one. New code and automatic rebuilds still need it.</span>
                </Label>
              </div>
            )}
          </fieldset>
        )}
        {!canManage && <Locked permission="environment:manage" />}
      </SettingsBlock>
      {canManage && (
        <SettingsBlock tone="danger" title="Delete environment"
          description={!env.pullRequest && appCount !== 0
            ? (appCount === undefined ? "Checking for apps…" : "Delete this environment's apps first. An environment with apps can't be deleted.")
            : removal}>
          <div>
            <ConfirmDialog
              trigger={<Button variant="outline" size="sm" className="text-destructive hover:text-destructive" disabled={!env.pullRequest && appCount !== 0}><Trash2 /> Delete {env.name}</Button>}
              title={`Delete ${env.name}?`}
              description={removal}
              confirmLabel="Delete environment"
              onConfirm={onDelete}
            />
          </div>
        </SettingsBlock>
      )}
    </SettingsPane>
  )
}
