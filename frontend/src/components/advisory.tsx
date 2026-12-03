import { useQuery } from "@tanstack/react-query"
import { ChevronDown, ChevronRight, CircleCheck, CircleHelp, Lightbulb, TriangleAlert } from "lucide-react"
import { useState } from "react"

import { CopyButton } from "@/components/copy-button"
import { SeverityPill, severityIcon, severityStyle } from "@/components/security"
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { api, type Advice, type Advisory, type Severity } from "@/lib/api"
import { cn, timeAgo } from "@/lib/utils"

type FailSeverity = Exclude<Severity, "unknown">
const failSeverities: FailSeverity[] = ["critical", "high", "medium", "low"]

// The order advice is listed in: what fails, worst first, then what can't be told yet,
// then what passes.
function rank(a: Advice) {
  if (a.status === "fail") return failSeverities.indexOf(a.severity ?? "low")
  return a.status === "unknown" ? 10 : 20
}

const sortAdvice = (advice: Advice[]) => [...advice].sort((a, b) => rank(a) - rank(b))

// worstFailing is the most severe failing advice's severity, or null when nothing fails.
function worstFailing(advice: Advice[]): FailSeverity | null {
  return failSeverities.find((s) => advice.some((a) => a.status === "fail" && a.severity === s)) ?? null
}

const failingAt = (advice: Advice[], s: FailSeverity) => advice.filter((a) => a.status === "fail" && a.severity === s).length

// useAdvisory reads the advice for an environment's apps, or one of them.
export function useAdvisory(envBase: string, appId?: string, enabled = true) {
  return useQuery({
    queryKey: ["advisory", envBase, appId ?? "all"],
    queryFn: () => api.get<Advisory>(`${envBase}/advisory${appId ? `?app=${appId}` : ""}`),
    refetchInterval: 60_000,
    enabled,
  })
}

// AdvisoryFlag marks the Advisory tab when something important fails. Low severity alone
// leaves the tab quiet, as with vulnerabilities.
export function AdvisoryFlag({ advice }: { advice: Advice[] }) {
  const sev = worstFailing(advice)
  if (!sev || sev === "low") return null
  const n = failingAt(advice, sev)
  const label = `${n} ${sev} ${n === 1 ? "recommendation" : "recommendations"}`
  return (
    <span className={cn("flex shrink-0 items-center gap-1 rounded border px-1.5 py-px text-[10px] font-medium", severityStyle[sev])} title={label} aria-label={label}>
      <TriangleAlert className="size-3" />{n}
    </span>
  )
}

// AppAdvisory lists one app's advice.
export function AppAdvisory({ envBase, appId }: { envBase: string; appId: string }) {
  const q = useAdvisory(envBase, appId)
  if (q.isPending) return <p className="text-muted-foreground text-sm">Loading…</p>
  if (q.isError) return <p className="text-destructive text-sm">{q.error.message}</p>
  const app = q.data.apps[0]
  if (!app) {
    return (
      <Empty className="border px-6 py-10">
        <EmptyHeader>
          <EmptyMedia variant="icon"><Lightbulb /></EmptyMedia>
          <EmptyTitle>Nothing to check yet</EmptyTitle>
          <EmptyDescription>Recommendations are based on what the app runs, so they show up after its first deploy.</EmptyDescription>
        </EmptyHeader>
      </Empty>
    )
  }
  return <AdviceList advice={app.advice} checkedAt={q.data.checkedAt} />
}

function AdviceList({ advice, checkedAt }: { advice: Advice[]; checkedAt: string }) {
  const sorted = sortAdvice(advice)
  const passing = advice.filter((a) => a.status === "pass").length
  return (
    <div className="grid min-w-0 grid-cols-1 gap-4">
      <div className="flex flex-wrap items-center gap-2 text-xs">
        {failSeverities.map((s) => {
          const n = failingAt(advice, s)
          return n > 0 && <SeverityPill key={s} severity={s}>{n} {s}</SeverityPill>
        })}
        <span className="text-muted-foreground">
          {passing} of {advice.length} followed · checked {timeAgo(checkedAt)}
        </span>
      </div>
      <ul className="grid gap-2">
        {sorted.map((a) => <AdviceRow key={a.id} advice={a} />)}
      </ul>
    </div>
  )
}

function StatusIcon({ advice }: { advice: Advice }) {
  if (advice.status === "pass") return <CircleCheck className="text-success size-4 shrink-0" aria-label="Followed" />
  if (advice.status === "unknown") return <CircleHelp className="text-muted-foreground size-4 shrink-0" aria-label="Can't tell yet" />
  return <TriangleAlert className={cn("size-4 shrink-0", severityIcon[advice.severity ?? "low"])} aria-label={`Not followed, ${advice.severity}`} />
}

// AdviceRow shows one check on a line, which opens to say why it matters and how to fix it.
function AdviceRow({ advice }: { advice: Advice }) {
  const [open, setOpen] = useState(advice.status === "fail" && (advice.severity === "critical" || advice.severity === "high"))
  const [snippet, setSnippet] = useState(0)
  const more = !!advice.detail || (advice.snippets?.length ?? 0) > 0
  const shown = advice.snippets?.[snippet]
  return (
    <li className="rounded-lg border">
      <button type="button" disabled={!more} onClick={() => setOpen((o) => !o)} aria-expanded={more ? open : undefined}
        className="flex w-full items-start gap-3 p-3 text-left disabled:cursor-default">
        <span className="mt-0.5"><StatusIcon advice={advice} /></span>
        <span className="grid min-w-0 flex-1 gap-0.5">
          <span className="flex flex-wrap items-center gap-2 text-sm font-medium">
            {advice.title}
            {advice.status === "fail" && advice.severity && <SeverityPill severity={advice.severity}>{advice.severity}</SeverityPill>}
          </span>
          <span className="text-muted-foreground text-xs break-words">{advice.summary}</span>
        </span>
        {more && (open ? <ChevronDown className="text-muted-foreground mt-0.5 size-4 shrink-0" /> : <ChevronRight className="text-muted-foreground mt-0.5 size-4 shrink-0" />)}
      </button>
      {more && open && (
        <div className="grid gap-3 border-t px-3 py-3 pl-10">
          {advice.detail && <p className="text-sm leading-relaxed">{advice.detail}</p>}
          {shown && (
            <div className="grid min-w-0 gap-1.5">
              <div className="flex items-center gap-1">
                {advice.snippets!.length > 1 && advice.snippets!.map((s, i) => (
                  <button key={s.label} type="button" onClick={() => setSnippet(i)} aria-pressed={i === snippet}
                    className={cn("rounded px-2 py-0.5 text-xs", i === snippet ? "bg-secondary font-medium" : "text-muted-foreground hover:text-foreground")}>
                    {s.label}
                  </button>
                ))}
                {advice.snippets!.length === 1 && <span className="text-muted-foreground text-xs">{shown.label}</span>}
                <CopyButton text={shown.code} label="example" className="ml-auto" />
              </div>
              <pre className="bg-muted overflow-x-auto rounded-md p-3 font-mono text-xs leading-relaxed">{shown.code}</pre>
            </div>
          )}
        </div>
      )}
    </li>
  )
}
