import { Check, CircleX, Lock } from "lucide-react"
import { Spinner } from "@/components/ui/spinner"
import { useEffect, useRef, useState, type ReactNode } from "react"

import { api } from "@/lib/api"

const restrictedNote = "Blocked by the restricted Pod Security Standard every environment enforces"

// canonical writes a value so that equal settings always give equal text: keys sorted,
// and missing values, nulls, and empty lists treated alike, since the server fills those
// in and orders keys its own way. Comparing raw JSON made every save look like a change,
// which saved again in a loop.
export function canonical(v: unknown): string {
  const clean = (x: unknown): unknown => {
    if (Array.isArray(x)) return x.map(clean)
    if (x && typeof x === "object") {
      const out: Record<string, unknown> = {}
      for (const k of Object.keys(x).sort()) {
        const val = (x as Record<string, unknown>)[k]
        if (val === undefined || val === null || (Array.isArray(val) && val.length === 0)) continue
        out[k] = clean(val)
      }
      return out
    }
    return x
  }
  return JSON.stringify(clean(v))
}

// useDraft keeps local edits until saved, and takes server changes when there are none.
export function useDraft<T>(saved: T) {
  const savedKey = canonical(saved)
  const [draft, setDraft] = useState(saved)
  const [base, setBase] = useState(savedKey)
  useEffect(() => {
    if (canonical(draft) === base || canonical(draft) === savedKey) {
      setDraft(saved)
    }
    setBase(savedKey)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [savedKey])
  return { draft, setDraft, dirty: canonical(draft) !== savedKey, reset: () => setDraft(saved) }
}

// Section saves on its own, so it shows a status line rather than a Save button.
// Section is a titled group of settings. hideTitle leaves the heading out, for a section
// placed under a heading of its own, such as one in the app's Settings tab.
export function Section({ title, description, canEdit, permission, status, hideTitle, children }: {
  title: string; description: string; canEdit: boolean; permission: string; status?: ReactNode; hideTitle?: boolean; children: ReactNode
}) {
  return (
    <section className="grid gap-4" aria-label={hideTitle ? title : undefined}>
      <div className="flex items-start justify-between gap-4">
        <div className="grid gap-1">
          {!hideTitle && <h3 className="text-sm font-semibold">{title}</h3>}
          <p className="text-muted-foreground text-xs">{description}</p>
        </div>
        {canEdit ? (
          <div className="shrink-0 text-xs" aria-live="polite">{status}</div>
        ) : (
          <span className="text-muted-foreground flex shrink-0 items-center gap-1.5 text-xs">
            <Lock className="size-3.5" />Requires the <em>{permission}</em> permission
          </span>
        )}
      </div>
      <fieldset disabled={!canEdit} className="grid gap-1 rounded-lg border">{children}</fieldset>
    </section>
  )
}

export function Row({ label, hint, children, locked }: { label: string; hint: string; children: ReactNode; locked?: boolean }) {
  return (
    <div className="flex items-center justify-between gap-6 border-b px-4 py-3 last:border-b-0">
      <div className="grid gap-0.5">
        <span className="text-sm">{label}</span>
        <span className="text-muted-foreground text-xs">{locked ? restrictedNote : hint}</span>
      </div>
      <div className="shrink-0">{children}</div>
    </div>
  )
}

// useAutosave saves a drawer section a moment after the last edit, and when the panel
// closes. Changes go live with the others through Apply, so there's no Save button. A version the server
// refused isn't sent again until it changes.
export function useAutosave<T>(path: string, draft: T, dirty: boolean, problem: string | null, onChanged: () => void, savedLabel = "Saved. Apply to deploy"): ReactNode {
  const key = canonical(draft)
  const [saving, setSaving] = useState(false)
  const [failure, setFailure] = useState<{ key: string; message: string } | null>(null)
  // The last version this hook saved. It's never sent twice, so a server that writes the
  // same settings back differently can't start a save loop.
  const sent = useRef<string | null>(null)
  const pending = dirty && key !== sent.current
  const latest = useRef({ path, draft, key, onChanged, ready: false })
  latest.current = { path, draft, key, onChanged, ready: pending && !problem && failure?.key !== key }

  const flush = useRef(async () => {
    const { path: p, draft: d, key: k, onChanged: changed, ready } = latest.current
    if (!ready) return
    setSaving(true)
    try {
      await api.put(p, d)
      sent.current = k
      setFailure(null)
      changed()
    } catch (e) {
      setFailure({ key: k, message: e instanceof Error ? e.message : String(e) })
    } finally {
      setSaving(false)
    }
  }).current

  useEffect(() => {
    if (!pending || saving || problem || failure?.key === key) return
    const t = setTimeout(flush, 700)
    return () => clearTimeout(t)
  }, [key, pending, saving, problem, failure, flush])

  // Save what's left when the panel closes.
  useEffect(() => () => { void flush() }, [flush])

  if (saving) return <span className="text-muted-foreground flex items-center gap-1.5"><Spinner className="size-3.5" aria-hidden="true" />Saving…</span>
  if (dirty && problem) return <span className="text-muted-foreground">Not saved yet: {problem}</span>
  if (failure?.key === key) return <span className="text-destructive flex items-center gap-1.5"><CircleX className="size-3.5 shrink-0" />Not saved: {failure.message}</span>
  if (pending) return <span className="text-muted-foreground">Saving…</span>
  return <span className="text-muted-foreground flex items-center gap-1.5"><Check className="size-3.5" />{savedLabel}</span>
}
