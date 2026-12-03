import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { RotateCcw, SlidersHorizontal, UserPlus, Users, X } from "lucide-react"
import { useState, type FormEvent, type ReactNode } from "react"
import { Link } from "react-router-dom"
import { toast } from "@yusufceng1z/ding-react"

import { ErrorNotice } from "@/components/page"
import { SettingsBlock, SettingsPane } from "@/components/settings-pane"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Skeleton } from "@/components/ui/skeleton"
import {
  api, type DirectoryUser, type EnvironmentAccess, type Environment, type Me, type PermissionDef, type ProjectTeam, type Team,
} from "@/lib/api"
import { can } from "@/lib/auth"
import { cn } from "@/lib/utils"

type Kind = "team" | "user"

// Editing is what's being set: a team or person already listed, or one being added.
type Editing = { kind: Kind; id?: string; name?: string; permissions: string[] }

// TeamRow is a team with access: it works on the whole project, or only on the chosen
// environment. permissions is what its members hold in that environment: null while each
// holds their own from the team, undefined when no environment is shown.
type TeamRow = { id: string; name: string; memberCount: number; onProject: boolean; permissions?: string[] | null }

function Permissions({ list }: { list: string[] | null }) {
  if (list === null) return <span className="text-muted-foreground text-xs">Each member&apos;s own permissions from the team</span>
  if (list.length === 0) return <Badge variant="outline" className="text-destructive border-destructive/40">No access</Badge>
  return <>{list.map((p) => <Badge key={p} variant="secondary" className="font-mono text-[11px]">{p}</Badge>)}</>
}

function Row({ title, subtitle, permissions, actions }: { title: ReactNode; subtitle: ReactNode; permissions?: ReactNode; actions?: ReactNode }) {
  return (
    <li className="flex flex-wrap items-center gap-x-3 gap-y-1.5 rounded-md border px-3 py-2">
      <div className="grid min-w-40">
        <span className="text-sm font-medium">{title}</span>
        <span className="text-muted-foreground text-xs">{subtitle}</span>
      </div>
      {permissions !== undefined && (
        <div className="order-last flex min-w-0 basis-full flex-wrap items-center gap-1 sm:order-none sm:basis-0 sm:flex-1">{permissions}</div>
      )}
      {actions && <div className="ml-auto flex items-center">{actions}</div>}
    </li>
  )
}

function IconButton({ label, title, onClick, disabled, children }: { label: string; title: string; onClick: () => void; disabled?: boolean; children: ReactNode }) {
  return (
    <Button variant="ghost" size="icon" className="size-7" aria-label={label} title={title} disabled={disabled} onClick={onClick}>{children}</Button>
  )
}

