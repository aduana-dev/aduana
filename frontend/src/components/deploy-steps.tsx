import { useQuery } from "@tanstack/react-query"
import { Check, ChevronDown, ChevronRight, CircleCheck, CircleDashed, CircleX, Copy, ExternalLink, LoaderCircle, Minus, TriangleAlert, X } from "lucide-react"
import { useEffect, useRef, useState, type ReactNode } from "react"
import { toast } from "@yusufceng1z/ding-react"

import { api, type DeployStep, type DeploySteps as Steps, type RunStatus } from "@/lib/api"
import { cn } from "@/lib/utils"

// Which deploy to show: a deployment, a run without one yet, or a build that hasn't
// started its run (waiting for CI, or queued).
export type StepsTarget = { deployment: string } | { run: string } | { build: string }

export type HeaderTone = "success" | "danger" | "progress" | "muted"

const headerText: Record<RunStatus, [HeaderTone, string]> = {
  building: ["progress", "Building"],
  awaiting_approval: ["progress", "Waiting for approval"],
  deploying: ["progress", "Rolling out"],
  succeeded: ["success", "Deployment successful"],
  failed: ["danger", "Deployment failed"],
  timed_out: ["danger", "Timed out"],
  superseded: ["muted", "Replaced by a newer deploy"],
}

const toneRow: Record<HeaderTone, string> = {
  success: "bg-emerald-500/[0.06] text-emerald-700 dark:text-emerald-400",
  danger: "bg-destructive/[0.06] text-destructive",
  progress: "bg-amber-500/[0.06] text-amber-600 dark:text-amber-400",
  muted: "bg-muted/40 text-muted-foreground",
}

const toneBorder: Record<HeaderTone, string> = {
  success: "border-emerald-500/20",
  danger: "border-destructive/20",
  progress: "border-amber-500/20",
  muted: "",
}

function ToneIcon({ tone }: { tone: HeaderTone }) {
  if (tone === "success") return <CircleCheck className="size-4 text-emerald-600 dark:text-emerald-400" />
  if (tone === "danger") return <CircleX className="text-destructive size-4" />
  if (tone === "progress") return <LoaderCircle className="size-4 animate-spin text-amber-500" />
  return <CircleDashed className="text-muted-foreground size-4" />
}

// DeploySteps is the expandable list under a deploy card: every step the deploy goes
// through, from CI to the webhooks told it settled. Each step opens to show what happened
// in it, such as the build's log or what a webhook answered. Steps load when opened, and
// reload while the deploy is still going.
export function DeploySteps({ base, target, defaultOpen, header, live, fallbackStatus }: {
  base: string
  target: StepsTarget
  defaultOpen?: boolean
  // Overrides the header, such as the active deploy's live health.
  header?: [HeaderTone, string]
  // Keep reloading even once settled, for the deploy that's running now.
  live?: boolean
  // What to show in the header before the steps load.
  fallbackStatus?: RunStatus | ""
}) {
  const [open, setOpen] = useState(!!defaultOpen)
  const query = "deployment" in target ? `deployment=${target.deployment}` : "run" in target ? `run=${target.run}` : `build=${target.build}`
  const steps = useQuery({
    queryKey: ["deploy-steps", base, query],
    queryFn: () => api.get<Steps>(`${base}/deploy-steps?${query}`),
    enabled: open,
    refetchInterval: (q) => (q.state.data?.open ? 3000 : live ? 5000 : false),
  })
  const status = steps.data?.status || fallbackStatus || ""
  const [tone, text] = header ?? (status ? headerText[status] : ["muted", "Steps"])

  return (
    <div className={cn("border-t", toneBorder[tone])}>
      <button type="button" onClick={() => setOpen((v) => !v)} aria-expanded={open}
        className={cn("flex w-full items-center gap-4 px-4 py-3 text-left text-sm", toneRow[tone])}>
        <span className="w-[6.5rem]" />
        <span className="flex w-8 justify-center"><ToneIcon tone={tone} /></span>
        <span>{text}</span>
        <ChevronDown className={cn("text-muted-foreground ml-auto size-4 transition-transform", open && "rotate-180")} />
      </button>
      {open && (
        <div className="py-1 pr-4 pl-4 sm:pl-[8.5rem]">
          {steps.isPending && <p className="text-muted-foreground flex items-center gap-2 py-3 text-xs"><LoaderCircle className="size-3.5 animate-spin" />Loading steps…</p>}
          {steps.isError && <p className="text-destructive py-3 text-xs">{steps.error.message}</p>}
          {steps.data && (
            <ul>
              {steps.data.steps.map((s) => <StepRow key={s.key} step={s} />)}
            </ul>
          )}
        </div>
      )}
    </div>
  )
}

function StepIcon({ state }: { state: DeployStep["state"] }) {
  switch (state) {
    case "done": return <Check className="size-4 text-emerald-600 dark:text-emerald-400" />
    case "running": return <LoaderCircle className="size-4 animate-spin text-amber-500" />
    case "failed": return <X className="text-destructive size-4" />
    case "warning": return <TriangleAlert className="size-4 text-amber-500" />
    case "skipped": return <Minus className="text-muted-foreground/60 size-4" />
    default: return <CircleDashed className="text-muted-foreground size-4" />
  }
}

