import { useQuery } from "@tanstack/react-query"
import { Ban, KeyRound } from "lucide-react"
import { useEffect, useState } from "react"

import { api } from "@/lib/api"

interface Match {
  source: { name: string; address: string; anonymous: boolean } | null
  allowed: boolean
  registry: string
}

// RegistryMatch says whether an image's registry is allowed and, when it signs in, which
// registry credentials the image will pull with. Developers never see the credentials.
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
    queryFn: () => api.get<Match>(`/registry-sources/match?image=${encodeURIComponent(settled)}`),
  })
  if (!match.data) return null
  if (!match.data.allowed) {
    return (
      <p role="alert" className="text-destructive flex items-start gap-1.5 text-xs">
        <Ban className="mt-px size-3.5 shrink-0" />
        {match.data.registry} isn't an allowed image registry, so this image can't be deployed. Ask whoever manages image registries to add it.
      </p>
    )
  }
  if (!match.data.source || match.data.source.anonymous) return null
  return (
    <p className="text-muted-foreground flex items-center gap-1.5 text-xs">
      <KeyRound className="size-3.5 shrink-0" />
      Pulls with the {match.data.source.name} registry credentials ({match.data.source.address}).
    </p>
  )
}
