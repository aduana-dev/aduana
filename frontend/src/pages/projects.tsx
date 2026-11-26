import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { ArrowUpDown, Check, ChevronDown, Database, GitBranch, Globe, LayoutGrid, List, ListFilter, MessagesSquare, Package, Plus, Star, Trash2, Zap } from "lucide-react"
import { useMemo, useState, type ReactNode } from "react"
import { Link } from "react-router-dom"
import { toast } from "@yusufceng1z/ding-react"

import { ConfirmDialog } from "@/components/name-dialog"
import { EmptyState, ErrorNotice, Page } from "@/components/page"
import { NewProjectDialog } from "@/components/project-access"
import { Spotlight, SpotlightButton } from "@/components/spotlight"
import { Button } from "@/components/ui/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { Skeleton } from "@/components/ui/skeleton"
import { api, type Me, type Project, type ProjectApp, type ProjectEnvironment } from "@/lib/api"
import { can } from "@/lib/auth"
import { cn } from "@/lib/utils"

type Sort = "activity" | "name" | "created"
type Show = "all" | "favorites" | "attention"
type View = "grid" | "list"

const sortLabels: Record<Sort, string> = { activity: "Recent activity", name: "Name", created: "Newest" }
const showLabels: Record<Show, string> = { all: "All projects", favorites: "Favorites", attention: "Needs attention" }

// useStored keeps a page preference in the browser, so it's still there next visit.
function useStored<T extends string>(key: string, fallback: T, allowed: readonly T[]): [T, (v: T) => void] {
  const [value, setValue] = useState<T>(() => {
    const v = localStorage.getItem(key) as T | null
    return v && allowed.includes(v) ? v : fallback
  })
  return [value, (v: T) => { localStorage.setItem(key, v); setValue(v) }]
}

// appIcon guesses what an app is from its image, so the cards read at a glance.
function appIcon(app: ProjectApp) {
  if (app.fromRepo) return GitBranch
  const image = app.image.toLowerCase().split("/").pop() ?? ""
  if (/^(postgres|postgis|mysql|mariadb|mongo|cockroach|clickhouse|timescale)/.test(image)) return Database
  if (/^(redis|valkey|keydb|memcached|dragonfly)/.test(image)) return Zap
  if (/^(rabbitmq|nats|kafka|redpanda|mosquitto|emqx)/.test(image)) return MessagesSquare
  if (/^(nginx|caddy|httpd|traefik|envoy|haproxy)/.test(image)) return Globe
  return Package
}

const stateDot: Record<ProjectApp["state"], string> = {
  online: "bg-emerald-500",
  deploying: "bg-amber-500",
  failing: "bg-destructive",
  new: "bg-muted-foreground",
}

const stateText: Record<ProjectApp["state"], string> = {
  online: "Online",
  deploying: "Deploying",
  failing: "Failing",
  new: "Not deployed yet",
}

function envDot(env: ProjectEnvironment | undefined) {
  if (!env?.apps.length) return "bg-muted-foreground/60"
  if (env.apps.some((a) => a.state === "failing")) return "bg-destructive"
  return env.online === env.apps.length ? "bg-emerald-500" : "bg-amber-500"
}

function onlineText(env: ProjectEnvironment | undefined) {
  if (!env?.apps.length) return "No apps yet"
  return `${env.online}/${env.apps.length} ${env.apps.length === 1 ? "app" : "apps"} online`
}

function needsAttention(p: Project) {
  return p.environments.some((e) => e.apps.some((a) => a.state === "failing"))
}

const timeFormat = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" })

function timeAgo(iso: string) {
  const seconds = (new Date(iso).getTime() - Date.now()) / 1000
  const steps: [Intl.RelativeTimeFormatUnit, number][] = [["year", 31536000], ["month", 2592000], ["week", 604800], ["day", 86400], ["hour", 3600], ["minute", 60]]
  for (const [unit, size] of steps) if (Math.abs(seconds) >= size) return timeFormat.format(Math.round(seconds / size), unit)
  return "just now"
}

function AppTile({ app, small }: { app: ProjectApp; small?: boolean }) {
  const Icon = appIcon(app)
  return (
    <span title={`${app.name}: ${stateText[app.state]}`}
      className={cn("bg-card relative flex items-center justify-center rounded-lg border shadow-sm", small ? "size-7 rounded-md" : "size-10")}>
      <Icon className={small ? "size-3.5" : "size-4.5"} />
      {app.state !== "online" && (
        <span className={cn("ring-card absolute -top-0.5 -right-0.5 size-2 rounded-full ring-2", stateDot[app.state])} />
      )}
    </span>
  )
}

