import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { ArrowUpDown, Check, ChevronDown, Circle, Database, Ellipsis, GitBranch, Globe, LayoutGrid, List, ListFilter, MessagesSquare, Package, Plus, Search, Star, Trash2, TriangleAlert, Zap } from "lucide-react"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader } from "@/components/ui/empty"
import { Spinner } from "@/components/ui/spinner"
import { useMemo, useState, useSyncExternalStore, type ReactNode } from "react"
import { Link } from "react-router-dom"
import { toast } from "@yusufceng1z/ding-react"

import { ConfirmDialog } from "@/components/name-dialog"
import { EmptyState, ErrorNotice, Page } from "@/components/page"
import { NewProjectDialog } from "@/components/new-project-dialog"
import { Spotlight, SpotlightButton } from "@/components/spotlight"
import { Button } from "@/components/ui/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuRadioGroup, DropdownMenuRadioItem, DropdownMenuTrigger, DropdownMenuGroup } from "@/components/ui/dropdown-menu"
import { Input } from "@/components/ui/input"
import { Skeleton } from "@/components/ui/skeleton"
import { api, type Me, type Project, type ProjectApp, type ProjectEnvironment } from "@/lib/api"
import { can } from "@/lib/auth"
import { cn } from "@/lib/utils"

type Sort = "activity" | "name" | "created"
type Show = "all" | "favorites" | "attention"
type View = "grid" | "list"

const sortLabels: Record<Sort, string> = { activity: "Recent activity", name: "Name", created: "Newest" }
const showLabels: Record<Show, string> = { all: "All projects", favorites: "Favorites", attention: "Needs attention" }

// useStored keeps a page preference in the browser, so it's still there next visit. Blocked
// storage just means it isn't remembered.
function useStored<T extends string>(key: string, fallback: T, allowed: readonly T[]): [T, (v: T) => void] {
  const [value, setValue] = useState<T>(() => {
    try {
      const v = localStorage.getItem(key) as T | null
      return v && allowed.includes(v) ? v : fallback
    } catch {
      return fallback
    }
  })
  return [value, (v: T) => {
    try { localStorage.setItem(key, v) } catch { /* Storage blocked: the choice lasts until the page closes */ }
    setValue(v)
  }]
}

