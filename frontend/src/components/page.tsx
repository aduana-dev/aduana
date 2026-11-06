import type { ReactNode } from "react"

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
          <SidebarTrigger className="mt-0.5 md:hidden" />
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

export function ErrorNotice({ error }: { error: unknown }) {
  return (
    <div role="alert" className="text-destructive rounded-lg border border-current/30 p-4 text-sm">
      {error instanceof Error ? error.message : "Something went wrong. Try again."}
    </div>
  )
}
