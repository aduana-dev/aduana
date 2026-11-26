import { TemplatesPage } from "@/pages/templates"
import { TemplatePage } from "@/pages/template"
import { TemplateEditorPage } from "@/pages/template-editor"
import { NetworkPage } from "@/pages/network"
import { Navigate, Route, Routes } from "react-router-dom"

import { AppShell } from "@/components/app-shell"
import { ErrorNotice } from "@/components/page"
import { Skeleton } from "@/components/ui/skeleton"
import { can, useMe } from "@/lib/auth"
import { AnalyticsPage } from "@/pages/analytics"
import { AuditPage } from "@/pages/audit"
import { CanvasPage } from "@/pages/canvas"
import { ClustersPage } from "@/pages/clusters"
import { DomainsPage } from "@/pages/domains"
import { GitPage } from "@/pages/git"
import { RegistriesPage } from "@/pages/registries"
import { LoginPage } from "@/pages/login"
import { ProjectsPage } from "@/pages/projects"
import { SetupPage } from "@/pages/setup"
import { TeamDetailPage, TeamsPage } from "@/pages/teams"
import { RolesPage } from "@/pages/roles"
import { UsersPage } from "@/pages/users"

export default function App() {
  const me = useMe()
  if (me.isPending) return <div className="p-8"><Skeleton className="h-10 w-48" /></div>
  if (me.isError) return <div className="p-8"><ErrorNotice error={me.error} /></div>

  const user = me.data
  if (!user) {
    return (
      <Routes>
        <Route path="/login" element={<LoginPage />} />
        <Route path="*" element={<Navigate to="/login" replace />} />
      </Routes>
    )
  }
  if (user.stage !== "full") {
    return (
      <Routes>
        <Route path="/setup" element={<SetupPage me={user} />} />
        <Route path="*" element={<Navigate to="/setup" replace />} />
      </Routes>
    )
  }
  return (
    <Routes>
      {/* /setup stays mounted so recovery codes survive the session reaching full access. */}
      <Route path="/setup" element={<SetupPage me={user} />} />
      <Route path="/login" element={<Navigate to="/" replace />} />
      <Route element={<AppShell me={user} />}>
        <Route index element={<Navigate to="/projects" replace />} />
        <Route path="/projects" element={<ProjectsPage me={user} />} />
        <Route path="/projects/:projectId" element={<CanvasPage me={user} />} />
        <Route path="/analytics" element={<AnalyticsPage />} />
        <Route path="/templates" element={<TemplatesPage me={user} />} />
        <Route path="/templates/:id" element={<TemplatePage me={user} />} />
        <Route path="/templates/:id/edit" element={<TemplateEditorPage />} />
        {can(user, "cluster:read") && <Route path="/clusters" element={<ClustersPage me={user} />} />}
        {can(user, "domain:manage") && <Route path="/domains" element={<DomainsPage />} />}
        {can(user, "git:connect") && <Route path="/git" element={<GitPage />} />}
        {can(user, "registry:manage") && <Route path="/registries" element={<RegistriesPage />} />}
        {can(user, "user:manage") && <Route path="/users" element={<UsersPage me={user} />} />}
        {can(user, "role:manage") && <Route path="/roles" element={<RolesPage />} />}
        <Route path="/teams" element={<TeamsPage me={user} />} />
        <Route path="/teams/:id" element={<TeamDetailPage me={user} />} />
        {can(user, "audit:read") && <Route path="/audit" element={<AuditPage />} />}
        {can(user, "network:destinations") && <Route path="/network" element={<NetworkPage />} />}
        <Route path="*" element={<Navigate to="/projects" replace />} />
      </Route>
    </Routes>
  )
}
