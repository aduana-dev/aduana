import { useMutation } from "@tanstack/react-query"
import { Search } from "lucide-react"
import { Spinner } from "@/components/ui/spinner"
import { useEffect, useState, type ReactNode } from "react"

import { RadioCards } from "@/components/deploy-strategy-settings"
import { InfoTip } from "@/components/info-tip"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Switch } from "@/components/ui/switch"
import {
  api, defaultAutoDeploy,
  type AutoDeployCheck, type AutoDeployKind, type AutoDeployPolicy, type AutoDeployStatus, type SemverLevel,
} from "@/lib/api"
import { timeAgo } from "@/lib/utils"

const kinds: { value: AutoDeployKind; title: string; description: string }[] = [
  { value: "semver", title: "Version numbers", description: "Tags like 1.4.2, v2.0.0 or 1.5.0-rc.1, compared as semantic versions." },
  { value: "alphabetical", title: "Alphabetical", description: "The last tag in alphabetical order, such as dates: main-20261116." },
  { value: "numeric", title: "Numeric", description: "The highest number, such as build numbers: 120 comes after 99." },
]

const levels: { value: SemverLevel; title: string; description: string }[] = [
  { value: "patch", title: "Patch", description: "1.4.2 → 1.4.9. Never a new minor or major version." },
  { value: "minor", title: "Minor", description: "1.4.2 → 1.9.0. Never a new major version." },
  { value: "major", title: "Major", description: "1.4.2 → 2.0.0. Any newer version." },
]

const outcomes: { value: "pending" | "now"; title: string; description: string }[] = [
  { value: "pending", title: "Add as a pending change", description: "It waits in Apply changes until someone deploys it." },
  { value: "now", title: "Deploy right away", description: "It deploys on its own, or asks for approval where approval is on." },
]

function Field({ id, label, hint, children }: { id: string; label: string; hint?: ReactNode; children: ReactNode }) {
  return (
    <div className="grid content-start gap-2">
      <div className="flex items-center gap-1.5">
        <Label htmlFor={id} className="text-muted-foreground text-xs">{label}</Label>
        {hint && <InfoTip>{hint}</InfoTip>}
      </div>
      {children}
    </div>
  )
}

