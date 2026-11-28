import type { DotState } from "@/lib/instances"
import { cn } from "@/lib/utils"

export function InstanceDot({ state, className }: { state: DotState; className?: string }) {
  return (
    <span className={cn("relative flex size-2 shrink-0", className)}>
      {state === "updating" && <span className="absolute inset-0 animate-ping rounded-full bg-info/70 motion-reduce:animate-none" />}
      <span className={cn("relative size-full rounded-full transition-colors duration-300", {
        ready: "bg-success",
        old: "bg-success/40",
        updating: "bg-info",
        failed: "bg-destructive",
        terminating: "bg-muted-foreground/50 animate-pulse motion-reduce:animate-none",
        idle: "bg-muted-foreground/30",
        gone: "border-muted-foreground/50 border bg-transparent",
      }[state])} />
    </span>
  )
}
