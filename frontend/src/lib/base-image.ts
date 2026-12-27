import { severities, type BaseImage, type Finding } from "@/lib/api"

// baseImageFixes says what a base image update fixes, in one sentence.
export function baseImageFixes(b: Pick<BaseImage, "compared" | "fixes" | "adds" | "counts">): string {
  if (!b.compared) return "Brings newer operating system packages."
  const own = b.adds > 0 ? ` The newer packages have ${b.adds} of their own.` : ""
  if (b.fixes === 0) return `Brings newer operating system packages. It fixes no known vulnerabilities.${own}`
  const worst = severities.filter((s) => (b.counts[s] ?? 0) > 0 && (s === "critical" || s === "high")).map((s) => `${b.counts[s]} ${s}`)
  return `Fixes ${b.fixes} ${b.fixes === 1 ? "vulnerability" : "vulnerabilities"}${worst.length ? `, ${worst.join(" and ")}` : ""}.${own}`
}

const skips: Record<NonNullable<BaseImage["skipped"]>, string> = {
  rollback: "Someone rolled it back, so it won't come by itself again.",
  unhealthy: "This app became unhealthy on it, so it won't come by itself again.",
  not_applied: "The cluster didn't apply it in time, so it won't come by itself again.",
  blocked: "The security gate stopped it, so it won't come by itself again.",
  rejected: "Someone turned it down, so it won't come by itself again.",
  stopped: "Someone stopped it, so it won't come by itself again.",
}

// baseImageSchedule says whether an update comes by itself, or why it won't.
export function baseImageSchedule(b: Pick<BaseImage, "automatic" | "skipped" | "paused">): string {
  if (b.skipped) return `${skips[b.skipped]} You can still update by hand.`
  if (b.paused) return "Automatic updates to it are paused, because it broke other apps."
  return b.automatic ? "It comes by itself. A few apps update at a time." : ""
}

const fixes: Record<NonNullable<Finding["fixedBy"]>, string> = {
  base_update: "Fixed by the base image update",
  base: "Fixed by a later base image update",
  rebuild: "Fixed by a rebuild",
  app: "Fixed in your dependencies",
}

// fixLabel says what fixes a finding, or nothing when that isn't known.
export const fixLabel = (f: Pick<Finding, "fixedBy">) => (f.fixedBy ? fixes[f.fixedBy] : "")

// notBlockingReason says why the security gate passes over a finding that's severe enough.
export const notBlockingReason: Record<NonNullable<Finding["notBlocking"]>, string> = {
  no_fix: "The security gate passes over it because there's no fix yet. It counts once there is one.",
  helper: "The security gate passes over it because it's in a program aduana's build adds, not in your app. A rebuild picks up the fix once it's out.",
}