// AppTiles lays the apps out like a small canvas: up to two rows of four, then a count.
function AppTiles({ apps, empty = "No apps yet" }: { apps: ProjectApp[]; empty?: string }) {
  if (!apps.length) return <span className="text-muted-foreground text-xs">{empty}</span>
  const shown = apps.length > 8 ? apps.slice(0, 7) : apps
  const more = apps.length - shown.length
  return (
    <div className="grid gap-3" style={{ gridTemplateColumns: `repeat(${Math.min(apps.length, 4)}, minmax(0, 1fr))` }}>
      {shown.map((a) => <AppTile key={a.id} app={a} />)}
      {more > 0 && (
        <span className="bg-card text-muted-foreground flex size-10 items-center justify-center rounded-lg border text-xs font-medium shadow-sm">+{more}</span>
      )}
    </div>
  )
}

function FavoriteButton({ project, onToggle }: { project: Project; onToggle: () => void }) {
  return (
    <Button variant="ghost" size="icon" className="size-8" onClick={onToggle}
      aria-pressed={project.favorite} aria-label={project.favorite ? `Remove ${project.name} from favorites` : `Add ${project.name} to favorites`}>
      <Star className={cn("size-4", project.favorite ? "fill-amber-400 text-amber-400" : "text-muted-foreground")} />
    </Button>
  )
}

function DeleteButton({ project, onDeleted }: { project: Project; onDeleted: () => unknown }) {
  return (
    <ConfirmDialog
      trigger={<Button variant="ghost" size="icon" className="text-muted-foreground size-8 opacity-0 group-hover:opacity-100 focus-visible:opacity-100" aria-label={`Delete ${project.name}`}><Trash2 /></Button>}
      title={`Delete ${project.name}?`}
      description="This can't be undone."
      confirmLabel="Delete project"
      onConfirm={() => api.delete(`/projects/${project.id}`).then(onDeleted)}
    />
  )
}

