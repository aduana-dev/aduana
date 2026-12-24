import { useQuery } from "@tanstack/react-query"
import { useSearchParams } from "react-router-dom"

import scene from "@/assets/brand/scene.avif"
import { Brand } from "@/components/brand"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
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
    // The scene is a night scene, so this page is dark in both themes, as the landing page's hero is.
    <main className="dark text-foreground relative isolate flex min-h-svh flex-col justify-end bg-[#1e1e2e] px-6 pt-72 pb-10 sm:px-12 md:pt-24 lg:px-20 lg:pb-16">
      <img src={scene} alt="" className="absolute inset-0 -z-20 size-full object-cover object-[78%_0] max-md:h-96 md:object-[100%_60%]" />
      {/* On a narrow screen the scene sits above the text and fades into it. */}
      <div aria-hidden className="absolute inset-0 -z-10 bg-[linear-gradient(transparent_8rem,#1e1e2e_20rem)] md:hidden" />
      <Brand className="text-3xl" markClassName="size-14" />
      <h1 className="display mt-6 max-w-[8em] text-5xl leading-[0.98] text-balance lg:text-7xl">Every deploy clears customs.</h1>
      <p className="text-muted-foreground mt-5 max-w-md text-lg">Sign in to ship and run your apps from one place.</p>
      {error && (
        <Alert variant="destructive" className="mt-6 max-w-md">
          <AlertDescription>{error}</AlertDescription>
        </Alert>
      )}
      <Button asChild size="xl" className="mt-8 self-start">
        <a href="/api/v1/auth/oidc/start">Continue with {config.data?.oidcLabel ?? "single sign-on"}</a>
      </Button>
    </main>
  )
}
