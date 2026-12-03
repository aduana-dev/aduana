import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Lock, Trash2 } from "lucide-react"
import { toast } from "@yusufceng1z/ding-react"

import { ConfirmDialog } from "@/components/name-dialog"
import { SettingsBlock, SettingsPane } from "@/components/settings-pane"
import { Button } from "@/components/ui/button"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { api, type Environment, type SecurityGate } from "@/lib/api"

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
  base: string; env: Environment; approval?: { requireApproval: boolean; allowSelfApproval: boolean }
  canManage: boolean; appCount?: number; onDelete: () => Promise<unknown>
}) {
  const queryClient = useQueryClient()
  const save = useMutation({
    mutationFn: (v: { requireApproval: boolean; allowSelfApproval: boolean }) => api.put(`${base}/approval`, v),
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
                onCheckedChange={(v) => save.mutate({ requireApproval: v, allowSelfApproval: approval.allowSelfApproval })} />
              <Label htmlFor="req-approval">Require deploy approval</Label>
            </div>
            <div className="flex items-center gap-3">
              <Switch id="self-approval" checked={approval.allowSelfApproval} disabled={!approval.requireApproval}
                onCheckedChange={(v) => save.mutate({ requireApproval: approval.requireApproval, allowSelfApproval: v })} />
              <Label htmlFor="self-approval">Let people approve their own deploys</Label>
            </div>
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

// EnvironmentSecurityGate is the environment's security gate, which everyone can read and
// only people with environment:security change.
export function EnvironmentSecurityGate({ base, canSecure }: { base: string; canSecure: boolean }) {
  const queryClient = useQueryClient()
  const gate = useQuery({ queryKey: ["security-gate", base], queryFn: () => api.get<SecurityGate>(`${base}/security-gate`) })
  const saveGate = useMutation({
    mutationFn: (v: Omit<SecurityGate, "available">) => api.put<SecurityGate>(`${base}/security-gate`, v),
    onSuccess: (g) => queryClient.setQueryData(["security-gate", base], g),
    onError: (e) => toast.error(e.message),
  })
  const g = gate.data
  const setGate = (patch: Partial<Omit<SecurityGate, "available">>) => g && saveGate.mutate({
    blockVulnerabilities: g.blockVulnerabilities, minSeverity: g.minSeverity, blockSecrets: g.blockSecrets, ...patch,
  })
  const locked = !canSecure || !g?.available || saveGate.isPending
  return (
    <SettingsPane title="Security gate"
      description="New images are scanned before they deploy here, and refused if the scan finds what you block. Rollbacks aren't checked.">
      {gate.isPending && <Skeleton className="h-24" />}
      {gate.isError && <p className="text-destructive text-sm">{gate.error.message}</p>}
      {g && (
        <SettingsBlock title="What to block">
          {!g.available && <p className="text-muted-foreground rounded-md border border-dashed px-3 py-2 text-xs">Scanning is off on this platform, so the gate can&apos;t check anything.</p>}
          <div className="flex flex-wrap items-center gap-3">
            <Switch id="gate-vulns" checked={g.blockVulnerabilities} disabled={locked}
              onCheckedChange={(v) => setGate({ blockVulnerabilities: v })} />
            <Label htmlFor="gate-vulns">Block known vulnerabilities</Label>
            <Select value={g.minSeverity} disabled={locked || !g.blockVulnerabilities}
              onValueChange={(v) => setGate({ minSeverity: v as SecurityGate["minSeverity"] })}>
              <SelectTrigger size="sm" className="ml-auto w-40" aria-label="Lowest severity to block"><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectGroup>
                  <SelectItem value="critical">Critical</SelectItem>
                  <SelectItem value="high">High or worse</SelectItem>
                  <SelectItem value="medium">Medium or worse</SelectItem>
                  <SelectItem value="low">Low or worse</SelectItem>
                </SelectGroup>
              </SelectContent>
            </Select>
          </div>
          <div className="flex items-center gap-3">
            <Switch id="gate-secrets" checked={g.blockSecrets} disabled={locked}
              onCheckedChange={(v) => setGate({ blockSecrets: v })} />
            <Label htmlFor="gate-secrets">Block images with secrets in their files</Label>
          </div>
          {!canSecure && <Locked permission="environment:security" />}
        </SettingsBlock>
      )}
    </SettingsPane>
  )
}
