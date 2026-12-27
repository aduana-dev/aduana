import { useState } from "react"
import { TemplatesPage } from "@/pages/templates"
import { TemplatePage } from "@/pages/template"
import { TemplateEditorPage } from "@/pages/template-editor"
import { NetworkPage } from "@/pages/network"
import { LogMaskingPage } from "@/pages/log-masking"
import { Navigate, Route, Routes, useLocation } from "react-router-dom"

import { AppShell } from "@/components/app-shell"
import { ErrorNotice } from "@/components/page"
import { Skeleton } from "@/components/ui/skeleton"
import { can, useMe } from "@/lib/auth"
import {
  AnalyticsActivityPage, AnalyticsAdvisoryPage, AnalyticsDomainsPage, AnalyticsImagesPage, AnalyticsIndexPage, AnalyticsSecurityPage,
} from "@/pages/analytics"
import { ObservabilityPage } from "@/pages/observability"
import { AuditPage } from "@/pages/audit"
import { CanvasPage } from "@/pages/canvas"
import { ClusterPage, ClustersPage, NewClusterPage } from "@/pages/clusters"
import { DomainsPage } from "@/pages/domains"
import { FeedbackPage } from "@/pages/feedback"
import { GitPage } from "@/pages/git"
import { PackageRegistriesPage } from "@/pages/package-registries"
import { RegistriesPage } from "@/pages/registries"
import { LoginPage } from "@/pages/login"
import { OAuthAuthorizePage, rememberAuthorize, takeAuthorize } from "@/pages/oauth-authorize"
import { ProjectsPage } from "@/pages/projects"
import { ProfilePage } from "@/pages/profile"
import { TeamDetailPage, TeamsPage } from "@/pages/teams"
import { RolesPage } from "@/pages/roles"
import { UsersPage } from "@/pages/users"

// Home is where sign-in lands. It goes back to an MCP client's consent page when that's
// what sent the person to sign in.
function Home() {
  const [back] = useState(takeAuthorize)
  return <Navigate to={back ?? "/projects"} replace />
}

export default function App() {
  const me = useMe()
  const location = useLocation()
  if (me.isPending) return <div className="p-8"><Skeleton className="h-10 w-48" /></div>
  if (me.isError) return <div className="p-8"><ErrorNotice error={me.error} /></div>

  const user = me.data
  if (!user) {
    if (location.pathname === "/oauth/authorize") rememberAuthorize(location.pathname + location.search)
    return (
      <Routes>
        <Route path="/login" element={<LoginPage />} />
        <Route path="*" element={<Navigate to="/login" replace />} />
      </Routes>
    )
  }
  return (
    <Routes>
      <Route path="/login" element={<Navigate to="/" replace />} />
      <Route path="/oauth/authorize" element={<OAuthAuthorizePage me={user} />} />
      <Route element={<AppShell me={user} />}>
        <Route index element={<Home />} />
        <Route path="/projects" element={<ProjectsPage me={user} />} />
        <Route path="/projects/:projectId" element={<CanvasPage me={user} />} />
        <Route path="/profile" element={<ProfilePage />} />
        <Route path="/feedback" element={<FeedbackPage me={user} />} />
        {can(user, "app:observability") && <Route path="/observability" element={<ObservabilityPage />} />}
        <Route path="/analytics" element={<AnalyticsIndexPage />} />
        {can(user, "analytics:security") && <Route path="/analytics/security" element={<AnalyticsSecurityPage />} />}
        {can(user, "analytics:advisory") && <Route path="/analytics/advisory" element={<AnalyticsAdvisoryPage />} />}
        {can(user, "analytics:activity") && <Route path="/analytics/activity" element={<AnalyticsActivityPage />} />}
        {can(user, "analytics:images") && <Route path="/analytics/images" element={<AnalyticsImagesPage />} />}
        {can(user, "analytics:domains") && <Route path="/analytics/domains" element={<AnalyticsDomainsPage />} />}
        <Route path="/templates" element={<TemplatesPage me={user} />} />
        <Route path="/templates/:id" element={<TemplatePage me={user} />} />
        <Route path="/templates/:id/edit" element={<TemplateEditorPage />} />
        {can(user, "cluster:read") && <Route path="/clusters" element={<ClustersPage me={user} />} />}
        {can(user, "cluster:manage") && <Route path="/clusters/new" element={<NewClusterPage />} />}
        {can(user, "cluster:read") && <Route path="/clusters/:clusterId" element={<ClusterPage me={user} />} />}
        {can(user, "domain:manage") && <Route path="/domains" element={<DomainsPage />} />}
        {can(user, "git:connect") && <Route path="/git" element={<GitPage />} />}
        {can(user, "registry:manage") && <Route path="/registries" element={<RegistriesPage />} />}
        {can(user, "registry:manage") && <Route path="/package-registries" element={<PackageRegistriesPage />} />}
        {can(user, "user:manage") && <Route path="/users" element={<UsersPage me={user} />} />}
        {can(user, "role:manage") && <Route path="/roles" element={<RolesPage />} />}
        <Route path="/teams" element={<TeamsPage me={user} />} />
        <Route path="/teams/:id" element={<TeamDetailPage me={user} />} />
        {can(user, "audit:read") && <Route path="/audit" element={<AuditPage />} />}
        {can(user, "network:destinations") && <Route path="/network" element={<NetworkPage />} />}
        {can(user, "logs:masking") && <Route path="/log-masking" element={<LogMaskingPage />} />}
        <Route path="*" element={<Navigate to="/projects" replace />} />
      </Route>
    </Routes>
  )
}
