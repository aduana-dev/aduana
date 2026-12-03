import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { toast } from "@yusufceng1z/ding-react"
import { ChevronDown, ChevronRight, ExternalLink, KeyRound, RefreshCw, ShieldAlert, ShieldCheck, ShieldQuestion, ShieldX } from "lucide-react"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { Spinner } from "@/components/ui/spinner"
import { useMemo, useState, type ReactNode } from "react"

import { Button } from "@/components/ui/button"
import { Switch } from "@/components/ui/switch"
import { api, severities, type Build, type Finding, type ScanSummary, type Severity } from "@/lib/api"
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
          <ShieldCheck className="size-3.5 shrink-0 text-success" />No known vulnerabilities in this image.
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

function FindingList({ findings, className }: { findings: Finding[]; className?: string }) {
  return (
    <ul className={cn("divide-y text-xs", className)}>
      {findings.map((f) => f.kind === "secret" ? (
        <li key={`secret-${f.ruleId}-${f.package}-${f.installed}`} className="grid grid-cols-[4.5rem_minmax(0,1fr)] gap-x-3 gap-y-0.5 px-4 py-2.5">
          <div className="row-span-2 pt-px"><SeverityPill severity={f.severity}>secret</SeverityPill></div>
          <div className="flex min-w-0 items-baseline gap-2">
            <KeyRound className={cn("size-3 shrink-0 self-center", severityIcon[f.severity])} />
            <span className="truncate font-mono font-medium" title={f.location}>{f.location}</span>
          </div>
          <div className="text-muted-foreground flex min-w-0 items-baseline gap-2">
            <span className="text-foreground shrink-0">{f.ruleId}</span>
            {f.title && <span className="truncate" title={f.title}>{f.title}</span>}
          </div>
        </li>
      ) : (
        <li key={`${f.ruleId}-${f.package}-${f.installed}`} className="grid grid-cols-[4.5rem_minmax(0,1fr)] gap-x-3 gap-y-0.5 px-4 py-2.5">
          <div className="row-span-3 pt-px"><SeverityPill severity={f.severity}>{f.severity}</SeverityPill></div>
          <div className="flex min-w-0 items-baseline gap-2">
            <span className="shrink-0 font-mono font-medium">{f.package}</span>
            <span className="text-muted-foreground truncate font-mono">
              {f.installed}{f.fixed ? <> → <span className="text-foreground">{f.fixed}</span></> : " · no fix yet"}
            </span>
          </div>
          <div className="text-muted-foreground flex min-w-0 items-baseline gap-2">
            {f.url ? (
              <a href={f.url} target="_blank" rel="noreferrer noopener" className="text-foreground shrink-0 hover:underline">{f.ruleId}<ExternalLink className="ml-0.5 inline size-3 opacity-60" /></a>
            ) : <span className="text-foreground shrink-0">{f.ruleId}</span>}
            {f.title && <span className="truncate" title={f.title}>{f.title}</span>}
          </div>
          {f.location && <div className="text-muted-foreground truncate font-mono text-[11px]" title={f.location}>{f.location}</div>}
        </li>
      ))}
    </ul>
  )
}

type ImageSecurity = { scan: ScanSummary | null; findings: Finding[]; next?: { image: string; scan: ScanSummary; findings: Finding[] } }

