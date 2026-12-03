import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { ArrowLeft, Plus, SlidersHorizontal, Trash2, X } from "lucide-react"
import { useState, type FormEvent } from "react"
import { Link, useNavigate, useParams } from "react-router-dom"
import { toast } from "@yusufceng1z/ding-react"

import { ConfirmDialog, NameDialog } from "@/components/name-dialog"
import { ErrorNotice, Page } from "@/components/page"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle,
} from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue, SelectGroup } from "@/components/ui/select"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import {
  api, type DirectoryUser, type Me, type OIDCTeamMapping, type PermissionDef, type ProjectGrant, type Team,
  type TeamDetail, type TeamMember,
} from "@/lib/api"
import { can } from "@/lib/auth"

function useProjectPermissions() {
  return useQuery({
    queryKey: ["permissions"],
    queryFn: () => api.get<{ permissions: PermissionDef[] }>("/permissions").then((r) => r.permissions),
    select: (all) => all.filter((p) => p.scope === "project"),
  })
}

export function TeamsPage({ me }: { me: Me }) {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const teams = useQuery({ queryKey: ["teams"], queryFn: () => api.get<{ teams: Team[] }>("/teams").then((r) => r.teams) })
  const all = can(me, "team:manage")
  return (
    <Page
      title="Teams"
      description={all
        ? "Teams decide who works on which project. Each member has their own permissions in the team's projects."
        : "The teams you're in. Each member has their own permissions in the team's projects."}
      action={can(me, "team:create") && (
        <NameDialog
          trigger={<Button><Plus /> New team</Button>}
          title="New team"
          description={all ? "Add members and projects next." : "You'll be its maintainer. Add members and projects next."}
          label="Team name"
          submitLabel="Create team"
          onSubmit={async (name) => {
            const t = await api.post<Team>("/teams", { name })
            await Promise.all([
              queryClient.invalidateQueries({ queryKey: ["teams"] }),
              queryClient.invalidateQueries({ queryKey: ["me"] }),
            ])
            navigate(`/teams/${t.id}`)
          }}
        />
      )}
    >
      {teams.isPending && <Skeleton className="h-40" />}
      {teams.isError && <ErrorNotice error={teams.error} />}
      {teams.data && teams.data.length === 0 && (
        <p className="text-muted-foreground text-sm">You're not in any team yet. Projects you create are still yours.</p>
      )}
      {teams.data && teams.data.length > 0 && (
        <div className="overflow-x-auto rounded-lg border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Team</TableHead>
                <TableHead className="text-right">Projects</TableHead>
                <TableHead className="text-right">Members</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {teams.data.map((t) => (
                <TableRow key={t.id}>
                  <TableCell>
                    <Link to={`/teams/${t.id}`} className="font-medium hover:underline">{t.name}</Link>
                    {me.access.maintains.includes(t.id) && <Badge variant="outline" className="ml-2">Maintainer</Badge>}
                  </TableCell>
                  <TableCell className="text-right">{t.projectCount}</TableCell>
                  <TableCell className="text-right">{t.memberCount}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
    </Page>
  )
}

function grantLabel(g: ProjectGrant) {
  return g.environments.length > 0 ? `${g.name} (${g.environments.join(", ")})` : g.name
}

// MemberDialog edits one member's permissions. Environment-scoped permissions take an
// optional list of environment names; blank means every environment.
function MemberDialog({ teamId, member, open, onOpenChange }: {
  teamId: string; member: TeamMember; open: boolean; onOpenChange: (v: boolean) => void
}) {
  const queryClient = useQueryClient()
  const catalog = useProjectPermissions()
  const [maintainer, setMaintainer] = useState(member.maintainer)
  const [held, setHeld] = useState(() => new Map(member.permissions.map((g) => [g.name, g.environments.join(", ")])))
  const save = useMutation({
    mutationFn: () => api.put(`/teams/${teamId}/members/${member.id}`, {
      maintainer,
      permissions: [...held].map(([name, envs]) => ({
        name, environments: envs.split(",").map((e) => e.trim()).filter(Boolean),
      })),
    }),
    onSuccess: async () => {
      toast.success("Permissions saved")
      onOpenChange(false)
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ["team", teamId] }),
        queryClient.invalidateQueries({ queryKey: ["me"] }),
      ])
    },
  })
  function toggle(name: string, on: boolean) {
    const next = new Map(held)
    if (on) next.set(name, "")
    else next.delete(name)
    setHeld(next)
  }
  function submit(e: FormEvent) {
    e.preventDefault()
    save.mutate()
  }
  return (
    <Dialog open={open} onOpenChange={(v) => { onOpenChange(v); save.reset() }}>
      <DialogContent className="max-h-[90svh] overflow-y-auto sm:max-w-xl">
        <form onSubmit={submit} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>{member.displayName}</DialogTitle>
            <DialogDescription>What {member.email} may do in this team's projects.</DialogDescription>
          </DialogHeader>
          {save.error && <ErrorNotice error={save.error} />}
          <div className="flex items-center gap-3 rounded-lg border p-3">
            <Switch id="maintainer" checked={maintainer} onCheckedChange={setMaintainer} />
            <Label htmlFor="maintainer" className="grid gap-0.5 font-normal">
              <span>Maintainer</span>
              <span className="text-muted-foreground text-xs">Manages the team's members and their permissions.</span>
            </Label>
          </div>
          <div className="grid gap-3">
            {catalog.data?.map((p) => (
              <div key={p.name} className="grid gap-1.5">
                <div className="flex items-start gap-2">
                  <Checkbox id={`perm-${p.name}`} className="mt-0.5" checked={held.has(p.name)}
                    onCheckedChange={(v) => toggle(p.name, v === true)} />
                  <Label htmlFor={`perm-${p.name}`} className="grid gap-0.5 font-normal">
                    <span>{p.description}</span>
                    <code className="text-muted-foreground text-xs">{p.name}</code>
                  </Label>
                </div>
                {p.envScoped && held.has(p.name) && (
                  <Input aria-label={`Environments for ${p.name}`} className="ml-6 h-8 w-auto text-sm"
                    placeholder="All environments, or e.g. staging, qa"
                    value={held.get(p.name)} onChange={(e) => setHeld(new Map(held).set(p.name, e.target.value))} />
                )}
              </div>
            ))}
          </div>
          <DialogFooter><Button type="submit" disabled={save.isPending}>Save permissions</Button></DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function MembersTab({ detail, me }: { detail: TeamDetail; me: Me }) {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const id = detail.team.id
  const [editing, setEditing] = useState<TeamMember | null>(null)
  const users = useQuery({
    queryKey: ["user-directory"], enabled: detail.canManage,
    queryFn: () => api.get<{ users: DirectoryUser[] }>("/user-directory").then((r) => r.users),
  })
  const refresh = () => Promise.all([
    queryClient.invalidateQueries({ queryKey: ["team", id] }),
    queryClient.invalidateQueries({ queryKey: ["me"] }),
  ])
  const add = useMutation({
    mutationFn: (userId: string) => api.post(`/teams/${id}/members`, { userId }),
    onSuccess: refresh,
    onError: (e) => toast.error(e.message),
  })
  const remove = useMutation({
    mutationFn: (userId: string) => api.delete(`/teams/${id}/members/${userId}`),
    onSuccess: async (_, userId) => {
      if (userId === me.user.id && !can(me, "team:manage")) {
        await queryClient.invalidateQueries({ queryKey: ["me"] })
        navigate("/teams")
        return
      }
      await refresh()
    },
    onError: (e) => toast.error(e.message),
  })
  const others = users.data?.filter((u) => !detail.members.some((m) => m.id === u.id)) ?? []
  return (
    <div className="flex flex-col gap-4">
      {detail.canManage && others.length > 0 && (
        <div className="flex flex-wrap items-center gap-2">
          <Select value="" onValueChange={(v) => add.mutate(v)}>
            <SelectTrigger className="w-full sm:w-72" aria-label="Add a member"><SelectValue placeholder="Add a member…" /></SelectTrigger>
            <SelectContent>
              <SelectGroup>
                {others.map((u) => <SelectItem key={u.id} value={u.id}>{u.email}</SelectItem>)}
              </SelectGroup>
            </SelectContent>
          </Select>
          <span className="text-muted-foreground text-xs">New members start with the team's default permissions.</span>
        </div>
      )}
      <div className="overflow-x-auto rounded-lg border">
        <Table>
          <TableBody>
            {detail.members.length === 0 && (
              <TableRow><TableCell className="text-muted-foreground text-sm">No members yet.</TableCell></TableRow>
            )}
            {detail.members.map((m) => (
              <TableRow key={m.id}>
                <TableCell className="min-w-48">
                  <div className="flex items-center gap-2 font-medium">
                    {m.displayName}
                    {m.maintainer && <Badge variant="outline">Maintainer</Badge>}
                    {m.source === "oidc" && <Badge variant="secondary">From SSO</Badge>}
                  </div>
                  <div className="text-muted-foreground text-xs">{m.email}</div>
                </TableCell>
                <TableCell>
                  <div className="flex flex-wrap gap-1">
                    {m.permissions.length === 0 && <span className="text-muted-foreground text-xs">Can see the projects only</span>}
                    {m.permissions.map((g) => <Badge key={g.name} variant="secondary" className="font-mono text-[11px]">{grantLabel(g)}</Badge>)}
                  </div>
                </TableCell>
                <TableCell className="text-right whitespace-nowrap">
                  {detail.canManage && (
                    <Button variant="ghost" size="icon" aria-label={`Edit ${m.email}`} onClick={() => setEditing(m)}>
                      <SlidersHorizontal />
                    </Button>
                  )}
                  {(detail.canManage || m.id === me.user.id) && (
                    <Button variant="ghost" size="icon" aria-label={m.id === me.user.id ? "Leave the team" : `Remove ${m.email}`}
                      disabled={remove.isPending} onClick={() => remove.mutate(m.id)}>
                      <X />
                    </Button>
                  )}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </div>
      {editing && (
        <MemberDialog key={editing.id} teamId={id} member={editing} open onOpenChange={(v) => { if (!v) setEditing(null) }} />
      )}
    </div>
  )
}

function DefaultsTab({ detail }: { detail: TeamDetail }) {
  const queryClient = useQueryClient()
  const catalog = useProjectPermissions()
  const [selected, setSelected] = useState(() => new Set(detail.team.defaultPermissions))
  const save = useMutation({
    mutationFn: () => api.put(`/teams/${detail.team.id}/defaults`, { permissions: [...selected] }),
    onSuccess: () => {
      toast.success("Defaults saved")
      return queryClient.invalidateQueries({ queryKey: ["team", detail.team.id] })
    },
    onError: (e) => toast.error(e.message),
  })
  return (
    <div className="flex flex-col gap-4">
      <p className="text-muted-foreground text-sm">
        What a new member starts with, whether added here or by single sign-on. Changing these doesn't change current members.
      </p>
      <div className="grid gap-3 rounded-lg border p-4 sm:grid-cols-2">
        {catalog.data?.map((p) => (
          <div key={p.name} className="flex items-start gap-2">
            <Checkbox id={`default-${p.name}`} className="mt-0.5" checked={selected.has(p.name)} onCheckedChange={(v) => {
              const next = new Set(selected)
              if (v === true) next.add(p.name)
              else next.delete(p.name)
              setSelected(next)
            }} />
            <Label htmlFor={`default-${p.name}`} className="grid gap-0.5 font-normal">
              <span>{p.description}</span>
              <code className="text-muted-foreground text-xs">{p.name}</code>
            </Label>
          </div>
        ))}
      </div>
      <div><Button disabled={save.isPending} onClick={() => save.mutate()}>Save defaults</Button></div>
    </div>
  )
}

function ProjectsTab({ detail }: { detail: TeamDetail }) {
  return (
    <div className="flex flex-col gap-4">
      <p className="text-muted-foreground text-sm">
        A project's owner, or anyone allowed to choose its teams, adds the team from the project's Access settings.
      </p>
      {detail.projects.length === 0 && <p className="text-muted-foreground text-sm">This team doesn't work on any project yet.</p>}
      <div className="flex flex-wrap gap-2">
        {detail.projects.map((p) => (
          <Button key={p.id} variant="outline" size="sm" asChild><Link to={`/projects/${p.id}`}>{p.name}</Link></Button>
        ))}
      </div>
    </div>
  )
}

function SSOTab({ detail }: { detail: TeamDetail }) {
  const queryClient = useQueryClient()
  const id = detail.team.id
  const [claim, setClaim] = useState("")
  const mappings = useQuery({
    queryKey: ["oidc-mappings", "teams"],
    queryFn: () => api.get<{ mappings: OIDCTeamMapping[] }>("/oidc-mappings/teams").then((r) => r.mappings),
  })
  const refresh = () => queryClient.invalidateQueries({ queryKey: ["oidc-mappings", "teams"] })
  const add = useMutation({
    mutationFn: () => api.post("/oidc-mappings/teams", { claimValue: claim, teamId: id }),
    onSuccess: () => { setClaim(""); return refresh() },
    onError: (e) => toast.error(e.message),
  })
  const remove = useMutation({
    mutationFn: (mappingId: string) => api.delete(`/oidc-mappings/teams/${mappingId}`),
    onSuccess: refresh,
    onError: (e) => toast.error(e.message),
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    add.mutate()
  }
  const mine = mappings.data?.filter((m) => m.teamId === id) ?? []
  return (
    <div className="flex flex-col gap-4">
      <p className="text-muted-foreground text-sm">
        People in these identity provider groups join this team with its default permissions when they sign in, and leave it when they no longer belong.
      </p>
      <form onSubmit={submit} className="flex flex-wrap items-end gap-2">
        <div className="grid gap-2">
          <Label htmlFor="claim">Identity provider group</Label>
          <Input id="claim" required value={claim} onChange={(e) => setClaim(e.target.value)} className="w-64" />
        </div>
        <Button type="submit" variant="outline" disabled={add.isPending}>Add mapping</Button>
      </form>
      <div className="flex flex-wrap gap-2">
        {mine.map((m) => (
          <Badge key={m.id} variant="secondary" className="gap-1 pr-1">
            {m.claimValue}
            <button type="button" aria-label={`Remove ${m.claimValue}`} onClick={() => remove.mutate(m.id)}
              className="hover:bg-muted rounded p-0.5"><X className="size-3" /></button>
          </Badge>
        ))}
      </div>
    </div>
  )
}

export function TeamDetailPage({ me }: { me: Me }) {
  const { id = "" } = useParams()
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const detail = useQuery({ queryKey: ["team", id], queryFn: () => api.get<TeamDetail>(`/teams/${id}`) })
  if (detail.isPending) return <Page title="Team"><Skeleton className="h-64" /></Page>
  if (detail.isError) return <Page title="Team"><ErrorNotice error={detail.error} /></Page>
  const t = detail.data.team
  return (
    <Page
      title={t.name}
      action={detail.data.canManage ? (
        <div className="flex gap-2">
          <NameDialog
            trigger={<Button variant="outline">Rename</Button>}
            title="Rename team" description="Projects and members stay as they are." label="Team name" submitLabel="Rename"
            onSubmit={async (name) => {
              await api.patch(`/teams/${t.id}`, { name })
              await queryClient.invalidateQueries({ queryKey: ["team", t.id] })
            }}
          />
          <ConfirmDialog
            trigger={<Button variant="outline"><Trash2 /> Delete team</Button>}
            title={`Delete ${t.name}?`}
            description="Its members lose access to the team's projects, unless another team or ownership gives it to them."
            confirmLabel="Delete team"
            onConfirm={async () => {
              await api.delete(`/teams/${t.id}`)
              await Promise.all([
                queryClient.invalidateQueries({ queryKey: ["teams"] }),
                queryClient.invalidateQueries({ queryKey: ["me"] }),
              ])
              navigate("/teams")
            }}
          />
        </div>
      ) : undefined}
    >
      <Button variant="ghost" size="sm" className="-mt-4 w-fit" asChild>
        <Link to="/teams"><ArrowLeft /> Teams</Link>
      </Button>
      <Tabs defaultValue="members">
        <TabsList>
          <TabsTrigger value="members">Members</TabsTrigger>
          {detail.data.canManage && <TabsTrigger value="defaults">Defaults</TabsTrigger>}
          <TabsTrigger value="projects">Projects</TabsTrigger>
          {can(me, "team:manage") && <TabsTrigger value="sso">Single sign-on</TabsTrigger>}
        </TabsList>
        <TabsContent value="members" className="mt-4"><MembersTab detail={detail.data} me={me} /></TabsContent>
        {detail.data.canManage && <TabsContent value="defaults" className="mt-4"><DefaultsTab detail={detail.data} /></TabsContent>}
        <TabsContent value="projects" className="mt-4"><ProjectsTab detail={detail.data} /></TabsContent>
        {can(me, "team:manage") && <TabsContent value="sso" className="mt-4"><SSOTab detail={detail.data} /></TabsContent>}
      </Tabs>
    </Page>
  )
}
