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
  "project:delete", "project:teams", "project:webhooks", "environment:manage", "environment:security", "app:read", "app:write", "app:delete", "app:deploy",
  "app:approve", "app:logs", "app:manifests", "app:network_policies", "secret:write", "domain:custom",
])

// The UI hides what a user can't do. The backend is what actually enforces it.
// For a project permission, a missing project asks whether the user holds it anywhere,
// and a missing environment whether they hold it in any environment of the project.
export function can(me: Me | null | undefined, permission: string, projectId?: string, environment?: string) {
  const a = me?.access
  if (!a) return false
  if (!projectPermissions.has(permission)) return a.permissions.includes(permission)
  if (a.allProjects) return true
  if (!projectId) return a.projects.some((p) => p.owner || p.permissions.some((g) => g.name === permission))
  const project = a.projects.find((p) => p.id === projectId)
  if (!project) return false
  if (project.owner) return true
  const grant = project.permissions.find((g) => g.name === permission)
  if (!grant) return false
  return !environment || grant.environments.length === 0 || grant.environments.includes(environment)
}

// managesTeam reports whether the user may change a team's members and permissions.
export function managesTeam(me: Me | null | undefined, teamId: string) {
  return can(me, "team:manage") || (me?.access.maintains.includes(teamId) ?? false)
}