// AccessSettings is the one place for who works on a project and what they may do: the
// teams on the whole project, and, for the chosen environment, what a team or one person
// holds there. Without an environment, or for a PR environment, it shows the teams only.
export function AccessSettings({ me, projectId, env }: { me: Me; projectId: string; env?: Environment }) {
  const queryClient = useQueryClient()
  const manage = can(me, "project:teams", projectId)
  const scoped = env && !env.pullRequest ? env : undefined
  const base = scoped ? `/projects/${projectId}/environments/${scoped.id}` : ""
  const projectTeams = useQuery({
    queryKey: ["project-teams", projectId], enabled: !scoped,
    queryFn: () => api.get<{ teams: ProjectTeam[] }>(`/projects/${projectId}/teams`).then((r) => r.teams),
  })
  const envAccess = useQuery({
    queryKey: ["environment-access", base], enabled: !!scoped,
    queryFn: () => api.get<EnvironmentAccess>(`${base}/access`),
  })
  const [editing, setEditing] = useState<Editing | null>(null)
  const refresh = () => Promise.all([
    queryClient.invalidateQueries({ queryKey: ["project-teams", projectId] }),
    queryClient.invalidateQueries({ queryKey: ["environment-access"] }),
    queryClient.invalidateQueries({ queryKey: ["teams"] }),
    queryClient.invalidateQueries({ queryKey: ["me"] }),
    queryClient.invalidateQueries({ queryKey: ["environments", projectId] }),
  ])
  const removeFromProject = useMutation({
    mutationFn: (teamId: string) => api.delete(`/projects/${projectId}/teams/${teamId}`),
    onSuccess: refresh,
    onError: (e) => toast.error(e.message),
  })
  const removeHere = useMutation({
    mutationFn: ({ kind, id }: { kind: Kind; id: string }) => api.delete(`${base}/access/${kind}s/${id}`),
    onSuccess: refresh,
    onError: (e) => toast.error(e.message),
  })
  const busy = removeFromProject.isPending || removeHere.isPending
  const query = scoped ? envAccess : projectTeams
  const teams: TeamRow[] | undefined = scoped
    ? envAccess.data?.teams
    : projectTeams.data?.map((t) => ({ ...t, onProject: true }))
  const people = envAccess.data?.users ?? []

  return (
    <SettingsPane title="Access"
      action={manage && (
        <>
          <Button size="sm" variant="outline" onClick={() => setEditing({ kind: "team", permissions: ["app:read"] })}><Users /> Add team</Button>
          {scoped && <Button size="sm" variant="outline" onClick={() => setEditing({ kind: "user", permissions: ["app:read"] })}><UserPlus /> Add person</Button>}
        </>
      )}
      description={scoped ? (
        <>
          Who works on this project, and what they may do in <span className="text-foreground font-medium">{scoped.name}</span>. A team on the
          whole project gives each member their own permissions from the team, in every environment, unless you set something else for {scoped.name} here.
          The project&apos;s owner, Admins and roles that reach every project always have full access.
        </>
      ) : (
        <>
          Who works on this project. A team on the whole project gives each member their own permissions from the team.
          The project&apos;s owner, Admins and roles that reach every project always have full access.
        </>
      )}>
      {env?.pullRequest && (
        <p className="text-muted-foreground rounded-lg border border-dashed px-4 py-3 text-sm">
          {env.name} is a PR environment: it has the same access as {env.pullRequest.baseName}. Pick {env.pullRequest.baseName} to change what people hold there.
        </p>
      )}
      {!env && (
        <p className="text-muted-foreground rounded-lg border border-dashed px-4 py-3 text-sm">
          Create an environment to set what a team or one person holds in it.
        </p>
      )}
      {query.isPending && <Skeleton className="h-40" />}
      {query.isError && <ErrorNotice error={query.error} />}
      {teams && (
        <SettingsBlock title="Teams"
          description={scoped
            ? `What each team's members hold in ${scoped.name}. A team added for ${scoped.name} only doesn't reach the other environments.`
            : "Members hold the permissions their team gives them, set on the team's page."}>
          <ul className="grid gap-1.5">
            {teams.length === 0 && <li className="text-muted-foreground text-sm">No teams yet.</li>}
            {teams.map((t) => (
              <Row key={t.id}
                title={<Link to={`/teams/${t.id}`} className="hover:underline">{t.name}</Link>}
                subtitle={<>
                  {t.memberCount} {t.memberCount === 1 ? "member" : "members"} ·{" "}
                  <span className={cn(!t.onProject && "text-foreground")}>{t.onProject ? "whole project" : `${scoped?.name} only`}</span>
                </>}
                permissions={t.permissions === undefined ? undefined : <Permissions list={t.permissions} />}
                actions={manage && (
                  <>
                    {scoped && (
                      <IconButton label={`Set ${t.name}'s permissions in ${scoped.name}`} title={`Set what ${t.name} holds in ${scoped.name}`}
                        onClick={() => setEditing({ kind: "team", id: t.id, name: t.name, permissions: t.permissions ?? ["app:read"] })}>
                        <SlidersHorizontal />
                      </IconButton>
                    )}
                    {scoped && t.onProject && t.permissions != null && (
                      <IconButton label={`Reset ${t.name}'s permissions in ${scoped.name}`} title="Go back to each member's own permissions from the team"
                        disabled={busy} onClick={() => removeHere.mutate({ kind: "team", id: t.id })}>
                        <RotateCcw />
                      </IconButton>
                    )}
                    <IconButton disabled={busy}
                      label={t.onProject ? `Remove ${t.name} from the project` : `Remove ${t.name} from ${scoped?.name}`}
                      title={t.onProject ? "Remove from the project, with what any environment set for it" : `Remove from ${scoped?.name}`}
                      onClick={() => (t.onProject ? removeFromProject.mutate(t.id) : removeHere.mutate({ kind: "team", id: t.id }))}>
                      <X />
                    </IconButton>
                  </>
                )} />
            ))}
          </ul>
        </SettingsBlock>
      )}
      {scoped && envAccess.data && (
        <SettingsBlock title="People" description={`Set for one person, this replaces everything their teams give them in ${scoped.name}.`}>
          <ul className="grid gap-1.5">
            {people.length === 0 && <li className="text-muted-foreground text-sm">Nobody is set one by one.</li>}
            {people.map((u) => (
              <Row key={u.id} title={u.displayName || u.email} subtitle={u.email} permissions={<Permissions list={u.permissions} />}
                actions={manage && (
                  <>
                    <IconButton label={`Set ${u.email}'s permissions in ${scoped.name}`} title={`Set what ${u.email} holds in ${scoped.name}`}
                      onClick={() => setEditing({ kind: "user", id: u.id, name: u.displayName || u.email, permissions: u.permissions })}>
                      <SlidersHorizontal />
                    </IconButton>
                    <IconButton label={`Remove ${u.email}`} title="Go back to what their teams give them" disabled={busy}
                      onClick={() => removeHere.mutate({ kind: "user", id: u.id })}>
                      <X />
                    </IconButton>
                  </>
                )} />
            ))}
          </ul>
        </SettingsBlock>
      )}
      {editing && (
        <AccessDialog me={me} projectId={projectId} env={scoped} editing={editing} listed={new Set([...(teams ?? []).map((t) => t.id), ...people.map((u) => u.id)])}
          onClose={() => setEditing(null)} onSaved={async () => { setEditing(null); await refresh() }} />
      )}
    </SettingsPane>
  )
}

