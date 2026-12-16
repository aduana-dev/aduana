import { keepPreviousData, useQuery } from "@tanstack/react-query"
import { Lock } from "lucide-react"
import { useEffect, useState } from "react"

import { Alert, AlertDescription } from "@/components/ui/alert"
import { Combobox, type ComboboxGroup } from "@/components/ui/combobox"
import { Field, FieldDescription, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { api, type GitOwner, type GitRepoRef, type GitSource } from "@/lib/api"
import { emptyRepoPick, repoFromUrl, type RepoPick } from "@/lib/repo-pick"
import { tech } from "@/lib/utils"

const providerName: Record<string, string> = { bitbucket_dc: "Bitbucket", github: "GitHub" }

// recentRepos is how many repos GitHub's list shows before anything is typed. It can hold
// thousands, so the rest are found by searching rather than loaded up front.
const recentRepos = 5

// RepoPicker chooses a repo the way each server is browsed: on Bitbucket a project, then one
// of its repos; on GitHub one of the repos the App or token can read, by owner. A server
// connected without signing in can't list its repos, so the repo is typed instead.
//
// base is where the lists come from: an environment's git-sources for a new app, or a
// template's. cloneUrl is for templates, which keep a clone URL: a typed repo must be one,
// and initialUrl, the one kept, is found again in the lists.
export function RepoPicker({ base, value, onChange, cloneUrl = false, initialUrl, idPrefix = "app" }: {
  base: string; value: RepoPick; onChange: (v: RepoPick) => void; cloneUrl?: boolean; initialUrl?: string; idPrefix?: string
}) {
  const sources = useQuery({
    queryKey: ["git-sources", base],
    queryFn: () => api.get<{ sources: GitSource[] }>(base).then((r) => r.sources),
  })
  const source = sources.data?.find((s) => s.id === value.connectionId)
  // With a single server there's nothing to choose. A kept URL picks its server and repo.
  useEffect(() => {
    if (value.connectionId || !sources.data) return
    const kept = initialUrl ? repoFromUrl(initialUrl) : null
    const match = kept && sources.data.find((s) => s.server.toLowerCase() === kept.host.toLowerCase())
    if (match) {
      onChange(match.authMethod === "none"
        ? { ...emptyRepoPick, connectionId: match.id, repo: initialUrl!, url: initialUrl }
        : { ...emptyRepoPick, connectionId: match.id, owner: kept!.owner, repo: kept!.repo, url: initialUrl })
    } else if (sources.data.length === 1) {
      onChange({ ...emptyRepoPick, connectionId: sources.data[0].id })
    }
  }, [sources.data, value.connectionId, onChange, initialUrl])

  const listable = !!source && source.authMethod !== "none"
  const byProject = source?.provider === "bitbucket_dc"
  const owners = useQuery({
    queryKey: ["git-source-owners", source?.id],
    queryFn: () => api.get<{ owners: GitOwner[] }>(`${base}/${source!.id}/owners`).then((r) => r.owners),
    enabled: listable && byProject,
    staleTime: 60_000,
  })
  // A Bitbucket project's repos are listed whole and narrowed as you type. GitHub's are
  // searched on the server as you type, a pause after the last key.
  const [search, setSearch] = useState("")
  const [term, setTerm] = useState("")
  useEffect(() => {
    const t = setTimeout(() => setTerm(search.trim()), 300)
    return () => clearTimeout(t)
  }, [search])
  const searched = !byProject
  const repos = useQuery({
    queryKey: ["git-source-repos", source?.id, byProject ? value.owner : "", searched ? term : ""],
    queryFn: () => {
      const q = byProject
        ? new URLSearchParams({ owner: value.owner })
        : new URLSearchParams({ limit: String(recentRepos), ...(term ? { q: term } : {}) })
      return api.get<{ repos: GitRepoRef[] }>(`${base}/${source!.id}/repos?${q}`).then((r) => r.repos)
    },
    enabled: listable && (!byProject || !!value.owner),
    staleTime: 60_000,
    // Keep showing the last results while the next search loads.
    placeholderData: searched ? keepPreviousData : undefined,
  })
  const failed = owners.error ?? repos.error

  if (sources.isError) return <Alert variant="destructive"><AlertDescription>{sources.error.message}</AlertDescription></Alert>
  if (sources.data?.length === 0) {
    return <Alert><AlertDescription>No Git server is connected yet. Ask your Platform team to connect one.</AlertDescription></Alert>
  }

  const repoOption = (r: GitRepoRef) => ({
    value: r.path, text: r.path,
    label: (
      <span className="flex min-w-0 items-center gap-1.5">
        <span className="truncate">{byProject ? r.name : r.path}</span>
        {r.private && <Lock aria-label="Private" className="text-muted-foreground size-3.5" />}
      </span>
    ),
    display: <span className="truncate font-mono text-xs">{r.path}</span>,
  })
  // GitHub lists every owner's repos together, so they're grouped by owner.
  const groups: ComboboxGroup[] = []
  for (const r of repos.data ?? []) {
    const heading = byProject ? undefined : r.owner
    let g = groups.find((x) => x.heading === heading)
    if (!g) groups.push(g = { heading, options: [] })
    g.options.push(repoOption(r))
  }
  const pickRepo = (path: string) => {
    const r = repos.data?.find((x) => x.path === path)
    onChange({ ...value, repo: path, defaultBranch: r?.defaultBranch, url: r?.url })
  }
  // Bitbucket keys and GitHub logins are case-insensitive, and a kept URL may differ in case
  // from the lists, so the lists' own spelling is shown as chosen.
  const same = (a: string, b: string) => a.toLowerCase() === b.toLowerCase()
  const ownerValue = owners.data?.find((o) => same(o.key, value.owner))?.key ?? value.owner
  const repoValue = repos.data?.find((r) => same(r.path, value.repo))?.path ?? value.repo
  // A search may not list the repo already picked, so the trigger names it by itself.
  const pickedDisplay = <span className="truncate font-mono text-xs">{value.repo}</span>
  const typing = searched && search.trim() !== term

  return (
    <>
      <Field>
        <FieldLabel htmlFor={`${idPrefix}-git-source`}>Git server</FieldLabel>
        <Select value={value.connectionId} onValueChange={(connectionId) => onChange({ ...emptyRepoPick, connectionId })} disabled={sources.isPending}>
          <SelectTrigger id={`${idPrefix}-git-source`} className="w-full"><SelectValue placeholder={sources.isPending ? "Loading…" : "Choose a Git server"} /></SelectTrigger>
          <SelectContent>
            <SelectGroup>
              {sources.data?.map((s) => (
                <SelectItem key={s.id} value={s.id}>
                  {s.name}
                  <span className="text-muted-foreground text-xs">
                    {providerName[s.provider] ?? s.provider} · {s.server}{s.authMethod === "app" ? " · GitHub App" : s.authMethod === "none" ? " · public repos" : ""}
                  </span>
                </SelectItem>
              ))}
            </SelectGroup>
          </SelectContent>
        </Select>
      </Field>
      {source && (!listable || failed) ? (
        <Field>
          <FieldLabel htmlFor={`${idPrefix}-repo`}>{cloneUrl ? "Clone URL" : "Repository"}</FieldLabel>
          <Input id={`${idPrefix}-repo`} required {...tech}
            placeholder={cloneUrl ? `https://${source.server}/…` : byProject ? "PROJECT/repo or a clone URL" : "owner/repo or a clone URL"}
            value={value.repo} onChange={(e) => onChange({ ...value, repo: e.target.value, defaultBranch: undefined, url: e.target.value })} />
          <FieldDescription>
            {failed
              ? <span className="text-destructive">{failed.message} {cloneUrl ? "Paste the repo's clone URL instead." : "Type the repo instead."}</span>
              : "This server is connected without signing in, so only public repos can be built, and they can't be listed."}
          </FieldDescription>
        </Field>
      ) : source && (
        <div className={byProject ? "grid gap-3 sm:grid-cols-2" : "grid"}>
          {byProject && (
            <Field>
              <FieldLabel htmlFor={`${idPrefix}-git-project`}>Project</FieldLabel>
              <Combobox id={`${idPrefix}-git-project`} className="w-full" value={ownerValue} disabled={owners.isPending}
                placeholder={owners.isPending ? "Loading…" : "Choose a project"} searchPlaceholder="Search projects" emptyText="No project matches."
                onValueChange={(owner) => onChange({ ...value, owner, repo: "", defaultBranch: undefined })}
                options={(owners.data ?? []).map((o) => ({
                  value: o.key, text: `${o.key} ${o.name}`,
                  label: <span className="flex min-w-0 items-center gap-2"><span className="font-mono text-xs">{o.key}</span><span className="text-muted-foreground truncate">{o.name}</span></span>,
                  display: <span className="font-mono text-xs">{o.key}</span>,
                }))} />
            </Field>
          )}
          <Field>
            <FieldLabel htmlFor={`${idPrefix}-repo`}>Repository</FieldLabel>
            <Combobox id={`${idPrefix}-repo`} className="w-full" value={repoValue} groups={groups}
              disabled={(byProject && !value.owner) || (byProject ? repos.isFetching : repos.isPending)}
              placeholder={byProject && !value.owner ? "Choose a project first" : repos.isPending ? "Loading…" : "Choose a repository"}
              searchPlaceholder="Search repositories"
              emptyText={repos.data?.length === 0 && !term
                ? (source.authMethod === "app" ? "The App can't read any repo yet. Add repos to its installation." : "No repos here.")
                : "No repo matches."}
              {...(searched && {
                search, onSearchChange: setSearch, searching: typing || repos.isFetching, valueDisplay: pickedDisplay,
                footer: term ? `Up to ${recentRepos} matches, most recently pushed first.` : `The ${recentRepos} most recently pushed. Type to search the rest.`,
              })}
              onValueChange={pickRepo} />
          </Field>
        </div>
      )}
    </>
  )
}
