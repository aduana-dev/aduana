import { useMutation, useQuery } from "@tanstack/react-query"
import { Monitor, TriangleAlert } from "lucide-react"
import { useState } from "react"

import { Brand } from "@/components/brand"
import { RadioCards } from "@/components/deploy-strategy-settings"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardDescription, CardFooter, CardHeader, CardTitle } from "@/components/ui/card"
import { Skeleton } from "@/components/ui/skeleton"
import { api, type ConsentView, type Me } from "@/lib/api"

// The authorization request travels in the URL; the backend checks it again on submit.
function authorizeParams(search: URLSearchParams) {
  const keys = ["response_type", "client_id", "redirect_uri", "code_challenge", "code_challenge_method", "state", "scope", "resource"]
  return Object.fromEntries(keys.map((k) => [k, search.get(k) ?? ""]))
}

const returnKey = "aduana.oauthReturn"

// rememberAuthorize keeps the consent page's address across the identity provider's
// sign-in, which always lands back on "/".
export function rememberAuthorize(path: string) {
  try {
    sessionStorage.setItem(returnKey, JSON.stringify({ path, at: Date.now() }))
  } catch {
    // Without storage the person opens the link from their MCP client again.
  }
}

// takeAuthorize returns the remembered consent page, once, if it's recent.
export function takeAuthorize(): string | null {
  try {
    const raw = sessionStorage.getItem(returnKey)
    sessionStorage.removeItem(returnKey)
    if (!raw) return null
    const { path, at } = JSON.parse(raw) as { path: string; at: number }
    if (typeof path !== "string" || !path.startsWith("/oauth/authorize?") || Date.now() - at > 10 * 60_000) return null
    return path
  } catch {
    return null
  }
}

// OAuthAuthorizePage is the consent page an MCP client such as Claude Code opens: the
// person chooses whether it may connect, and whether it may only read or also change things.
export function OAuthAuthorizePage({ me }: { me: Me }) {
  const [search] = useState(() => new URLSearchParams(window.location.search))
  const params = authorizeParams(search)
  const view = useQuery({
    queryKey: ["oauth-authorize", search.toString()],
    queryFn: () => api.get<ConsentView>(`/oauth/authorize?${search.toString()}`),
    retry: false,
  })
  const [scope, setScope] = useState<"read" | "write">("read")
  const decide = useMutation({
    mutationFn: (allow: boolean) => api.post<{ redirect: string }>("/oauth/authorize", { params, allow, scope }),
    onSuccess: (r) => window.location.assign(r.redirect),
  })
  const v = view.data

  return (
    <main className="yard flex min-h-svh flex-col items-center justify-center gap-6 p-4">
      <Brand />
      <Card className="w-full max-w-md">
        {view.isPending && <CardContent><Skeleton className="h-48" /></CardContent>}
        {view.isError && (
          <>
            <CardHeader>
              <CardTitle>This connection can't go ahead</CardTitle>
            </CardHeader>
            <CardContent>
              <Alert variant="destructive">
                <AlertDescription>{view.error.message}</AlertDescription>
              </Alert>
            </CardContent>
          </>
        )}
        {v && (
          <>
            <CardHeader>
              <CardTitle>Allow {v.clientName} to use aduana?</CardTitle>
              <CardDescription>
                It will act as you, {me.user.displayName} ({me.user.email}), with your permissions. Everything it does is
                recorded in the audit log under your name, marked as coming from {v.clientName}.
              </CardDescription>
            </CardHeader>
            <CardContent className="flex flex-col gap-4">
              {v.loopback ? (
                <Alert>
                  <Monitor />
                  <AlertTitle>A program on this computer</AlertTitle>
                  <AlertDescription>
                    aduana hands the connection to <code className="text-xs">{v.redirectHost}</code>. Only allow it if you
                    just started this from {v.clientName} yourself.
                  </AlertDescription>
                </Alert>
              ) : (
                <Alert variant="destructive">
                  <TriangleAlert />
                  <AlertTitle>A website, not a program on this computer</AlertTitle>
                  <AlertDescription>
                    aduana hands the connection to <code className="text-xs">{v.redirectHost}</code>. Only allow it if you
                    know and trust that site.
                  </AlertDescription>
                </Alert>
              )}
              <RadioCards label="What it may do" value={scope} onChange={setScope} options={[
                { value: "read", title: "Read only", description: "See your projects, apps, settings, deploys, logs and metrics. It can't change anything, except send feedback about aduana once you agree." },
                {
                  value: "write", title: "Read and change", disabled: !v.allowWrite,
                  description: v.allowWrite
                    ? "Also create apps, change settings and variables, and deploy, as far as your permissions allow. Deploys show you their plan first."
                    : `${v.clientName} only asked to read.`,
                },
              ]} />
              <p className="text-muted-foreground text-xs">
                The connection lasts {v.days} days, then you sign in again. You can end it any time under Profile → Connected apps.
              </p>
              {decide.error && (
                <Alert variant="destructive">
                  <AlertDescription>{decide.error.message}</AlertDescription>
                </Alert>
              )}
            </CardContent>
            <CardFooter className="justify-end gap-2">
              <Button variant="outline" disabled={decide.isPending} onClick={() => decide.mutate(false)}>Deny</Button>
              <Button disabled={decide.isPending} onClick={() => decide.mutate(true)}>Allow</Button>
            </CardFooter>
          </>
        )}
      </Card>
    </main>
  )
}
