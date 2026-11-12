import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { toast } from "@yusufceng1z/ding-react"

import { ErrorNotice, Page } from "@/components/page"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { api, type Me, type User } from "@/lib/api"

export function UsersPage({ me }: { me: Me }) {
  const queryClient = useQueryClient()
  const users = useQuery({ queryKey: ["users"], queryFn: () => api.get<{ users: User[] }>("/users").then((r) => r.users) })
  const toggle = useMutation({
    mutationFn: (u: User) => api.patch(`/users/${u.id}`, { disabled: !u.disabledAt }),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["users"] }),
    onError: (e) => toast.error(e.message),
  })
  return (
    <Page title="Users" description="People appear here after their first sign-in. Disabling a user signs them out at once.">
      {users.isPending && <Skeleton className="h-40" />}
      {users.isError && <ErrorNotice error={users.error} />}
      {users.data && (
        <div className="overflow-x-auto rounded-lg border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>User</TableHead>
                <TableHead>Groups</TableHead>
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
                      {u.isLocal && <Badge variant="outline">Local</Badge>}
                      {u.disabledAt && <Badge variant="destructive">Disabled</Badge>}
                    </div>
                    <div className="text-muted-foreground text-xs">{u.email}</div>
                  </TableCell>
                  <TableCell>
                    <div className="flex flex-wrap gap-1">
                      {u.groupNames.map((g) => <Badge key={g} variant="secondary">{g}</Badge>)}
                    </div>
                  </TableCell>
                  <TableCell className="text-muted-foreground text-sm">
                    {u.lastLoginAt ? new Date(u.lastLoginAt).toLocaleString() : "Never"}
                  </TableCell>
                  <TableCell className="text-right">
                    {u.id !== me.user.id && (
                      <Button variant="outline" size="sm" disabled={toggle.isPending} onClick={() => toggle.mutate(u)}>
                        {u.disabledAt ? "Enable" : "Disable"}
                      </Button>
                    )}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
    </Page>
  )
}
