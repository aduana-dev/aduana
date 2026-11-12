import { useQuery, useQueryClient } from "@tanstack/react-query"
import { useState, type FormEvent } from "react"
import { useSearchParams } from "react-router-dom"

import { Brand } from "@/components/brand"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { api, type AuthConfig } from "@/lib/api"

const oidcErrors: Record<string, string> = {
  account_disabled: "Your account has been disabled. Ask an Admin for help.",
  provider_unavailable: "Single sign-on is unavailable right now. Try again shortly.",
  provider_denied: "Your identity provider didn't allow this sign-in.",
  email_missing: "Your identity provider didn't share an email address.",
}

export function LoginPage() {
  const [params] = useSearchParams()
  const queryClient = useQueryClient()
  const config = useQuery({ queryKey: ["auth-config"], queryFn: () => api.get<AuthConfig>("/auth/config") })
  const [email, setEmail] = useState("")
  const [password, setPassword] = useState("")
  const [showLocal, setShowLocal] = useState(false)
  const [busy, setBusy] = useState(false)
  const code = params.get("error")
  const [error, setError] = useState(code ? (oidcErrors[code] ?? "We couldn't sign you in. Try again.") : "")
  const oidc = config.data?.oidcEnabled

  async function submit(e: FormEvent) {
    e.preventDefault()
    setBusy(true)
    setError("")
    try {
      await api.post("/auth/login", { email, password })
      await queryClient.invalidateQueries({ queryKey: ["me"] })
    } catch (err) {
      setError(err instanceof Error ? err.message : "We couldn't sign you in.")
    } finally {
      setBusy(false)
    }
  }

  async function devAdmin() {
    setBusy(true)
    setError("")
    try {
      await api.post("/auth/dev-admin", {})
      await queryClient.invalidateQueries({ queryKey: ["me"] })
    } catch (err) {
      setError(err instanceof Error ? err.message : "We couldn't sign you in.")
    } finally {
      setBusy(false)
    }
  }

  return (
    <main className="bg-muted/40 flex min-h-svh flex-col items-center justify-center gap-6 p-4">
      <Brand />
      <Card className="w-full max-w-sm">
        <CardHeader>
          <CardTitle>Sign in</CardTitle>
          <CardDescription>Ship and run your apps from one place.</CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          {error && (
            <Alert variant="destructive">
              <AlertDescription>{error}</AlertDescription>
            </Alert>
          )}
          {oidc && (
            <Button asChild>
              <a href="/api/v1/auth/oidc/start">Continue with {config.data?.oidcLabel}</a>
            </Button>
          )}
          {config.data?.devAdminLogin && (
            <Button variant="secondary" onClick={devAdmin} disabled={busy}>
              Continue as local Admin (dev)
            </Button>
          )}
          {oidc && !showLocal ? (
            <Button variant="ghost" size="sm" onClick={() => setShowLocal(true)}>
              Sign in with the local Admin account
            </Button>
          ) : (
            config.data && (
              <form onSubmit={submit} className="flex flex-col gap-4">
                <div className="grid gap-2">
                  <Label htmlFor="email">Email</Label>
                  <Input id="email" type="email" autoComplete="username" required value={email}
                    onChange={(e) => setEmail(e.target.value)} />
                </div>
                <div className="grid gap-2">
                  <Label htmlFor="password">Password</Label>
                  <Input id="password" type="password" autoComplete="current-password" required value={password}
                    onChange={(e) => setPassword(e.target.value)} />
                </div>
                <Button type="submit" variant={oidc ? "outline" : "default"} disabled={busy}>
                  {busy ? "Signing in…" : "Sign in"}
                </Button>
              </form>
            )
          )}
        </CardContent>
      </Card>
    </main>
  )
}