// The list layout has five columns, which don't fit a phone, so narrow screens get cards.
const narrowQuery = "(max-width: 639px)"
function useNarrow() {
  return useSyncExternalStore(
    (notify) => {
      const m = window.matchMedia(narrowQuery)
      m.addEventListener("change", notify)
      return () => m.removeEventListener("change", notify)
    },
    () => window.matchMedia(narrowQuery).matches,
    () => false,
  )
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

const stateText: Record<ProjectApp["state"], string> = {
  online: "Online",
  deploying: "Deploying",
  failing: "Failing",
  new: "Not deployed yet",
}

function envDot(env: ProjectEnvironment | undefined) {
  if (!env?.apps.length) return "bg-muted-foreground/60"
  if (env.apps.some((a) => a.state === "failing")) return "bg-destructive"
  return env.online === env.apps.length ? "bg-success" : "bg-warning"
}

function onlineText(env: ProjectEnvironment | undefined) {
  if (!env?.apps.length) return "No apps yet"
  return `${env.online}/${env.apps.length} ${env.apps.length === 1 ? "app" : "apps"} online`
}

const failing = (e: ProjectEnvironment) => e.apps.some((a) => a.state === "failing")

function needsAttention(p: Project) {
  return p.environments.some(failing)
}

const timeFormat = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" })

function timeAgo(iso: string) {
  const seconds = (new Date(iso).getTime() - Date.now()) / 1000
  const steps: [Intl.RelativeTimeFormatUnit, number][] = [["year", 31536000], ["month", 2592000], ["week", 604800], ["day", 86400], ["hour", 3600], ["minute", 60]]
  for (const [unit, size] of steps) if (Math.abs(seconds) >= size) return timeFormat.format(Math.round(seconds / size), unit)
  return "just now"
}

// StateMark flags an app that isn't online with a shape as well as a colour.
function StateMark({ state }: { state: ProjectApp["state"] }) {
  if (state === "online") return null
  return (
    <span aria-hidden className="bg-card ring-card absolute -top-1 -right-1 flex size-4 items-center justify-center rounded-full ring-2">
      {state === "failing" ? <TriangleAlert className="text-destructive size-3" />
        : state === "deploying" ? <Spinner className="text-warning size-3 motion-reduce:animate-none" />
        : <Circle className="text-muted-foreground size-2.5" />}
    </span>
  )
}

// AppTile is one app: its icon, its state, and with a caption its name. Without a caption the
// name and state still reach screen readers and the tooltip.
function AppTile({ app, small, caption }: { app: ProjectApp; small?: boolean; caption?: boolean }) {
  const Icon = appIcon(app)
  return (
    <span title={`${app.name}: ${stateText[app.state]}`} className="flex min-w-0 flex-col items-center gap-1">
      <span className={cn("bg-card relative flex shrink-0 items-center justify-center rounded-lg border shadow-sm", small ? "size-7 rounded-md" : "size-10")}>
        <Icon className={small ? "size-3.5" : "size-4.5"} aria-hidden="true" />
        <StateMark state={app.state} />
      </span>
      {caption && <span aria-hidden className={cn("max-w-full truncate text-xs", app.state === "failing" ? "text-destructive font-medium" : "text-muted-foreground")}>{app.name}</span>}
      <span className="sr-only">{app.name}: {stateText[app.state]}</span>
    </span>
  )
}

// AppTiles lays the apps out like a small canvas: up to two rows of four, then a count.
function AppTiles({ apps, label, empty = "No apps yet" }: { apps: ProjectApp[]; label: string; empty?: string }) {
  if (!apps.length) return <span className="text-muted-foreground text-xs">{empty}</span>
  const shown = apps.length > 8 ? apps.slice(0, 7) : apps
  const more = apps.length - shown.length
  return (
    <ul aria-label={label} className="grid gap-x-3 gap-y-2" style={{ gridTemplateColumns: `repeat(${Math.min(apps.length, 4)}, minmax(0, 1fr))` }}>
      {shown.map((a) => <li key={a.id} className="flex min-w-0 justify-center"><AppTile app={a} caption /></li>)}
      {more > 0 && (
        <li className="flex justify-center">
          <span className="bg-card text-muted-foreground flex size-10 items-center justify-center rounded-lg border text-xs font-medium shadow-sm">+{more}<span className="sr-only"> more apps</span></span>
        </li>
      )}
    </ul>
  )
}

function FavoriteButton({ project, onToggle }: { project: Project; onToggle: () => void }) {
  return (
    <Button variant="ghost" size="icon" className="size-8" onClick={onToggle}
      aria-pressed={project.favorite} aria-label={`Favorite ${project.name}`}>
      <Star className={cn("size-4", project.favorite ? "fill-ctp-yellow text-ctp-yellow" : "text-muted-foreground")} />
    </Button>
  )
}

// ProjectMenu keeps delete out of reach of the star, and visible on touch screens.
function ProjectMenu({ project, onDeleted }: { project: Project; onDeleted: () => unknown }) {
  const [confirming, setConfirming] = useState(false)
  return (
    <>
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button variant="ghost" size="icon" className="text-muted-foreground size-8" aria-label={`Actions for ${project.name}`}><Ellipsis /></Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          <DropdownMenuGroup>
            <DropdownMenuItem variant="destructive" onSelect={() => setConfirming(true)}><Trash2 /> Delete project…</DropdownMenuItem>
          </DropdownMenuGroup>
        </DropdownMenuContent>
      </DropdownMenu>
      <ConfirmDialog
        open={confirming} onOpenChange={setConfirming}
        title={`Delete ${project.name}?`}
        description="The project, its environments and its apps are removed. This can't be undone."
        confirmLabel="Delete project"
        onConfirm={() => api.delete(`/projects/${project.id}`).then(onDeleted)}
      />
    </>
  )
}

// EnvPicker chooses which environment a card shows, when the project has more than one.
// Without a choice it shows prod, and offers the others when there's no prod yet.
function EnvPicker({ envs, env, onChange }: { envs: ProjectEnvironment[]; env: ProjectEnvironment | undefined; onChange: (id: string) => void }) {
  const label = env?.name ?? (envs.length ? "No production" : "No environments")
  if (envs.length < 2 && (env || !envs.length)) return <span>{label}</span>
  return (
    <DropdownMenu>
      <DropdownMenuTrigger aria-label={`Environment: ${label}. Change environment`}
        className="hover:text-foreground pointer-events-auto relative z-10 flex items-center gap-1 rounded outline-none focus-visible:ring-2">
        {label} <ChevronDown className="size-3" />
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start">
        <DropdownMenuGroup>
          {envs.map((e) => (
            <DropdownMenuItem key={e.id} onSelect={() => onChange(e.id)}>
              <span className={cn("size-2 rounded-full", envDot(e))} /> {e.name}
              {e.id === env?.id && <Check className="ml-auto" />}
            </DropdownMenuItem>
          ))}
        </DropdownMenuGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

interface ItemProps {
  project: Project
  canDelete: boolean
  attention: boolean // The "Needs attention" filter is on, so cards open on the environment that's failing
  onFavorite: () => void
  onDeleted: () => unknown
}

const NO_PRODUCTION = "There's no production environment just yet"

// Cards show the production environment unless someone picks another (or the attention filter
// is on, which shows where it's failing). While prod is missing or has no apps, they say so.
function useEnvChoice(project: Project, attention: boolean) {
  const [envId, setEnvId] = useState<string>()
  const picked = project.environments.find((e) => e.id === envId)
  const prod = project.environments.find((e) => e.production)
  const failingOne = attention ? project.environments.find(failing) : undefined
  const env = picked ?? failingOne ?? prod
  const noProduction = !picked && !failingOne && !prod?.apps.length
  // A failure in an environment the card isn't showing would otherwise go unseen.
  const hidden = project.environments.find((e) => e.id !== env?.id && failing(e))
  const href = `/projects/${project.id}${env ? `?env=${encodeURIComponent(env.name)}` : ""}`
  return { env, noProduction, hidden, setEnvId, href }
}

function HiddenFailure({ env }: { env: ProjectEnvironment }) {
  return (
    <span className="text-destructive flex items-center gap-1 font-medium">
      <TriangleAlert className="size-3.5" aria-hidden="true" />Failing in {env.name}
    </span>
  )
}

const updated = (p: Project) => `Updated ${timeAgo(p.lastActivity)}`

// The project's name is the link, stretched over the whole card. Its buttons sit above it so
// they stay clickable.
function ProjectCard({ project, canDelete, attention, onFavorite, onDeleted }: ItemProps) {
  const { env, noProduction, hidden, setEnvId, href } = useEnvChoice(project, attention)
  return (
    <article className="group bg-card hover:border-foreground/20 has-[h3_a:focus-visible]:ring-ring/50 relative flex flex-col rounded-xl border transition-colors has-[h3_a:focus-visible]:ring-3">
      <header className="flex items-center gap-1 py-2 pr-2 pl-4">
        <h3 className="min-w-0 flex-1 truncate text-sm font-semibold">
          <Link to={href} className="outline-none after:absolute after:inset-0 after:rounded-xl">{project.name}</Link>
        </h3>
        <div className="relative z-10 flex">
          <FavoriteButton project={project} onToggle={onFavorite} />
          {canDelete && <ProjectMenu project={project} onDeleted={onDeleted} />}
        </div>
      </header>
      <div className="bg-muted/30 pointer-events-none mx-2 mb-2 flex flex-col rounded-lg border"
        style={{ backgroundImage: "radial-gradient(circle, var(--border) 1px, transparent 1px)", backgroundSize: "14px 14px" }}>
        <div className="flex h-44 items-center justify-center p-4">
          <AppTiles apps={noProduction ? [] : env?.apps ?? []} label={`Apps in ${env?.name ?? "this project"}`} empty={noProduction ? NO_PRODUCTION : undefined} />
        </div>
        <footer className="text-muted-foreground flex flex-wrap items-center gap-x-2 gap-y-1 px-3 pb-2.5 text-xs">
          <span aria-hidden className={cn("size-2 rounded-full", envDot(env))} />
          <EnvPicker envs={project.environments} env={env} onChange={setEnvId} />
          {env && <><span aria-hidden>·</span><span>{onlineText(env)}</span></>}
          {hidden && <HiddenFailure env={hidden} />}
          <span className="ml-auto" title={new Date(project.lastActivity).toLocaleString()}>{updated(project)}</span>
        </footer>
      </div>
    </article>
  )
}

const rowColumns = "grid grid-cols-[minmax(0,1.4fr)_minmax(0,1.2fr)_minmax(0,1fr)_7rem_5.5rem]"

function ProjectRow({ project, canDelete, attention, onFavorite, onDeleted }: ItemProps) {
  const { env, noProduction, hidden, setEnvId, href } = useEnvChoice(project, attention)
  const apps = noProduction ? [] : env?.apps ?? []
  return (
    <div role="row" className={cn(rowColumns, "group hover:bg-muted/40 has-[a:focus-visible]:ring-ring/50 relative items-center gap-4 px-4 py-2.5 text-sm has-[a:focus-visible]:ring-2 has-[a:focus-visible]:ring-inset")}>
      <span role="cell" className="truncate font-medium">
        <Link to={href} className="outline-none after:absolute after:inset-0">{project.name}</Link>
      </span>
      <span role="cell" className="text-muted-foreground flex min-w-0 flex-wrap items-center gap-x-2 text-xs">
        <span aria-hidden className={cn("size-2 shrink-0 rounded-full", envDot(env))} />
        <EnvPicker envs={project.environments} env={env} onChange={setEnvId} />
        {env && <span className="truncate">· {onlineText(env)}</span>}
        {hidden && <HiddenFailure env={hidden} />}
      </span>
      <span role="cell">
        {noProduction ? <span className="text-muted-foreground truncate text-xs">{NO_PRODUCTION}</span> : (
          <ul aria-label={`Apps in ${env?.name ?? "this project"}`} className="flex items-center gap-1.5">
            {apps.slice(0, 5).map((a) => <li key={a.id}><AppTile app={a} small /></li>)}
            {apps.length > 5 && <li className="text-muted-foreground text-xs">+{apps.length - 5}<span className="sr-only"> more apps</span></li>}
          </ul>
        )}
      </span>
      <span role="cell" className="text-muted-foreground text-xs" title={new Date(project.lastActivity).toLocaleString()}>{timeAgo(project.lastActivity)}</span>
      <span role="cell" className="relative z-10 flex justify-end">
        <FavoriteButton project={project} onToggle={onFavorite} />
        {canDelete && <ProjectMenu project={project} onDeleted={onDeleted} />}
      </span>
    </div>
  )
}

// ProjectTable is the list layout, with column headers for screen readers too.
function ProjectTable({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div role="table" aria-label={label} className="bg-card divide-y overflow-hidden rounded-xl border">
      <div role="row" className={cn(rowColumns, "text-muted-foreground gap-4 px-4 py-2 text-xs font-medium")}>
        <span role="columnheader">Name</span><span role="columnheader">Environment</span><span role="columnheader">Apps</span>
        <span role="columnheader">Last activity</span><span role="columnheader" className="sr-only">Actions</span>
      </div>
      {children}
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
        <DropdownMenuRadioGroup value={value} onValueChange={(v) => onChange(v as T)}>
          {(Object.keys(options) as T[]).map((k) => (
            <DropdownMenuRadioItem key={k} value={k}>{options[k]}</DropdownMenuRadioItem>
          ))}
        </DropdownMenuRadioGroup>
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
  const [query, setQuery] = useState("")
  const narrow = useNarrow()
  const layout: View = narrow ? "grid" : view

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

  // The order is worked out when what's shown, or something that decides it, changes, and not on
  // every refresh. A busy project doesn't jump to the front under the pointer as activity arrives.
  const needle = query.trim().toLowerCase()
  const structure = (projects.data ?? []).map((p) => `${p.id}${p.favorite ? "*" : ""}${needsAttention(p) ? "!" : ""}`).sort().join(",")
  const order = useMemo(() => {
    const matches = (p: Project) => !needle || p.name.toLowerCase().includes(needle)
      || p.environments.some((e) => e.apps.some((a) => a.name.toLowerCase().includes(needle)))
    const by: Record<Sort, (a: Project, b: Project) => number> = {
      activity: (a, b) => b.lastActivity.localeCompare(a.lastActivity),
      name: (a, b) => a.name.localeCompare(b.name, undefined, { sensitivity: "base" }),
      created: (a, b) => b.createdAt.localeCompare(a.createdAt),
    }
    // Favorites come first, then the chosen order.
    return (projects.data ?? [])
      .filter((p) => (show !== "favorites" || p.favorite) && (show !== "attention" || needsAttention(p)) && matches(p))
      .sort((a, b) => Number(b.favorite) - Number(a.favorite) || by[sort](a, b))
      .map((p) => p.id)
    // eslint-disable-next-line react-hooks/exhaustive-deps -- projects.data is read through structure, on purpose
  }, [structure, show, sort, needle])
  const byId = new Map((projects.data ?? []).map((p) => [p.id, p]))
  const list = order.map((id) => byId.get(id)).filter((p): p is Project => !!p)
  // With favorites mixed in, they get a heading of their own, so the order isn't a surprise.
  const favorites = list.filter((p) => p.favorite)
  const sections = favorites.length > 0 && favorites.length < list.length
    ? [{ title: "Favorites", hidden: false, items: favorites }, { title: "Other projects", hidden: false, items: list.filter((p) => !p.favorite) }]
    : [{ title: "Projects", hidden: true, items: list }]

  const newProject = can(me, "project:create") && (
    <NewProjectDialog me={me} trigger={<Button><Plus /> New project</Button>} onCreated={refresh} />
  )
  const total = projects.data?.length ?? 0
  const itemProps = (p: Project): ItemProps => ({
    project: p,
    canDelete: can(me, "project:delete", p.id),
    attention: show === "attention",
    onFavorite: () => favorite.mutate(p),
    onDeleted: refresh,
  })
  const reset = () => { setShow("all"); setQuery("") }
  const noMatch = needle ? `No projects match “${query.trim()}”.`
    : show === "favorites" ? "No favorites yet. Star a project to see it here."
    : show === "attention" ? "Nothing needs attention. Every app is healthy."
    : "No projects match."

  return (
    <Page title="Projects" action={
      <div className="flex items-center gap-2">
        {total > 0 && <SpotlightButton onClick={() => setSpotlight(true)} />}
        {newProject}
      </div>
    }>
      {projects.isPending && (
        <div aria-busy="true">
          <span className="sr-only" role="status">Loading projects…</span>
          {layout === "grid" ? (
            <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
              <Skeleton className="h-60" /><Skeleton className="h-60" /><Skeleton className="h-60" />
            </div>
          ) : (
            <div className="grid gap-2"><Skeleton className="h-12" /><Skeleton className="h-12" /><Skeleton className="h-12" /><Skeleton className="h-12" /></div>
          )}
        </div>
      )}
      {projects.isError && <ErrorNotice error={projects.error} onRetry={() => projects.refetch()} />}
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
            <span aria-live="polite" className="text-muted-foreground mr-2 flex items-center gap-2 border-r pr-3 text-sm">
              <LayoutGrid className="size-4" aria-hidden="true" /> {list.length === total ? total : `${list.length} of ${total}`} {total === 1 ? "project" : "projects"}
            </span>
            <div className="relative mr-1 w-full sm:w-56">
              <Search className="text-muted-foreground pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2" aria-hidden="true" />
              <Input type="search" className="h-8 pl-8" placeholder="Filter projects…" aria-label="Filter projects by project or app name"
                autoComplete="off" spellCheck={false} value={query} onChange={(e) => setQuery(e.target.value)} />
            </div>
            <Choice icon={<ArrowUpDown />} label="Sort by" value={sort} options={sortLabels} onChange={setSort} />
            <Choice icon={<ListFilter />} label="Show" value={show} options={showLabels} onChange={setShow} />
            {!narrow && (
              <div className="ml-auto flex rounded-lg border p-0.5" role="group" aria-label="Layout">
                <Button variant={view === "grid" ? "secondary" : "ghost"} size="icon" className="size-7" aria-label="Show as cards" aria-pressed={view === "grid"} onClick={() => setView("grid")}><LayoutGrid /></Button>
                <Button variant={view === "list" ? "secondary" : "ghost"} size="icon" className="size-7" aria-label="Show as a list" aria-pressed={view === "list"} onClick={() => setView("list")}><List /></Button>
              </div>
            )}
          </div>
          {list.length === 0 && (
            <Empty className="border px-6 py-12">
              <EmptyHeader>
                <EmptyDescription>{noMatch}</EmptyDescription>
              </EmptyHeader>
              {(show !== "all" || needle) && (
                <EmptyContent>
                  <Button variant="link" className="h-auto p-0" onClick={reset}>
                    {show !== "all" ? "Show all projects" : "Clear filter"}
                  </Button>
                </EmptyContent>
              )}
            </Empty>
          )}
          {sections.filter((sec) => sec.items.length > 0).map((sec) => (
            <section key={sec.title} className="grid gap-2">
              <h2 className={cn("text-muted-foreground text-xs font-medium", sec.hidden && "sr-only")}>{sec.title}</h2>
              {layout === "grid" ? (
                <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
                  {sec.items.map((p) => <ProjectCard key={p.id} {...itemProps(p)} />)}
                </div>
              ) : (
                <ProjectTable label={sec.title}>
                  {sec.items.map((p) => <ProjectRow key={p.id} {...itemProps(p)} />)}
                </ProjectTable>
              )}
            </section>
          ))}
        </>
      )}
      <Spotlight open={spotlight} onOpenChange={setSpotlight} placeholder="Find an app or project…" />
    </Page>
  )
}
