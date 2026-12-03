import { GitPullRequest, ShieldCheck, SlidersHorizontal, Users, Webhook, type LucideIcon } from "lucide-react"
import { useCallback, useEffect, useRef, type ReactNode } from "react"
import { useSearchParams } from "react-router-dom"

import { AccessSettings } from "@/components/access-settings"
import { EnvironmentGeneral, EnvironmentSecurityGate } from "@/components/environment-settings"
import { EnvironmentWebhooks } from "@/components/environment-webhooks"
import { PREnvironmentSettings } from "@/components/pr-environments"
import { SettingsPane } from "@/components/settings-pane"
import { Badge } from "@/components/ui/badge"
import type { Environment, Me } from "@/lib/api"
import { can } from "@/lib/auth"
import { cn } from "@/lib/utils"

type SectionId = "general" | "security" | "pull-requests" | "webhooks" | "access"
type Item = { id: SectionId; label: string; icon: LucideIcon }

// ProjectSettings is the project page's Settings view: the chosen environment's settings,
// including who has access. A side menu picks one page at a time, kept in the URL.
export function ProjectSettings({ me, projectId, env, approval, appCount, onDeleteEnvironment }: {
  me: Me; projectId: string; env?: Environment
  approval?: { requireApproval: boolean; allowSelfApproval: boolean }; appCount?: number
  onDeleteEnvironment: () => Promise<unknown>
}) {
  const [params, setParams] = useSearchParams()
  const setSection = useCallback((id: SectionId) => setParams((p) => { p.set("section", id); return p }, { replace: true }), [setParams])
  const envItems: Item[] = !env ? [] : [
    { id: "general", label: "General", icon: SlidersHorizontal },
    { id: "security", label: "Security gate", icon: ShieldCheck },
    ...(env.pullRequest ? [] : [{ id: "pull-requests", label: "PR environments", icon: GitPullRequest }] satisfies Item[]),
    // Access lists the project's teams too, but reads as what people may do in this environment.
    { id: "access", label: "Access", icon: Users },
    ...(!env.pullRequest && can(me, "environment:webhooks", projectId, env.name) ? [{ id: "webhooks", label: "Webhooks", icon: Webhook }] satisfies Item[] : []),
  ]
  // Before the project has an environment, Access is all there is: its teams.
  const items: Item[] = env ? envItems : [{ id: "access", label: "Access", icon: Users }]
  const asked = params.get("section")
  const section = items.find((i) => i.id === asked)?.id ?? items[0].id
  const base = env ? `/projects/${projectId}/environments/${env.id}` : ""
  // On narrow screens the menu scrolls sideways: keep the chosen page in view.
  const nav = useRef<HTMLDivElement>(null)
  useEffect(() => {
    nav.current?.querySelector("[aria-current=page]")?.scrollIntoView({ block: "nearest", inline: "nearest" })
  }, [section])

  let pane: ReactNode = null
  if (env && section === "general") {
    pane = <EnvironmentGeneral key={env.id} base={base} env={env} approval={approval} appCount={appCount} onDelete={onDeleteEnvironment}
      canManage={can(me, "environment:manage", projectId, env.name)} />
  } else if (env && section === "security") {
    pane = <EnvironmentSecurityGate key={env.id} base={base} canSecure={can(me, "environment:security", projectId, env.name)} />
  } else if (env && section === "pull-requests") {
    pane = env.production ? (
      <SettingsPane title="PR environments">
        <p className="text-muted-foreground rounded-lg border border-dashed px-4 py-6 text-center text-sm">
          PR environments aren&apos;t available here: a production cluster only runs the prod environment.
        </p>
      </SettingsPane>
    ) : <PREnvironmentSettings key={env.id} base={base} projectId={projectId} canManage={can(me, "environment:manage", projectId, env.name)} />
  } else if (env && section === "webhooks") {
    pane = <EnvironmentWebhooks key={env.id} base={base} envName={env.name} />
  } else {
    pane = <AccessSettings key={env?.id} me={me} projectId={projectId} env={env} />
  }

  return (
    <div className="flex min-h-0 flex-1 flex-col md:flex-row">
      <nav aria-label="Settings" className="shrink-0 border-b md:w-56 md:border-r md:border-b-0 lg:w-60">
        <div ref={nav} className="flex gap-1 overflow-x-auto p-2 md:flex-col md:gap-5 md:p-3">
          <NavGroup label={env ? (
            <>
              <span>Environment</span>
              <Badge variant={env.production ? "destructive" : "outline"} className="max-w-full truncate px-1.5 py-0 font-mono text-[11px]">{env.name}</Badge>
            </>
          ) : <span>Project</span>} items={items} section={section} onSelect={setSection} />
        </div>
      </nav>
      <div className="min-h-0 min-w-0 flex-1 overflow-auto">
        <div className="mx-auto w-full max-w-3xl p-4 md:p-8">{pane}</div>
      </div>
    </div>
  )
}

function NavGroup({ label, items, section, onSelect }: { label: ReactNode; items: Item[]; section: SectionId; onSelect: (id: SectionId) => void }) {
  return (
    <div role="group" className="flex shrink-0 gap-1 md:flex-col md:gap-0.5">
      <p className="text-muted-foreground hidden min-w-0 items-center gap-1.5 px-2 pb-1 text-xs font-medium md:flex">{label}</p>
      {items.map(({ id, label: text, icon: Icon }) => (
        <button key={id} type="button" aria-current={section === id ? "page" : undefined} onClick={() => onSelect(id)}
          className={cn(
            "flex items-center gap-2 rounded-md px-2 py-1.5 text-left text-sm whitespace-nowrap transition-colors",
            section === id ? "bg-muted text-foreground font-medium" : "text-muted-foreground hover:bg-muted/60 hover:text-foreground",
          )}>
          <Icon className="size-4 shrink-0" />{text}
        </button>
      ))}
    </div>
  )
}
