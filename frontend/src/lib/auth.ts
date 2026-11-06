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

// The UI hides what a user can't do. The backend is what actually enforces it.
export function can(me: Me | null | undefined, permission: string, projectId?: string) {
  const grant = me?.permissions.find((g) => g.permission === permission)
  if (!grant) return false
  if (grant.allProjects || !projectId) return true
  return grant.projectIds.includes(projectId)
}
