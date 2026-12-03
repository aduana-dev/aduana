import { useQuery } from "@tanstack/react-query"

import { api, ApiError, setCsrfToken, type Me } from "@/lib/api"

export function useMe() {
  return useQuery({
    queryKey: ["me"],
    queryFn: async () => {
      try {
        const me = await api.get<Me>("/auth/me")
        setCsrfToken(me.csrfToken)
        return me
      } catch (e) {
        if (e instanceof ApiError && e.status === 401) return null
        throw e
      }
    },
    staleTime: 30_000,
  })
}

// Project permissions come from teams; every other permission comes from the role.
const projectPermissions = new Set([
  "project:delete", "project:teams", "environment:manage", "environment:security", "environment:webhooks", "app:read", "app:write",
  "app:delete", "app:deploy", "app:approve", "app:observability", "app:alerts-write", "app:manifests", "secret:write", "domain:custom",
])
// These hold for the whole project; the others may differ from one environment to the next.
const projectWide = new Set(["project:delete", "project:teams"])

// The UI hides what a user can't do. The backend is what actually enforces it.
// For a project permission, a missing project asks whether the user holds it anywhere,
// and a missing environment whether they hold it in any environment of the project.
// includedIn names the permission that carries another along, as the backend's does.
const includedIn: Record<string, string> = { "app:alerts-write": "app:write" }

export function can(me: Me | null | undefined, permission: string, projectId?: string, environment?: string): boolean {
  if (includedIn[permission] && can(me, includedIn[permission], projectId, environment)) return true
  const a = me?.access
  if (!a) return false
  if (!projectPermissions.has(permission)) return a.permissions.includes(permission)
  if (a.allProjects) return true
  const envScoped = !projectWide.has(permission)
  const held = (p: (typeof a.projects)[number]) => p.owner || p.permissions.some((g) => g.name === permission) ||
    (envScoped && Object.values(p.environments ?? {}).some((list) => list.includes(permission)))
  if (!projectId) return a.projects.some(held)
  const project = a.projects.find((p) => p.id === projectId)
  if (!project) return false
  if (project.owner) return true
  if (!environment || !envScoped) return held(project)
  // An environment's access settings replace what the teams give there. A PR environment
  // follows its base environment's.
  const set = project.environments?.[prBase(environment) ?? environment]
  if (set) return set.includes(permission)
  const grant = project.permissions.find((g) => g.name === permission)
  if (!grant) return false
  if (grant.environments.length === 0 || grant.environments.includes(environment)) return true
  const base = prBase(environment)
  return base !== null && grant.environments.includes(base)
}

// prBase is the environment a PR environment copies, read from its name as the backend
// does: staging's PR environment for #12 is staging-pr-12. Permissions on the base cover it.
export function prBase(environment: string): string | null {
  const m = /^(.+?)-pr-\d/.exec(environment)
  return m ? m[1] : null
}

// managesTeam reports whether the user may change a team's members and permissions.
export function managesTeam(me: Me | null | undefined, teamId: string) {
  return can(me, "team:manage") || (me?.access.maintains.includes(teamId) ?? false)
}
