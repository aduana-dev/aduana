import { ArrowLeft } from "lucide-react"
import type { ReactNode } from "react"

import { Button } from "@/components/ui/button"
import { cn } from "@/lib/utils"

// SettingsPane is one page of the project's Settings view: a heading, what it's for, and
// its own actions.
export function SettingsPane({ title, description, action, onBack, children }: {
  title: ReactNode; description?: ReactNode; action?: ReactNode; onBack?: () => void; children: ReactNode
}) {
  return (
    <section className="grid gap-5">
      <header className="flex flex-col gap-3 sm:flex-row sm:items-start sm:justify-between">
        <div className="grid min-w-0 flex-1 gap-1">
          <h2 className="flex items-center gap-2 text-base font-semibold tracking-tight">
            {onBack && <Button type="button" variant="ghost" size="icon" className="-ml-2 size-7" aria-label="Back" onClick={onBack}><ArrowLeft /></Button>}
            {title}
          </h2>
          {description && <p className="text-muted-foreground text-sm">{description}</p>}
        </div>
        {action && <div className="flex shrink-0 flex-wrap items-center gap-2">{action}</div>}
      </header>
      {children}
    </section>
  )
}

// SettingsBlock groups related settings inside a pane, under a small heading.
export function SettingsBlock({ title, description, tone, children, className }: {
  title: ReactNode; description?: ReactNode; tone?: "danger"; children?: ReactNode; className?: string
}) {
  return (
    <div className={cn("grid gap-3 rounded-lg border p-4", tone === "danger" && "border-destructive/40", className)}>
      <div className="grid gap-0.5">
        <h3 className={cn("flex items-center gap-2 text-sm font-medium", tone === "danger" && "text-destructive")}>{title}</h3>
        {description && <p className="text-muted-foreground text-xs">{description}</p>}
      </div>
      {children}
    </div>
  )
}
