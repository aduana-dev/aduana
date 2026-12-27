import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { toast } from "@yusufceng1z/ding-react"
import { ChevronDown, ChevronRight, EyeOff, ExternalLink, History, KeyRound, Lock, RefreshCw, Search, ShieldAlert, ShieldCheck, ShieldQuestion, ShieldX, Undo2 } from "lucide-react"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { Spinner } from "@/components/ui/spinner"
import { useMemo, useState, type ReactNode } from "react"

import { ConfirmDialog } from "@/components/name-dialog"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { Textarea } from "@/components/ui/textarea"
import { api, severities, type Build, type Finding, type FindingIgnoreRecord, type ScanSummary, type SecurityGate, type Severity } from "@/lib/api"
import { fixLabel, notBlockingReason } from "@/lib/base-image"
import { cn, timeAgo } from "@/lib/utils"

export const severityStyle: Record<Severity, string> = {
  critical: "border-destructive/30 bg-destructive/10 text-destructive",
  high: "border-ctp-peach/30 bg-ctp-peach/10 text-ctp-peach",
  medium: "border-warning/30 bg-warning/10 text-warning",
  low: "border-border bg-muted text-muted-foreground",
  unknown: "text-muted-foreground",
}

export const severityIcon: Record<Severity, string> = {
  critical: "text-destructive",
  high: "text-ctp-peach",
  medium: "text-warning",
  low: "text-muted-foreground",
  unknown: "text-muted-foreground",
}

export function SeverityPill({ severity, children }: { severity: Severity; children: ReactNode }) {
  return <span className={cn("inline-flex h-5 items-center rounded border px-1.5 text-[11px] font-medium whitespace-nowrap", severityStyle[severity])}>{children}</span>
}

const checking = (s: ScanSummary) => s.status === "queued" || s.status === "scanning" || s.status === "pending" || s.status === "matching"
// A re-check keeps the findings it's about to replace, so they stay visible meanwhile.
const hasResult = (s: ScanSummary) => s.status === "succeeded" || ((s.status === "pending" || s.status === "matching") && !!s.finishedAt)

const total = (s: ScanSummary) => severities.reduce((n, sev) => n + (s.counts[sev] ?? 0), 0)
const worst = (s: ScanSummary): Severity => severities.find((sev) => s.counts[sev] > 0) ?? "unknown"
const breakdown = (s: ScanSummary) => severities.filter((sev) => s.counts[sev] > 0).map((sev) => `${s.counts[sev]} ${sev}`).join(", ")

// SecurityFlag marks an app card whose deployed image has known critical, high or medium
// vulnerabilities. Low ones alone don't flag a card, so the canvas stays quiet.
// compact leaves the severity's name out, for tight spots such as canvas cards: the colour
// says it, and hovering shows the full breakdown.
// scanStep says which step a scan without a result is on, in plain words.
function scanStep(s: ScanSummary) {
  if (s.status === "queued") return "Waiting for the cluster to scan the image"
  if (s.status === "scanning") return "The cluster is listing the image's packages"
  return "Checking the packages against the vulnerability database"
}

// ScanningFlag shows that the first scan of an image is under way, so an app with no
// result yet doesn't look stuck.
function ScanningFlag({ scan, className }: { scan: ScanSummary; className?: string }) {
  const label = `Scanning for vulnerabilities: ${scanStep(scan).toLowerCase()}`
  return (
    <span className={cn("text-muted-foreground flex shrink-0 items-center gap-1 rounded border px-1.5 py-px text-[10px] font-medium", className)}
      title={label} aria-label={label}>
      <Spinner className="size-3" aria-hidden="true" />Scanning
    </span>
  )
}

export function SecurityFlag({ scan, compact, className }: { scan: ScanSummary; compact?: boolean; className?: string }) {
  if (checking(scan) && !hasResult(scan)) return <ScanningFlag scan={scan} className={className} />
  if (!hasResult(scan)) return null
  if (scan.secrets > 0) {
    const label = `Secrets found in the deployed image's files: ${scan.secrets}`
    return (
      <span className={cn("flex shrink-0 items-center gap-1 rounded border px-1.5 py-px text-[10px] font-medium", severityStyle.critical, className)}
        title={label} aria-label={label}>
        <KeyRound className="size-3" />{scan.secrets}{!compact && ` ${scan.secrets === 1 ? "secret" : "secrets"}`}
      </span>
    )
  }
  const sev = worst(scan)
  if (!["critical", "high", "medium"].includes(sev)) return null
  const label = `Known vulnerabilities in the deployed image: ${breakdown(scan)}`
  return (
    <span className={cn("flex shrink-0 items-center gap-1 rounded border px-1.5 py-px text-[10px] font-medium", severityStyle[sev], className)}
      title={label} aria-label={label}>
      <ShieldAlert className="size-3" />{scan.counts[sev]}{!compact && ` ${sev}`}
    </span>
  )
}

