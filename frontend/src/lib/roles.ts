import { useQuery } from "@tanstack/react-query"

import { api, type RoleDef } from "@/lib/api"

// useRoles lists every role, most powerful first.
export function useRoles(enabled = true) {
  return useQuery({
    queryKey: ["roles"], enabled,
    queryFn: () => api.get<{ roles: RoleDef[] }>("/roles").then((r) => r.roles),
  })
}
