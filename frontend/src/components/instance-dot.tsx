import type { DotState } from "@/lib/instances"
import { cn } from "@/lib/utils"

export function InstanceDot({ state, className }: { state: DotState; className?: string }) {
  return (
    <span className={cn("relative flex size-2 shrink-0", className)}>
      {state === "updating" && <span className="absolute inset-0 animate-ping rounded-full bg-blue-500/70 motion-reduce:animate-none" />}
      <span className={cn("relative size-full rounded-full transition-colors duration-300", {
        ready: "bg-emerald-500",
        old: "bg-emerald-500/40",
        updating: "bg-blue-500",
        failed: "bg-destructive",
        terminating: "bg-muted-foreground/50 animate-pulse motion-reduce:animate-none",
        idle: "bg-muted-foreground/30",
        gone: "border-muted-foreground/50 border bg-transparent",
      }[state])} />
    </span>
  )
}
