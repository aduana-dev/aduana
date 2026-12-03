import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { useState, type FormEvent, type ReactNode } from "react"

import { ErrorNotice } from "@/components/page"
import { Button } from "@/components/ui/button"
import {
  Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger,
} from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue, SelectGroup } from "@/components/ui/select"
import { api, type Me, type Project, type Team } from "@/lib/api"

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
