import { useQuery } from "@tanstack/react-query"
import { Ban, Boxes, HardDrive, Search, Tag, TriangleAlert } from "lucide-react"
import { cn } from "cn"
import { useState } from "react"
import { Link, useSearchParams } from "react-router-dom"

import { CopyButton } from "@/components/copy-button"
import { ErrorNotice, h2 } from "@/components/page"
import { count, Figure, Ranked, tally } from "@/components/ranked"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Combobox } from "@/components/ui/combobox"
import { Input } from "@/components/ui/input"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Skeleton } from "@/components/ui/skeleton"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { api, type ImageUse, type RegistryAnalytics } from "@/lib/api"
import { tech } from "@/lib/utils"

const ALL = "all"
const PAGE = 25

// formatBytes writes a size the way registries do, in decimal units.
function formatBytes(n: number) {
  if (n < 1000) return `${n} B`
  const units = ["kB", "MB", "GB", "TB"]
  let v = n, i = -1
  do { v /= 1000; i++ } while (v >= 1000 && i < units.length - 1)
  return `${v >= 100 ? Math.round(v) : v.toFixed(1)} ${units[i]}`
}

const BUILT = "built"
// registryKey groups a use under the listed registry that covers it. Images aduana built
// share one group, and each registry that isn't allowed gets its own.
const registryKey = (u: ImageUse) => (u.built ? BUILT : u.sourceId || `host:${u.registry}`)
const registryLabel = (u: ImageUse) => (u.built ? "Built by aduana" : u.sourceName || u.registry || "Unknown")
const imageName = (u: ImageUse) => (u.repository ? `${u.repository}${u.tag ? `:${u.tag}` : ""}` : u.image)
// A tag named latest, or no tag at all, can change under a running app.
const floating = (u: ImageUse) => !u.built && u.tag === "latest"
const canvasLink = (u: ImageUse) => `/projects/${u.projectId}?env=${u.environmentId}&app=${u.appId}`

const useStates: Record<ImageUse["state"], { label: string; dot: string }> = {
  running: { label: "Running", dot: "bg-success" },
  stopped: { label: "Stopped", dot: "bg-muted-foreground/50" },
  not_deployed: { label: "Not deployed", dot: "border border-muted-foreground/60" },
}

const shows: Record<string, { label: string; keep: (u: ImageUse) => boolean }> = {
  blocked: { label: "Not allowed", keep: (u) => !u.allowed },
  latest: { label: "On the latest tag", keep: floating },
  unmeasured: { label: "Size unknown", keep: (u) => u.sizeBytes === null },
}

// distinct keeps one use per image, so a size shared by many apps counts once.
function distinct(uses: ImageUse[]) {
  const seen = new Map<string, ImageUse>()
  for (const u of uses) {
    const had = seen.get(u.image)
    if (!had || (had.sizeBytes === null && u.sizeBytes !== null)) seen.set(u.image, u)
  }
  return [...seen.values()]
}

// The four cells of an image row, shared by the table and the stacked layout narrow screens get.
type ImageRow = ImageUse & { uses: ImageUse[] }

function ImageCell({ row }: { row: ImageRow }) {
  return (
    <>
      <span className="flex items-start gap-1">
        <span className="font-mono text-sm break-all" title={row.image}>{imageName(row)}</span>
        <CopyButton text={row.image} label="image reference" className="shrink-0" />
      </span>
      <div className="text-muted-foreground flex flex-wrap items-center gap-1.5 text-xs">
        {row.digest && (
          <span className="flex items-center gap-0.5">
            <span className="font-mono" title={row.digest}>{row.digest.replace("sha256:", "").slice(0, 12)}</span>
            <CopyButton text={row.digest} label="digest" />
          </span>
        )}
        {floating(row) && (
          <Badge variant="outline" className="border-warning/60">
            <TriangleAlert className="text-warning" aria-hidden="true" />Floating tag
          </Badge>
        )}
      </div>
    </>
  )
}

function RegistryCell({ row }: { row: ImageRow }) {
  return (
    <>
      {registryLabel(row)}
      <div className="text-muted-foreground flex flex-wrap items-center gap-1.5 text-xs">
        {!row.built && <span className="font-mono">{row.registry}</span>}
        {!row.allowed && <Badge variant="destructive">Not allowed</Badge>}
      </div>
    </>
  )
}

