import { ProjectAccess } from "@/components/project-access"
import { ProjectWebhooks } from "@/components/project-webhooks"
import type { Me } from "@/lib/api"
import { can } from "@/lib/auth"

// ProjectSettings is the project page's Settings view: who has access, and the webhooks
// that hear about its deploys.
export function ProjectSettings({ me, projectId }: { me: Me; projectId: string }) {
  return (
    <div className="min-h-0 flex-1 overflow-auto p-4">
      <div className="mx-auto grid w-full max-w-3xl gap-6">
        <ProjectAccess me={me} projectId={projectId} />
        {can(me, "project:webhooks", projectId) && <ProjectWebhooks projectId={projectId} />}
      </div>
    </div>
  )
}
