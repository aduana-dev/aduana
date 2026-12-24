// @vitest-environment jsdom
import { beforeEach, describe, expect, it } from "vitest"

import { defaultRange, dropInstance, recall, remember, storageKeyFor, withChanges, type Memory } from "@/lib/observability-filters"

const storageKey = storageKeyFor("user-1", "project-a")

function memory(overrides: Partial<Memory> = {}): Memory {
  return { storageKey, keys: ["range", "sort", "pill", "oapp"], draft: { current: null }, ...overrides }
}

beforeEach(() => localStorage.clear())

describe("storageKeyFor", () => {
  it("keeps each user's and each project's filters apart", () => {
    expect(storageKeyFor("user-1", "project-a")).not.toBe(storageKeyFor("user-2", "project-a"))
    expect(storageKeyFor("user-1", "project-a")).not.toBe(storageKeyFor("user-1", "project-b"))
  })
})

describe("withChanges", () => {
  it("writes the range when nothing else sets it", () => {
    expect(withChanges(new URLSearchParams(), {}).get("range")).toBe(defaultRange)
  })

  it("replaces a parameter and removes it when the change is null", () => {
    const params = new URLSearchParams("sort=oldest&range=1h")
    const next = withChanges(params, { sort: "newest", range: null })
    expect(next.get("sort")).toBe("newest")
    expect(next.get("range")).toBe(defaultRange)
  })

  it("keeps every value of a list parameter", () => {
    const next = withChanges(new URLSearchParams(), { pill: ["level=error", "service=api"] })
    expect(next.getAll("pill")).toEqual(["level=error", "service=api"])
  })

  it("doesn't change the parameters it was given", () => {
    const params = new URLSearchParams("sort=oldest")
    withChanges(params, { sort: "newest" })
    expect(params.get("sort")).toBe("oldest")
  })
})

describe("dropInstance", () => {
  it("removes only the instance pill", () => {
    const p = new URLSearchParams()
    p.append("pill", "instance=api-1")
    p.append("pill", "level=error")
    p.append("pill", "instance!=api-2")
    dropInstance(p)
    expect(p.getAll("pill")).toEqual(["level=error"])
  })
})

describe("remember and recall", () => {
  it("gives back what was remembered", () => {
    remember(memory(), [["range", "1h"], ["sort", "oldest"]])
    expect(recall(memory())).toEqual([["range", "1h"], ["sort", "oldest"]])
  })

  it("leaves out parameters that aren't filters of the view", () => {
    remember(memory(), [["range", "1h"], ["trace", "abc"]])
    expect(recall(memory())).toEqual([["range", "1h"]])
  })

  it("doesn't remember a trace ID picked as a pill", () => {
    remember(memory({ keys: ["pill"] }), [["pill", "trace_id=4bf92f3577b34da6a3ce929d0e0e4736"], ["pill", "level=error"]])
    expect(recall(memory({ keys: ["pill"] }))).toEqual([["pill", "level=error"]])
  })

  it("keeps an instance pill for the environment it was picked in", () => {
    remember(memory({ place: "@production" }), [["pill", "instance=api-1"], ["pill", "level=error"]])
    expect(recall(memory({ place: "@production" }))).toEqual([["pill", "instance=api-1"], ["pill", "level=error"]])
  })

  it("leaves out an instance pill picked in another environment", () => {
    remember(memory({ place: "@staging" }), [["pill", "instance=api-1"], ["pill", "level=error"]])
    expect(recall(memory({ place: "@production" }))).toEqual([["pill", "level=error"]])
  })

  it("keeps the search text of a remembered view", () => {
    remember(memory({ keys: ["lq"] }), [["lq", "timeout"]])
    expect(recall(memory({ keys: ["lq"] }))).toEqual([["lq", "timeout"]])
  })

  it("returns nothing when storage holds nothing", () => {
    expect(recall(memory())).toEqual([])
  })
})
