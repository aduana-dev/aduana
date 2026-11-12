import { useMutation, useQueryClient } from "@tanstack/react-query"
import { Check, Copy } from "lucide-react"
import { QRCodeSVG } from "qrcode.react"
import { useEffect, useRef, useState, type FormEvent } from "react"
import { Navigate, useNavigate } from "react-router-dom"
import { toast } from "@yusufceng1z/ding-react"

import { Brand } from "@/components/brand"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Checkbox } from "@/components/ui/checkbox"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { api, setCsrfToken, type Me } from "@/lib/api"

function Shell({ title, description, children }: { title: string; description: string; children: React.ReactNode }) {
  return (
    <main className="bg-muted/40 flex min-h-svh flex-col items-center justify-center gap-6 p-4">
      <Brand />
      <Card className="w-full max-w-md">
        <CardHeader>
          <CardTitle>{title}</CardTitle>
          <CardDescription>{description}</CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">{children}</CardContent>
      </Card>
    </main>
  )
}

function FormError({ error }: { error: Error | null }) {
  if (!error) return null
  return (
    <Alert variant="destructive">
      <AlertDescription>{error.message}</AlertDescription>
    </Alert>
  )
}

function ChangePassword({ onDone }: { onDone: () => void }) {
  const [current, setCurrent] = useState("")
  const [next, setNext] = useState("")
  const save = useMutation({
    mutationFn: () => api.post("/auth/password", { currentPassword: current, newPassword: next }),
    onSuccess: onDone,
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    save.mutate()
  }
  return (
    <Shell title="Choose a new password" description="The starting password only works for this first sign-in.">
      <form onSubmit={submit} className="flex flex-col gap-4">
        <FormError error={save.error} />
        <div className="grid gap-2">
          <Label htmlFor="current">Current password</Label>
          <Input id="current" type="password" autoComplete="current-password" required value={current}
            onChange={(e) => setCurrent(e.target.value)} />
        </div>
        <div className="grid gap-2">
          <Label htmlFor="new">New password</Label>
          <Input id="new" type="password" autoComplete="new-password" required minLength={12} value={next}
            onChange={(e) => setNext(e.target.value)} />
          <p className="text-muted-foreground text-xs">Use at least 12 characters.</p>
        </div>
        <Button type="submit" disabled={save.isPending}>Continue</Button>
      </form>
    </Shell>
  )
}

function EnrollMFA({ onCodes }: { onCodes: (codes: string[]) => void }) {
  const [code, setCode] = useState("")
  const enroll = useMutation({
    mutationFn: () => api.post<{ otpauthUrl: string; secret: string }>("/auth/mfa/enroll"),
  })
  // Enrolling replaces the stored secret, so it must run exactly once per visit.
  const started = useRef(false)
  const { mutate: start } = enroll
  useEffect(() => {
    if (started.current) return
    started.current = true
    start()
  }, [start])
  const confirm = useMutation({
    mutationFn: () => api.post<{ recoveryCodes: string[] }>("/auth/mfa/confirm", { code }),
    onSuccess: async (data) => {
      // The session rotated, so fetch the new CSRF token without leaving this flow.
      const me = await api.get<Me>("/auth/me")
      setCsrfToken(me.csrfToken)
      onCodes(data.recoveryCodes)
    },
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    confirm.mutate()
  }
  return (
    <Shell title="Set up two-step sign-in" description="Scan this with an authenticator app, then enter the 6-digit code it shows.">
      <FormError error={enroll.error ?? confirm.error} />
      {enroll.data && (
        <>
          <div className="flex justify-center rounded-lg bg-white p-4">
            <QRCodeSVG value={enroll.data.otpauthUrl} size={176} title="Authenticator setup code" />
          </div>
          <details className="text-muted-foreground text-xs">
            <summary className="cursor-pointer">Can't scan it?</summary>
            <code className="mt-2 block break-all select-all">{enroll.data.secret}</code>
          </details>
          <form onSubmit={submit} className="flex flex-col gap-4">
            <div className="grid gap-2">
              <Label htmlFor="code">6-digit code</Label>
              <Input id="code" inputMode="numeric" autoComplete="one-time-code" pattern="[0-9]{6}" maxLength={6}
                required value={code} onChange={(e) => setCode(e.target.value)} />
            </div>
            <Button type="submit" disabled={confirm.isPending}>Confirm</Button>
          </form>
        </>
      )}
    </Shell>
  )
}

function RecoveryCodes({ codes, onDone }: { codes: string[]; onDone: () => void }) {
  const [saved, setSaved] = useState(false)
  const [copied, setCopied] = useState(false)
  async function copy() {
    try {
      await navigator.clipboard.writeText(codes.join("\n"))
      setCopied(true)
    } catch {
      toast.error("Couldn't copy. Select the codes and copy them by hand.")
    }
  }
  return (
    <Shell title="Save your recovery codes" description="Each code signs you in once if you lose your authenticator. They won't be shown again.">
      <ul className="bg-muted grid gap-1 rounded-lg p-4 text-center font-mono text-sm select-all">
        {codes.map((c) => <li key={c}>{c}</li>)}
      </ul>
      <Button variant="outline" onClick={copy}>
        {copied ? <Check /> : <Copy />} {copied ? "Copied" : "Copy codes"}
      </Button>
      <div className="flex items-center gap-2">
        <Checkbox id="saved" checked={saved} onCheckedChange={(v) => setSaved(v === true)} />
        <Label htmlFor="saved">I've stored these somewhere safe</Label>
      </div>
      <Button disabled={!saved} onClick={onDone}>Finish</Button>
    </Shell>
  )
}

function VerifyMFA({ onDone }: { onDone: () => void }) {
  const [useRecovery, setUseRecovery] = useState(false)
  const [value, setValue] = useState("")
  const verify = useMutation({
    mutationFn: () => api.post("/auth/mfa/verify", useRecovery ? { recoveryCode: value } : { code: value }),
    onSuccess: onDone,
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    verify.mutate()
  }
  return (
    <Shell title="Enter your code" description={useRecovery ? "Each recovery code works once." : "Open your authenticator app for a 6-digit code."}>
      <form onSubmit={submit} className="flex flex-col gap-4">
        <FormError error={verify.error} />
        <div className="grid gap-2">
          <Label htmlFor="mfa">{useRecovery ? "Recovery code" : "6-digit code"}</Label>
          <Input id="mfa" autoFocus required value={value} autoComplete="one-time-code"
            inputMode={useRecovery ? "text" : "numeric"} onChange={(e) => setValue(e.target.value)} />
        </div>
        <Button type="submit" disabled={verify.isPending}>Sign in</Button>
        <Button type="button" variant="ghost" size="sm" onClick={() => { setUseRecovery(!useRecovery); setValue("") }}>
          {useRecovery ? "Use my authenticator app" : "Use a recovery code"}
        </Button>
      </form>
    </Shell>
  )
}

export function SetupPage({ me }: { me: Me }) {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const [codes, setCodes] = useState<string[] | null>(null)
  const refresh = () => queryClient.invalidateQueries({ queryKey: ["me"] })
  const finish = async () => {
    await refresh()
    navigate("/", { replace: true })
  }

  if (codes) return <RecoveryCodes codes={codes} onDone={finish} />
  if (me.stage === "full") return <Navigate to="/" replace />
  if (me.next === "change_password") return <ChangePassword onDone={refresh} />
  if (me.next === "enroll_mfa") return <EnrollMFA onCodes={setCodes} />
  return <VerifyMFA onDone={finish} />
}