// ScanLine sums up a scan in one row, for a build or for an app's deployed image.
function ScanLine({ scan, action }: { scan: ScanSummary; action?: ReactNode }) {
  if (checking(scan) && !hasResult(scan)) {
    return (
      <p className="text-muted-foreground flex items-center gap-2 text-xs">
        <Spinner className="size-3.5 shrink-0" aria-hidden="true" />Scanning for vulnerabilities. {scanStep(scan)}…
      </p>
    )
  }
  if (scan.status === "failed") {
    return (
      <p className="text-muted-foreground flex items-start gap-2 text-xs leading-relaxed break-words">
        <ShieldX className="mt-px size-3.5 shrink-0" />
        <span>The image couldn't be scanned. {scan.message}</span>
      </p>
    )
  }
  const count = total(scan)
  const ignored = scan.ignored > 0 && (
    <span className="text-muted-foreground flex items-center gap-1"><EyeOff className="size-3" />{scan.ignored} ignored</span>
  )
  const secrets = scan.secrets > 0 && (
    <p className="flex items-center gap-2 text-xs">
      <KeyRound className={cn("size-3.5 shrink-0", severityIcon.critical)} />
      <span className="font-medium">{scan.secrets} {scan.secrets === 1 ? "secret" : "secrets"} found in the image's files.</span>
      <span className="text-muted-foreground">Remove them from the image and rotate them.</span>
    </p>
  )
  if (count === 0) {
    return (
      <div className="grid gap-2">
        {secrets}
        <div className="flex flex-wrap items-center gap-2 text-xs">
          <ShieldCheck className="size-3.5 shrink-0 text-success" />No known vulnerabilities in this image{scan.ignored > 0 ? " apart from ignored ones" : ""}.
          {ignored}
          {scan.secrets > 0 && action}
        </div>
      </div>
    )
  }
  return (
    <div className="grid gap-2">
    {secrets}
    <div className="flex flex-wrap items-center gap-2 text-xs">
      <ShieldAlert className={cn("size-3.5 shrink-0", severityIcon[worst(scan)])} />
      <span className="font-medium">{count} known {count === 1 ? "vulnerability" : "vulnerabilities"}</span>
      {severities.filter((s) => scan.counts[s] > 0).map((s) => <SeverityPill key={s} severity={s}>{scan.counts[s]} {s}</SeverityPill>)}
      <span className="text-muted-foreground">{scan.fixable === count ? "All have a fix." : scan.fixable === 0 ? "None has a fix yet." : `${scan.fixable} have a fix.`}</span>
      {ignored}
      {action}
    </div>
    </div>
  )
}

// BuildScan shows what the scan of a build's image found, and lists the vulnerabilities
// on request.
export function BuildScan({ base, build }: { base: string; build: Build }) {
  const [open, setOpen] = useState(false)
  const scan = build.scan
  if (!scan) return null
  const listable = hasResult(scan) && (total(scan) > 0 || scan.secrets > 0)
  return (
    <div className="border-t">
      <div className="px-4 py-2.5">
        <ScanLine scan={scan} action={listable && (
          <Button variant="ghost" size="sm" className="ml-auto h-7" onClick={() => setOpen((v) => !v)} aria-expanded={open}>
            {open ? "Hide" : "View"}<ChevronDown className={cn("transition-transform", open && "rotate-180")} />
          </Button>
        )} />
      </div>
      {open && <BuildFindings base={base} buildId={build.id} />}
    </div>
  )
}

function BuildFindings({ base, buildId }: { base: string; buildId: string }) {
  const findings = useQuery({
    queryKey: ["findings", base, buildId],
    queryFn: () => api.get<{ findings: Finding[] }>(`${base}/builds/${buildId}/findings`),
  })
  if (findings.isPending) return <p className="text-muted-foreground border-t px-4 py-3 text-xs">Loading…</p>
  if (findings.isError) return <p className="text-destructive border-t px-4 py-3 text-xs">{findings.error.message}</p>
  return <FindingList findings={findings.data.findings} className="max-h-96 overflow-y-auto border-t" />
}

