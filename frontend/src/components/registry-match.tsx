import { useQuery } from "@tanstack/react-query"
import { KeyRound } from "lucide-react"
import { useEffect, useState } from "react"

import { api } from "@/lib/api"

// RegistryMatch says which registry source an image will pull with, so developers know
// a private image is covered without ever seeing its credentials.
export function RegistryMatch({ image }: { image: string }) {
  const [settled, setSettled] = useState(image.trim())
  useEffect(() => {
    const t = setTimeout(() => setSettled(image.trim()), 400)
    return () => clearTimeout(t)
  }, [image])
  const match = useQuery({
    queryKey: ["registry-match", settled],
    enabled: settled.length > 2,
    staleTime: 60_000,
    queryFn: () => api.get<{ source: { name: string; address: string } | null }>(`/registry-sources/match?image=${encodeURIComponent(settled)}`).then((r) => r.source),
  })
  if (!match.data) return null
  return (
    <p className="text-muted-foreground flex items-center gap-1.5 text-xs">
      <KeyRound className="size-3.5 shrink-0" />
      Pulls with the {match.data.name} registry credentials ({match.data.address}).
    </p>
  )
}
