import { useQuery, useQueryClient } from "@tanstack/react-query"
import { Plus, Trash2 } from "lucide-react"
import { Link } from "react-router-dom"

import { ConfirmDialog, NameDialog } from "@/components/name-dialog"
import { EmptyState, ErrorNotice, Page } from "@/components/page"
import { Button } from "@/components/ui/button"
import { Card, CardAction, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Skeleton } from "@/components/ui/skeleton"
import { api, type Me, type Project } from "@/lib/api"
import { can } from "@/lib/auth"

export function ProjectsPage({ me }: { me: Me }) {
  const queryClient = useQueryClient()
  const projects = useQuery({
    queryKey: ["projects"],
    queryFn: () => api.get<{ projects: Project[] }>("/projects").then((r) => r.projects),
  })
  const refresh = () => queryClient.invalidateQueries({ queryKey: ["projects"] })
  const newProject = can(me, "project:create") && (
    <NameDialog
      trigger={<Button><Plus /> New project</Button>}
      title="New project"
      description="A project groups a team's apps."
      label="Project name"
      submitLabel="Create project"
      onSubmit={(name) => api.post("/projects", { name }).then(refresh)}
    />
  )

  return (
    <Page title="Projects" description="Your team's apps live inside projects." action={newProject || undefined}>
      {projects.isPending && (
        <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
          <Skeleton className="h-24" /><Skeleton className="h-24" /><Skeleton className="h-24" />
        </div>
      )}
      {projects.isError && <ErrorNotice error={projects.error} />}
      {projects.data?.length === 0 && (
        <EmptyState
          title="No projects yet"
          body={can(me, "project:create")
            ? "Create your first project to start adding apps."
            : "You'll see projects here once you're added to one. Ask your Platform team if you need access."}
          action={newProject || undefined}
        />
      )}
      {!!projects.data?.length && (
        <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
          {projects.data.map((p) => (
            <Card key={p.id}>
              <CardHeader>
                <CardTitle><Link to={`/projects/${p.id}`} className="hover:underline">{p.name}</Link></CardTitle>
                <CardDescription>{p.slug}</CardDescription>
                {can(me, "project:delete", p.id) && (
                  <CardAction>
                    <ConfirmDialog
                      trigger={<Button variant="ghost" size="icon" aria-label={`Delete ${p.name}`}><Trash2 /></Button>}
                      title={`Delete ${p.name}?`}
                      description="This can't be undone."
                      confirmLabel="Delete project"
                      onConfirm={() => api.delete(`/projects/${p.id}`).then(refresh)}
                    />
                  </CardAction>
                )}
              </CardHeader>
            </Card>
          ))}
        </div>
      )}
    </Page>
  )
}
