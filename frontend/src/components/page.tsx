import type { ReactNode } from "react"

import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyTitle } from "@/components/ui/empty"
import { Button } from "@/components/ui/button"
import { SidebarTrigger } from "@/components/ui/sidebar"

// SidebarBar holds the button that opens the sidebar on a phone, where the sidebar is
// hidden. On wider screens the button is in the sidebar itself.
export function SidebarBar() {
  return (
    <div className="px-3 py-2 md:hidden">
      <SidebarTrigger />
    </div>
  )
}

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
    <>
      <SidebarBar />
      <div className="mx-auto flex w-full max-w-5xl flex-col gap-6 px-4 pb-4 md:p-8">
        <header className="flex flex-wrap items-start justify-between gap-3">
          <div>
            <h1 className="display text-4xl leading-none">{title}</h1>
            {description && <p className="text-muted-foreground mt-2 text-sm">{description}</p>}
          </div>
          {action}
        </header>
        {children}
      </div>
    </>
  )
}

export function EmptyState({ title, body, action }: { title: string; body: string; action?: ReactNode }) {
  return (
    <Empty className="border px-6 py-14">
      <EmptyHeader>
        <EmptyTitle role="heading" aria-level={2} className="text-2xl leading-tight">{title}</EmptyTitle>
        <EmptyDescription>{body}</EmptyDescription>
      </EmptyHeader>
      {action && <EmptyContent>{action}</EmptyContent>}
    </Empty>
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
