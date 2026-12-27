import { describe, expect, it } from "vitest"

import { baseImageFixes, baseImageSchedule, fixLabel, rebuildSchedule, runtimeFindings } from "./base-image"

describe("baseImageFixes", () => {
  it("counts what the update fixes, naming only the severe ones", () => {
    expect(baseImageFixes({ compared: true, fixes: 102, adds: 0, counts: { critical: 2, high: 14, medium: 60, low: 26 } })).toBe("Fixes 102 vulnerabilities, 2 critical and 14 high.")
    expect(baseImageFixes({ compared: true, fixes: 1, adds: 5, counts: { low: 1 } })).toBe("Fixes 1 vulnerability. The newer packages have 5 of their own.")
  })
  it("doesn't claim a fix it can't show", () => {
    expect(baseImageFixes({ compared: true, fixes: 0, adds: 0, counts: {} })).toContain("no known vulnerabilities")
    expect(baseImageFixes({ compared: false, fixes: 0, adds: 0, counts: {} })).not.toContain("vulnerabilities")
  })
})

it("says nothing about a finding nothing fixes", () => {
  expect(fixLabel({})).toBe("")
  expect(fixLabel({ fixedBy: "rebuild" })).toBe("Fixed by a rebuild")
})

it("says why an update doesn't come by itself", () => {
  expect(baseImageSchedule({ automatic: true })).toContain("by itself")
  expect(baseImageSchedule({ automatic: false })).toBe("")
  expect(baseImageSchedule({ automatic: false, skipped: "rollback", paused: true })).toContain("rolled it back")
  expect(baseImageSchedule({ automatic: false, paused: true })).toContain("paused")
})

it("says what's wrong with a runtime", () => {
  expect(runtimeFindings({ fixes: 3, counts: { high: 1, medium: 2 }, runtimes: ["Node.js 22.10.0"] })).toBe("Node.js 22.10.0 has 3 vulnerabilities, 1 high, with a fix.")
  expect(runtimeFindings({ fixes: 4, counts: {}, runtimes: ["Node.js 22.10.0", "tar 6.2.0", "glob 9.0.0"] })).toBe("Node.js 22.10.0, tar 6.2.0 and 1 more have 4 vulnerabilities, with a fix.")
})

it("says when a rebuild comes, or why it doesn't", () => {
  expect(rebuildSchedule({ automatic: true })).toContain("rebuilds the commit that runs")
  expect(rebuildSchedule({ automatic: false })).toContain("off for this app")
  expect(rebuildSchedule({ automatic: false, skipped: "unhealthy" })).toContain("undid it")
  expect(rebuildSchedule({ automatic: false, paused: true })).toContain("paused")
})