const WHOLE_PROJECT = "project"
const HERE_ONLY = "environment"

function AccessDialog({ me, projectId, env, editing, listed, onClose, onSaved }: {
  me: Me; projectId: string; env?: Environment; editing: Editing; listed: Set<string>
  onClose: () => void; onSaved: () => Promise<unknown>
}) {
  const adding = !editing.id
  const team = editing.kind === "team"
  const [subject, setSubject] = useState(editing.id ?? "")
  // A team being added works on the whole project, or only on this environment.
  const [scope, setScope] = useState(adding && team ? WHOLE_PROJECT : HERE_ONLY)
  const [held, setHeld] = useState(() => new Set(editing.permissions))
  // Where the permissions are set, if they are: a team added to the whole project keeps
  // each member's own.
  const here = scope === HERE_ONLY ? env : undefined
  const setsPermissions = !!here
  const catalog = useQuery({
    queryKey: ["permissions"],
    queryFn: () => api.get<{ permissions: PermissionDef[] }>("/permissions").then((r) => r.permissions),
    select: (all) => all.filter((p) => p.scope === "project" && p.envScoped),
  })
  const teams = useQuery({
    queryKey: ["teams"], enabled: adding && team,
    queryFn: () => api.get<{ teams: Team[] }>("/teams").then((r) => r.teams),
  })
  const users = useQuery({
    queryKey: ["user-directory"], enabled: adding && !team,
    queryFn: () => api.get<{ users: DirectoryUser[] }>("/user-directory").then((r) => r.users),
  })
  const choices = team
    ? (teams.data ?? []).filter((t) => !listed.has(t.id)).map((t) => ({ id: t.id, label: t.name }))
    : (users.data ?? []).filter((u) => !listed.has(u.id))
      .map((u) => ({ id: u.id, label: u.displayName && u.displayName !== u.email ? `${u.displayName} (${u.email})` : u.email }))
  const save = useMutation({
    mutationFn: () => here
      ? api.put(`/projects/${projectId}/environments/${here.id}/access/${editing.kind}s/${subject}`, { permissions: [...held] })
      : api.post(`/projects/${projectId}/teams`, { teamId: subject }),
    onSuccess: async () => {
      toast.success("Access saved")
      await onSaved()
    },
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    save.mutate()
  }
  // People without full access may only give what they hold in the environment themselves.
  const grantable = (p: string) => editing.permissions.includes(p) || (!!env && can(me, p, projectId, env.name))
  const toggle = (p: string, on: boolean) => {
    const next = new Set(held)
    if (on) next.add(p)
    else next.delete(p)
    setHeld(next)
  }
  const title = adding
    ? `Add a ${team ? "team" : "person"}`
    : `${editing.name} in ${env?.name}`
  return (
    <Dialog open onOpenChange={(v) => !v && onClose()}>
      <DialogContent className="max-h-[90svh] overflow-y-auto sm:max-w-xl">
        <form onSubmit={submit} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>{title}</DialogTitle>
            <DialogDescription>
              {!here
                ? "The team works on the whole project. Each member holds their own permissions from the team, in every environment."
                : team
                  ? `Every member holds these in ${here.name}, in place of their own permissions from the team. Leave everything unchecked to keep them out of ${here.name}.`
                  : `${adding ? "They hold" : `${editing.name} holds`} exactly these in ${here.name}, whatever their teams give them. Leave everything unchecked to keep them out of ${here.name}.`}
            </DialogDescription>
          </DialogHeader>
          {save.error && <ErrorNotice error={save.error} />}
          {adding && (
            <div className="grid gap-2">
              <Label>{team ? "Team" : "Person"}</Label>
              <Select value={subject} onValueChange={setSubject}>
                <SelectTrigger aria-label={team ? "Team" : "Person"}>
                  <SelectValue placeholder={team ? "Choose a team" : "Choose a person"} />
                </SelectTrigger>
                <SelectContent>
                  <SelectGroup>
                    {choices.map((c) => <SelectItem key={c.id} value={c.id}>{c.label}</SelectItem>)}
                  </SelectGroup>
                </SelectContent>
              </Select>
              {team && <p className="text-muted-foreground text-xs">You can add the teams you&apos;re in.</p>}
            </div>
          )}
          {adding && team && env && (
            <div role="radiogroup" aria-label="Where" className="grid gap-2">
              <Label>Where</Label>
              {[
                { value: WHOLE_PROJECT, label: "The whole project", hint: "Every environment. Each member holds their own permissions from the team." },
                { value: HERE_ONLY, label: `Only ${env.name}`, hint: "Every member holds the permissions you choose below, and sees no other environment." },
              ].map((o) => (
                <button key={o.value} type="button" role="radio" aria-checked={scope === o.value} onClick={() => setScope(o.value)}
                  className={cn("grid gap-0.5 rounded-md border px-3 py-2 text-left text-sm transition-colors",
                    scope === o.value ? "border-primary bg-primary/5" : "hover:bg-muted/60")}>
                  <span className="font-medium">{o.label}</span>
                  <span className="text-muted-foreground text-xs">{o.hint}</span>
                </button>
              ))}
            </div>
          )}
          {setsPermissions && (
            <div className="grid gap-3">
              {catalog.isPending && <Skeleton className="h-40" />}
              {catalog.data?.map((p) => (
                <div key={p.name} className="flex items-start gap-2">
                  <Checkbox id={`env-perm-${p.name}`} className="mt-0.5" checked={held.has(p.name)} disabled={!grantable(p.name) && !held.has(p.name)}
                    onCheckedChange={(v) => toggle(p.name, v === true)} />
                  <Label htmlFor={`env-perm-${p.name}`} className="grid gap-0.5 font-normal">
                    <span>{p.description}</span>
                    <code className="text-muted-foreground text-xs">
                      {p.name}{!grantable(p.name) && " · you don't hold it here, so you can't give it"}
                    </code>
                  </Label>
                </div>
              ))}
            </div>
          )}
          <DialogFooter>
            <Button type="button" variant="ghost" onClick={onClose}>Cancel</Button>
            <Button type="submit" disabled={save.isPending || !subject}>{setsPermissions ? "Save access" : "Add team"}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
