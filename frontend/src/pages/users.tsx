import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { X } from "lucide-react"
import { useState, type FormEvent } from "react"
import { toast } from "@yusufceng1z/ding-react"

import { ErrorNotice, Page } from "@/components/page"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Skeleton } from "@/components/ui/skeleton"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { api, type Me, type OIDCRoleMapping, type Role, type RoleDef, type User } from "@/lib/api"
import { can } from "@/lib/auth"
import { useRoles } from "@/lib/roles"

function RoleMappings({ roles }: { roles: RoleDef[] }) {
  const queryClient = useQueryClient()
  const [claim, setClaim] = useState("")
  const mappable = roles.filter((r) => r.name !== "user") // Everyone unmapped is a user
  const [picked, setRole] = useState<Role>("")
  const role = picked || mappable[0]?.name || ""
  const labelOf = (name: Role) => roles.find((r) => r.name === name)?.label ?? name
  const mappings = useQuery({
    queryKey: ["oidc-mappings", "roles"],
    queryFn: () => api.get<{ mappings: OIDCRoleMapping[] }>("/oidc-mappings/roles").then((r) => r.mappings),
  })
  const refresh = () => queryClient.invalidateQueries({ queryKey: ["oidc-mappings", "roles"] })
  const add = useMutation({
    mutationFn: () => api.post("/oidc-mappings/roles", { claimValue: claim, role }),
    onSuccess: () => { setClaim(""); return refresh() },
    onError: (e) => toast.error(e.message),
  })
  const remove = useMutation({
    mutationFn: (id: string) => api.delete(`/oidc-mappings/roles/${id}`),
    onSuccess: refresh,
    onError: (e) => toast.error(e.message),
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    add.mutate()
  }
  return (
    <section className="flex flex-col gap-3 rounded-lg border p-4">
      <div>
        <h2 className="text-sm font-medium">Roles from single sign-on</h2>
        <p className="text-muted-foreground text-sm">
          People in these identity provider groups get the role when they sign in, and go back to User when they leave
          the group. Someone in several groups gets the most powerful role. A role you set by hand is kept.
        </p>
      </div>
      <form onSubmit={submit} className="flex flex-wrap items-end gap-2">
        <div className="grid gap-2">
          <Label htmlFor="role-claim">Identity provider group</Label>
          <Input id="role-claim" required value={claim} onChange={(e) => setClaim(e.target.value)} className="w-64" />
        </div>
        <Select value={role} onValueChange={setRole}>
          <SelectTrigger className="w-44" aria-label="Role"><SelectValue /></SelectTrigger>
          <SelectContent>
            {mappable.map((r) => <SelectItem key={r.name} value={r.name}>{r.label}</SelectItem>)}
          </SelectContent>
        </Select>
        <Button type="submit" variant="outline" disabled={add.isPending}>Add mapping</Button>
      </form>
      <div className="flex flex-wrap gap-2">
        {mappings.data?.map((m) => (
          <Badge key={m.id} variant="secondary" className="gap-1 pr-1">
            {m.claimValue} → {labelOf(m.role)}
            <button type="button" aria-label={`Remove ${m.claimValue}`} onClick={() => remove.mutate(m.id)}
              className="hover:bg-muted rounded p-0.5"><X className="size-3" /></button>
          </Badge>
        ))}
      </div>
    </section>
  )
}

export function UsersPage({ me }: { me: Me }) {
  const queryClient = useQueryClient()
  const users = useQuery({ queryKey: ["users"], queryFn: () => api.get<{ users: User[] }>("/users").then((r) => r.users) })
  const canRoles = can(me, "role:manage")
  const roles = useRoles()
  const labelOf = (name: Role) => roles.data?.find((r) => r.name === name)?.label ?? name
  const refresh = () => Promise.all([
    queryClient.invalidateQueries({ queryKey: ["users"] }),
    queryClient.invalidateQueries({ queryKey: ["me"] }),
  ])
  const toggle = useMutation({
    mutationFn: (u: User) => api.patch(`/users/${u.id}`, { disabled: !u.disabledAt }),
    onSuccess: refresh,
    onError: (e) => toast.error(e.message),
  })
  const setRole = useMutation({
    mutationFn: ({ id, role }: { id: string; role: Role }) => api.patch(`/users/${id}`, { role }),
    onSuccess: refresh,
    onError: (e) => toast.error(e.message),
  })
  return (
    <Page
      title="Users"
      description={`People appear here after their first sign-in. Disabling a user signs them out at once. ${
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
                      {u.isLocal && <Badge variant="outline">Local</Badge>}
                      {u.disabledAt && <Badge variant="destructive">Disabled</Badge>}
                    </div>
                    <div className="text-muted-foreground text-xs">{u.email}</div>
                  </TableCell>
                  <TableCell>
                    {canRoles ? (
                      <Select value={u.role} onValueChange={(role) => setRole.mutate({ id: u.id, role })}>
                        <SelectTrigger size="sm" className="w-40" aria-label={`Role of ${u.email}`}><SelectValue /></SelectTrigger>
                        <SelectContent>
                          {roles.data?.map((r) => (
                            <SelectItem key={r.name} value={r.name} title={r.description}>{r.label}</SelectItem>
                          )) ?? <SelectItem value={u.role}>{labelOf(u.role)}</SelectItem>}
                        </SelectContent>
                      </Select>
                    ) : (
                      <span className="text-sm">{labelOf(u.role)}</span>
                    )}
                    {u.roleSource === "oidc" && u.role !== "user" && <div className="text-muted-foreground text-xs">From SSO</div>}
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
      {canRoles && roles.data && <RoleMappings roles={roles.data} />}
    </Page>
  )
}