const dateFormat = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric" })
const shortDate = (iso: string) => dateFormat.format(new Date(iso))

// IgnoredBadge marks a finding the app ignores for now, with the reason on hover.
function IgnoredBadge({ ignore }: { ignore: NonNullable<Finding["ignore"]> }) {
  const label = `Ignored until ${shortDate(ignore.expiresAt)}${ignore.by ? ` by ${ignore.by}` : ""}: ${ignore.reason}`
  return (
    <span className="text-muted-foreground inline-flex h-5 shrink-0 items-center gap-1 rounded border border-dashed px-1.5 text-[11px]" title={label} aria-label={label}>
      <EyeOff className="size-3" />Ignored until {shortDate(ignore.expiresAt)}
    </span>
  )
}

// NotBlockingBadge marks a finding the security gate passes over, with why on hover.
function NotBlockingBadge({ reason }: { reason: NonNullable<Finding["notBlocking"]> }) {
  const label = `Not blocking. ${notBlockingReason[reason]}`
  return <span className="text-muted-foreground inline-flex h-5 shrink-0 items-center rounded border border-dashed px-1.5 text-[11px]" title={label} aria-label={label}>Not blocking</span>
}

// FindingList lists findings, secrets and vulnerabilities alike. action adds a control to
// each row, such as ignoring it.
function FindingList({ findings, className, action }: { findings: Finding[]; className?: string; action?: (f: Finding) => ReactNode }) {
  return (
    <ul className={cn("divide-y text-xs", className)}>
      {findings.map((f) => {
        const act = action?.(f)
        const passedOver = !f.ignore && f.notBlocking
        const side = (f.ignore || passedOver || act) && (
          <div className="col-start-3 row-span-3 row-start-1 flex items-start gap-1.5 self-start">
            {f.ignore && <IgnoredBadge ignore={f.ignore} />}
            {passedOver && <NotBlockingBadge reason={passedOver} />}
            {act}
          </div>
        )
        return f.kind === "secret" ? (
          <li key={`secret-${f.ruleId}-${f.package}-${f.installed}`} className="grid grid-cols-[4.5rem_minmax(0,1fr)_auto] gap-x-3 gap-y-0.5 px-4 py-2.5">
            <div className={cn("row-span-2 pt-px", f.ignore && "opacity-50")}><SeverityPill severity={f.severity}>secret</SeverityPill></div>
            <div className={cn("flex min-w-0 items-baseline gap-2", f.ignore && "opacity-60")}>
              <KeyRound className={cn("size-3 shrink-0 self-center", severityIcon[f.severity])} />
              <span className="truncate font-mono font-medium" title={f.location}>{f.location}</span>
            </div>
            {side}
            <div className={cn("text-muted-foreground col-start-2 flex min-w-0 items-baseline gap-2", f.ignore && "opacity-60")}>
              <span className="text-foreground shrink-0">{f.ruleId}</span>
              {f.title && <span className="truncate" title={f.title}>{f.title}</span>}
            </div>
          </li>
        ) : (
          <li key={`${f.ruleId}-${f.package}-${f.installed}`} className="grid grid-cols-[4.5rem_minmax(0,1fr)_auto] gap-x-3 gap-y-0.5 px-4 py-2.5">
            <div className={cn("row-span-3 pt-px", f.ignore && "opacity-50")}><SeverityPill severity={f.severity}>{f.severity}</SeverityPill></div>
            <div className={cn("flex min-w-0 items-baseline gap-2", f.ignore && "opacity-60")}>
              <span className="shrink-0 font-mono font-medium">{f.package}</span>
              <span className="text-muted-foreground truncate font-mono">
                {f.installed}{f.fixed ? <> → <span className="text-foreground">{f.fixed}</span></> : " · no fix yet"}
              </span>
            </div>
            {side}
            <div className={cn("text-muted-foreground col-start-2 flex min-w-0 items-baseline gap-2", f.ignore && "opacity-60")}>
              {f.url ? (
                <a href={f.url} target="_blank" rel="noreferrer noopener" className="text-foreground shrink-0 hover:underline">{f.ruleId}<ExternalLink className="ml-0.5 inline size-3 opacity-60" /></a>
              ) : <span className="text-foreground shrink-0">{f.ruleId}</span>}
              {f.title && <span className="truncate" title={f.title}>{f.title}</span>}
            </div>
            {(f.location || fixLabel(f)) && (
              <div className={cn("text-muted-foreground col-start-2 flex min-w-0 items-baseline gap-1.5 text-[11px]", f.ignore && "opacity-60")}>
                {fixLabel(f) && <span className="shrink-0">{fixLabel(f)}</span>}
                {fixLabel(f) && f.location && <span aria-hidden>·</span>}
                {f.location && <span className="truncate font-mono" title={f.location}>{f.location}</span>}
              </div>
            )}
          </li>
        )
      })}
    </ul>
  )
}

