import type { ReactNode } from "react"

import { appKind, kindColor, kindIcon } from "@/lib/app-kind"
import { appTech } from "@/lib/tech"
import { cn } from "@/lib/utils"

// AppMark is an app's icon on a small flat tile, the same wherever the app shows up: the logo of
// what it runs, or a plain icon when that isn't known. An app that was never deployed gets a
// dashed outline, as on the canvas. children sit over its corner.
// Logos fill more of the tile than the plain icons, since their detail is finer. Screen readers
// hear the technology's name, and hovering shows it unless title says something else.
export function AppMark({ app, title, outline, className, children }: { app: { image?: string; fromRepo?: boolean; tech?: string }; title?: string; outline?: boolean; className?: string; children?: ReactNode }) {
  const tech = appTech(app)
  const kind = tech?.kind ?? appKind(app)
  const Icon = kindIcon[kind]
  return (
    <span {...(tech ? { role: "img", "aria-label": tech.name } : { "aria-hidden": true })} title={title ?? tech?.name} className={cn("relative flex size-6 shrink-0 items-center justify-center rounded-md border bg-(--face) [&>svg]:size-3.5",
      outline ? "border-muted-foreground/60 border-dashed" : "border-ctp-surface1", className)}>
      {tech ? <svg viewBox={tech.box ?? "0 0 24 24"} className="size-3/4!" fill={kindColor[kind]}><path d={tech.path} /></svg> : <Icon style={{ color: kindColor[kind] }} />}
      {children}
    </span>
  )
}
