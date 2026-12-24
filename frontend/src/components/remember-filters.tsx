import { useLayoutEffect, useMemo, type ReactNode } from "react"
import { useSearchParams } from "react-router-dom"

import { useMe } from "@/lib/auth"
import { MemoryContext, defaultRange, recall, storageKeyFor, traceKeys, type Memory } from "@/lib/observability-filters"

// RememberFilters opens an Observability view with the filters the person last picked in
// this browser, unless the URL already has some: a link shows only what it says. scope is
// what they're remembered for, such as a project.
export function RememberFilters({ scope, keys, children }: { scope: string; keys: string[]; children: ReactNode }) {
  const userId = useMe().data?.user.id ?? ""
  const memory: Memory = useMemo(() => ({ storageKey: storageKeyFor(userId, scope), keys }), [userId, scope, keys])
  const [params, setParams] = useSearchParams()
  const bare = ![...keys, ...traceKeys].some((k) => params.has(k))
  // Before paint, and before the view reads anything with filters it's about to replace.
  useLayoutEffect(() => {
    if (!bare) return
    const next = new URLSearchParams(params)
    for (const [k, v] of recall(memory)) next.append(k, v)
    if (!next.has("range")) next.set("range", defaultRange)
    setParams(next, { replace: true })
  }, [bare, params, memory, setParams])
  if (bare) return null
  return <MemoryContext value={memory}>{children}</MemoryContext>
}