type ImageSecurity = { scan: ScanSummary | null; findings: Finding[]; next?: { image: string; scan: ScanSummary; findings: Finding[] } }

// VulnerabilitiesTab is the app's security gate, then the known vulnerabilities and secrets
// in the image it has deployed. When the next deploy would ship a different image that has
// been scanned, that image comes first: it's the one the gate checks. People who manage
// security ignore findings that don't affect the app, until a date and with a reason.
export function VulnerabilitiesTab({ base, fromRepo, canScan, canSecure }: { base: string; fromRepo: boolean; canScan: boolean; canSecure: boolean }) {
  const queryClient = useQueryClient()
  const [ignoring, setIgnoring] = useState<Finding | null>(null)
  const [removing, setRemoving] = useState<Finding | null>(null)
  const scanNow = useMutation({
    mutationFn: () => api.post(`${base}/security/scan`),
    onSuccess: () => {
      toast.success("Scan started.")
      void queryClient.invalidateQueries({ queryKey: ["security", base] })
    },
    onError: (e) => toast.error(e.message),
  })
  const security = useQuery({
    queryKey: ["security", base],
    queryFn: () => api.get<ImageSecurity>(`${base}/security`),
    refetchInterval: (q) => {
      const d = q.state.data
      return (d?.scan && checking(d.scan)) || (d?.next && checking(d.next.scan)) ? 3000 : 30000
    },
  })
  const changed = () => {
    void queryClient.invalidateQueries({ queryKey: ["security", base] })
    void queryClient.invalidateQueries({ queryKey: ["finding-ignores", base] })
    void queryClient.invalidateQueries({ queryKey: ["gate-check", base] })
  }
  const action = canSecure ? (f: Finding) => f.ignore ? (
    <Button variant="ghost" size="sm" className="h-6 px-2 text-xs" onClick={() => setRemoving(f)} title="The gate counts it again">
      <Undo2 />Remove ignore
    </Button>
  ) : (
    <Button variant="ghost" size="sm" className="h-6 px-2 text-xs" onClick={() => setIgnoring(f)} title="The gate skips it until a date you pick">
      <EyeOff />Ignore
    </Button>
  ) : undefined

  let body: ReactNode
  if (security.isPending) body = <p className="text-muted-foreground text-sm">Loading…</p>
  else if (security.isError) body = <p className="text-destructive text-sm">{security.error.message}</p>
  else {
    const { scan, findings, next } = security.data
    const busy = scanNow.isPending || (!!scan && checking(scan))
    const scanButton = canScan && (
      <Button variant="outline" size="sm" disabled={busy} onClick={() => scanNow.mutate()}
        title="Check the deployed image against today's vulnerability database">
        <RefreshCw className={cn(busy && "animate-spin")} />Scan now
      </Button>
    )
    const nextSection = next && (
      <ImageSection scan={next.scan} findings={next.findings} action={action} defaultOpen
        label={<>Next deploy's image {next.scan.digest?.slice(0, 19)}{next.scan.finishedAt && <> · checked {timeAgo(next.scan.finishedAt)}</>}</>}
        title="Not deployed yet. The security gate checks this image before it ships." />
    )
    body = !scan ? (
      <>
        {nextSection}
        <Empty className="border px-6 py-10">
          <EmptyHeader>
            <EmptyMedia variant="icon"><ShieldQuestion /></EmptyMedia>
            <EmptyTitle>{next ? "No deployed image has been scanned yet." : "The image this app runs hasn't been scanned yet."}</EmptyTitle>
            {!next && (
              <EmptyDescription>
                {fromRepo
                  ? "Images built from a repo are scanned after each successful build. Older ones are scanned on the app's cluster within a minute of being deployed."
                  : "Deployed images are scanned on the app's cluster within a minute. An image shows here after its first deploy."}
              </EmptyDescription>
            )}
          </EmptyHeader>
          {scanButton && <EmptyContent>{scanButton}</EmptyContent>}
        </Empty>
      </>
    ) : (
      <>
        {nextSection}
        <ImageSection scan={scan} findings={findings} action={action} defaultOpen={!next} rescan={scanButton}
          label={<>Deployed image {scan.digest?.slice(0, 19)}{scan.finishedAt && <> · checked {timeAgo(scan.finishedAt)}</>}</>}
          title={next ? "Running now" : undefined} />
      </>
    )
  }
  return (
    <div className="grid min-w-0 grid-cols-1 gap-6">
      <GateSettings base={base} canSecure={canSecure} />
      {body}
      <IgnoreHistory base={base} />
      {ignoring && <IgnoreDialog base={base} finding={ignoring} onClose={() => setIgnoring(null)} onDone={changed} />}
      {removing?.ignore && (
        <ConfirmDialog open onOpenChange={(v) => !v && setRemoving(null)}
          title={`Stop ignoring ${removing.ruleId}?`}
          description={`The security gate counts it again from now on, so ${removing.kind === "secret" ? "an image with this secret" : "an image with it"} may be refused. The reason stays on record.`}
          confirmLabel="Remove ignore"
          onConfirm={async () => {
            await api.delete(`${base}/security/ignores/${removing.ignore!.id}`)
            changed()
          }} />
      )}
    </div>
  )
}

const gateLevels: { value: SecurityGate["minSeverity"]; label: string }[] = [
  { value: "critical", label: "Critical only" },
  { value: "high", label: "High or worse" },
  { value: "medium", label: "Medium or worse" },
  { value: "low", label: "Low or worse" },
]

// GateSettings is the app's security gate, which everyone can read and only people with
// environment:security change.
function GateSettings({ base, canSecure }: { base: string; canSecure: boolean }) {
  const queryClient = useQueryClient()
  const gate = useQuery({ queryKey: ["security-gate", base], queryFn: () => api.get<SecurityGate>(`${base}/security-gate`) })
  const save = useMutation({
    mutationFn: (v: Omit<SecurityGate, "available">) => api.put<SecurityGate>(`${base}/security-gate`, v),
    onSuccess: (g) => {
      queryClient.setQueryData(["security-gate", base], g)
      void queryClient.invalidateQueries({ queryKey: ["gate-check", base] })
    },
    onError: (e) => toast.error(e.message),
  })
  const g = gate.data
  const set = (patch: Partial<Omit<SecurityGate, "available">>) => g && save.mutate({
    blockVulnerabilities: g.blockVulnerabilities, minSeverity: g.minSeverity, blockSecrets: g.blockSecrets, ignoreUnfixed: g.ignoreUnfixed, ...patch,
  })
  const locked = !canSecure || !g?.available || save.isPending
  return (
    <section className="bg-card grid gap-3 rounded-lg border px-4 py-3" aria-labelledby="gate-title">
      <div className="grid gap-0.5">
        <h3 id="gate-title" className="flex items-center gap-2 text-sm font-medium">
          <ShieldCheck className="text-muted-foreground size-4" />Security gate
        </h3>
        <p className="text-muted-foreground text-xs">
          A new image is scanned before this app deploys it, and refused if the scan finds what you block here. Ignored findings don&apos;t count. Rollbacks aren&apos;t checked.
        </p>
      </div>
      {gate.isPending && <Skeleton className="h-16" />}
      {gate.isError && <p className="text-destructive text-xs">{gate.error.message}</p>}
      {g && (
        <div className="grid gap-3">
          {!g.available && <p className="text-muted-foreground rounded-md border border-dashed px-3 py-2 text-xs">Scanning is off on this platform, so the gate can&apos;t check anything.</p>}
          <div className="flex flex-wrap items-center gap-3">
            <Switch id="gate-vulns" checked={g.blockVulnerabilities} disabled={locked} onCheckedChange={(v) => set({ blockVulnerabilities: v })} />
            <Label htmlFor="gate-vulns">Block known vulnerabilities</Label>
            <Select value={g.minSeverity} disabled={locked || !g.blockVulnerabilities}
              onValueChange={(v) => set({ minSeverity: v as SecurityGate["minSeverity"] })}>
              <SelectTrigger size="sm" className="ml-auto w-40" aria-label="Lowest severity to block"><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectGroup>
                  {gateLevels.map((l) => <SelectItem key={l.value} value={l.value}>{l.label}</SelectItem>)}
                </SelectGroup>
              </SelectContent>
            </Select>
          </div>
          <div className="flex items-start gap-3">
            <Switch id="gate-unfixed" className="mt-0.5" checked={g.ignoreUnfixed} disabled={locked || !g.blockVulnerabilities} onCheckedChange={(v) => set({ ignoreUnfixed: v })} />
            <Label htmlFor="gate-unfixed" className="grid gap-1 font-normal">
              <span className="font-medium">Ignore vulnerabilities with no fix</span>
              <span className="text-muted-foreground text-xs">They&apos;re still listed below, and count again once a fix is out.</span>
            </Label>
          </div>
          <div className="flex items-center gap-3">
            <Switch id="gate-secrets" checked={g.blockSecrets} disabled={locked} onCheckedChange={(v) => set({ blockSecrets: v })} />
            <Label htmlFor="gate-secrets">Block images with secrets in their files</Label>
          </div>
          {!canSecure && (
            <p className="text-muted-foreground flex items-center gap-1.5 text-xs">
              <Lock className="size-3.5" />Changing the gate or ignoring findings needs the <code>environment:security</code> permission.
            </p>
          )}
        </div>
      )}
    </section>
  )
}

const maxIgnoreDays = 30
// dayInput is a date as an <input type="date"> value, in local time.
const dayInput = (d: Date) => `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, "0")}-${String(d.getDate()).padStart(2, "0")}`
const inDays = (n: number) => { const d = new Date(); d.setDate(d.getDate() + n); return d }

// IgnoreDialog ignores a finding until the end of a day at most 30 days ahead, with a reason
// the security team can review later.
function IgnoreDialog({ base, finding, onClose, onDone }: { base: string; finding: Finding; onClose: () => void; onDone: () => void }) {
  const [reason, setReason] = useState("")
  const [until, setUntil] = useState(dayInput(inDays(maxIgnoreDays)))
  const min = dayInput(inDays(1)), max = dayInput(inDays(maxIgnoreDays))
  const valid = reason.trim() !== "" && until >= min && until <= max
  const ignore = useMutation({
    mutationFn: () => api.post(`${base}/security/ignores`, {
      kind: finding.kind, ruleId: finding.ruleId, package: finding.package, reason: reason.trim(),
      expiresAt: new Date(`${until}T23:59:59`).toISOString(),
    }),
    onSuccess: () => {
      toast.success(`${finding.ruleId} is ignored until ${shortDate(new Date(`${until}T23:59:59`).toISOString())}.`)
      onDone()
      onClose()
    },
  })
  const what = finding.kind === "secret" ? `the secret ${finding.ruleId} in ${finding.package}` : `${finding.ruleId} in ${finding.package}`
  return (
    <Dialog open onOpenChange={(v) => !v && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Ignore {finding.ruleId}?</DialogTitle>
          <DialogDescription>
            The security gate skips {what} in every image of this app until the end of the date you pick. After that it counts again.
          </DialogDescription>
        </DialogHeader>
        <form id="ignore-form" className="grid gap-4" onSubmit={(e) => { e.preventDefault(); if (valid) ignore.mutate() }}>
          <div className="grid gap-2">
            <Label htmlFor="ignore-reason">Reason</Label>
            <Textarea id="ignore-reason" required maxLength={1000} value={reason} onChange={(e) => setReason(e.target.value)}
              placeholder={finding.kind === "secret" ? "Such as: a test key that grants nothing" : "Such as: the vulnerable code path isn't reachable from this app"} />
            <p className="text-muted-foreground text-xs">Your security team reviews ignores and their reasons.</p>
          </div>
          <div className="grid gap-2">
            <Label htmlFor="ignore-until">Ignore until</Label>
            <Input id="ignore-until" type="date" required min={min} max={max} value={until} onChange={(e) => setUntil(e.target.value)} className="w-44" />
            <p className="text-muted-foreground text-xs">At most {maxIgnoreDays} days from today.</p>
          </div>
          {ignore.error && <Alert variant="destructive"><AlertDescription>{ignore.error.message}</AlertDescription></Alert>}
        </form>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>Cancel</Button>
          <Button type="submit" form="ignore-form" disabled={!valid || ignore.isPending}><EyeOff />Ignore</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

const statusLabel: Record<FindingIgnoreRecord["status"], string> = { active: "Active", expired: "Expired", removed: "Removed" }

// IgnoreHistory lists every ignore of the app's findings with its reason, newest first, so
// expired and removed ones stay reviewable.
function IgnoreHistory({ base }: { base: string }) {
  const [open, setOpen] = useState(false)
  const history = useQuery({
    queryKey: ["finding-ignores", base],
    queryFn: () => api.get<{ ignores: FindingIgnoreRecord[] }>(`${base}/security/ignores`).then((r) => r.ignores),
  })
  const rows = history.data ?? []
  if (!rows.length) return null
  return (
    <section className="bg-card grid min-w-0 grid-cols-1 rounded-lg border">
      <button type="button" className="flex items-center gap-3 px-4 py-3 text-left" aria-expanded={open} onClick={() => setOpen((o) => !o)}>
        <ChevronRight className={cn("text-muted-foreground size-4 shrink-0 transition-transform", open && "rotate-90")} />
        <History className="text-muted-foreground size-4" />
        <span className="text-sm font-medium">Ignore history</span>
        <span className="text-muted-foreground text-xs">
          {rows.filter((r) => r.status === "active").length} active · {rows.length} in all
        </span>
      </button>
      {open && (
        <ul className="divide-y border-t text-xs">
          {rows.map((r) => (
            <li key={r.id} className="grid gap-1 px-4 py-2.5">
              <div className="flex min-w-0 flex-wrap items-center gap-2">
                <span className={cn("rounded border px-1.5 py-px text-[10px] font-medium",
                  r.status === "active" ? "border-primary/40 text-primary" : "text-muted-foreground")}>{statusLabel[r.status]}</span>
                {r.kind === "secret" && <KeyRound className="text-muted-foreground size-3" />}
                <span className="font-medium">{r.ruleId}</span>
                <span className="text-muted-foreground truncate font-mono">{r.package}</span>
              </div>
              <p className="break-words">{r.reason}</p>
              <p className="text-muted-foreground">
                By {r.createdByEmail ?? "a deleted user"} {timeAgo(r.createdAt)}, until {shortDate(r.expiresAt)}
                {r.status === "removed" && r.endedAt && <>. Ended {timeAgo(r.endedAt)}{r.endedByEmail && <> by {r.endedByEmail}</>}</>}
              </p>
            </li>
          ))}
        </ul>
      )}
    </section>
  )
}

type KindFilter = "all" | "vulnerability" | "secret"
type FixFilter = "any" | "fixed" | "unfixed"
type StatusFilter = "all" | "open" | "ignored"

function FilterSelect<T extends string>({ label, value, onChange, options }: { label: string; value: T; onChange: (v: T) => void; options: [T, string][] }) {
  return (
    <Select value={value} onValueChange={(v) => onChange(v as T)}>
      <SelectTrigger size="sm" className="h-8 w-auto min-w-28 text-xs" aria-label={label}><SelectValue /></SelectTrigger>
      <SelectContent>
        <SelectGroup>{options.map(([v, l]) => <SelectItem key={v} value={v}>{l}</SelectItem>)}</SelectGroup>
      </SelectContent>
    </Select>
  )
}

// ImageSection sums up one image's scan on a single row, which expands to list its
// findings, with filters: text (CVE, rule, package or file), kind, severity, fix and
// whether the app ignores them.
function ImageSection({ scan, findings, label, title, rescan, action, defaultOpen }: {
  scan: ScanSummary; findings: Finding[]; label: ReactNode; title?: string; rescan?: ReactNode; action?: (f: Finding) => ReactNode; defaultOpen?: boolean
}) {
  const [open, setOpen] = useState(!!defaultOpen)
  const [query, setQuery] = useState("")
  const [kind, setKind] = useState<KindFilter>("all")
  const [shown, setShown] = useState<Set<Severity>>(new Set(severities))
  const [fix, setFix] = useState<FixFilter>("any")
  const [status, setStatus] = useState<StatusFilter>("all")
  const bySeverity = useMemo(() => {
    const out = {} as Record<Severity, number>
    for (const f of findings) out[f.severity] = (out[f.severity] ?? 0) + 1
    return out
  }, [findings])
  const visible = useMemo(() => {
    const q = query.trim().toLowerCase()
    return findings.filter((f) =>
      (kind === "all" || f.kind === kind)
      && shown.has(f.severity)
      // Secrets have no fixed version: a fix filter keeps vulnerabilities only.
      && (fix === "any" || (f.kind === "vulnerability" && (fix === "fixed") === !!f.fixed))
      && (status === "all" || (status === "ignored") === !!f.ignore)
      && (!q || [f.ruleId, f.package, f.title, f.location].some((v) => v.toLowerCase().includes(q))))
  }, [findings, query, kind, shown, fix, status])
  const toggle = (s: Severity) => setShown((prev) => {
    const next = new Set(prev)
    if (next.has(s)) next.delete(s)
    else next.add(s)
    return next
  })
  const filtered = query !== "" || kind !== "all" || shown.size !== severities.length || fix !== "any" || status !== "all"
  const reset = () => { setQuery(""); setKind("all"); setShown(new Set(severities)); setFix("any"); setStatus("all") }
  return (
    <section className="bg-card grid min-w-0 grid-cols-1 rounded-lg border">
      <div className="flex items-center gap-3 px-4 py-3">
        <button type="button" className="flex min-w-0 flex-1 items-start gap-3 text-left disabled:cursor-default" disabled={!findings.length}
          aria-expanded={open} onClick={() => setOpen((o) => !o)}>
          <ChevronRight className={cn("text-muted-foreground mt-0.5 size-4 shrink-0 transition-transform", open && findings.length && "rotate-90", !findings.length && "invisible")} />
          <span className="grid min-w-0 flex-1 gap-2">
            <span className="flex items-center gap-2 text-sm font-medium">Findings{title && <span className="text-muted-foreground text-xs font-normal">{title}</span>}</span>
            <ScanLine scan={scan} />
            <span className="text-muted-foreground truncate font-mono text-[11px]" title={scan.digest}>{label}</span>
          </span>
        </button>
        {rescan}
      </div>
      {open && !!findings.length && (
        <div className="grid min-w-0 grid-cols-1 gap-3 border-t px-4 py-4">
          <div className="flex flex-wrap items-center gap-2 text-xs">
            <div className="relative min-w-44 flex-1">
              <Search className="text-muted-foreground pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2" />
              <Input aria-label="Filter by CVE, rule, package or file" placeholder="CVE, package or file…" className="h-8 pl-8 text-xs"
                value={query} onChange={(e) => setQuery(e.target.value)} />
            </div>
            <FilterSelect label="Kind" value={kind} onChange={setKind}
              options={[["all", "All kinds"], ["vulnerability", "Vulnerabilities"], ["secret", "Secrets"]]} />
            <FilterSelect label="Fix" value={fix} onChange={setFix}
              options={[["any", "Any fix"], ["fixed", "Has a fix"], ["unfixed", "No fix yet"]]} />
            <FilterSelect label="Ignored" value={status} onChange={setStatus}
              options={[["all", "Ignored or not"], ["open", "Not ignored"], ["ignored", "Ignored"]]} />
          </div>
          <div className="flex flex-wrap items-center gap-2 text-xs">
            <span className="text-muted-foreground">Severity</span>
            {severities.filter((s) => bySeverity[s] > 0).map((s) => (
              <button key={s} type="button" onClick={() => toggle(s)} aria-pressed={shown.has(s)}
                className={cn("transition-opacity", !shown.has(s) && "opacity-40")}>
                <SeverityPill severity={s}>{bySeverity[s]} {s}</SeverityPill>
              </button>
            ))}
            <span className="text-muted-foreground ml-auto">{visible.length} of {findings.length}</span>
            {filtered && <Button variant="ghost" size="sm" className="h-6 px-2 text-xs" onClick={reset}>Clear filters</Button>}
          </div>
          <div className="bg-card overflow-hidden rounded-lg border">
            {visible.length === 0
              ? <p className="text-muted-foreground px-4 py-6 text-center text-xs">No findings match these filters.</p>
              : <FindingList findings={visible} action={action} />}
          </div>
        </div>
      )}
    </section>
  )
}
