import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Blocks, Building2, PackageSearch, BookOpen, Boxes, ChartLine, ChevronRight, LayoutTemplate, ChevronsUpDown, FolderKanban, GitBranch, Globe, ExternalLink, EyeOff, KeyRound, LogOut, MessageSquarePlus, Moon, UserRound, ScrollText, Network, Server, Sun, Telescope, UserCog, Users } from "lucide-react"
import { Spinner } from "@/components/ui/spinner"
import { useState } from "react"
import { Link, NavLink, Outlet, useLocation } from "react-router-dom"

import { Brand } from "@/components/brand"
import { ClaudeLogo } from "@/components/claude-logo"
import { ConnectClaudeDialog } from "@/components/connect-claude"
import { useTheme } from "@/components/theme"
import { Avatar, AvatarFallback } from "@/components/ui/avatar"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuSeparator, DropdownMenuTrigger, DropdownMenuGroup } from "@/components/ui/dropdown-menu"
import {
  Sidebar, SidebarContent, SidebarFooter, SidebarGroup, SidebarGroupContent, SidebarGroupLabel, SidebarHeader,
  SidebarInset, SidebarMenu, SidebarMenuAction, SidebarMenuBadge, SidebarMenuButton, SidebarMenuItem, SidebarMenuSub,
  SidebarMenuSubButton, SidebarMenuSubItem, SidebarProvider, SidebarRail, SidebarTrigger, useSidebar,
} from "@/components/ui/sidebar"
import { api, type Me } from "@/lib/api"
import { allowedAnalyticsPages } from "@/lib/analytics-pages"
import { can } from "@/lib/auth"

function NavItem({ to, icon: Icon, label, count = 0 }: { to: string; icon: typeof Users; label: string; count?: number }) {
  const { pathname } = useLocation()
  return (
    <SidebarMenuItem>
      <SidebarMenuButton asChild className="h-9 gap-3 px-2.5" tooltip={count ? `${label} (${count} to approve)` : label} isActive={pathname === to || pathname.startsWith(`${to}/`)}>
        <NavLink to={to} className="relative">
          <Icon />
          {/* The badge hides with the labels, so a collapsed sidebar gets a dot instead. */}
          {count > 0 && <span aria-hidden className="bg-primary in-data-[active=true]:bg-primary-foreground absolute top-1 left-5 hidden size-2 rounded-full group-data-[collapsible=icon]:block" />}
          <span>{label}</span>
          {count > 0 && <span className="sr-only">, {count} to approve</span>}
        </NavLink>
      </SidebarMenuButton>
      {count > 0 && <SidebarMenuBadge aria-hidden className="bg-primary text-primary-foreground! peer-data-active/menu-button:bg-primary-foreground peer-data-active/menu-button:text-primary! top-2! rounded-full">{count}</SidebarMenuBadge>}
    </SidebarMenuItem>
  )
}

type SubItem = { to: string; label: string; show: boolean }

