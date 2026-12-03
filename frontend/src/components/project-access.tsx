import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Plus, Users, X } from "lucide-react"
import { useState, type FormEvent, type ReactNode } from "react"
import { Link } from "react-router-dom"
import { toast } from "@yusufceng1z/ding-react"

import { ErrorNotice } from "@/components/page"
import { Button } from "@/components/ui/button"
import {
  Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger,
} from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue, SelectGroup } from "@/components/ui/select"
import { api, type Me, type Project, type ProjectTeam, type Team } from "@/lib/api"
import { can } from "@/lib/auth"

const NO_TEAM = "__none__"

function useMyTeams(enabled: boolean) {
  return useQuery({
    queryKey: ["teams"], enabled,
    queryFn: () => api.get<{ teams: Team[] }>("/teams").then((r) => r.teams),
  })
}

// NewProjectDialog creates a project, optionally for one of the person's teams. The
// creator always has full access to the projects they create.
export function NewProjectDialog({ me, trigger, onCreated }: { me: Me; trigger: ReactNode; onCreated: () => Promise<unknown> }) {
  const queryClient = useQueryClient()
  const [open, setOpen] = useState(false)
  const [name, setName] = useState("")
  const [teamId, setTeamId] = useState(NO_TEAM)
  const teams = useMyTeams(open)
  // Someone who manages every team sees them all, but offers only theirs here to keep it short.
  const choices = teams.data?.filter((t) => me.access.teams.includes(t.id)) ?? []
  const save = useMutation({
    mutationFn: () => api.post<Project>("/projects", { name, ...(teamId !== NO_TEAM && { teamId }) }),
    onSuccess: async () => {
      setOpen(false)
      setName("")
      setTeamId(NO_TEAM)
      await Promise.all([onCreated(), queryClient.invalidateQueries({ queryKey: ["me"] })])
    },
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    save.mutate()
  }
  return (
    <Dialog open={open} onOpenChange={(v) => { setOpen(v); save.reset() }}>
      <DialogTrigger asChild>{trigger}</DialogTrigger>
      <DialogContent>
        <form onSubmit={submit} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>New project</DialogTitle>
            <DialogDescription>A project groups a team's apps. You'll have full access to it.</DialogDescription>
          </DialogHeader>
          {save.error && <ErrorNotice error={save.error} />}
          <div className="grid gap-2">
            <Label htmlFor="project-name">Project name</Label>
            <Input id="project-name" autoFocus required maxLength={64} value={name} onChange={(e) => setName(e.target.value)} />
          </div>
          {choices.length > 0 && (
            <div className="grid gap-2">
              <Label>Team</Label>
              <Select value={teamId} onValueChange={setTeamId}>
                <SelectTrigger aria-label="Team"><SelectValue /></SelectTrigger>
                <SelectContent>
                  <SelectGroup>
                    <SelectItem value={NO_TEAM}>Just me for now</SelectItem>
                    {choices.map((t) => <SelectItem key={t.id} value={t.id}>{t.name}</SelectItem>)}
                  </SelectGroup>
                </SelectContent>
              </Select>
              <p className="text-muted-foreground text-xs">Its members get their usual permissions in this project.</p>
            </div>
          )}
          <DialogFooter><Button type="submit" disabled={save.isPending}>Create project</Button></DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

// ProjectAccessDialog lists the teams working on a project, and lets people allowed to
// choose them add or remove teams.
// Pass open and onOpenChange to control it from elsewhere, and triggerClassName to restyle or hide its button.
export function ProjectAccessDialog({ me, projectId, projectName, open: controlled, onOpenChange, triggerClassName }: {
  me: Me; projectId: string; projectName?: string; open?: boolean; onOpenChange?: (v: boolean) => void; triggerClassName?: string
}) {
  const queryClient = useQueryClient()
  const [own, setOwn] = useState(false)
  const open = controlled ?? own
  const setOpen = onOpenChange ?? setOwn
  const manage = can(me, "project:teams", projectId)
  const current = useQuery({
    queryKey: ["project-teams", projectId], enabled: open,
    queryFn: () => api.get<{ teams: ProjectTeam[] }>(`/projects/${projectId}/teams`).then((r) => r.teams),
  })
  const teams = useMyTeams(open && manage)
  const refresh = () => Promise.all([
    queryClient.invalidateQueries({ queryKey: ["project-teams", projectId] }),
    queryClient.invalidateQueries({ queryKey: ["teams"] }),
  ])
  const add = useMutation({
    mutationFn: (teamId: string) => api.post(`/projects/${projectId}/teams`, { teamId }),
    onSuccess: refresh,
    onError: (e) => toast.error(e.message),
  })
  const remove = useMutation({
    mutationFn: (teamId: string) => api.delete(`/projects/${projectId}/teams/${teamId}`),
    onSuccess: refresh,
    onError: (e) => toast.error(e.message),
  })
  const others = teams.data?.filter((t) => !current.data?.some((c) => c.id === t.id)) ?? []
  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogTrigger asChild>
        <Button variant="ghost" size="sm" className={triggerClassName} aria-label="Who has access"><Users /> <span className="hidden sm:inline">Access</span></Button>
      </DialogTrigger>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Access to {projectName ?? "this project"}</DialogTitle>
          <DialogDescription>
            The project's owner, Admins and Platform have full access. Members of these teams have the permissions their team gives them.
          </DialogDescription>
        </DialogHeader>
        {current.isError && <ErrorNotice error={current.error} />}
        <ul className="grid gap-1">
          {current.data?.length === 0 && <li className="text-muted-foreground text-sm">No teams yet.</li>}
          {current.data?.map((t) => (
            <li key={t.id} className="flex items-center gap-2 rounded-md border px-3 py-2 text-sm">
              <Link to={`/teams/${t.id}`} className="font-medium hover:underline">{t.name}</Link>
              <span className="text-muted-foreground">{t.memberCount} {t.memberCount === 1 ? "member" : "members"}</span>
              {manage && (
                <Button variant="ghost" size="icon" className="ml-auto size-7" aria-label={`Remove ${t.name}`}
                  disabled={remove.isPending} onClick={() => remove.mutate(t.id)}><X /></Button>
              )}
            </li>
          ))}
        </ul>
        {manage && others.length > 0 && (
          <DialogFooter className="sm:justify-start">
            <Select value="" onValueChange={(v) => add.mutate(v)}>
              <SelectTrigger className="w-full sm:w-64" aria-label="Add a team">
                <Plus className="text-muted-foreground" /><SelectValue placeholder="Add a team…" />
              </SelectTrigger>
              <SelectContent>
                <SelectGroup>
                  {others.map((t) => <SelectItem key={t.id} value={t.id}>{t.name}</SelectItem>)}
                </SelectGroup>
              </SelectContent>
            </Select>
          </DialogFooter>
        )}
      </DialogContent>
    </Dialog>
  )
}
