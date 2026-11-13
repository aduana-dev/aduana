import type { Instance } from "@/lib/api"

// DotState is how an instance looks on the canvas and in the logs: "old" serves the
// previous revision until the rollout replaces it, and "gone" has logs but no pod anymore.
export type DotState = "ready" | "old" | "updating" | "failed" | "terminating" | "idle" | "gone"

export function dotState(i: Instance): DotState {
  if (i.state === "failed") return "failed"
  if (i.state === "terminating") return "terminating"
  if (i.state === "starting") return "updating"
  return i.outdated ? "old" : "ready"
}

export const dotLabel: Record<DotState, string> = {
  ready: "Healthy", old: "Previous version", updating: "Starting", failed: "Failing",
  terminating: "Stopping", idle: "Not running", gone: "Stopped",
}

// Ordering for a row of dots: up-to-date first, then what's changing, then what's leaving.
export const dotOrder: Record<DotState, number> = { ready: 0, updating: 1, failed: 2, old: 3, terminating: 4, idle: 5, gone: 6 }

// Blue/green slots: the name people read and the colour that marks each one.
export const slotName = (slot: string) => (slot === "blue" ? "Blue" : "Green")
export const slotDot: Record<string, string> = { blue: "bg-blue-500", green: "bg-emerald-500" }
