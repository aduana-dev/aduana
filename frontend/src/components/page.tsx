import type { ReactNode } from "react"

import { Button } from "@/components/ui/button"
import { SidebarTrigger } from "@/components/ui/sidebar"

export function Page({
  title,
  description,
  action,
  children,
}: {
  title: string
  description?: string
  action?: ReactNode
  children: ReactNode
}) {
  return (
    <div className="mx-auto flex w-full max-w-5xl flex-col gap-6 p-4 md:p-8">
      <header className="flex flex-wrap items-start justify-between gap-3">
        <div className="flex items-start gap-2">
          <SidebarTrigger className="mt-0.5" />
          <div>
            <h1 className="text-xl font-semibold tracking-tight">{title}</h1>
            {description && <p className="text-muted-foreground mt-1 text-sm">{description}</p>}
          </div>
        </div>
        {action}
      </header>
      {children}
    </div>
  )
}

export function EmptyState({ title, body, action }: { title: string; body: string; action?: ReactNode }) {
  return (
    <div className="flex flex-col items-center gap-2 rounded-xl border border-dashed px-6 py-16 text-center">
      <h2 className="font-medium">{title}</h2>
      <p className="text-muted-foreground max-w-sm text-sm">{body}</p>
      {action && <div className="mt-3">{action}</div>}
    </div>
  )
}

export function ErrorNotice({ error, onRetry }: { error: unknown; onRetry?: () => void }) {
  return (
    <div role="alert" className="text-destructive flex flex-wrap items-center justify-between gap-2 rounded-lg border border-current/30 p-4 text-sm">
      <span>{error instanceof Error ? error.message : "Something went wrong. Try again."}</span>
      {onRetry && <Button variant="outline" size="sm" onClick={onRetry}>Retry</Button>}
    </div>
  )
}

// h2 makes a card title a level-2 heading, so the h3s inside cards nest under it.
export const h2 = { role: "heading", "aria-level": 2 } as const