// NavParent is a menu item with pages under it. It opens by itself while you're on one
// of them, and its chevron opens or closes it. Its own link, and its icon when the
// sidebar is down to icons, go to to, its first page.
function NavParent({ to, icon: Icon, label, items }: { to: string; icon: typeof Users; label: string; items: SubItem[] }) {
  const { pathname } = useLocation()
  const { state, isMobile } = useSidebar()
  const inside = items.some((i) => i.show && pathname === i.to)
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

// NavGroup is a section of the menu. A collapsible one is a single row, like Analytics,
// with its pages listed under it. It remembers whether you opened or closed it; until you
// do, it's open only while you're on one of its pages. When the sidebar is down to icons,
// it shows each page's icon instead.
function NavGroup({ label, icon: Icon, collapsible = false, paths, subItems, children }: { label?: string; icon?: typeof Users; collapsible?: boolean; paths: string[]; subItems: { to: string; label: string; count?: number }[]; children: React.ReactNode }) {
  const { pathname } = useLocation()
  const { state, isMobile } = useSidebar()
  const inside = paths.some((to) => pathname === to || pathname.startsWith(`${to}/`))
  const key = `sidebar_group_${label}`
  const [toggled, setToggledState] = useState<boolean | null>(() => {
    try {
      const v = localStorage.getItem(key)
      return v === null ? null : v === "true"
    } catch {
      return null
    }
  })
  const setToggled = (v: boolean) => {
    setToggledState(v)
    try { localStorage.setItem(key, String(v)) } catch { /* private mode */ }
  }
  const iconsOnly = state === "collapsed" && !isMobile
  const open = !collapsible || iconsOnly || (toggled ?? inside)
  const menu = <SidebarGroupContent><SidebarMenu className="gap-1">{children}</SidebarMenu></SidebarGroupContent>
  if (!collapsible || !label || iconsOnly) {
    return (
      // Collapsible groups sit right under the main one, as if in the same list.
      <SidebarGroup className={collapsible ? "pt-1 pb-0" : label ? "py-3" : "pt-3 pb-0"}>
        {label && !collapsible && <SidebarGroupLabel className="px-2.5">{label}</SidebarGroupLabel>}
        {menu}
      </SidebarGroup>
    )
  }
  // Styled like NavParent (Analytics): a menu row with a chevron, its pages listed under it.
  return (
    <SidebarGroup className="pt-1 pb-0">
      <SidebarGroupContent>
        <SidebarMenu className="gap-1">
          <Collapsible asChild open={open} onOpenChange={setToggled}>
            <SidebarMenuItem>
              <CollapsibleTrigger asChild>
                <SidebarMenuButton className="h-9 gap-3 px-2.5" tooltip={label} isActive={inside && !open}>
                  {Icon && <Icon />}
                  <span>{label}</span>
                </SidebarMenuButton>
              </CollapsibleTrigger>
              <CollapsibleTrigger asChild>
                <SidebarMenuAction className="top-2! data-[state=open]:rotate-90" aria-label={open ? `Hide ${label} pages` : `Show ${label} pages`}>
                  <ChevronRight />
                </SidebarMenuAction>
              </CollapsibleTrigger>
              <CollapsibleContent>
                <SidebarMenuSub className="mt-1">
                  {subItems.map((i) => (
                    <SidebarMenuSubItem key={i.to}>
                      <SidebarMenuSubButton asChild isActive={pathname === i.to || pathname.startsWith(`${i.to}/`)}>
                        <NavLink to={i.to}>
                          <span>{i.label}</span>
                          {!!i.count && <span className="bg-primary text-primary-foreground in-data-[active=true]:bg-primary-foreground in-data-[active=true]:text-primary ml-auto rounded-full px-1.5 text-xs tabular-nums">{i.count}<span className="sr-only"> to approve</span></span>}
                        </NavLink>
                      </SidebarMenuSubButton>
                    </SidebarMenuSubItem>
                  ))}
                </SidebarMenuSub>
              </CollapsibleContent>
            </SidebarMenuItem>
          </Collapsible>
        </SidebarMenu>
      </SidebarGroupContent>
    </SidebarGroup>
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
  const analytics = allowedAnalyticsPages(me)
  // A group shows when the person can open at least one of its pages, so no
  // permission can grant a route without a menu entry.
  const groups: { label?: string; icon?: typeof Users; collapsible?: boolean; items: { to: string; icon: typeof Users; label: string; show: boolean; count?: number; children?: SubItem[] }[] }[] = [
    {
      items: [
        { to: "/projects", icon: FolderKanban, label: "Projects", show: true },
        { to: "/templates", icon: LayoutTemplate, label: "Templates", show: true },
        // Observability across projects shows only the environments where you hold it.
        { to: "/observability", icon: Telescope, label: "Observability", show: can(me, "app:observability") },
        // Analytics opens on the first of its pages you may see.
        { to: analytics[0]?.to ?? "/analytics", icon: ChartLine, label: "Analytics", show: analytics.length > 0, children: analytics.map((p) => ({ to: p.to, label: p.label, show: true })) },
      ],
    },
    {
      label: "Platform",
      icon: Blocks,
      collapsible: true,
      items: [
        { to: "/clusters", icon: Server, label: "Clusters", show: can(me, "cluster:read") },
        { to: "/domains", icon: Globe, label: "Domains", show: can(me, "domain:manage"), count: pendingEndpoints },
        { to: "/network", icon: Network, label: "Network destinations", show: can(me, "network:destinations") },
        { to: "/log-masking", icon: EyeOff, label: "Log masking", show: can(me, "logs:masking") },
        { to: "/git", icon: GitBranch, label: "Git sources", show: can(me, "git:connect") },
        { to: "/registries", icon: Boxes, label: "Image registries", show: can(me, "registry:manage") },
        { to: "/package-registries", icon: PackageSearch, label: "Package registries", show: can(me, "registry:manage") },
      ],
    },
    {
      label: "Organization",
      icon: Building2,
      collapsible: true,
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
        {/* Down to icons there's no room beside the mark, so the button goes under it. */}
        <SidebarHeader className="flex-row items-center justify-between p-4 group-data-[collapsible=icon]:flex-col group-data-[collapsible=icon]:px-2.5">
          <Brand />
          <SidebarTrigger />
        </SidebarHeader>
        <SidebarContent>
          <nav aria-label="Main" className="flex flex-col">
          {groups.map((group) => {
            const items = group.items.filter((item) => item.show)
            if (items.length === 0) return null
            return (
              <NavGroup key={group.label ?? "main"} label={group.label} icon={group.icon} collapsible={group.collapsible} paths={items.flatMap((i) => [i.to, ...(i.children ?? []).map((c) => c.to)])} subItems={items}>
                {items.map((item) => item.children
                  ? <NavParent key={item.to} to={item.to} icon={item.icon} label={item.label} items={item.children} />
                  : <NavItem key={item.to} to={item.to} icon={item.icon} label={item.label} count={item.count} />)}
              </NavGroup>
            )
          })}
          </nav>
        </SidebarContent>
        <SidebarFooter>
          <SidebarMenu>
            <SidebarMenuItem className="mb-1.5">
              <SidebarMenuButton className="h-9 gap-3 px-2.5" tooltip="Connect Claude Code" onClick={() => setConnectOpen(true)}>
                <ClaudeLogo className="text-[#D97757]" />
                <span>Connect Claude Code</span>
              </SidebarMenuButton>
              <ConnectClaudeDialog open={connectOpen} onOpenChange={setConnectOpen} />
            </SidebarMenuItem>
            <SidebarMenuItem>
              <SidebarMenuButton asChild className="h-9 gap-3 px-2.5" tooltip="Feedback on GitHub">
                <a href="https://github.com/aduana-dev/aduana/issues" target="_blank" rel="noreferrer">
                  <MessageSquarePlus />
                  <span>Feedback on GitHub</span>
                  <ExternalLink className="ml-auto size-3.5 opacity-60" aria-hidden />
                  <span className="sr-only">(opens in a new tab)</span>
                </a>
              </SidebarMenuButton>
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
            <SidebarMenuItem className="border-sidebar-border mt-1.5 border-t pt-2">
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
