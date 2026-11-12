import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { ArrowLeft, Plus, Trash2, X } from "lucide-react"
import { useState, type FormEvent } from "react"
import { Link, useNavigate, useParams } from "react-router-dom"
import { toast } from "@yusufceng1z/ding-react"

import { ConfirmDialog, NameDialog } from "@/components/name-dialog"
import { ErrorNotice, Page } from "@/components/page"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import {
  api, type Group, type GroupDetail, type Me, type OIDCMapping, type PermissionDef, type Project, type User,
} from "@/lib/api"
import { can } from "@/lib/auth"

export function GroupsPage() {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const groups = useQuery({ queryKey: ["groups"], queryFn: () => api.get<{ groups: Group[] }>("/groups").then((r) => r.groups) })
  return (
    <Page
      title="Groups"
      description="A person's access is everything their groups grant."
      action={
        <NameDialog
          trigger={<Button><Plus /> New group</Button>}
          title="New group"
          description="Start empty, then choose its permissions."
          label="Group name"
          submitLabel="Create group"
          onSubmit={async (name) => {
            const g = await api.post<Group>("/groups", { name })
            await queryClient.invalidateQueries({ queryKey: ["groups"] })
            navigate(`/groups/${g.id}`)
          }}
        />
      }
    >
      {groups.isPending && <Skeleton className="h-40" />}
      {groups.isError && <ErrorNotice error={groups.error} />}
      {groups.data && (
        <div className="overflow-x-auto rounded-lg border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Group</TableHead>
                <TableHead>Projects</TableHead>
                <TableHead className="text-right">Members</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {groups.data.map((g) => (
                <TableRow key={g.id}>
                  <TableCell>
                    <Link to={`/groups/${g.id}`} className="font-medium hover:underline">{g.name}</Link>
                    {g.isSystem && <Badge variant="outline" className="ml-2">Default</Badge>}
                  </TableCell>
                  <TableCell className="text-muted-foreground text-sm">{g.allProjects ? "All projects" : "Selected projects"}</TableCell>
                  <TableCell className="text-right">{g.memberCount}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
    </Page>
  )
}

function PermissionsTab({ detail }: { detail: GroupDetail }) {
  const queryClient = useQueryClient()
  const catalog = useQuery({
    queryKey: ["permissions"],
    queryFn: () => api.get<{ permissions: PermissionDef[] }>("/permissions").then((r) => r.permissions),
  })
  const [selected, setSelected] = useState(() => new Set(detail.permissions))
  const dirty = selected.size !== detail.permissions.length || detail.permissions.some((p) => !selected.has(p))
  const save = useMutation({
    mutationFn: () => api.put(`/groups/${detail.group.id}/permissions`, { permissions: [...selected] }),
    onSuccess: () => {
      toast.success("Permissions saved")
      return queryClient.invalidateQueries({ queryKey: ["group", detail.group.id] })
    },
    onError: (e) => toast.error(e.message),
  })
  function toggle(name: string, on: boolean) {
    const next = new Set(selected)
    if (on) next.add(name)
    else next.delete(name)
    setSelected(next)
  }
  return (
    <div className="flex flex-col gap-4">
      {(["project", "global"] as const).map((scope) => (
        <section key={scope} className="rounded-lg border p-4">
          <h2 className="mb-3 text-sm font-medium">{scope === "project" ? "Within its projects" : "Across the platform"}</h2>
          <div className="grid gap-3 sm:grid-cols-2">
            {catalog.data?.filter((p) => p.scope === scope).map((p) => (
              <div key={p.name} className="flex items-start gap-2">
                <Checkbox id={p.name} className="mt-0.5" checked={selected.has(p.name)}
                  onCheckedChange={(v) => toggle(p.name, v === true)} />
                <Label htmlFor={p.name} className="grid gap-0.5 font-normal">
                  <span>{p.description}</span>
                  <code className="text-muted-foreground text-xs">{p.name}</code>
                </Label>
              </div>
            ))}
          </div>
        </section>
      ))}
      <div><Button disabled={!dirty || save.isPending} onClick={() => save.mutate()}>Save permissions</Button></div>
    </div>
  )
}

function ProjectsTab({ detail }: { detail: GroupDetail }) {
  const queryClient = useQueryClient()
  const projects = useQuery({
    queryKey: ["projects"],
    queryFn: () => api.get<{ projects: Project[] }>("/projects").then((r) => r.projects),
  })
  const [all, setAll] = useState(detail.group.allProjects)
  const [ids, setIds] = useState(() => new Set(detail.projectIds))
  const save = useMutation({
    mutationFn: () => api.put(`/groups/${detail.group.id}/scope`, { allProjects: all, projectIds: all ? [] : [...ids] }),
    onSuccess: () => {
      toast.success("Project access saved")
      return queryClient.invalidateQueries({ queryKey: ["group", detail.group.id] })
    },
    onError: (e) => toast.error(e.message),
  })
  return (
    <div className="flex flex-col gap-4">
      <div className="flex items-center gap-3 rounded-lg border p-4">
        <Switch id="all" checked={all} onCheckedChange={setAll} />
        <Label htmlFor="all">Applies to all projects</Label>
      </div>
      {!all && (
        <div className="grid gap-3 rounded-lg border p-4 sm:grid-cols-2">
          {projects.data?.length === 0 && <p className="text-muted-foreground text-sm">No projects exist yet.</p>}
          {projects.data?.map((p) => (
            <div key={p.id} className="flex items-center gap-2">
              <Checkbox id={p.id} checked={ids.has(p.id)} onCheckedChange={(v) => {
                const next = new Set(ids)
                if (v === true) next.add(p.id)
                else next.delete(p.id)
                setIds(next)
              }} />
              <Label htmlFor={p.id} className="font-normal">{p.name}</Label>
            </div>
          ))}
        </div>
      )}
      <div><Button disabled={save.isPending} onClick={() => save.mutate()}>Save project access</Button></div>
    </div>
  )
}

function MembersTab({ detail, me }: { detail: GroupDetail; me: Me }) {
  const queryClient = useQueryClient()
  const id = detail.group.id
  const canListUsers = can(me, "user:manage")
  const users = useQuery({
    queryKey: ["users"], enabled: canListUsers,
    queryFn: () => api.get<{ users: User[] }>("/users").then((r) => r.users),
  })
  const refresh = () => queryClient.invalidateQueries({ queryKey: ["group", id] })
  const add = useMutation({
    mutationFn: (userId: string) => api.post(`/groups/${id}/members`, { userId }),
    onSuccess: refresh,
    onError: (e) => toast.error(e.message),
  })
  const remove = useMutation({
    mutationFn: (userId: string) => api.delete(`/groups/${id}/members/${userId}`),
    onSuccess: refresh,
    onError: (e) => toast.error(e.message),
  })
  const others = users.data?.filter((u) => !detail.members.some((m) => m.id === u.id)) ?? []
  return (
    <div className="flex flex-col gap-4">
      {canListUsers && others.length > 0 && (
        <Select value="" onValueChange={(v) => add.mutate(v)}>
          <SelectTrigger className="w-full sm:w-72" aria-label="Add a member"><SelectValue placeholder="Add a member…" /></SelectTrigger>
          <SelectContent>
            {others.map((u) => <SelectItem key={u.id} value={u.id}>{u.email}</SelectItem>)}
          </SelectContent>
        </Select>
      )}
      <div className="overflow-x-auto rounded-lg border">
        <Table>
          <TableBody>
            {detail.members.length === 0 && (
              <TableRow><TableCell className="text-muted-foreground text-sm">No members yet.</TableCell></TableRow>
            )}
            {detail.members.map((m) => (
              <TableRow key={m.id}>
                <TableCell>
                  <div className="font-medium">{m.displayName}</div>
                  <div className="text-muted-foreground text-xs">{m.email}</div>
                </TableCell>
                <TableCell>{m.source === "oidc" && <Badge variant="secondary">From SSO</Badge>}</TableCell>
                <TableCell className="text-right">
                  <Button variant="ghost" size="icon" aria-label={`Remove ${m.email}`} disabled={remove.isPending} onClick={() => remove.mutate(m.id)}>
                    <X />
                  </Button>
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </div>
    </div>
  )
}

function SSOTab({ detail }: { detail: GroupDetail }) {
  const queryClient = useQueryClient()
  const id = detail.group.id
  const [claim, setClaim] = useState("")
  const mappings = useQuery({
    queryKey: ["oidc-mappings"],
    queryFn: () => api.get<{ mappings: OIDCMapping[] }>("/oidc-mappings").then((r) => r.mappings),
  })
  const refresh = () => queryClient.invalidateQueries({ queryKey: ["oidc-mappings"] })
  const add = useMutation({
    mutationFn: () => api.post("/oidc-mappings", { claimValue: claim, groupId: id }),
    onSuccess: () => { setClaim(""); return refresh() },
    onError: (e) => toast.error(e.message),
  })
  const remove = useMutation({
    mutationFn: (mappingId: string) => api.delete(`/oidc-mappings/${mappingId}`),
    onSuccess: refresh,
    onError: (e) => toast.error(e.message),
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    add.mutate()
  }
  const mine = mappings.data?.filter((m) => m.groupId === id) ?? []
  return (
    <div className="flex flex-col gap-4">
      <p className="text-muted-foreground text-sm">
        People in these identity provider groups join this group when they sign in, and leave it when they no longer belong.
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

export function GroupDetailPage({ me }: { me: Me }) {
  const { id = "" } = useParams()
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const detail = useQuery({ queryKey: ["group", id], queryFn: () => api.get<GroupDetail>(`/groups/${id}`) })
  if (detail.isPending) return <Page title="Group"><Skeleton className="h-64" /></Page>
  if (detail.isError) return <Page title="Group"><ErrorNotice error={detail.error} /></Page>
  const g = detail.data.group
  return (
    <Page
      title={g.name}
      description={g.isSystem ? "A default group. You can change what it grants." : undefined}
      action={!g.isSystem ? (
        <ConfirmDialog
          trigger={<Button variant="outline"><Trash2 /> Delete group</Button>}
          title={`Delete ${g.name}?`}
          description="Its members lose whatever this group granted them."
          confirmLabel="Delete group"
          onConfirm={async () => {
            await api.delete(`/groups/${g.id}`)
            await queryClient.invalidateQueries({ queryKey: ["groups"] })
            navigate("/groups")
          }}
        />
      ) : undefined}
    >
      <Button variant="ghost" size="sm" className="-mt-4 w-fit" asChild>
        <Link to="/groups"><ArrowLeft /> Groups</Link>
      </Button>
      <Tabs defaultValue="permissions">
        <TabsList>
          <TabsTrigger value="permissions">Permissions</TabsTrigger>
          <TabsTrigger value="projects">Projects</TabsTrigger>
          <TabsTrigger value="members">Members</TabsTrigger>
          <TabsTrigger value="sso">Single sign-on</TabsTrigger>
        </TabsList>
        <TabsContent value="permissions" className="mt-4"><PermissionsTab detail={detail.data} /></TabsContent>
        <TabsContent value="projects" className="mt-4"><ProjectsTab detail={detail.data} /></TabsContent>
        <TabsContent value="members" className="mt-4"><MembersTab detail={detail.data} me={me} /></TabsContent>
        <TabsContent value="sso" className="mt-4"><SSOTab detail={detail.data} /></TabsContent>
      </Tabs>
    </Page>
  )
}