function SizeCell({ row }: { row: ImageRow }) {
  return (
    <>
      {row.sizeBytes !== null
        ? <span className="tabular-nums">{formatBytes(row.sizeBytes)}</span>
        : <span className="text-muted-foreground text-sm">{row.sizeError ? "Couldn't be read" : "Not measured yet"}</span>}
      {row.sizeBytes !== null && <div className="text-muted-foreground text-xs">{count(row.layers, "layer")}{row.platform && ` · ${row.platform}`}</div>}
      {row.sizeBytes === null && row.sizeError && <div className="text-muted-foreground line-clamp-2 text-xs break-words" title={row.sizeError}>{row.sizeError}</div>}
    </>
  )
}

function UsedByCell({ row }: { row: ImageRow }) {
  return (
    <>
      <ul className="grid gap-1">
        {row.uses.slice(0, 3).map((u) => (
          <li key={`${u.appId}${u.state}`} className="flex items-baseline gap-2">
            <span aria-hidden className={cn("size-2 shrink-0 rounded-full", useStates[u.state].dot)} />
            <span className="min-w-0">
              <Link to={canvasLink(u)} className="font-medium underline-offset-4 hover:underline">{u.appName}</Link>
              <span className="text-muted-foreground text-xs"> {u.projectName} · {u.environmentName} · {useStates[u.state].label.toLowerCase()}</span>
            </span>
          </li>
        ))}
      </ul>
      {row.uses.length > 3 && <p className="text-muted-foreground mt-1 text-xs">and {row.uses.length - 3} more</p>}
    </>
  )
}

// The URL keys of the filters. The Analytics page's other tabs have a project filter of
// their own, so these carry a prefix, except registry, which only this tab uses.
const keys: Record<string, string> = { registry: "registry", project: "imageProject", state: "imageState", show: "imageShow" }

