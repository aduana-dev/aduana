import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { toast } from "@yusufceng1z/ding-react"

import { UserConnectionsDialog } from "@/components/connect-claude"
import { ErrorNotice, Page } from "@/components/page"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { api, type Me, type Role, type User } from "@/lib/api"
import { useRoles } from "@/lib/roles"

export function UsersPage({ me }: { me: Me }) {
  const queryClient = useQueryClient()
  const users = useQuery({ queryKey: ["users"], queryFn: () => api.get<{ users: User[] }>("/users").then((r) => r.users) })
  const roles = useRoles()
  const labelOf = (name: Role) => roles.data?.find((r) => r.name === name)?.label ?? name
  const refresh = () => Promise.all([
    queryClient.invalidateQueries({ queryKey: ["users"] }),
    queryClient.invalidateQueries({ queryKey: ["me"] }),
  ])
  const [connections, setConnections] = useState<User | null>(null)
  const toggle = useMutation({
    mutationFn: (u: User) => api.patch(`/users/${u.id}`, { disabled: !u.disabledAt }),
    onSuccess: refresh,
    onError: (e) => toast.error(e.message),
  })
  return (
    <Page
      title="Users"
      description={`People appear here after their first sign-in. Their role comes from their identity provider groups each time they sign in. Disabling a user signs them out at once. ${
        roles.data?.map((r) => r.description ? `${r.label}: ${r.description.toLowerCase()}.` : "").filter(Boolean).join(" ") ?? ""}`}
    >
      {users.isPending && <Skeleton className="h-40" />}
      {users.isError && <ErrorNotice error={users.error} />}
      {users.data && (
        <div className="overflow-x-auto rounded-lg border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>User</TableHead>
                <TableHead>Role</TableHead>
                <TableHead>Teams</TableHead>
                <TableHead>Last sign-in</TableHead>
                <TableHead><span className="sr-only">Actions</span></TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {users.data.map((u) => (
                <TableRow key={u.id}>
                  <TableCell>
                    <div className="flex items-center gap-2 font-medium">
                      {u.displayName}
                      {u.disabledAt && <Badge variant="destructive">Disabled</Badge>}
                    </div>
                    <div className="text-muted-foreground text-xs">{u.email}</div>
                  </TableCell>
                  <TableCell>
                    {u.role ? (
                      <span className="text-sm">{labelOf(u.role)}</span>
                    ) : (
                      <Badge variant="outline" title="None of their identity provider groups maps to a role">No role</Badge>
                    )}
                  </TableCell>
                  <TableCell>
                    <div className="flex flex-wrap gap-1">
                      {u.teamNames.map((g) => <Badge key={g} variant="secondary">{g}</Badge>)}
                    </div>
                  </TableCell>
                  <TableCell className="text-muted-foreground text-sm">
                    {u.lastLoginAt ? new Date(u.lastLoginAt).toLocaleString() : "Never"}
                  </TableCell>
                  <TableCell className="text-right">
                    <div className="flex justify-end gap-2">
                      <Button variant="ghost" size="sm" onClick={() => setConnections(u)}>Connected apps</Button>
                      {u.id !== me.user.id && (
                        <Button variant="outline" size="sm" disabled={toggle.isPending} onClick={() => toggle.mutate(u)}>
                          {u.disabledAt ? "Enable" : "Disable"}
                        </Button>
                      )}
                    </div>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
      <UserConnectionsDialog user={connections} onClose={() => setConnections(null)} />
    </Page>
  )
}
