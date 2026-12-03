import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Copy, Lock, Pencil, Plus, Trash2, TriangleAlert } from "lucide-react"
import { cn } from "cn"
import { Spinner } from "@/components/ui/spinner"
import { useMemo, useState, type FormEvent } from "react"
import { toast } from "@yusufceng1z/ding-react"

import { ConfirmDialog } from "@/components/name-dialog"
import { EmptyState, ErrorNotice, Page } from "@/components/page"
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
import { Textarea } from "@/components/ui/textarea"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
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

// The first permission badges a row shows before "+n more".
const visiblePermissions = 4

// groupOf buckets permissions by their prefix ("cluster:read" -> "Cluster") so a long list scans.
function groupPermissions(perms: PermissionDef[]) {
  const groups = new Map<string, PermissionDef[]>()
  for (const p of perms) {
    const key = p.name.split(":")[0]
    groups.set(key, [...(groups.get(key) ?? []), p])
  }
  return [...groups].map(([key, items]) => ({ title: key.charAt(0).toUpperCase() + key.slice(1), items }))
}

function copy(text: string) {
  navigator.clipboard.writeText(text).then(() => toast.success("Copied"), () => toast.error("Couldn't copy"))
}

// RoleDialog creates a role, or edits one when given it.
function RoleDialog({ role, open, onOpenChange }: { role?: RoleDef; open: boolean; onOpenChange: (v: boolean) => void }) {
  const queryClient = useQueryClient()
  const catalog = useRolePermissions()
  const [label, setLabel] = useState(role?.label ?? "")
  const [description, setDescription] = useState(role?.description ?? "")
  const [allProjects, setAllProjects] = useState(role?.allProjects ?? false)
  const [held, setHeld] = useState(() => new Set(role?.permissions ?? []))
  const [discarding, setDiscarding] = useState(false)
  const dirty = label !== (role?.label ?? "") || description !== (role?.description ?? "")
    || allProjects !== (role?.allProjects ?? false)
    || held.size !== (role?.permissions.length ?? 0) || [...held].some((n) => !role?.permissions.includes(n))
  const groups = useMemo(() => groupPermissions(catalog.data ?? []), [catalog.data])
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
    <>
    <Dialog open={open} onOpenChange={(v) => {
      if (!v && dirty && !save.isPending) { setDiscarding(true); return }
      onOpenChange(v)
      save.reset()
    }}>
      <DialogContent className="max-h-[90svh] overflow-y-auto sm:max-w-3xl">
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
            <Label htmlFor="role-label">Name <span className="text-destructive" aria-hidden="true">*</span></Label>
            <Input id="role-label" required aria-required="true" maxLength={64} autoFocus value={label}
              aria-describedby="role-label-help" onChange={(e) => setLabel(e.target.value)} />
            <p id="role-label-help" className="text-muted-foreground text-xs">Shown in Aduana. Up to 64 characters.</p>
          </div>
          <div className="grid gap-2">
            <Label htmlFor="role-description">Description <span className="text-muted-foreground font-normal">(optional)</span></Label>
            <Textarea id="role-description" maxLength={280} rows={2} value={description}
              onChange={(e) => setDescription(e.target.value)} />
          </div>
          <div className={cn("flex items-center gap-3 rounded-lg border p-3", allProjects && "border-warning/50 bg-warning/5")}>
            <Switch id="role-all-projects" checked={allProjects} onCheckedChange={setAllProjects} />
            <Label htmlFor="role-all-projects" className="grid gap-0.5 font-normal">
              <span>Every project</span>
              <span className="text-muted-foreground text-xs">
                Sees every project and holds every project permission in it, without being in a team.
              </span>
              {allProjects && (
                <span className="text-warning flex items-center gap-1 text-xs font-medium">
                  <TriangleAlert className="size-3.5" aria-hidden="true" />A broad grant. Give it to trusted roles only.
                </span>
              )}
            </Label>
          </div>
          <fieldset className="grid gap-3">
            <legend className="text-sm font-medium">Permissions</legend>
            <p className="text-muted-foreground -mt-1 text-xs">
              {held.size} selected. These apply to Aduana itself, not to a single project.
            </p>
            {catalog.isPending && <Skeleton className="h-32" aria-label="Loading permissions" />}
            {catalog.isError && <ErrorNotice error={catalog.error} onRetry={() => catalog.refetch()} />}
            {groups.map((g) => (
              <div key={g.title} className="grid gap-2">
                <h3 className="text-muted-foreground text-xs font-medium tracking-wide uppercase">{g.title}</h3>
                <div className="grid gap-3 sm:grid-cols-2">
                  {g.items.map((p) => (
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
              </div>
            ))}
          </fieldset>
          <DialogFooter>
            <Button type="submit" disabled={save.isPending || !catalog.data} aria-busy={save.isPending}>
              {save.isPending && <Spinner aria-hidden="true" />}
              {save.isPending ? "Saving…" : role ? "Save role" : "Create role"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
    {discarding && (
      <ConfirmDialog
        open onOpenChange={(v) => { if (!v) setDiscarding(false) }}
        title="Discard changes?"
        description="You have unsaved changes to this role. Closing now loses them."
        confirmLabel="Discard"
        onConfirm={async () => { onOpenChange(false); save.reset() }}
      />
    )}
    </>
  )
}

// PermissionBadges shows the first few and discloses the rest on demand.
function PermissionBadges({ permissions }: { permissions: string[] }) {
  const [all, setAll] = useState(false)
  if (permissions.length === 0) return <span className="text-muted-foreground text-xs">None</span>
  const shown = all ? permissions : permissions.slice(0, visiblePermissions)
  const hidden = permissions.length - visiblePermissions
  return (
    <div className="flex flex-wrap gap-1">
      {shown.map((p) => <Badge key={p} variant="secondary" className="font-mono text-xs">{p}</Badge>)}
      {hidden > 0 && (
        <Button variant="ghost" size="xs" aria-expanded={all} onClick={() => setAll(!all)}>
          {all ? "Show fewer" : `+${hidden} more`}
        </Button>
      )}
    </div>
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
      description="A role decides what someone may do in Aduana itself, such as managing clusters. Admin always holds everything."
      action={<Button onClick={() => setEditing("new")}><Plus /> New role</Button>}
    >
      <details className="text-muted-foreground -mt-2 max-w-prose text-sm">
        <summary className="hover:text-foreground focus-visible:ring-ring/50 w-fit cursor-pointer rounded-sm font-medium outline-none focus-visible:ring-3">
          How people get a role
        </summary>
        <p className="mt-2 leading-relaxed">
          People get a role from their identity provider groups when they sign in. Each role's groups are set with its
          environment variable. Someone in several groups gets the most powerful role. Someone with no matching group can't sign in.
        </p>
      </details>
      {roles.isPending && <Skeleton className="h-40" aria-label="Loading roles" />}
      {roles.isError && <ErrorNotice error={roles.error} onRetry={() => roles.refetch()} />}
      {roles.data?.length === 0 && (
        <EmptyState title="No roles yet" body="Create a role to decide what people may do in Aduana." />
      )}
      {roles.data && roles.data.length > 0 && (
        <ul className="grid gap-3">
          {roles.data.map((r) => (
            <li key={r.name} className="grid gap-4 rounded-lg border p-4">
              <div className="flex items-start justify-between gap-3">
                <div className="min-w-0">
                  <h2 className="flex flex-wrap items-center gap-2 font-medium">
                    {r.label}
                    {r.locked && (
                      <Tooltip>
                        <TooltipTrigger asChild>
                          <span tabIndex={0} className="focus-visible:ring-ring/50 rounded-sm outline-none focus-visible:ring-3">
                            <Lock className="text-muted-foreground size-3.5" role="img" aria-label="Locked: can't be changed" />
                          </span>
                        </TooltipTrigger>
                        <TooltipContent>Admin always holds every permission, so it can't be edited.</TooltipContent>
                      </Tooltip>
                    )}
                    {r.permanent && <Badge variant="outline" className="text-xs" title="Built in, so it can't be deleted">Built in</Badge>}
                  </h2>
                  {r.description && <p className="text-muted-foreground mt-0.5 text-sm">{r.description}</p>}
                  <p className="text-muted-foreground mt-1 text-xs tabular-nums">
                    {r.userCount === 1 ? "1 person" : `${r.userCount} people`} · {r.allProjects ? "Every project" : "Own and team projects"}
                  </p>
                </div>
                <div className="flex shrink-0 gap-1">
                  {!r.locked && (
                    <Tooltip>
                      <TooltipTrigger asChild>
                        <Button variant="ghost" size="icon-lg" aria-label={`Edit ${r.label}`} onClick={() => setEditing(r)}>
                          <Pencil />
                        </Button>
                      </TooltipTrigger>
                      <TooltipContent>Edit</TooltipContent>
                    </Tooltip>
                  )}
                  {!r.permanent && (
                    <Tooltip>
                      <TooltipTrigger asChild>
                        <Button variant="ghost" size="icon-lg" className="hover:text-destructive"
                          aria-label={`Delete ${r.label}`} onClick={() => setDeleting(r)}>
                          <Trash2 />
                        </Button>
                      </TooltipTrigger>
                      <TooltipContent>Delete</TooltipContent>
                    </Tooltip>
                  )}
                </div>
              </div>
              <div className="grid gap-4 md:grid-cols-2">
                <div className="grid content-start gap-1.5">
                  <h3 className="text-muted-foreground text-xs font-medium">Permissions</h3>
                  <PermissionBadges permissions={r.permissions} />
                </div>
                <div className="grid content-start gap-1.5">
                  <h3 className="text-muted-foreground text-xs font-medium">Identity provider groups</h3>
                  <div className="flex flex-wrap gap-1">
                    {r.groups.length === 0 && (
                      <span className="text-warning flex items-center gap-1 text-xs font-medium">
                        <TriangleAlert className="size-3.5" aria-hidden="true" />None, so nobody gets it
                      </span>
                    )}
                    {r.groups.map((g) => <Badge key={g} variant="outline" className="max-w-full break-all">{g}</Badge>)}
                  </div>
                  <div className="flex items-center gap-1">
                    <code className="text-muted-foreground text-xs break-all">{r.envVar}</code>
                    <Button variant="ghost" size="icon-xs" aria-label={`Copy ${r.envVar}`} onClick={() => copy(r.envVar)}>
                      <Copy />
                    </Button>
                  </div>
                </div>
              </div>
            </li>
          ))}
        </ul>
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
