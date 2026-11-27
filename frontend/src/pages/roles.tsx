import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Lock, Plus, SlidersHorizontal, Trash2 } from "lucide-react"
import { useState, type FormEvent } from "react"
import { toast } from "@yusufceng1z/ding-react"

import { ConfirmDialog } from "@/components/name-dialog"
import { ErrorNotice, Page } from "@/components/page"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle,
} from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { Textarea } from "@/components/ui/textarea"
import { api, type PermissionDef, type RoleDef } from "@/lib/api"
import { useRoles } from "@/lib/roles"

// Defining roles is admin-only, so role:manage is never offered to another role.
const reserved = new Set(["role:manage"])

function useRolePermissions() {
  return useQuery({
    queryKey: ["permissions"],
    queryFn: () => api.get<{ permissions: PermissionDef[] }>("/permissions").then((r) => r.permissions),
    select: (all) => all.filter((p) => p.scope === "global" && !reserved.has(p.name)),
  })
}

// RoleDialog creates a role, or edits one when given it.
function RoleDialog({ role, open, onOpenChange }: { role?: RoleDef; open: boolean; onOpenChange: (v: boolean) => void }) {
  const queryClient = useQueryClient()
  const catalog = useRolePermissions()
  const [label, setLabel] = useState(role?.label ?? "")
  const [description, setDescription] = useState(role?.description ?? "")
  const [allProjects, setAllProjects] = useState(role?.allProjects ?? false)
  const [held, setHeld] = useState(() => new Set(role?.permissions ?? []))
  const save = useMutation({
    mutationFn: () => {
      const body = { label, description, allProjects, permissions: [...held] }
      return role ? api.put(`/roles/${role.name}`, body) : api.post("/roles", body)
    },
    onSuccess: async () => {
      toast.success(role ? "Role saved" : "Role created")
      onOpenChange(false)
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ["roles"] }),
        queryClient.invalidateQueries({ queryKey: ["me"] }),
      ])
    },
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    save.mutate()
  }
  return (
    <Dialog open={open} onOpenChange={(v) => { onOpenChange(v); save.reset() }}>
      <DialogContent className="max-h-[90svh] overflow-y-auto sm:max-w-xl">
        <form onSubmit={submit} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>{role ? `Edit ${role.label}` : "New role"}</DialogTitle>
            <DialogDescription>
              {role
                ? `Changes apply at once to the ${role.userCount === 1 ? "person" : `${role.userCount} people`} holding it.`
                : "What people with this role may do in Aduana. Project work still comes from teams."}
            </DialogDescription>
          </DialogHeader>
          {save.error && <ErrorNotice error={save.error} />}
          <div className="grid gap-2">
            <Label htmlFor="role-label">Name</Label>
            <Input id="role-label" required maxLength={64} autoFocus value={label} onChange={(e) => setLabel(e.target.value)} />
          </div>
          <div className="grid gap-2">
            <Label htmlFor="role-description">Description</Label>
            <Textarea id="role-description" maxLength={280} rows={2} value={description}
              onChange={(e) => setDescription(e.target.value)} />
          </div>
          <div className="flex items-center gap-3 rounded-lg border p-3">
            <Switch id="role-all-projects" checked={allProjects} onCheckedChange={setAllProjects} />
            <Label htmlFor="role-all-projects" className="grid gap-0.5 font-normal">
              <span>Every project</span>
              <span className="text-muted-foreground text-xs">
                Sees every project and holds every project permission in it, without being in a team.
              </span>
            </Label>
          </div>
          <div className="grid gap-3">
            {catalog.data?.map((p) => (
              <div key={p.name} className="flex items-start gap-2">
                <Checkbox id={`role-perm-${p.name}`} className="mt-0.5" checked={held.has(p.name)} onCheckedChange={(v) => {
                  const next = new Set(held)
                  if (v === true) next.add(p.name)
                  else next.delete(p.name)
                  setHeld(next)
                }} />
                <Label htmlFor={`role-perm-${p.name}`} className="grid gap-0.5 font-normal">
                  <span>{p.description}</span>
                  <code className="text-muted-foreground text-xs">{p.name}</code>
                </Label>
              </div>
            ))}
          </div>
          <DialogFooter>
            <Button type="submit" disabled={save.isPending}>{role ? "Save role" : "Create role"}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

export function RolesPage() {
  const queryClient = useQueryClient()
  const roles = useRoles()
  const [editing, setEditing] = useState<RoleDef | "new" | null>(null)
  const [deleting, setDeleting] = useState<RoleDef | null>(null)
  return (
    <Page
      title="Roles"
      description="A role decides what someone may do in Aduana itself, such as managing clusters. Admin always holds everything. People get a role from their identity provider groups when they sign in: each role's groups are set with its environment variable, and someone in several gets the most powerful. Without a group, they can't sign in."
      action={<Button onClick={() => setEditing("new")}><Plus /> New role</Button>}
    >
      {roles.isPending && <Skeleton className="h-40" />}
      {roles.isError && <ErrorNotice error={roles.error} />}
      {roles.data && (
        <div className="overflow-x-auto rounded-lg border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Role</TableHead>
                <TableHead>Permissions</TableHead>
                <TableHead>Projects</TableHead>
                <TableHead>Identity provider groups</TableHead>
                <TableHead className="text-right">People</TableHead>
                <TableHead><span className="sr-only">Actions</span></TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {roles.data.map((r) => (
                <TableRow key={r.name}>
                  <TableCell className="min-w-48">
                    <div className="flex items-center gap-2 font-medium">
                      {r.label}
                      {r.locked && <Lock className="text-muted-foreground size-3.5" aria-label="Can't be changed" />}
                    </div>
                    {r.description && <div className="text-muted-foreground text-xs">{r.description}</div>}
                  </TableCell>
                  <TableCell>
                    <div className="flex flex-wrap gap-1">
                      {r.permissions.length === 0 && <span className="text-muted-foreground text-xs">None</span>}
                      {r.permissions.map((p) => <Badge key={p} variant="secondary" className="font-mono text-[11px]">{p}</Badge>)}
                    </div>
                  </TableCell>
                  <TableCell className="text-sm whitespace-nowrap">
                    {r.allProjects ? "Every project" : "Own and teams'"}
                  </TableCell>
                  <TableCell className="min-w-48">
                    <div className="flex flex-wrap gap-1">
                      {r.groups.length === 0 && <span className="text-muted-foreground text-xs">None, so nobody gets it</span>}
                      {r.groups.map((g) => <Badge key={g} variant="outline">{g}</Badge>)}
                    </div>
                    <code className="text-muted-foreground text-[11px]">{r.envVar}</code>
                  </TableCell>
                  <TableCell className="text-right">{r.userCount}</TableCell>
                  <TableCell className="text-right whitespace-nowrap">
                    {!r.locked && (
                      <Button variant="ghost" size="icon" aria-label={`Edit ${r.label}`} onClick={() => setEditing(r)}>
                        <SlidersHorizontal />
                      </Button>
                    )}
                    {!r.permanent && (
                      <Button variant="ghost" size="icon" aria-label={`Delete ${r.label}`} onClick={() => setDeleting(r)}>
                        <Trash2 />
                      </Button>
                    )}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
      {editing && (
        <RoleDialog key={editing === "new" ? "new" : editing.name} role={editing === "new" ? undefined : editing}
          open onOpenChange={(v) => { if (!v) setEditing(null) }} />
      )}
      {deleting && (
        <ConfirmDialog
          open onOpenChange={(v) => { if (!v) setDeleting(null) }}
          title={`Delete ${deleting.label}?`}
          description={deleting.userCount > 0
            ? `${deleting.userCount === 1 ? "One person holds" : `${deleting.userCount} people hold`} this role. They're signed out and left without a role until their groups map to another one.`
            : `Remove ${deleting.envVar} from the backend's environment too.`}
          confirmLabel="Delete role"
          onConfirm={async () => {
            await api.delete(`/roles/${deleting.name}`)
            await queryClient.invalidateQueries({ queryKey: ["roles"] })
          }}
        />
      )}
    </Page>
  )
}