// SecurityTab lists the known vulnerabilities in the image an app has deployed, and any
// secrets found in its files. When the next deploy would ship a different image that has been
// scanned, that image comes first: it's the one the security gate checks.
export function SecurityTab({ base, fromRepo, canScan }: { base: string; fromRepo: boolean; canScan: boolean }) {
  const queryClient = useQueryClient()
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

  if (security.isPending) return <p className="text-muted-foreground text-sm">Loading…</p>
  if (security.isError) return <p className="text-destructive text-sm">{security.error.message}</p>
  const { scan, findings, next } = security.data
  const busy = scanNow.isPending || (!!scan && checking(scan))
  const scanButton = canScan && (
    <Button variant="outline" size="sm" disabled={busy} onClick={() => scanNow.mutate()}
      title="Check the deployed image against today's vulnerability database">
      <RefreshCw className={cn(busy && "animate-spin")} />Scan now
    </Button>
  )
  const nextSection = next && (
    <ImageSection scan={next.scan} findings={next.findings}
      label={<>Next deploy's image {next.scan.digest?.slice(0, 19)}{next.scan.finishedAt && <> · checked {timeAgo(next.scan.finishedAt)}</>}</>}
      title="Not deployed yet. The security gate checks this image before it ships." />
  )
  if (!scan) {
    return (
      <div className="grid min-w-0 grid-cols-1 gap-6">
        {nextSection}
        <Empty className="border px-6 py-10">
          <EmptyHeader>
            <EmptyMedia variant="icon"><ShieldQuestion /></EmptyMedia>
            <EmptyTitle>{next ? "No deployed image has been scanned yet." : "The image this app runs hasn't been scanned yet."}</EmptyTitle>
            {!next && (
              <EmptyDescription>
                {fromRepo
                  ? "Images built from a repo are scanned after each successful build. Older ones are scanned on the app's cluster within a minute of being deployed, once its agent is at 0.5.0 or later."
                  : "Deployed images are scanned on the app's cluster within a minute, once its agent is at 0.5.0 or later. An image shows here after its first deploy, when it's pinned to a digest."}
              </EmptyDescription>
            )}
          </EmptyHeader>
          {scanButton && <EmptyContent>{scanButton}</EmptyContent>}
        </Empty>
      </div>
    )
  }
  return (
    <div className="grid min-w-0 grid-cols-1 gap-6">
      {nextSection}
      <ImageSection scan={scan} findings={findings} action={scanButton}
        label={<>Deployed image {scan.digest?.slice(0, 19)}{scan.finishedAt && <> · checked {timeAgo(scan.finishedAt)}</>}</>}
        title={next ? "Running now" : undefined} />
    </div>
  )
}

// ImageSection sums up one image's scan on a single row, which expands to list its
// findings, with filters.
function ImageSection({ scan, findings, label, title, action }: { scan: ScanSummary; findings: Finding[]; label: ReactNode; title?: string; action?: ReactNode }) {
  const [open, setOpen] = useState(false)
  const [shown, setShown] = useState<Set<Severity>>(new Set(severities))
  const [fixableOnly, setFixableOnly] = useState(false)
  const visible = useMemo(() => findings.filter((f) => f.kind === "secret" || (shown.has(f.severity) && (!fixableOnly || f.fixed))), [findings, shown, fixableOnly])
  const toggle = (s: Severity) => setShown((prev) => {
    const next = new Set(prev)
    if (next.has(s)) next.delete(s)
    else next.add(s)
    return next
  })
  return (
    <section className="bg-card grid min-w-0 grid-cols-1 rounded-lg border">
      <div className="flex items-center gap-3 px-4 py-3">
        <button type="button" className="flex min-w-0 flex-1 items-start gap-3 text-left disabled:cursor-default" disabled={!findings.length}
          aria-expanded={open} onClick={() => setOpen((o) => !o)}>
          <ChevronRight className={cn("text-muted-foreground mt-0.5 size-4 shrink-0 transition-transform", open && "rotate-90", !findings.length && "invisible")} />
          <span className="grid min-w-0 flex-1 gap-2">
            <span className="flex items-center gap-2 text-sm font-medium">Vulnerabilities{title && <span className="text-muted-foreground text-xs font-normal">{title}</span>}</span>
            <ScanLine scan={scan} />
            <span className="text-muted-foreground truncate font-mono text-[11px]" title={scan.digest}>{label}</span>
          </span>
        </button>
        {action}
      </div>
      {open && !!findings.length && (
        <div className="grid min-w-0 grid-cols-1 gap-4 border-t px-4 py-4">
          <div className="flex flex-wrap items-center gap-2 text-xs">
            {severities.filter((s) => scan.counts[s] > 0).map((s) => (
              <button key={s} type="button" onClick={() => toggle(s)} aria-pressed={shown.has(s)}
                className={cn("transition-opacity", !shown.has(s) && "opacity-40")}>
                <SeverityPill severity={s}>{scan.counts[s]} {s}</SeverityPill>
              </button>
            ))}
            <label className="text-muted-foreground ml-auto flex items-center gap-2">
              Only with a fix<Switch checked={fixableOnly} onCheckedChange={setFixableOnly} />
            </label>
          </div>
          <div className="bg-card overflow-hidden rounded-lg border">
            {visible.length === 0
              ? <p className="text-muted-foreground px-4 py-6 text-center text-xs">No vulnerabilities match these filters.</p>
              : <FindingList findings={visible} />}
          </div>
        </div>
      )}
    </section>
  )
}