// EnvPicker chooses which environment a card shows, when the project has more than one.
// Without a choice it shows prod, and offers the others when there's no prod yet.
function EnvPicker({ envs, env, onChange }: { envs: ProjectEnvironment[]; env: ProjectEnvironment | undefined; onChange: (id: string) => void }) {
  const label = env?.name ?? (envs.length ? "No production" : "No environments")
  if (envs.length < 2 && (env || !envs.length)) return <span>{label}</span>
  return (
    <DropdownMenu>
      <DropdownMenuTrigger className="hover:text-foreground pointer-events-auto relative z-10 flex items-center gap-1 rounded outline-none focus-visible:ring-2">
        {label} <ChevronDown className="size-3" />
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start">
        {envs.map((e) => (
          <DropdownMenuItem key={e.id} onSelect={() => onChange(e.id)}>
            <span className={cn("size-2 rounded-full", envDot(e))} /> {e.name}
            {e.id === env?.id && <Check className="ml-auto" />}
          </DropdownMenuItem>
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

interface ItemProps {
  project: Project
  canDelete: boolean
  onFavorite: () => void
  onDeleted: () => unknown
}

const NO_PRODUCTION = "There's no production environment just yet"

// Cards show the production environment unless someone picks another. While prod is
// missing or has no apps, they say so instead.
function useEnvChoice(project: Project) {
  const [envId, setEnvId] = useState<string>()
  const picked = project.environments.find((e) => e.id === envId)
  const prod = project.environments.find((e) => e.production)
  const env = picked ?? prod
  const noProduction = !picked && !prod?.apps.length
  const href = `/projects/${project.id}${env ? `?env=${encodeURIComponent(env.name)}` : ""}`
  return { env, noProduction, setEnvId, href }
}

// The whole card opens the project. Its buttons sit above the link so they stay clickable.
function ProjectCard({ project, canDelete, onFavorite, onDeleted }: ItemProps) {
  const { env, noProduction, setEnvId, href } = useEnvChoice(project)
  return (
    <article className="group bg-card hover:border-foreground/20 relative flex flex-col rounded-xl border transition-colors">
      <Link to={href} className="focus-visible:ring-ring/50 absolute inset-0 rounded-xl outline-none focus-visible:ring-3" aria-label={`Open ${project.name}`} />
      <header className="flex items-center gap-1 py-2 pr-2 pl-4">
        <h2 className="min-w-0 flex-1 truncate text-sm font-semibold">{project.name}</h2>
        <div className="relative z-10 flex">
          {canDelete && <DeleteButton project={project} onDeleted={onDeleted} />}
          <FavoriteButton project={project} onToggle={onFavorite} />
        </div>
      </header>
      <div className="bg-muted/30 pointer-events-none mx-2 mb-2 flex flex-col rounded-lg border"
        style={{ backgroundImage: "radial-gradient(circle, var(--border) 1px, transparent 1px)", backgroundSize: "14px 14px" }}>
        <div className="flex h-44 items-center justify-center p-4"><AppTiles apps={noProduction ? [] : env?.apps ?? []} empty={noProduction ? NO_PRODUCTION : undefined} /></div>
        <footer className="text-muted-foreground flex items-center gap-2 px-3 pb-2.5 text-xs">
          <span className={cn("size-2 rounded-full", envDot(env))} />
          <EnvPicker envs={project.environments} env={env} onChange={setEnvId} />
          {env && <><span aria-hidden>·</span><span>{onlineText(env)}</span></>}
        </footer>
      </div>
    </article>
  )
}

function ProjectRow({ project, canDelete, onFavorite, onDeleted }: ItemProps) {
  const { env, noProduction, setEnvId, href } = useEnvChoice(project)
  const apps = noProduction ? [] : env?.apps ?? []
  return (
    <div className="group hover:bg-muted/40 relative grid grid-cols-[minmax(0,1.4fr)_minmax(0,1fr)_minmax(0,1fr)_7rem_4.5rem] items-center gap-4 px-4 py-2.5 text-sm">
      <Link to={href} className="focus-visible:ring-ring/50 absolute inset-0 outline-none focus-visible:ring-3" aria-label={`Open ${project.name}`} />
      <span className="truncate font-medium">{project.name}</span>
      <span className="text-muted-foreground flex min-w-0 items-center gap-2 text-xs">
        <span className={cn("size-2 shrink-0 rounded-full", envDot(env))} />
        <EnvPicker envs={project.environments} env={env} onChange={setEnvId} />
        {env && <span className="truncate">· {onlineText(env)}</span>}
      </span>
      <span className="flex items-center gap-1.5">
        {noProduction && <span className="text-muted-foreground truncate text-xs">{NO_PRODUCTION}</span>}
        {apps.slice(0, 5).map((a) => <AppTile key={a.id} app={a} small />)}
        {apps.length > 5 && <span className="text-muted-foreground text-xs">+{apps.length - 5}</span>}
      </span>
      <span className="text-muted-foreground text-xs" title={new Date(project.lastActivity).toLocaleString()}>{timeAgo(project.lastActivity)}</span>
      <span className="relative z-10 flex justify-end">
        {canDelete && <DeleteButton project={project} onDeleted={onDeleted} />}
        <FavoriteButton project={project} onToggle={onFavorite} />
      </span>
    </div>
  )
}

function Choice<T extends string>({ icon, label, value, options, onChange }: {
  icon: ReactNode; label: string; value: T; options: Record<T, string>; onChange: (v: T) => void
}) {
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button variant="ghost" size="sm" className="text-muted-foreground">
          {icon} {label}: {options[value]} <ChevronDown className="size-3.5" />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start">
        <DropdownMenuLabel>{label}</DropdownMenuLabel>
        {(Object.keys(options) as T[]).map((k) => (
          <DropdownMenuItem key={k} onSelect={() => onChange(k)}>
            {options[k]} {k === value && <Check className="ml-auto" />}
          </DropdownMenuItem>
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

export function ProjectsPage({ me }: { me: Me }) {
  const queryClient = useQueryClient()
  const projects = useQuery({
    queryKey: ["projects"],
    queryFn: () => api.get<{ projects: Project[] }>("/projects").then((r) => r.projects),
    refetchInterval: 30_000,
  })
  const refresh = () => queryClient.invalidateQueries({ queryKey: ["projects"] })
  const [spotlight, setSpotlight] = useState(false)
  const [sort, setSort] = useStored<Sort>("aduana.projects.sort", "activity", ["activity", "name", "created"])
  const [show, setShow] = useStored<Show>("aduana.projects.show", "all", ["all", "favorites", "attention"])
  const [view, setView] = useStored<View>("aduana.projects.view", "grid", ["grid", "list"])

  // Stars show at once and roll back if the server says no.
  const favorite = useMutation({
    mutationFn: (p: Project) => (p.favorite ? api.delete(`/projects/${p.id}/favorite`) : api.put(`/projects/${p.id}/favorite`, {})),
    onMutate: async (p) => {
      await queryClient.cancelQueries({ queryKey: ["projects"] })
      const before = queryClient.getQueryData<Project[]>(["projects"])
      queryClient.setQueryData<Project[]>(["projects"], (list) => list?.map((x) => (x.id === p.id ? { ...x, favorite: !p.favorite } : x)))
      return { before }
    },
    onError: (e, _p, ctx) => { queryClient.setQueryData(["projects"], ctx?.before); toast.error(e.message) },
    onSettled: refresh,
  })

  const list = useMemo(() => {
    const rows = (projects.data ?? []).filter((p) =>
      (show !== "favorites" || p.favorite) &&
      (show !== "attention" || needsAttention(p)))
    const by: Record<Sort, (a: Project, b: Project) => number> = {
      activity: (a, b) => b.lastActivity.localeCompare(a.lastActivity),
      name: (a, b) => a.name.localeCompare(b.name, undefined, { sensitivity: "base" }),
      created: (a, b) => b.createdAt.localeCompare(a.createdAt),
    }
    // Favorites come first, then the chosen order.
    return rows.sort((a, b) => Number(b.favorite) - Number(a.favorite) || by[sort](a, b))
  }, [projects.data, show, sort])

  const newProject = can(me, "project:create") && (
    <NewProjectDialog me={me} trigger={<Button><Plus /> New</Button>} onCreated={refresh} />
  )
  const total = projects.data?.length ?? 0
  const itemProps = (p: Project): ItemProps => ({
    project: p,
    canDelete: can(me, "project:delete", p.id),
    onFavorite: () => favorite.mutate(p),
    onDeleted: refresh,
  })

  return (
    <Page title="Projects" action={
      <div className="flex items-center gap-2">
        {total > 0 && <SpotlightButton onClick={() => setSpotlight(true)} />}
        {newProject}
      </div>
    }>
      {projects.isPending && (
        <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
          <Skeleton className="h-60" /><Skeleton className="h-60" /><Skeleton className="h-60" />
        </div>
      )}
      {projects.isError && <ErrorNotice error={projects.error} />}
      {projects.data?.length === 0 && (
        <EmptyState
          title="No projects yet"
          body={can(me, "project:create")
            ? "Create your first project to start adding apps."
            : "You'll see projects here once one of your teams works on one. Ask a team maintainer if you need access."}
          action={newProject || undefined}
        />
      )}
      {total > 0 && (
        <>
          <div className="-mt-2 flex flex-wrap items-center gap-1">
            <span className="text-muted-foreground mr-2 flex items-center gap-2 border-r pr-3 text-sm">
              <LayoutGrid className="size-4" /> {list.length === total ? total : `${list.length} of ${total}`} {total === 1 ? "project" : "projects"}
            </span>
            <Choice icon={<ArrowUpDown />} label="Sort by" value={sort} options={sortLabels} onChange={setSort} />
            <Choice icon={<ListFilter />} label="Show" value={show} options={showLabels} onChange={setShow} />
            <div className="ml-auto flex rounded-lg border p-0.5" role="group" aria-label="Layout">
              <Button variant={view === "grid" ? "secondary" : "ghost"} size="icon" className="size-7" aria-label="Show as cards" aria-pressed={view === "grid"} onClick={() => setView("grid")}><LayoutGrid /></Button>
              <Button variant={view === "list" ? "secondary" : "ghost"} size="icon" className="size-7" aria-label="Show as a list" aria-pressed={view === "list"} onClick={() => setView("list")}><List /></Button>
            </div>
          </div>
          {list.length === 0 && (
            <div className="text-muted-foreground rounded-xl border border-dashed px-6 py-12 text-center text-sm">
              No projects match.{" "}
              <button type="button" className="text-foreground underline underline-offset-4" onClick={() => setShow("all")}>Show all projects</button>
            </div>
          )}
          {view === "grid" && list.length > 0 && (
            <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
              {list.map((p) => <ProjectCard key={p.id} {...itemProps(p)} />)}
            </div>
          )}
          {view === "list" && list.length > 0 && (
            <div className="bg-card divide-y overflow-hidden rounded-xl border">
              <div className="text-muted-foreground grid grid-cols-[minmax(0,1.4fr)_minmax(0,1fr)_minmax(0,1fr)_7rem_4.5rem] gap-4 px-4 py-2 text-xs font-medium">
                <span>Name</span><span>Environment</span><span>Apps</span><span>Last activity</span><span />
              </div>
              {list.map((p) => <ProjectRow key={p.id} {...itemProps(p)} />)}
            </div>
          )}
        </>
      )}
      <Spotlight open={spotlight} onOpenChange={setSpotlight} placeholder="Find an app or project…" />
    </Page>
  )
}
