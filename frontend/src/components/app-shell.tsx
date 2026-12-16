import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { BookOpen, Bot, Boxes, ChartLine, ChevronRight, LayoutTemplate, ChevronsUpDown, FolderKanban, GitBranch, Globe, ExternalLink, KeyRound, LogOut, Moon, UserRound, ScrollText, Network, Server, Sun, UserCog, Users } from "lucide-react"
import { Spinner } from "@/components/ui/spinner"
import { useState } from "react"
import { Link, NavLink, Outlet, useLocation } from "react-router-dom"

import { Brand } from "@/components/brand"
import { ConnectClaudeDialog } from "@/components/connect-claude"
import { useTheme } from "@/components/theme"
import { Avatar, AvatarFallback } from "@/components/ui/avatar"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuSeparator, DropdownMenuTrigger, DropdownMenuGroup } from "@/components/ui/dropdown-menu"
import {
  Sidebar, SidebarContent, SidebarFooter, SidebarGroup, SidebarGroupContent, SidebarGroupLabel, SidebarHeader,
  SidebarInset, SidebarMenu, SidebarMenuAction, SidebarMenuBadge, SidebarMenuButton, SidebarMenuItem, SidebarMenuSub,
  SidebarMenuSubButton, SidebarMenuSubItem, SidebarProvider, SidebarRail, useSidebar,
} from "@/components/ui/sidebar"
import { api, type Me } from "@/lib/api"
import { can } from "@/lib/auth"

function NavItem({ to, icon: Icon, label, count = 0 }: { to: string; icon: typeof Users; label: string; count?: number }) {
  const { pathname } = useLocation()
  return (
    <SidebarMenuItem>
      <SidebarMenuButton asChild className="h-9 gap-3 px-2.5" tooltip={count ? `${label} (${count} to approve)` : label} isActive={pathname === to || pathname.startsWith(`${to}/`)}>
        <NavLink to={to} className="relative">
          <Icon />
          {/* The badge hides with the labels, so a collapsed sidebar gets a dot instead. */}
          {count > 0 && <span aria-hidden className="bg-primary absolute top-1 left-5 hidden size-2 rounded-full group-data-[collapsible=icon]:block" />}
          <span>{label}</span>
          {count > 0 && <span className="sr-only">, {count} to approve</span>}
        </NavLink>
      </SidebarMenuButton>
      {count > 0 && <SidebarMenuBadge aria-hidden className="bg-primary text-primary-foreground! top-2! rounded-full">{count}</SidebarMenuBadge>}
    </SidebarMenuItem>
  )
}

type SubItem = { to: string; label: string; show: boolean }

// NavParent is a menu item with pages under it. It opens by itself while you're on one
// of them, and its chevron opens or closes it. With the sidebar down to icons, its icon
// goes to its first page.
function NavParent({ to, icon: Icon, label, items }: { to: string; icon: typeof Users; label: string; items: SubItem[] }) {
  const { pathname } = useLocation()
  const { state, isMobile } = useSidebar()
  const inside = pathname === to || pathname.startsWith(`${to}/`)
  const [toggled, setToggled] = useState<boolean | null>(null)
  const open = toggled ?? inside
  const iconsOnly = state === "collapsed" && !isMobile
  return (
    <Collapsible asChild open={open} onOpenChange={setToggled}>
      <SidebarMenuItem>
        <SidebarMenuButton asChild className="h-9 gap-3 px-2.5" tooltip={label} isActive={inside && (!open || iconsOnly)}>
          <NavLink to={to} onClick={() => setToggled(true)}>
            <Icon />
            <span>{label}</span>
          </NavLink>
        </SidebarMenuButton>
        <CollapsibleTrigger asChild>
          <SidebarMenuAction className="top-2! data-[state=open]:rotate-90" aria-label={open ? `Hide ${label} pages` : `Show ${label} pages`}>
            <ChevronRight />
          </SidebarMenuAction>
        </CollapsibleTrigger>
        <CollapsibleContent>
          <SidebarMenuSub className="mt-1">
            {items.filter((i) => i.show).map((i) => (
              <SidebarMenuSubItem key={i.to}>
                <SidebarMenuSubButton asChild isActive={pathname === i.to}>
                  <NavLink to={i.to} end>{i.label}</NavLink>
                </SidebarMenuSubButton>
              </SidebarMenuSubItem>
            ))}
          </SidebarMenuSub>
        </CollapsibleContent>
      </SidebarMenuItem>
    </Collapsible>
  )
}

