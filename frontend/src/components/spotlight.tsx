import { useQuery } from "@tanstack/react-query"
import { Search } from "lucide-react"
import { useEffect, type ReactNode } from "react"
import { useNavigate } from "react-router-dom"

import { Button } from "@/components/ui/button"
import { Command, CommandDialog, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList } from "@/components/ui/command"
import { api, type Project, type ProjectApp } from "@/lib/api"
import { cn } from "@/lib/utils"

const stateDot: Record<ProjectApp["state"], string> = {
  online: "bg-emerald-500",
  deploying: "bg-amber-500",
  failing: "bg-destructive",
  new: "bg-muted-foreground",
}

// appNames lets a project be found by the apps it runs.
function appNames(p: Project) {
  return [...new Set(p.environments.flatMap((e) => e.apps.map((a) => a.name)))]
}

// SpotlightButton opens the spotlight from a page header.
export function SpotlightButton({ onClick }: { onClick: () => void }) {
  return (
    <Button variant="ghost" size="sm" onClick={onClick} aria-label="Search">
      <Search /> <kbd className="text-muted-foreground hidden text-xs sm:inline">⌘K</kbd>
    </Button>
  )
}

// Spotlight is the ⌘K palette. Pages pass their own groups as children; projects
// the user can read are always listed after them, and their apps too unless the
// page lists apps itself.
export function Spotlight({ open, onOpenChange, placeholder = "Find an app or project…", currentProjectId, showApps = true, onOpenProject, children }: {
  open: boolean
  onOpenChange: (open: boolean) => void
  placeholder?: string
  currentProjectId?: string
  showApps?: boolean
  onOpenProject?: (id: string) => void // Runs before navigating, so a page can drop its own state
  children?: ReactNode
}) {
  const navigate = useNavigate()
  // /projects only returns projects the user can read
  const projects = useQuery({
    queryKey: ["projects"],
    queryFn: () => api.get<{ projects: Project[] }>("/projects").then((r) => r.projects),
  })
  const others = projects.data?.filter((p) => p.id !== currentProjectId) ?? []
  const apps = showApps
    ? (projects.data ?? []).flatMap((p) => p.environments.flatMap((e) => e.apps.map((a) => ({ app: a, project: p, env: e }))))
    : []

  useEffect(() => {
    function onKey(e: KeyboardEvent) {
      if (e.key.toLowerCase() === "k" && (e.metaKey || e.ctrlKey)) {
        e.preventDefault()
        onOpenChange(!open)
      }
    }
    window.addEventListener("keydown", onKey)
    return () => window.removeEventListener("keydown", onKey)
  }, [open, onOpenChange])

  function go(id: string, query = "") {
    onOpenChange(false)
    onOpenProject?.(id)
    navigate(`/projects/${id}${query}`)
  }

  return (
    <CommandDialog open={open} onOpenChange={onOpenChange}>
      <Command>
        <CommandInput placeholder={placeholder} />
        <CommandList>
          <CommandEmpty>Nothing matches.</CommandEmpty>
          {children}
          {apps.length > 0 && (
            <CommandGroup heading="Apps">
              {apps.map(({ app, project, env }) => (
                <CommandItem key={`${env.id}/${app.id}`} value={`app ${app.name} ${project.name} ${env.name}`}
                  onSelect={() => go(project.id, `?env=${env.id}&app=${app.id}`)}>
                  <span className={cn("size-2 shrink-0 rounded-full", stateDot[app.state])} />
                  <span className="truncate">{app.name}</span>
                  <span className="text-muted-foreground ml-auto truncate text-xs">{project.name} · {env.name}</span>
                </CommandItem>
              ))}
            </CommandGroup>
          )}
          {others.length > 0 && (
            <CommandGroup heading="Projects">
              {others.map((p) => (
                <CommandItem key={p.id} value={`project ${p.name}`} keywords={appNames(p)} onSelect={() => go(p.id)}>{p.name}</CommandItem>
              ))}
            </CommandGroup>
          )}
        </CommandList>
      </Command>
    </CommandDialog>
  )
}
