import type { ReactNode } from "react"
import { cn } from "cn"
import type { PermissionDef } from "@/lib/api"

// groupPermissions buckets permissions by their prefix ("cluster:read" -> "Cluster"), so a long
// list scans in sections.
export function groupPermissions(perms: PermissionDef[]) {
  const groups = new Map<string, PermissionDef[]>()
  for (const p of perms) {
    const key = p.name.split(":")[0]
    groups.set(key, [...(groups.get(key) ?? []), p])
  }
  return [...groups].map(([key, items]) => ({ title: key.charAt(0).toUpperCase() + key.slice(1), items }))
}

// PermissionSections lays the permissions out under a heading per area. children draws one permission.
export function PermissionSections({ permissions, columns = 1, className, children }: {
  permissions: PermissionDef[]; columns?: 1 | 2; className?: string; children: (p: PermissionDef) => ReactNode
}) {
  return (
    <div className={cn("grid gap-4", className)}>
      {groupPermissions(permissions).map((g) => (
        <section key={g.title} aria-label={g.title} className="grid gap-2">
          <h3 className="text-muted-foreground border-b pb-1 text-xs font-medium tracking-wide uppercase">{g.title}</h3>
          <div className={cn("grid gap-3", columns === 2 && "sm:grid-cols-2")}>
            {g.items.map((p) => <div key={p.name}>{children(p)}</div>)}
          </div>
        </section>
      ))}
    </div>
  )
}