// duration is how long a step took, or has been going, in a short form.
function duration(from?: string, to?: string): string {
  if (!from) return ""
  const ms = (to ? new Date(to).getTime() : Date.now()) - new Date(from).getTime()
  if (ms < 0) return ""
  const s = Math.round(ms / 1000)
  if (s < 60) return `${s}s`
  const m = Math.floor(s / 60)
  if (m < 60) return `${m}m ${s % 60}s`
  return `${Math.floor(m / 60)}h ${m % 60}m`
}

function clock(iso: string) {
  return new Date(iso).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit" })
}

const lineColor = {
  info: "text-foreground/80",
  success: "text-emerald-700 dark:text-emerald-400",
  warn: "text-amber-700 dark:text-amber-400",
  error: "text-destructive",
}

function StepRow({ step }: { step: DeployStep }) {
  const hasDetails = step.lines.length > 0 || !!step.log
  // A failed step opens by itself: that's where the reason is.
  const [open, setOpen] = useState(step.state === "failed" && hasDetails)
  const wasFailed = useRef(step.state === "failed")
  useEffect(() => {
    if (step.state === "failed" && !wasFailed.current && hasDetails) setOpen(true)
    wasFailed.current = step.state === "failed"
  }, [step.state, hasDetails])
  const took = step.state === "running" || step.finishedAt ? duration(step.startedAt, step.finishedAt) : ""
  const muted = step.state === "skipped" || step.state === "waiting"

  const summary: ReactNode = step.summary && (
    <span className={cn("min-w-0 truncate text-xs", step.state === "failed" ? "text-destructive" : step.state === "warning" ? "text-amber-700 dark:text-amber-400" : "text-muted-foreground")}
      title={step.summary}>
      {step.summary}
    </span>
  )
  return (
    <li className="border-b border-dashed last:border-b-0">
      <button type="button" disabled={!hasDetails} onClick={() => setOpen((v) => !v)} aria-expanded={hasDetails ? open : undefined}
        className="group flex w-full min-w-0 items-center gap-3 py-2.5 text-left disabled:cursor-default">
        <span className="flex w-8 shrink-0 justify-center"><StepIcon state={step.state} /></span>
        <span className={cn("shrink-0 text-sm", muted && "text-muted-foreground")}>{step.label}</span>
        <span className="ml-auto flex min-w-0 items-center gap-3">
          {summary}
          {took && <span className="text-muted-foreground shrink-0 text-xs tabular-nums">{took}</span>}
          <ChevronRight className={cn("size-4 shrink-0 transition-transform", hasDetails ? "text-muted-foreground group-hover:text-foreground" : "invisible", open && "rotate-90")} />
        </span>
      </button>
      {open && hasDetails && <StepDetails step={step} />}
    </li>
  )
}

function StepDetails({ step }: { step: DeployStep }) {
  return (
    <div className="grid gap-2 pb-3 pl-11">
      {step.lines.length > 0 && (
        <ul className="grid gap-1 font-mono text-[11px] leading-relaxed">
          {step.lines.map((l, i) => (
            <li key={i} className="flex min-w-0 gap-3">
              <span className="text-muted-foreground w-16 shrink-0 tabular-nums">{l.at ? clock(l.at) : ""}</span>
              {l.url ? (
                <a href={l.url} target="_blank" rel="noreferrer noopener" className={cn("min-w-0 break-words hover:underline", lineColor[l.level])}>
                  {l.text}<ExternalLink className="ml-1 inline size-3 opacity-60" />
                </a>
              ) : <span className={cn("min-w-0 break-words whitespace-pre-wrap", lineColor[l.level])}>{l.text}</span>}
            </li>
          ))}
        </ul>
      )}
      {step.log && <LogView log={step.log} />}
    </div>
  )
}

// LogView shows raw output, scrolled to its end where failures are, and keeps following it
// while it grows unless the reader scrolled up.
function LogView({ log }: { log: string }) {
  const ref = useRef<HTMLPreElement>(null)
  const follow = useRef(true)
  useEffect(() => {
    const el = ref.current
    if (el && follow.current) el.scrollTop = el.scrollHeight
  }, [log])
  const copy = () => {
    navigator.clipboard.writeText(log).then(() => toast.success("Log copied"), () => toast.error("Couldn't copy the log"))
  }
  return (
    <div className="relative">
      <pre ref={ref} onScroll={(e) => { const el = e.currentTarget; follow.current = el.scrollHeight - el.scrollTop - el.clientHeight < 24 }}
        className="bg-muted/50 max-h-80 overflow-auto rounded-md border p-3 font-mono text-[11px] leading-relaxed break-words whitespace-pre-wrap">
        {log}
      </pre>
      <button type="button" onClick={copy} title="Copy log" aria-label="Copy log"
        className="bg-background/80 text-muted-foreground hover:text-foreground absolute top-2 right-2 rounded border p-1">
        <Copy className="size-3.5" />
      </button>
    </div>
  )
}
