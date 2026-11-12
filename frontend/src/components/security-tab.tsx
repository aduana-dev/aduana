import { Check, CircleX, LoaderCircle, Lock } from "lucide-react"
import { useEffect, useRef, useState, type ReactNode } from "react"

import { Badge } from "@/components/ui/badge"
import { Input } from "@/components/ui/input"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Switch } from "@/components/ui/switch"
import { api, type AppSpec, type SecuritySpec } from "@/lib/api"

const defaultSecurity: SecuritySpec = {
  runAsRoot: false, allowPrivilegeEscalation: false, privileged: false, readOnlyRootFilesystem: false,
  addCapabilities: [], seccompProfile: "RuntimeDefault", automountServiceAccountToken: false,
}

const restrictedNote = "Blocked by the environment's restricted Pod Security Standard"

interface Props {
  base: string
  spec: AppSpec
  canSecurity: boolean
  onChanged: () => void
}

export function SecurityTab({ base, spec, canSecurity, onChanged }: Props) {
  return (
    <div className="grid gap-8">
      <p className="text-muted-foreground text-sm">
        Every environment enforces the <Badge variant="outline">restricted</Badge> Pod Security Standard. Changes here are
        applied with the other changes from the canvas.
      </p>
      <WorkloadSection base={base} saved={{ ...defaultSecurity, ...spec.security }} canEdit={canSecurity} onChanged={onChanged} />
    </div>
  )
}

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
export function Section({ title, description, canEdit, permission, status, children }: {
  title: string; description: string; canEdit: boolean; permission: string; status?: ReactNode; children: ReactNode
}) {
  return (
    <section className="grid gap-4">
      <div className="flex items-start justify-between gap-4">
        <div className="grid gap-1">
          <h3 className="text-sm font-semibold">{title}</h3>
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
export function useAutosave<T>(path: string, draft: T, dirty: boolean, problem: string | null, onChanged: () => void): ReactNode {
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

  if (saving) return <span className="text-muted-foreground flex items-center gap-1.5"><LoaderCircle className="size-3.5 animate-spin" />Saving…</span>
  if (dirty && problem) return <span className="text-muted-foreground">Not saved yet: {problem}</span>
  if (failure?.key === key) return <span className="text-destructive flex items-center gap-1.5"><CircleX className="size-3.5 shrink-0" />Not saved: {failure.message}</span>
  if (pending) return <span className="text-muted-foreground">Saving…</span>
  return <span className="text-muted-foreground flex items-center gap-1.5"><Check className="size-3.5" />Saved. Apply to deploy</span>
}


function idValue(v: number | undefined) {
  return v === undefined ? "" : String(v)
}

function parseId(text: string): number | undefined {
  const t = text.trim()
  if (t === "" || !/^\d+$/.test(t)) return undefined
  return Number(t)
}

function WorkloadSection({ base, saved, canEdit, onChanged }: { base: string; saved: SecuritySpec; canEdit: boolean; onChanged: () => void }) {
  const { draft: s, setDraft, dirty } = useDraft(saved)
  const status = useAutosave(base + "/security", s, dirty && canEdit, null, onChanged)
  const set = (patch: Partial<SecuritySpec>) => setDraft({ ...s, ...patch })
  const netBind = s.addCapabilities.includes("NET_BIND_SERVICE")

  return (
    <Section title="Workload security" description="How the app's containers run on the node."
      canEdit={canEdit} permission="Edit app security settings" status={status}>
      <Row label="Run as non-root" hint="The container must not run as user 0." locked>
        <Switch checked={!s.runAsRoot} disabled aria-label="Run as non-root" />
      </Row>
      <Row label="Privileged" hint="Gives the container full access to the node." locked>
        <Switch checked={s.privileged} disabled aria-label="Privileged" />
      </Row>
      <Row label="Allow privilege escalation" hint="Lets a process gain more privileges than its parent." locked>
        <Switch checked={s.allowPrivilegeEscalation} disabled aria-label="Allow privilege escalation" />
      </Row>
      <Row label="Seccomp profile" hint="Filters the system calls the container can make." locked>
        <Select value={s.seccompProfile} disabled>
          <SelectTrigger className="w-40"><SelectValue /></SelectTrigger>
          <SelectContent>
            <SelectItem value="RuntimeDefault">RuntimeDefault</SelectItem>
            <SelectItem value="Unconfined">Unconfined</SelectItem>
          </SelectContent>
        </Select>
      </Row>
      <Row label="Capabilities" hint="All Linux capabilities are dropped. NET_BIND_SERVICE lets the app listen on ports below 1024.">
        <label className="flex items-center gap-2 text-xs">
          <Switch checked={netBind} aria-label="Add NET_BIND_SERVICE"
            onCheckedChange={(v) => set({ addCapabilities: v ? ["NET_BIND_SERVICE"] : [] })} />
          <code>NET_BIND_SERVICE</code>
        </label>
      </Row>
      <Row label="Read-only root filesystem" hint="The app can only write to /tmp, which is emptied on restart.">
        <Switch checked={s.readOnlyRootFilesystem} aria-label="Read-only root filesystem"
          onCheckedChange={(v) => set({ readOnlyRootFilesystem: v })} />
      </Row>
      <Row label="Mount service account token" hint="Lets the app call the Kubernetes API with its own identity.">
        <Switch checked={s.automountServiceAccountToken} aria-label="Mount service account token"
          onCheckedChange={(v) => set({ automountServiceAccountToken: v })} />
      </Row>
      {([
        ["runAsUser", "User ID", "Overrides the image's user. Leave empty to use the image's."],
        ["runAsGroup", "Group ID", "Overrides the image's primary group."],
        ["fsGroup", "Filesystem group", "Group that owns mounted volumes."],
      ] as const).map(([key, label, hint]) => (
        <Row key={key} label={label} hint={hint}>
          <Input className="w-32 font-mono text-xs" inputMode="numeric" placeholder="Image default"
            value={idValue(s[key])} aria-label={label}
            onChange={(e) => set({ [key]: parseId(e.target.value) })} />
        </Row>
      ))}
    </Section>
  )
}