// ImageAnalytics shows which images apps run, from where, and what they weigh. Every figure
// follows the filters, which live in the URL so a view can be shared.
export function ImageAnalytics() {
  const [params, setParams] = useSearchParams()
  const get = (k: string) => params.get(keys[k]) ?? ALL
  const set = (k: string, v: string) => setParams((p) => {
    if (v === ALL || v === "") p.delete(keys[k])
    else p.set(keys[k], v)
    return p
  }, { replace: true })
  const toggle = (k: string, v: string) => set(k, get(k) === v ? ALL : v)
  const [search, setSearch] = useState("")
  const [limit, setLimit] = useState(PAGE)
  const analytics = useQuery({
    queryKey: ["registry-analytics"],
    queryFn: () => api.get<RegistryAnalytics>("/registry-sources/analytics"),
    refetchInterval: 60_000,
  })
  if (analytics.isPending) {
    return (
      <div className="grid gap-6" aria-busy="true">
        <span className="sr-only" role="status">Loading images…</span>
        <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4"><Skeleton className="h-24" /><Skeleton className="h-24" /><Skeleton className="h-24" /><Skeleton className="h-24" /></div>
        <Skeleton className="h-64" />
      </div>
    )
  }
  if (analytics.isError) return <ErrorNotice error={analytics.error} onRetry={() => analytics.refetch()} />
  const { registries, images } = analytics.data
  const registry = get("registry"), project = get("project"), state = get("state"), show = get("show")
  const needle = search.trim().toLowerCase()
  const matches = (u: ImageUse, skip?: string) =>
    (skip === "registry" || registry === ALL || registryKey(u) === registry)
    && (skip === "project" || project === ALL || u.projectId === project)
    && (state === ALL || u.state === state)
    && (show === ALL || (shows[show]?.keep(u) ?? true))
    && (!needle || `${u.image} ${u.registry} ${u.digest} ${registryLabel(u)} ${u.appName} ${u.projectName} ${u.environmentName} ${u.clusterName}`.toLowerCase().includes(needle))
  const shown = images.filter((u) => matches(u))
  const filtered = registry !== ALL || project !== ALL || state !== ALL || show !== ALL || !!needle
  const size = (u: ImageUse) => u.sizeBytes ?? 0

  // Each list keeps its own filter out, so the other choices stay visible beside the picked one.
  const forRegistry = images.filter((u) => matches(u, "registry"))
  const byRegistry = tally(forRegistry, registryKey, registryLabel)
  const sizeByRegistry = tally(distinct(forRegistry), registryKey, registryLabel, size).filter((r) => r.value > 0)
  if (!filtered) for (const r of registries) if (!byRegistry.some((row) => row.key === r.id)) byRegistry.push({ key: r.id, label: r.name, value: 0 })
  // A project's weight is the distinct images its own apps use.
  const forProject = images.filter((u) => matches(u, "project"))
  const sizeByProject = [...new Set(forProject.map((u) => u.projectId))].map((id) => {
    const own = forProject.filter((u) => u.projectId === id)
    return { key: id, label: own[0].projectName, value: distinct(own).reduce((n, u) => n + size(u), 0) }
  }).filter((r) => r.value > 0)
  const projects = tally(images, (u) => u.projectId, (u) => u.projectName).sort((a, b) => a.label.localeCompare(b.label))
  const registryOptions = tally(images, registryKey, registryLabel).sort((a, b) => a.label.localeCompare(b.label))
  for (const r of registries) if (!registryOptions.some((o) => o.key === r.id)) registryOptions.push({ key: r.id, label: r.name, value: 0 })

  const unique = distinct(shown)
  const measured = unique.filter((u) => u.sizeBytes !== null)
  const total = measured.reduce((n, u) => n + size(u), 0)
  const largest = measured.reduce<ImageUse | null>((top, u) => (!top || size(u) > size(top) ? u : top), null)
  const blocked = shown.filter((u) => !u.allowed)
  const onLatest = shown.filter(floating)
  const pinned = unique.filter((u) => u.image.includes("@sha256:")).length
  const rows = unique
    .map((u) => ({ ...u, uses: shown.filter((x) => x.image === u.image) }))
    .sort((a, b) => (b.sizeBytes ?? -1) - (a.sizeBytes ?? -1) || a.image.localeCompare(b.image))
  const option = (v: string, text: string) => <SelectItem key={v} value={v}>{text}</SelectItem>
  return (
    <div className="grid gap-6">
      <div className="flex flex-wrap items-center gap-2">
        <div className="relative min-w-48 flex-1">
          <Search className="text-muted-foreground absolute top-2.5 left-2.5 size-4" aria-hidden="true" />
          <Input aria-label="Search images" {...tech} className="pl-8" placeholder="Search images, registries, apps, projects" value={search} onChange={(e) => { setSearch(e.target.value); setLimit(PAGE) }} />
        </div>
        <Combobox value={registry} onValueChange={(v) => set("registry", v)} aria-label="Registry" className="w-48" searchPlaceholder="Search registries" emptyText="No registry matches."
          options={[{ value: ALL, label: "All registries" }, ...registryOptions.map((r) => ({ value: r.key, label: r.label }))]} />
        <Combobox value={project} onValueChange={(v) => set("project", v)} aria-label="Project" className="w-44" searchPlaceholder="Search projects" emptyText="No project matches."
          options={[{ value: ALL, label: "All projects" }, ...projects.map((p) => ({ value: p.key, label: p.label }))]} />
        <Select value={state} onValueChange={(v) => set("state", v)}>
          <SelectTrigger aria-label="State" className="w-36"><SelectValue /></SelectTrigger>
          <SelectContent>{option(ALL, "Any state")}{Object.entries(useStates).map(([k, v]) => option(k, v.label))}</SelectContent>
        </Select>
        <Select value={show} onValueChange={(v) => set("show", v)}>
          <SelectTrigger aria-label="Show" className="w-44"><SelectValue /></SelectTrigger>
          <SelectContent>{option(ALL, "Every image")}{Object.entries(shows).map(([k, v]) => option(k, v.label))}</SelectContent>
        </Select>
        {filtered && (
          <Button variant="ghost" size="sm" onClick={() => { setSearch(""); setParams((p) => { for (const k of Object.values(keys)) p.delete(k); return p }, { replace: true }) }}>
            Clear filters
          </Button>
        )}
      </div>

      <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
        <Figure title="Images" icon={Boxes} value={unique.length}
          detail={unique.length ? `Used by ${count(new Set(shown.map((u) => u.appId)).size, "app")}, from ${count(new Set(shown.map(registryKey)).size, "registry", "registries")}` : "Nothing matches"} />
        <Figure title="Total size" icon={HardDrive} value={measured.length ? formatBytes(total) : "—"}
          detail={largest ? `Largest: ${formatBytes(size(largest))}. ${unique.length - measured.length ? `${unique.length - measured.length} not measured` : `About ${formatBytes(Math.round(total / measured.length))} each`}` : "No size is known yet"} />
        <Figure title="Not allowed" icon={Ban} value={blocked.length}
          detail={blocked.length ? `${count(blocked.length, "use")} of a registry that isn't listed. They can't be deployed` : "Every image is from an allowed registry"} />
        <Figure title="On the latest tag" icon={Tag} value={onLatest.length}
          detail={onLatest.length ? "Can change without a deploy" : pinned ? `None. ${count(pinned, "image")} pinned by digest` : "No image uses latest"} />
      </div>

      <div className="grid gap-4 lg:grid-cols-3">
        <Ranked title="By registry" description="Apps using images from each one" unit="app" rows={byRegistry}
          picked={registry} onPick={(k) => toggle("registry", k)} empty="No registries yet." />
        <Ranked title="Size by registry" description="What its images weigh, each counted once" unit="byte" format={formatBytes} rows={sizeByRegistry}
          picked={registry} onPick={(k) => toggle("registry", k)} empty="No size is known yet." />
        <Ranked title="Size by project" description="The images each project's apps use" unit="byte" format={formatBytes} rows={sizeByProject}
          picked={project} onPick={(k) => toggle("project", k)} empty="No size is known yet." />
      </div>

      <Card>
        <CardHeader>
          <CardTitle {...h2}>Images</CardTitle>
          <CardDescription>
            {count(rows.length, "image")}{filtered ? " matching the filters" : ""}, largest first. Sizes are compressed, as a node downloads them, and are read from the registry in the background.
          </CardDescription>
        </CardHeader>
        <CardContent>
          <p className="sr-only" role="status">{filtered ? `${count(rows.length, "image")} match the filters` : `${count(rows.length, "image")}`}</p>
          {rows.length === 0 && <p className="text-muted-foreground text-sm">{images.length ? "No image matches these filters." : "No app runs an image yet."}</p>}
          {rows.length > 0 && (
            <>
              <div className="hidden md:block">
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>Image</TableHead>
                      <TableHead>Registry</TableHead>
                      <TableHead className="text-right">Size</TableHead>
                      <TableHead>Used by</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {rows.slice(0, limit).map((row) => (
                      <TableRow key={row.image}>
                        <TableCell className="max-w-72 whitespace-normal"><ImageCell row={row} /></TableCell>
                        <TableCell className="whitespace-normal"><RegistryCell row={row} /></TableCell>
                        <TableCell className="text-right whitespace-nowrap"><SizeCell row={row} /></TableCell>
                        <TableCell className="whitespace-normal"><UsedByCell row={row} /></TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              </div>
              {/* Below md the four columns don't fit, so each image is a block of its own. */}
              <ul className="grid gap-3 md:hidden">
                {rows.slice(0, limit).map((row) => (
                  <li key={row.image} className="grid gap-3 rounded-lg border p-3">
                    <div><ImageCell row={row} /></div>
                    <dl className="grid gap-2 text-sm">
                      <div><dt className="text-muted-foreground text-xs">Registry</dt><dd><RegistryCell row={row} /></dd></div>
                      <div><dt className="text-muted-foreground text-xs">Size</dt><dd><SizeCell row={row} /></dd></div>
                      <div><dt className="text-muted-foreground text-xs">Used by</dt><dd><UsedByCell row={row} /></dd></div>
                    </dl>
                  </li>
                ))}
              </ul>
            </>
          )}
          {rows.length > limit && (
            <Button variant="outline" size="sm" className="mt-4" onClick={() => setLimit(limit + PAGE)}>Show {Math.min(PAGE, rows.length - limit)} more</Button>
          )}
        </CardContent>
      </Card>
    </div>
  )
}