// How many endpoints wait for approval, for people who manage domains.
function usePendingEndpoints(enabled: boolean) {
  return useQuery({
    queryKey: ["domain-requests", "count"],
    enabled,
    queryFn: () => api.get<{ pending: number }>("/domains/requests").then((r) => r.pending),
    refetchInterval: 30_000,
  }).data ?? 0
}

// The sidebar remembers whether it was collapsed; SidebarProvider writes this cookie.
function sidebarOpen() {
  try {
    return !document.cookie.split("; ").includes("sidebar_state=false")
  } catch {
    return true
  }
}

function initials(name: string) {
  return name.split(/\s+/).map((p) => p[0]).slice(0, 2).join("").toUpperCase()
}

export function AppShell({ me }: { me: Me }) {
  const queryClient = useQueryClient()
  const { theme, toggle } = useTheme()
  const [connectOpen, setConnectOpen] = useState(false)
  const logout = useMutation({
    mutationFn: () => api.post("/auth/logout"),
    onSuccess: () => queryClient.clear(),
    onSettled: () => window.location.assign("/login"),
  })
  const pendingEndpoints = usePendingEndpoints(can(me, "domain:manage"))
  // A group shows when the person can open at least one of its pages, so no
  // permission can grant a route without a menu entry.
  const groups: { label?: string; items: { to: string; icon: typeof Users; label: string; show: boolean; count?: number; children?: SubItem[] }[] }[] = [
    {
      items: [
        { to: "/projects", icon: FolderKanban, label: "Projects", show: true },
        { to: "/templates", icon: LayoutTemplate, label: "Templates", show: true },
        {
          to: "/analytics", icon: ChartLine, label: "Analytics", show: true, children: [
            { to: "/analytics", label: "Overview", show: true },
            { to: "/analytics/security", label: "Security", show: true },
            { to: "/analytics/advisory", label: "Advisory", show: true },
            { to: "/analytics/activity", label: "Activity", show: true },
            { to: "/analytics/images", label: "Images", show: can(me, "registry:manage") },
            { to: "/analytics/domains", label: "Domains", show: can(me, "domain:manage") },
          ],
        },
      ],
    },
    {
      label: "Platform",
      items: [
        { to: "/clusters", icon: Server, label: "Clusters", show: can(me, "cluster:read") },
        { to: "/domains", icon: Globe, label: "Domains", show: can(me, "domain:manage"), count: pendingEndpoints },
        { to: "/network", icon: Network, label: "Network destinations", show: can(me, "network:destinations") },
      ],
    },
    {
      label: "Connections",
      items: [
        { to: "/git", icon: GitBranch, label: "Git sources", show: can(me, "git:connect") },
        { to: "/registries", icon: Boxes, label: "Image registries", show: can(me, "registry:manage") },
      ],
    },
    {
      label: "Organization",
      items: [
        { to: "/teams", icon: Users, label: "Teams", show: true },
        { to: "/users", icon: UserCog, label: "Users", show: can(me, "user:manage") },
        { to: "/roles", icon: KeyRound, label: "Roles", show: can(me, "role:manage") },
        { to: "/audit", icon: ScrollText, label: "Audit log", show: can(me, "audit:read") },
      ],
    },
  ]

  return (
    <SidebarProvider defaultOpen={sidebarOpen()}>
      <a href="#main" className="bg-background text-foreground focus-visible:ring-ring sr-only z-50 rounded-md px-3 py-2 text-sm focus:not-sr-only focus:fixed focus:top-2 focus:left-2 focus-visible:ring-2">
        Skip to content
      </a>
      <Sidebar collapsible="icon">
        <SidebarHeader className="p-4 group-data-[collapsible=icon]:px-2.5">
          <Brand />
        </SidebarHeader>
        <SidebarContent>
          <nav aria-label="Main" className="flex flex-col">
          {groups.map((group) => {
            const items = group.items.filter((item) => item.show)
            if (items.length === 0) return null
            return (
              <SidebarGroup key={group.label ?? "main"} className="py-3">
                {group.label && <SidebarGroupLabel className="px-2.5">{group.label}</SidebarGroupLabel>}
                <SidebarGroupContent>
                  <SidebarMenu className="gap-1">
                    {items.map((item) => item.children
                      ? <NavParent key={item.to} to={item.to} icon={item.icon} label={item.label} items={item.children} />
                      : <NavItem key={item.to} to={item.to} icon={item.icon} label={item.label} count={item.count} />)}
                  </SidebarMenu>
                </SidebarGroupContent>
              </SidebarGroup>
            )
          })}
          </nav>
        </SidebarContent>
        <SidebarFooter>
          <SidebarMenu>
            <SidebarMenuItem>
              <SidebarMenuButton className="h-9 gap-3 px-2.5" tooltip="Connect Claude Code" onClick={() => setConnectOpen(true)}>
                <Bot />
                <span>Connect Claude Code</span>
              </SidebarMenuButton>
              <ConnectClaudeDialog open={connectOpen} onOpenChange={setConnectOpen} />
            </SidebarMenuItem>
            <SidebarMenuItem>
              <SidebarMenuButton asChild className="h-9 gap-3 px-2.5" tooltip="Documentation">
                <a href="/docs/" target="_blank" rel="noreferrer">
                  <BookOpen />
                  <span>Documentation</span>
                  <ExternalLink className="ml-auto size-3.5 opacity-60" aria-hidden />
                  <span className="sr-only">(opens in a new tab)</span>
                </a>
              </SidebarMenuButton>
            </SidebarMenuItem>
            <SidebarMenuItem>
              <DropdownMenu>
                <DropdownMenuTrigger asChild>
                  <SidebarMenuButton size="lg">
                    <Avatar className="size-8 rounded-lg">
                      <AvatarFallback className="rounded-lg">{initials(me.user.displayName)}</AvatarFallback>
                    </Avatar>
                    <span className="grid flex-1 text-left text-sm leading-tight">
                      <span className="truncate font-medium">{me.user.displayName}</span>
                      <span className="text-muted-foreground truncate text-xs">{me.user.email}</span>
                    </span>
                    <ChevronsUpDown className="ml-auto size-4" />
                  </SidebarMenuButton>
                </DropdownMenuTrigger>
                <DropdownMenuContent side="top" align="start" className="w-56">
                  <DropdownMenuGroup>
                    <DropdownMenuLabel className="truncate">{me.user.displayName}</DropdownMenuLabel>
                  </DropdownMenuGroup>
                  <DropdownMenuSeparator />
                  <DropdownMenuGroup>
                    <DropdownMenuItem asChild>
                      <Link to="/profile"><UserRound /> Profile</Link>
                    </DropdownMenuItem>
                    <DropdownMenuItem onSelect={(e) => { e.preventDefault(); toggle() }}>
                      {theme === "dark" ? <Sun /> : <Moon />}
                      {theme === "dark" ? "Light theme" : "Dark theme"}
                    </DropdownMenuItem>
                  </DropdownMenuGroup>
                  <DropdownMenuSeparator />
                  <DropdownMenuGroup>
                    <DropdownMenuItem variant="destructive" disabled={logout.isPending} onSelect={() => logout.mutate()}>
                      {logout.isPending ? <Spinner /> : <LogOut />}
                      {logout.isPending ? "Signing out…" : "Sign out"}
                    </DropdownMenuItem>
                  </DropdownMenuGroup>
                </DropdownMenuContent>
              </DropdownMenu>
            </SidebarMenuItem>
          </SidebarMenu>
        </SidebarFooter>
        <SidebarRail />
      </Sidebar>
      <SidebarInset id="main" tabIndex={-1} className="outline-none">
        <Outlet />
      </SidebarInset>
    </SidebarProvider>
  )
}
