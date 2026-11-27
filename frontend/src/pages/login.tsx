import { useQuery } from "@tanstack/react-query"
import { useSearchParams } from "react-router-dom"

import { Brand } from "@/components/brand"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { api, type AuthConfig } from "@/lib/api"

const oidcErrors: Record<string, string> = {
  account_disabled: "Your account has been disabled. Ask an Admin for help.",
  no_role: "None of your identity provider groups gives access to Aduana. Ask an Admin to add you to one.",
  provider_unavailable: "Single sign-on is unavailable right now. Try again shortly.",
  provider_denied: "Your identity provider didn't allow this sign-in.",
  email_missing: "Your identity provider didn't share an email address.",
}

// People sign in only through the identity provider.
export function LoginPage() {
  const [params] = useSearchParams()
  const config = useQuery({ queryKey: ["auth-config"], queryFn: () => api.get<AuthConfig>("/auth/config") })
  const code = params.get("error")
  const error = code ? (oidcErrors[code] ?? "We couldn't sign you in. Try again.") : ""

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
          <Button asChild>
            <a href="/api/v1/auth/oidc/start">Continue with {config.data?.oidcLabel ?? "single sign-on"}</a>
          </Button>
        </CardContent>
      </Card>
    </main>
  )
}
