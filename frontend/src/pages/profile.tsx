import { useQuery } from "@tanstack/react-query"
import { Link } from "react-router-dom"

import { ErrorNotice, Page } from "@/components/page"
import { Badge } from "@/components/ui/badge"
import { Skeleton } from "@/components/ui/skeleton"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { api, type Profile } from "@/lib/api"

function Field({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="grid gap-1 sm:grid-cols-[10rem_1fr] sm:gap-4">
      <dt className="text-muted-foreground text-sm">{label}</dt>
      <dd className="min-w-0 text-sm break-words">{children}</dd>
    </div>
  )
}

const when = (t: string | null) => (t ? new Date(t).toLocaleString() : "Never")

// ProfilePage shows the signed-in person's record. It's read-only: it all comes from the
// identity provider, or from the people who manage teams.
export function ProfilePage() {
  const profile = useQuery({ queryKey: ["profile"], queryFn: () => api.get<Profile>("/auth/profile") })
  const p = profile.data
  return (
    <Page
      title="Profile"
      description="Your details come from your identity provider and update each time you sign in. To change them, or your groups, ask whoever runs it."
    >
      {profile.isPending && <Skeleton className="h-60" />}
      {profile.isError && <ErrorNotice error={profile.error} />}
      {p && (
        <div className="flex flex-col gap-6">
          <section className="rounded-lg border p-4">
            <h2 className="mb-3 text-sm font-medium">Personal information</h2>
            <dl className="grid gap-3">
              <Field label="Name">{p.displayName}</Field>
              <Field label="Email">{p.email}</Field>
              <Field label="Role">{p.role.label || <span className="text-muted-foreground">None</span>}</Field>
              <Field label="Identity provider"><code className="text-xs">{p.issuer}</code></Field>
              <Field label="Account ID"><code className="text-xs">{p.subject}</code></Field>
              <Field label="Last sign-in">{when(p.lastLoginAt)}</Field>
              <Field label="First sign-in">{when(p.createdAt)}</Field>
            </dl>
          </section>

          <section className="flex flex-col gap-3">
            <div>
              <h2 className="text-sm font-medium">Identity provider groups</h2>
              <p className="text-muted-foreground text-sm">
                As of your last sign-in. Your role is the most powerful one your groups give.
              </p>
            </div>
            <div className="overflow-x-auto rounded-lg border">
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>Group</TableHead>
                    <TableHead>Gives</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {p.groups.length === 0 && (
                    <TableRow>
                      <TableCell colSpan={2} className="text-muted-foreground text-sm">Your identity provider sent no groups.</TableCell>
                    </TableRow>
                  )}
                  {p.groups.map((g) => (
                    <TableRow key={g.name}>
                      <TableCell className="font-mono text-xs">{g.name}</TableCell>
                      <TableCell>
                        <div className="flex flex-wrap gap-1">
                          {g.roles.map((r) => <Badge key={r}>Role: {r}</Badge>)}
                          {g.teams.map((t) => <Badge key={t} variant="secondary">Team: {t}</Badge>)}
                          {g.roles.length === 0 && g.teams.length === 0 && (
                            <span className="text-muted-foreground text-xs">Nothing in Aduana</span>
                          )}
                        </div>
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </div>
          </section>

          <section className="flex flex-col gap-3">
            <h2 className="text-sm font-medium">Teams</h2>
            {p.teams.length === 0 ? (
              <p className="text-muted-foreground text-sm">You're not in any team.</p>
            ) : (
              <div className="flex flex-wrap gap-2">
                {p.teams.map((t) => (
                  <Link key={t.id} to={`/teams/${t.id}`}>
                    <Badge variant="outline" className="gap-1">
                      {t.name}
                      {t.maintainer && <span className="text-muted-foreground">· maintainer</span>}
                      {t.source === "oidc" && <span className="text-muted-foreground">· from SSO</span>}
                    </Badge>
                  </Link>
                ))}
              </div>
            )}
          </section>
        </div>
      )}
    </Page>
  )
}
