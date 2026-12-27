import { severities, type AppRuntime, type BaseImage, type Finding, type SkipReason } from "@/lib/api"

// baseImageFixes says what a base image update fixes, in one sentence.
export function baseImageFixes(b: Pick<BaseImage, "compared" | "fixes" | "adds" | "counts">): string {
  if (!b.compared) return "Brings newer operating system packages."
  const own = b.adds > 0 ? ` The newer packages have ${b.adds} of their own.` : ""
  if (b.fixes === 0) return `Brings newer operating system packages. It fixes no known vulnerabilities.${own}`
  return `Fixes ${vulnerabilities(b)}.${own}`
}

// vulnerabilities counts them, naming how many are critical or high.
function vulnerabilities(b: Pick<BaseImage, "fixes" | "counts">): string {
  const worst = severities.filter((s) => (b.counts[s] ?? 0) > 0 && (s === "critical" || s === "high")).map((s) => `${b.counts[s]} ${s}`)
  return `${b.fixes} ${b.fixes === 1 ? "vulnerability" : "vulnerabilities"}${worst.length ? `, ${worst.join(" and ")}` : ""}`
}

const skips: Record<SkipReason, string> = {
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
  if (b.paused) return "Automatic updates to it are paused, because it broke several apps."
  return b.automatic ? "It comes by itself. A few apps update at a time." : ""
}

// runtimeFindings says what's wrong with an app's language runtime, in one sentence.
export function runtimeFindings(r: Pick<AppRuntime, "fixes" | "counts" | "runtimes">): string {
  const shown = r.runtimes.slice(0, 2).join(r.runtimes.length > 2 ? ", " : " and ")
  const more = r.runtimes.length > 2 ? ` and ${r.runtimes.length - 2} more` : ""
  return `${shown}${more} ${r.runtimes.length === 1 ? "has" : "have"} ${vulnerabilities(r)}, with a fix.`
}

const rebuildSkips: Record<SkipReason, string> = {
  rollback: "Someone rolled the last rebuild back.",
  unhealthy: "This app became unhealthy after the last rebuild, so aduana undid it.",
  not_applied: "The cluster didn't apply the last rebuild in time.",
  blocked: "The security gate stopped the last rebuild.",
  rejected: "Someone turned the last rebuild down.",
  stopped: "Someone stopped the last rebuild.",
}

// rebuildSchedule says whether a rebuild comes by itself, or why it won't.
export function rebuildSchedule(r: Pick<AppRuntime, "automatic" | "skipped" | "paused">): string {
  if (r.skipped) return `${rebuildSkips[r.skipped]} It's tried again when newer build tools are out.`
  if (r.paused) return "Automatic rebuilds are paused, because they broke several apps."
  return r.automatic
    ? "When newer build tools are out, aduana rebuilds the commit that runs, and deploys it if that fixes any."
    : "Automatic rebuilds are off for this app. Building it again may fix them."
}

const fixes: Record<NonNullable<Finding["fixedBy"]>, string> = {
  base_update: "Fixed by the base image update",
  base: "Fixed by a later base image update",
  rebuild: "Fixed by a rebuild",
  app: "Fixed in your dependencies",
  version: "Fixed in another version, which your repo chooses",
}

// fixLabel says what fixes a finding, or nothing when that isn't known.
export const fixLabel = (f: Pick<Finding, "fixedBy">) => (f.fixedBy ? fixes[f.fixedBy] : "")

// notBlockingReason says why the security gate passes over a finding that's severe enough.
export const notBlockingReason: Record<NonNullable<Finding["notBlocking"]>, string> = {
  no_fix: "The security gate passes over it because there's no fix yet. It counts once there is one.",
  runtime: "The security gate passes over it because it's in the language runtime the build chose, not in your app. A rebuild picks up the fix once it's out.",
  helper: "The security gate passes over it because it's in a program aduana's build adds, not in your app. A rebuild picks up the fix once it's out.",
}