// AutoDeployFields edits a policy. Text fields report each keystroke through onChange and
// call onCommit when they lose focus or on Enter, so callers that save can wait for that.
export function AutoDeployFields({ value, onChange, onCommit, canDeploy }: {
  value: AutoDeployPolicy
  onChange: (p: AutoDeployPolicy) => void
  onCommit?: (p: AutoDeployPolicy) => void
  canDeploy: boolean
}) {
  const pick = (next: AutoDeployPolicy) => { onChange(next); onCommit?.(next) }
  const commitText = () => onCommit?.(value)
  const onKeyDown = (e: React.KeyboardEvent) => { if (e.key === "Enter") { e.preventDefault(); commitText() } }
  return (
    <div className="@container grid gap-5">
      <RadioCards label="Tag ordering" value={value.policy} onChange={(policy) => pick({ ...value, policy })} options={kinds} />
      {value.policy === "semver" && (
        <div className="grid gap-2">
          <span className="text-muted-foreground text-xs">Follow updates up to</span>
          <RadioCards label="Updates to follow" value={value.semverLevel} onChange={(semverLevel) => pick({ ...value, semverLevel })} options={levels} />
        </div>
      )}
      <div className="grid gap-4 @lg:grid-cols-2">
        {value.policy === "semver" && (
          <Field id="auto-prerelease" label="Pre-releases (optional)"
            hint={<>Matches the part after the dash, with * as a wildcard: <code>rc.*</code>, <code>alpha*</code>, <code>preview.*</code>. Empty follows stable versions only. Bump the version on each build: tags that differ only by commit can't be ordered.</>}>
            <Input id="auto-prerelease" className="font-mono text-xs" placeholder="rc.*" value={value.prerelease}
              onChange={(e) => onChange({ ...value, prerelease: e.target.value })} onBlur={commitText} onKeyDown={onKeyDown} />
          </Field>
        )}
        <Field id="auto-filter" label={value.policy === "semver" ? "Tag filter (optional)" : "Tag filter"}
          hint={value.policy === "semver"
            ? <>A regular expression tags must match, such as <code>^1\.</code> to stay on version 1.</>
            : <>A regular expression tags must match, such as <code>^main-</code>. With a capture group, only that part is compared: <code>{"^build-(\\d+)$"}</code>.{value.policy === "alphabetical" && !value.tagFilter && " Without a filter, tags such as latest count too."}</>}>
          <Input id="auto-filter" className="font-mono text-xs" placeholder={value.policy === "numeric" ? "^build-(\\d+)$" : value.policy === "alphabetical" ? "^main-" : "^1\\."}
            value={value.tagFilter} onChange={(e) => onChange({ ...value, tagFilter: e.target.value })} onBlur={commitText} onKeyDown={onKeyDown} />
        </Field>
      </div>
      <div className="grid gap-2">
        <span className="text-muted-foreground text-xs">When a newer tag is found</span>
        <RadioCards label="When a newer tag is found" className="@lg:grid-cols-2" value={value.deployNow ? "now" : "pending"}
          onChange={(v) => pick({ ...value, deployNow: v === "now" })}
          options={outcomes.map((o) => o.value === "now" && !canDeploy
            ? { ...o, disabled: true, description: "You need permission to deploy to choose this." }
            : o)} />
      </div>
    </div>
  )
}

function checkQuery(p: AutoDeployPolicy) {
  return new URLSearchParams({ policy: p.policy, semverLevel: p.semverLevel, prerelease: p.prerelease, tagFilter: p.tagFilter }).toString()
}

// AutoDeploySettings is the Auto-deploy setting of an image app. Choices save at once, text
// when its field loses focus. The app follows the policy once it's deployed, so nothing is
// picked while someone is still choosing.
export function AutoDeploySettings({ base, status, canWrite, canDeploy, onSaved }: {
  base: string // The app's API path
  status?: AutoDeployStatus
  canWrite: boolean
  canDeploy: boolean
  onSaved: () => void
}) {
  const [enabled, setEnabled] = useState(!!status)
  const [draft, setDraft] = useState<AutoDeployPolicy>(status ?? defaultAutoDeploy)
  const server = status ? JSON.stringify(policyOf(status)) : ""
  const [saved, setSaved] = useState<string>(server)
  // Take changes made elsewhere, such as a discard from the canvas.
  useEffect(() => {
    setSaved(server)
    setEnabled(!!server)
    if (server) setDraft(JSON.parse(server) as AutoDeployPolicy)
  }, [server])
  const save = useMutation({
    mutationFn: (body: { enabled: boolean } & Partial<AutoDeployPolicy>) => api.put(`${base}/auto-deploy`, body),
    onSuccess: (_, body) => { setSaved(body.enabled ? JSON.stringify(policyOf(body as AutoDeployPolicy)) : ""); onSaved() },
  })
  const check = useMutation({
    mutationFn: (p: AutoDeployPolicy) => api.get<AutoDeployCheck>(`${base}/auto-deploy/check?${checkQuery(p)}`),
  })
  const commit = (p: AutoDeployPolicy) => {
    if (!canWrite || JSON.stringify(policyOf(p)) === saved) return
    save.mutate({ enabled: true, ...policyOf(p) })
  }
  const toggle = (on: boolean) => {
    setEnabled(on)
    check.reset()
    if (on) commit(draft)
    else if (saved) save.mutate({ enabled: false })
  }

  return (
    <div className="grid gap-4">
      <div className="flex items-start gap-3 rounded-lg border p-3">
        <Switch id="auto-deploy" checked={enabled} disabled={!canWrite} onCheckedChange={toggle} className="mt-0.5" />
        <Label htmlFor="auto-deploy" className="grid gap-1 font-normal">
          <span>Follow new image versions</span>
          <span className="text-muted-foreground text-xs">Checks the registry every 30 seconds for a newer tag of this image. Starts, stops or changes once you deploy it.</span>
        </Label>
      </div>
      {enabled && (
        <fieldset disabled={!canWrite} className="grid gap-5 rounded-lg border p-4">
          <AutoDeployFields value={draft} onChange={setDraft} onCommit={commit} canDeploy={canDeploy} />
          {save.error && <Alert variant="destructive"><AlertDescription>{save.error.message}</AlertDescription></Alert>}
          <div className="grid gap-3 border-t pt-4">
            <div className="flex flex-wrap items-center gap-3">
              <Button type="button" variant="outline" size="sm" disabled={check.isPending} onClick={() => check.mutate(draft)}>
                {check.isPending ? <Spinner /> : <Search />}Check now
              </Button>
              <span className="text-muted-foreground text-xs">
                {save.isPending ? "Saving…" : status?.waiting ? "Not live until you deploy it" : status?.lastCheckedAt ? `Last checked ${timeAgo(status.lastCheckedAt)}` : "Not checked yet"}
                {status?.lastOfferedTag && ` · last found ${status.lastOfferedTag}`}
              </span>
            </div>
            {status?.lastError && !check.data && (
              <p className="text-destructive text-xs leading-relaxed break-words">The last check failed: {status.lastError}</p>
            )}
            {check.error && <Alert variant="destructive"><AlertDescription>{check.error.message}</AlertDescription></Alert>}
            {check.data && <CheckResult result={check.data} />}
          </div>
        </fieldset>
      )}
    </div>
  )
}

function CheckResult({ result }: { result: AutoDeployCheck }) {
  if (result.error) return <p className="text-destructive text-xs leading-relaxed break-words">{result.error}</p>
  return (
    <div className="grid gap-2 text-xs">
      <p>
        {result.picked
          ? <>Would move from <code className="font-mono">{result.current}</code> to <code className="font-mono font-medium">{result.picked}</code>.</>
          : <>Nothing newer than <code className="font-mono">{result.current}</code> matches.</>}
      </p>
      {result.matching.length > 0 && (
        <div className="flex flex-wrap items-center gap-1.5">
          <span className="text-muted-foreground">Matching tags, newest first:</span>
          {result.matching.map((t) => (
            <Badge key={t} variant={t === result.picked ? "default" : t === result.current ? "secondary" : "outline"} className="font-mono">{t}</Badge>
          ))}
        </div>
      )}
    </div>
  )
}

function policyOf(p: AutoDeployPolicy): AutoDeployPolicy {
  return { policy: p.policy, semverLevel: p.semverLevel, prerelease: p.prerelease.trim(), tagFilter: p.tagFilter.trim(), deployNow: p.deployNow }
}
