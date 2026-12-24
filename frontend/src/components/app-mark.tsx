import type { ReactNode } from "react"

import { kindColor, kindIcon, type AppKind } from "@/lib/app-kind"
import { cn } from "@/lib/utils"

// AppMark is an app's icon on a small flat tile, the same wherever the app shows up. An app that
// was never deployed gets a dashed outline, as on the canvas. children sit over its corner.
export function AppMark({ kind, outline, className, children }: { kind: AppKind; outline?: boolean; className?: string; children?: ReactNode }) {
  const Icon = kindIcon[kind]
  return (
    <span aria-hidden className={cn("relative flex size-6 shrink-0 items-center justify-center rounded-md border bg-(--face) [&>svg]:size-3.5",
      outline ? "border-muted-foreground/60 border-dashed" : "border-ctp-surface1", className)}>
      <Icon style={{ color: kindColor[kind] }} />
      {children}
    </span>
  )
}
