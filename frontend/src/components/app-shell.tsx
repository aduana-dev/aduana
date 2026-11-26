import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Boxes, ChartLine, LayoutTemplate, ChevronsUpDown, FolderKanban, GitBranch, Globe, KeyRound, LogOut, Moon, ScrollText, Network, Server, Sun, UserCog, Users } from "lucide-react"
import { NavLink, Outlet, useLocation } from "react-router-dom"

import { Brand } from "@/components/brand"
import { useTheme } from "@/components/theme"
import { Avatar, AvatarFallback } from "@/components/ui/avatar"
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuSeparator, DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import {
  Sidebar, SidebarContent, SidebarFooter, SidebarGroup, SidebarGroupContent, SidebarGroupLabel, SidebarHeader,
  SidebarInset, SidebarMenu, SidebarMenuBadge, SidebarMenuButton, SidebarMenuItem, SidebarProvider, SidebarRail,
} from "@/components/ui/sidebar"
import { api, type Me } from "@/lib/api"
import { can } from "@/lib/auth"

function NavItem({ to, icon: Icon, label, count = 0 }: { to: string; icon: typeof Users; label: string; count?: number }) {
  const { pathname } = useLocation()
  return (
    <SidebarMenuItem>
      <SidebarMenuButton asChild tooltip={count ? `${label} (${count} to approve)` : label} isActive={pathname === to || pathname.startsWith(`${to}/`)}>
        <NavLink to={to} className="relative">
          <Icon />
          {/* The badge hides with the labels, so a collapsed sidebar gets a dot instead. */}
          {count > 0 && <span aria-hidden className="bg-primary absolute top-1 left-5 hidden size-2 rounded-full group-data-[collapsible=icon]:block" />}
          <span>{label}</span>
        </NavLink>
      </SidebarMenuButton>
      {count > 0 && <SidebarMenuBadge className="bg-primary text-primary-foreground! rounded-full">{count}</SidebarMenuBadge>}
    </SidebarMenuItem>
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
  const logout = useMutation({
    mutationFn: () => api.post("/auth/logout"),
    onSuccess: () => queryClient.clear(),
    onSettled: () => window.location.assign("/login"),
  })
  const admin = can(me, "user:manage") || can(me, "audit:read") || can(me, "cluster:read") || can(me, "network:destinations") || can(me, "git:connect") || can(me, "registry:manage") || can(me, "domain:manage")
  const pendingEndpoints = usePendingEndpoints(can(me, "domain:manage"))

  return (
    <SidebarProvider defaultOpen={sidebarOpen()}>
      <Sidebar collapsible="icon">
        <SidebarHeader className="p-4 group-data-[collapsible=icon]:px-2.5">
          <Brand />
        </SidebarHeader>
        <SidebarContent>
          <SidebarGroup>
            <SidebarGroupContent>
              <SidebarMenu>
                <NavItem to="/projects" icon={FolderKanban} label="Projects" />
                <NavItem to="/templates" icon={LayoutTemplate} label="Templates" />
                <NavItem to="/analytics" icon={ChartLine} label="Analytics" />
                <NavItem to="/teams" icon={Users} label="Teams" />
              </SidebarMenu>
            </SidebarGroupContent>
          </SidebarGroup>
          {admin && (
            <SidebarGroup>
              <SidebarGroupLabel>Administration</SidebarGroupLabel>
              <SidebarGroupContent>
                <SidebarMenu>
                  {can(me, "cluster:read") && <NavItem to="/clusters" icon={Server} label="Clusters" />}
                  {can(me, "domain:manage") && <NavItem to="/domains" icon={Globe} label="Domains" count={pendingEndpoints} />}
                  {can(me, "git:connect") && <NavItem to="/git" icon={GitBranch} label="Git Sources" />}
                  {can(me, "registry:manage") && <NavItem to="/registries" icon={Boxes} label="Image Registries" />}
                  {can(me, "network:destinations") && <NavItem to="/network" icon={Network} label="Network destinations" />}
                  {can(me, "user:manage") && <NavItem to="/users" icon={UserCog} label="Users" />}
                  {can(me, "role:manage") && <NavItem to="/roles" icon={KeyRound} label="Roles" />}
                  {can(me, "audit:read") && <NavItem to="/audit" icon={ScrollText} label="Audit log" />}
                </SidebarMenu>
              </SidebarGroupContent>
            </SidebarGroup>
          )}
        </SidebarContent>
        <SidebarFooter>
          <SidebarMenu>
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
                  <DropdownMenuLabel className="truncate">{me.user.email}</DropdownMenuLabel>
                  <DropdownMenuSeparator />
                  <DropdownMenuItem onSelect={(e) => { e.preventDefault(); toggle() }}>
                    {theme === "dark" ? <Sun /> : <Moon />}
                    {theme === "dark" ? "Light theme" : "Dark theme"}
                  </DropdownMenuItem>
                  <DropdownMenuItem onSelect={() => logout.mutate()}>
                    <LogOut /> Sign out
                  </DropdownMenuItem>
                </DropdownMenuContent>
              </DropdownMenu>
            </SidebarMenuItem>
          </SidebarMenu>
        </SidebarFooter>
        <SidebarRail />
      </Sidebar>
      <SidebarInset>
        <Outlet />
      </SidebarInset>
    </SidebarProvider>
  )
}
