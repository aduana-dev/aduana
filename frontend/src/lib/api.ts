export class ApiError extends Error {
  status: number
  code: string
  // A deploy the security gate holds while an app's new image is scanned: reason "scanning" and the app's ID.
  reason?: string
  appId?: string
  // The whole response body, for errors that carry more than a message, such as which
  // inputs a template deploy is missing.
  body?: Record<string, unknown>
  constructor(status: number, code: string, message: string, extra?: { reason?: string; appId?: string; body?: Record<string, unknown> }) {
    super(message)
    this.status = status
    this.code = code
    this.reason = extra?.reason
    this.appId = extra?.appId
    this.body = extra?.body
  }
}

let csrfToken = ""
export function setCsrfToken(token: string) {
  csrfToken = token
}

async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
  const headers: Record<string, string> = {}
  if (body !== undefined) headers["Content-Type"] = "application/json"
  if (method !== "GET" && csrfToken) headers["X-CSRF-Token"] = csrfToken
  const res = await fetch(`/api/v1${path}`, {
    method,
    headers,
    credentials: "same-origin",
    body: body === undefined ? undefined : JSON.stringify(body),
  })
  if (res.status === 204) return undefined as T
  const data = await res.json().catch(() => null)
  if (!res.ok) {
    throw new ApiError(
      res.status,
      data?.error?.code ?? "unknown",
      data?.error?.message ?? "Something went wrong. Try again.",
      { reason: data?.error?.reason, appId: data?.error?.appId, body: data ?? undefined },
    )
  }
  return data as T
}

export const api = {
  get: <T>(path: string) => request<T>("GET", path),
  post: <T>(path: string, body: unknown = {}) => request<T>("POST", path, body),
  put: <T>(path: string, body: unknown) => request<T>("PUT", path, body),
  patch: <T>(path: string, body: unknown) => request<T>("PATCH", path, body),
  delete: <T>(path: string) => request<T>("DELETE", path),
}


export type FeedbackKind = "idea" | "problem"
export type FeedbackStatus = "open" | "planned" | "done" | "declined"

// Something a person said about aduana itself. Everyone signed in sees all of it.
export interface Feedback {
  id: number // Shown as #12
  kind: FeedbackKind
  title: string
  details: string
  status: FeedbackStatus
  reason: string // Why it was declined
  via: string // The MCP client it came through; empty from the web app
  author: string // Empty once their account is deleted
  votes: number
  voted: boolean // By the signed-in person
  createdAt: string
  statusChangedAt: string
}

// A role's name. Admins define roles; "admin" and "user" always exist.
export type Role = string

export interface RoleDef {
  name: Role // Fixed slug
  label: string
  description: string
  permissions: string[] // Global
  allProjects: boolean // Reaches every project with every project permission
  userCount: number
  locked: boolean // Admin: always holds everything
  permanent: boolean // Admin and user: can't be deleted
  envVar: string // The variable naming the IdP groups that grant it
  groups: string[] // From envVar; empty when nobody can get the role
}

export interface ProjectGrant {
  name: string
  environments: string[] // Empty means every environment
}

export interface ProjectAccess {
  id: string
  owner: boolean // Created it, so holds every project permission
  permissions: ProjectGrant[] // From the teams that work on the project
  // What the user holds in environments whose access settings name them or their team,
  // replacing permissions there. PR environments follow their base environment's.
  environments: Record<string, string[]>
}

export interface Access {
  role: Role
  permissions: string[] // Global, from the role
  allProjects: boolean // The role reaches every project
  projects: ProjectAccess[]
  teams: string[]
  maintains: string[]
}

export interface Me {
  user: { id: string; email: string; displayName: string }
  csrfToken: string
  access: Access
}

// ConsentView is what the consent page shows about an MCP client asking to connect.
export interface ConsentView {
  clientName: string
  redirectHost: string // Where aduana sends the browser back, with the code
  loopback: boolean // A program on this computer, such as Claude Code
  allowWrite: boolean // The client asked to make changes too
  days: number // How long the connection lasts
}

// OAuthGrant is one connection from an MCP client, on the Profile page.
export interface OAuthGrant {
  id: string
  clientName: string
  redirectHost: string
  scope: "read" | "write"
  createdAt: string
  lastUsedAt: string | null
  expiresAt: string
}

export interface Profile {
  id: string
  email: string
  displayName: string
  issuer: string
  subject: string
  role: { name: string; label: string } // Empty when no group maps to a role
  groups: { name: string; roles: string[]; teams: string[] }[] // From the last sign-in, with what each gives
  teams: { id: string; name: string; maintainer: boolean; source: "manual" | "oidc" }[]
  lastLoginAt: string | null
  createdAt: string
}

export interface AuthConfig {
  oidcLabel: string
}

export interface Project {
  id: string
  name: string
  slug: string
  createdAt: string
  favorite: boolean // Starred by the person signed in
  lastActivity: string
  environments: ProjectEnvironment[]
}

export interface ProjectEnvironment {
  id: string
  name: string
  online: number
  production: boolean // The project's prod environment
  apps: ProjectApp[]
}

export interface ProjectApp {
  id: string
  name: string
  image: string
  fromRepo: boolean
  tech?: string // What its image runs, such as laravel, once a scan has told
  state: "online" | "deploying" | "failing" | "new"
}

export interface User {
  id: string
  email: string
  displayName: string
  role: Role | null // From IdP groups at sign-in; null when none map to a role
  disabledAt: string | null
  lastLoginAt: string | null
  teamNames: string[]
}

export interface DirectoryUser {
  id: string
  email: string
  displayName: string
}

export interface Team {
  id: string
  name: string
  defaultPermissions: string[]
  memberCount?: number
  projectCount?: number
}

export interface TeamMember {
  id: string
  email: string
  displayName: string
  disabledAt: string | null
  source: "manual" | "oidc"
  maintainer: boolean
  permissions: ProjectGrant[]
}

export interface TeamDetail {
  team: Team
  members: TeamMember[]
  projects: { id: string; name: string; slug: string }[]
  canManage: boolean
}

export interface ProjectTeam {
  id: string
  name: string
  memberCount: number
}

// EnvironmentAccess is what an environment sets for teams and people. A team's
// permissions are null while each member holds their own from the team.
export interface EnvironmentAccess {
  teams: { id: string; name: string; memberCount: number; onProject: boolean; permissions: string[] | null }[]
  users: { id: string; email: string; displayName: string; permissions: string[] }[]
}

export type WebhookEvent = "pre_deploy" | "post_deploy"
export type WebhookMethod = "GET" | "POST" | "PUT" | "PATCH" | "DELETE"

export interface WebhookParam {
  name: string
  value: string
}

export interface WebhookHeader {
  name: string
  value: string
  secret: boolean // Hidden after saving; an empty value keeps the saved one
}

export interface Webhook {
  id: string
  name: string
  url: string
  events: WebhookEvent[]
  enabled: boolean
  method: WebhookMethod
  params: WebhookParam[]
  headers: WebhookHeader[] // Secret ones come back without their value
  body: string // Empty sends the event's JSON
  createdAt: string
  updatedAt: string
  lastStatus: "" | "pending" | "delivered" | "failed"
  secret?: string // Only right after it's made: on create and on rotate
}

export interface WebhookDelivery {
  id: string
  runId: string | null
  event: WebhookEvent | "ping"
  payload: { deploy?: { kind: string; status: string }; app?: { name: string }; environment?: { name: string } }
  status: "pending" | "delivered" | "failed"
  attempts: number
  responseCode: number | null
  lastError: string
  createdAt: string
  deliveredAt: string | null
  nextAttemptAt: string | null
}

export interface PermissionDef {
  name: string
  scope: "project" | "global"
  envScoped: boolean
  description: string
}

export interface OIDCTeamMapping {
  id: string
  claimValue: string
  teamId: string
  teamName: string
}

export interface AuditEvent {
  id: string
  seq: number
  occurredAt: string
  actorType: string
  actorId: string | null
  actorLabel: string
  action: string
  targetType: string
  targetId: string
  projectId: string | null
  outcome: "success" | "denied" | "failed"
  changes: unknown
  requestId: string
  ip: string
  userAgent: string
}

export interface AuditFilterOptions {
  // id is what the actor filter takes: an actor's ID, or "system" or "anonymous".
  actors: { id: string; type: string; label: string }[]
  actions: string[]
  projects: { id: string; name: string }[]
  apps: { id: string; name: string; environmentName: string; projectId: string; projectName: string }[]
}

export interface Integrity {
  ok: boolean
  checked: number
  brokenAt?: number
  reason?: string
  checkedAt: string
}

export interface ClusterDomain {
  id: string
  domain: string
  isDefault: boolean
}

export interface Cluster {
  id: string
  name: string
  gatewayClass: string
  gatewayNamespace: string
  clusterIssuer: string
  agentVersion: string
  kubernetesVersion: string
  hasGatewayApi: boolean
  hasCertManager: boolean
  connected: boolean
  enrolled: boolean
  buildClusterId: string | null
  // The environments it runs: the names listed, and with allEnvironments, every one but
  // prod. prod runs only where it is listed.
  allEnvironments: boolean
  environments: string[]
  allProjects: boolean
  projectIds: string[] // The projects it runs, when not every project
  outdated: boolean
  domains: ClusterDomain[] | null
  usage: ClusterUsage | null // Null before agent 0.9.0 reports, or when its report is stale
  storage: { usedBytes: number; capacityBytes: number } | null // App volumes; null when the cluster has none
  telemetry: ClusterTelemetry
  telemetryPasswords: boolean // Whether the store's passwords are saved. They are never sent back.
  gateway: GatewayStatus | null // Null until agent 0.15.0 or later reports
  // Whether the agent applied the latest cluster-wide bundle, which carries the telemetry
  // pod. Null before the cluster had one.
  telemetryDeploy: { revision: number; createdAt: string; appliedAt: string | null; error?: string } | null
  telemetryPod: TelemetryPodStatus | null // Null until agent 0.16.0 or later reports
}

// TelemetryPodStatus is the telemetry DaemonSet as the cluster's agent last saw it.
export interface TelemetryPodStatus {
  found: boolean // The DaemonSet exists
  desired: number // Nodes that should run a pod
  ready: number
  updated: number // Pods on the current configuration
  available: number
  // At most 20, the ones that aren't ready first. reason says why a container isn't running.
  pods: { name: string; node: string; ready: boolean; restarts: number; reason?: string; message?: string }[]
  reportedAt: string
  stale: boolean // The last report is too old to be sure it still holds
}

// GatewayStatus is the cluster's shared Gateway as its agent last reported it. Its
// addresses are where DNS for the cluster's domains has to point.
export interface GatewayStatus {
  found: boolean // The Gateway exists
  programmed: boolean
  reason?: string // From the Programmed condition
  message?: string
  addresses: { type: "IPAddress" | "Hostname" | string; value: string }[]
  reportedAt: string
  stale: boolean // The last report is too old to be sure it still holds
}

// ClusterTelemetry is a cluster's observability switch, where it stores what it observes,
// and what each signal keeps and for how long.
export interface ClusterTelemetry {
  enabled: boolean
  // The ClickHouse the cluster writes to. The cluster must reach it; the platform needn't.
  store: {
    address: string // Its HTTP interface, such as https://clickhouse.internal:8443
    database: string // The cluster's own database
    writeUser: string // The collectors' login
    readUser: string // The agent's login, for the platform's queries
  }
  // retentionDays: how long each signal is kept, 1 to 365, set when its tables are first created.
  traces: { on: boolean; percent: number; retentionDays: number } // percent: share of requests traced
  // Every line is kept, unless it is under minLevel ("" keeps every level) or matches an exclude pattern.
  logs: { on: boolean; minLevel: LogLevel; exclude: string[]; retentionDays: number }
  // Metrics count every request, so they have no share. They're sent every minute, per route.
  metrics: { on: boolean; retentionDays: number }
  // Backends outside aduana that get some of the telemetry too, over OTLP. ClickHouse always
  // gets everything aduana shows.
  destinations: TelemetryDestination[]
}

export type LogLevel = "" | "debug" | "info" | "warn" | "error"

// TelemetryDestination is one such backend. Header values are write-only: every header
// listed has a value saved, which is never sent back.
export interface TelemetryDestination {
  id: string // Empty for a new one; the platform assigns it
  name: string
  endpoint: string // For HTTP, the base /v1/traces and the like are added to
  protocol: "http" | "grpc"
  headers: string[]
  traces: boolean // The same traces ClickHouse gets
  // Null when it gets no logs. The cluster's exclusions apply; the lowest level is its own.
  logs: { minLevel: LogLevel } | null
  // Null when it gets no metrics. It gets every metric, less those matching a drop rule.
  metrics: { drop: string[]; delta: boolean } | null
}

// TelemetryCheck is what the cluster's agent found when it tried each login.
export interface TelemetryCheck {
  read: { ok: boolean; error?: string }
  write: { ok: boolean; error?: string }
  lastDataAt: string | null // When the newest log line, metric or span was written
}

export interface ClusterList {
  clusters: Cluster[]
  telemetryAgent: string // The first agent version that can run the telemetry pod and read its data
  projects: { id: string; name: string }[] // Every project, for limiting a cluster to some
  environmentNames: string[] // The names environments go by, for limiting a cluster to some
}

// ClusterUsage covers every node and pod in the cluster, not only aduana's.
export interface ClusterUsage {
  nodes: number
  readyNodes: number
  pods: number
  cpuAllocatable: number // Millicores
  memoryAllocatable: number // Bytes
  cpuRequested: number
  memoryRequested: number
  cpuUsed: number | null // Null without metrics-server
  memoryUsed: number | null
}

export interface Environment {
  id: string
  projectId: string
  name: string
  namespace: string // The Kubernetes namespace its apps run in
  clusterId: string
  clusterName: string
  production: boolean // The prod environment
  domains: string[] // The ones on the cluster that this project may use
  defaultDomain: string
  approvalDomains?: string[] // Endpoints under these wait for someone to approve them
  connected: boolean
  pullRequest: PullRequestInfo | null // Set on a PR environment
}

// PullRequestInfo is the pull request a PR environment was made for.
export interface PullRequestInfo {
  baseEnvironmentId: string
  baseName: string
  number: number
  title: string
  url: string
  author: string
  repo: string
  headBranch: string
  targetBranch: string
  headSha: string
  notes: string[]
  commentError: string
}

// PRRule is how an environment makes PR environments.
export interface PRRule {
  environmentId: string
  enabled: boolean
  targetBranch: string
  maxEnvironments: number
  commentOnPr: boolean
  ignoredAuthors: string[]
  lastCheckedAt: string | null
  lastError: string
}

// TrackedPullRequest is a pull request a rule acted on.
export interface TrackedPullRequest {
  id: string
  environmentId: string | null
  repo: string
  number: number
  title: string
  url: string
  author: string
  headBranch: string
  headSha: string
  status: "active" | "skipped" | "dismissed" | "closed"
  reason: string
  notes: string[]
  commentError: string
}

export interface PRRuleView {
  rule: PRRule | null
  branches: string[] // The ones this environment's repo apps build from
  triggerApps: { name: string; repo: string; connection: string; deployed: boolean }[]
  pullRequests: TrackedPullRequest[]
}

// EndpointNotice is an external endpoint that doesn't serve yet: it waits for someone
// who manages domains to approve it, or they refused it.
export interface EndpointNotice {
  appId: string
  host: string
  path: string
  status: "pending" | "rejected"
  reason: string
}

// Domain is a base domain apps get addresses under. It's defined once and served by the
// clusters it's put on.
export interface Domain {
  id: string
  name: string
  allProjects: boolean // Every project may use it; otherwise only `projects`
  requiresApproval: boolean
  createdAt: string
  projects: { id: string; name: string }[]
  clusters: { id: string; name: string; isDefault: boolean; gateway: GatewayStatus | null }[]
  endpoints: number
  hostnames: number
  pending: number
}

export interface DomainsPage {
  domains: Domain[]
  clusters: { id: string; name: string }[] // Every cluster a domain can be put on
  projects: { id: string; name: string }[] // Every project a domain can be limited to
}

export interface EndpointRequest {
  id: string
  host: string
  path: string
  status: "pending" | "approved" | "rejected"
  reason: string
  requestedAt: string
  decidedAt: string | null
  domain: string
  appId: string
  appName: string
  environmentId: string
  environmentName: string
  projectId: string
  projectName: string
  clusterName: string
  requestedByName: string
  requestedByEmail: string
  decidedByName: string
  decidedByEmail: string
}

// EndpointUse is one host and path an app claims under a domain.
export interface EndpointUse {
  host: string
  path: string
  domain: string
  protocol: string // How the cluster's Gateway serves it: HTTPS
  listenPort: number // 443
  stripPrefix: boolean // The path is removed before the request reaches the app
  port: number // The app's port it sends to; 0 when the app no longer has the port it names
  portName: string // Empty for the application port
  state: "live" | "not_deployed" | "pending" | "rejected"
  appId: string
  appName: string
  environmentId: string
  environmentName: string
  projectId: string
  projectName: string
  clusterName: string
  addedBy: string // Empty when it isn't known
  addedAt: string | null
}

export interface DomainAnalytics {
  domains: { id: string; name: string; allProjects: boolean; requiresApproval: boolean; clusters: string[] }[]
  endpoints: EndpointUse[]
}

// Route sends requests for a host, under a path prefix, to an app.
export interface Route {
  host: string
  path: string
  stripPrefix?: boolean
  port?: string // Name of an extra TCP port. Empty is the application port
}

export function routeURL(r: Route) {
  return r.path === "/" ? r.host : `${r.host}${r.path}`
}

// AppPort is an extra port beside the main application port. Other apps reach it on the same number.
export interface AppPort {
  name: string
  port: number
  protocol: "TCP" | "UDP"
}

// HealthSpec is an app's readiness check. It never restarts an instance; it only
// decides whether the instance receives traffic.
export interface HealthSpec {
  type?: "http" | "tcp" | "exec"
  path?: string
  port?: number
  command?: string[]
  initialDelaySeconds?: number
  periodSeconds?: number
  timeoutSeconds?: number
  failureThreshold?: number
}

// Instance is one running copy (pod) of an app. outdated means it still runs a previous
// revision and the current rollout will replace it.
export interface Instance {
  name: string
  state: "ready" | "starting" | "failed" | "terminating"
  outdated: boolean
  restarts: number
  message: string
}

export interface AppSpec {
  image: string
  imageBuilder?: "buildpacks" // Set when aduana built the image without a Dockerfile
  port: number
  ports?: AppPort[]
  instances: Instances
  command?: string[]
  resources: Resources
  variables: Record<string, string>
  routes: Route[]
  health?: HealthSpec
  appSecurity?: AppSecurity
  network?: NetworkSpec
  deploy?: DeploySpec
  // volume is persistent storage, one claim per instance. It makes the app stateful.
  volume?: Volume
  // configFiles are text files mounted read-only into every instance.
  configFiles?: ConfigFile[]
}

// ConfigFile is a text file mounted read-only at path in every instance. Saving a change
// to one restarts the app when the changes are applied.
export interface ConfigFile {
  path: string
  content: string
}

// Limits on an app's config files: how many, and their size together.
export const maxConfigFiles = 20
export const maxConfigFileBytes = 256 * 1024

// Volume is an app's persistent storage. name is made by the server when it's attached
// and kept after; leave it empty for a new volume.
export interface Volume {
  name?: string
  mountPath: string
  sizeGi: number
}

// A volume's size is a whole number of GiB in this range. It can grow but not shrink.
export const minVolumeSize = 1
export const maxVolumeSize = 100

// VolumeUsage is how full one instance's volume is.
export interface VolumeUsage {
  instance: string
  claim: string
  usedBytes: number
  capacityBytes: number
}

// DeploySpec is how a new revision replaces the running one.
export type DeployStrategy = "rolling" | "recreate" | "blueGreen"
// WorkloadType is what the app runs as: interchangeable instances, or instances with
// stable names that start and update in order (a StatefulSet).
export type WorkloadType = "stateless" | "stateful"
export type PreviewMode = "none" | "header" | "subdomain"
export interface DeploySpec {
  workload?: WorkloadType // Unset is stateless. Stateful always updates rolling, one at a time
  // startOrder is how a stateful app's instances start and stop: unset (one at a time,
  // each waiting for the one before) or "parallel" (all at once, as clusters such as RabbitMQ need).
  startOrder?: "ordered" | "parallel"
  strategy?: DeployStrategy // Unset is rolling
  // Rolling: how far an update may go above, and below, the number of instances: "1" or "25%".
  rolling?: { maxSurge?: string; maxUnavailable?: string }
  blueGreen?: {
    autoPromote?: boolean // Move traffic as soon as the new revision is healthy
    scaleDownDelaySeconds?: number // Keep the previous revision running for an instant rollback
    preview?: { mode?: PreviewMode; headerName?: string; headerValue?: string; suffix?: string }
  }
}

// AutoDeployPolicy is how an image app follows its image's newer tags. It saves at once,
// outside the app's settings, so it isn't a change to apply. Repo apps never have one.
export type AutoDeployKind = "semver" | "alphabetical" | "numeric"
export type SemverLevel = "patch" | "minor" | "major"
export interface AutoDeployPolicy {
  policy: AutoDeployKind
  semverLevel: SemverLevel
  prerelease: string // Glob on the part after "-", such as rc.*; empty means stable versions only
  tagFilter: string // Regular expression; its first capture group, if any, is what's compared
  deployNow: boolean // Deploy a new tag right away instead of adding it as a pending change
}
export interface AutoDeployStatus extends AutoDeployPolicy {
  lastCheckedAt: string | null
  lastOfferedTag: string | null
  lastError: string | null
  waiting?: boolean // This policy was saved but isn't deployed, so it isn't followed yet
}
export interface AutoDeployCheck {
  current: string
  picked: string
  matching: string[]
  error: string
}
export const defaultAutoDeploy: AutoDeployPolicy = { policy: "semver", semverLevel: "minor", prerelease: "", tagFilter: "", deployNow: false }

export const defaultSurge = "25%"
export const defaultUnavailable = "25%"
export const defaultBlueGreenDelay = 300
export const defaultPreviewHeader = "X-Aduana-Preview"
export const defaultPreviewValue = "true"
export const defaultPreviewSuffix = "preview"

// previewHost adds the suffix to a host's first label: a.example.com is a-preview.example.com.
export function previewHost(host: string, suffix: string) {
  const dot = host.indexOf(".")
  return dot < 0 ? `${host}-${suffix}` : `${host.slice(0, dot)}-${suffix}${host.slice(dot)}`
}

// Instances is how many copies run. With autoscale on, between min and max following CPU
// use; off, min copies run and max equals min.
export interface Instances {
  min: number
  max: number
  autoscale?: boolean
  // Average use, in percent of what each instance has, above which instances are added.
  // Unset leaves that resource out; with autoscale at least one is set.
  targetCpu?: number
  targetMemory?: number
  scaleDownDelaySeconds?: number // How long use must stay low before instances are removed
}

export const defaultTargetCpu = 75
export const defaultTargetMemory = 80
export const defaultScaleDownDelay = 300
export const maxInstances = 50

// Resources is what each instance gets: a CPU request with no limit, and guaranteed memory.
// Values are the Kubernetes quantities in cpuSteps and memorySteps.
export interface Resources {
  cpu: string
  memory: string
}

export const cpuSteps = ["50m", "100m", "250m", "500m", "1", "1500m", "2", "2500m", "3", "4"]
export const memorySteps = ["64Mi", "128Mi", "256Mi", "512Mi", "1Gi", "1536Mi", "2Gi", "2560Mi", "3Gi", "4Gi", "6Gi", "8Gi"]
export const defaultResources: Resources = { cpu: "100m", memory: "256Mi" }

// cpuLabel and memoryLabel show a quantity the way people read it: 1.5 CPU, 1.5 GiB.
export function cpuLabel(q: string) {
  const cores = q.endsWith("m") ? Number(q.slice(0, -1)) / 1000 : Number(q)
  return cores < 1 ? `${q}` : `${cores} CPU`
}
export function memoryLabel(q: string) {
  if (q.endsWith("Gi")) return `${q.slice(0, -2)} GiB`
  const mi = Number(q.slice(0, -2))
  return mi >= 1024 ? `${mi / 1024} GiB` : `${mi} MiB`
}

// AppSecurity is what an app overrides of the default workload security. IDs must be at least 100.
export interface AppSecurity {
  user?: number
  group?: number
  fsGroup?: number
  readOnlyRootFilesystem?: boolean
}

// SecuritySpec is the platform's workload security, which every app runs with. Changing it needs platform:security.
export interface SecuritySpec {
  runAsRoot: boolean
  runAsUser?: number
  runAsGroup?: number
  fsGroup?: number
  allowPrivilegeEscalation: boolean
  privileged: boolean
  readOnlyRootFilesystem: boolean
  addCapabilities: string[]
  seccompProfile: "RuntimeDefault" | "Unconfined"
  automountServiceAccountToken: boolean
}

export type LinkState = "open" | "ingress-only" | "egress-only"

// Link is traffic between two apps that their network policies allow. State is what the
// latest settings allow; liveState is what the cluster enforces now.
export interface Link {
  from: string
  to: string
  state: LinkState | ""
  liveState: LinkState | ""
  addresses?: string[] // How the caller reaches the target, such as api:8080
  // The ports the caller's and the target's latest rules allow: null when they don't let the
  // traffic through, empty for every port.
  egress?: PolicyPort[] | null
  ingress?: PolicyPort[] | null
}

// ExternalNode is something outside the environment its apps talk to: another namespace,
// a named destination, an IP block, or a namespace selector.
export interface ExternalNode {
  id: string
  kind: "namespace" | "destination" | "cidr" | "selector"
  label: string
  detail?: string
}

// ExternalLink is traffic between an app and an external node. Ours is set when the app's
// own rules allow it; theirs lists the other namespace's policies that allow it.
export interface ExternalLink {
  node: string
  app: string
  direction: "in" | "out"
  ours: boolean
  theirs?: string[]
  state: "open" | "blocked" | ""
  liveState: "open" | "blocked" | ""
  // Full names to call across namespaces, such as api.billing-prod.svc.cluster.local:8080.
  addresses?: string[]
}

export interface LabelExpression {
  key: string
  operator: "In" | "NotIn" | "Exists" | "DoesNotExist"
  values?: string[]
}

export interface LabelSelector {
  matchLabels?: Record<string, string>
  matchExpressions?: LabelExpression[]
}

export type PeerKind = "workload" | "app" | "selector" | "cidr" | "destination"

export interface Peer {
  kind: PeerKind
  app?: string
  podSelector?: LabelSelector
  namespaceSelector?: LabelSelector
  cidr?: string
  except?: string[]
  destination?: string
  environment?: string // For workload: this environment's ID, with app naming one of its apps or "*" for all. Rules can't name other environments
  ports?: PolicyPort[] // None means every port
}

export interface PolicyPort {
  protocol: "TCP" | "UDP" | "SCTP"
  port: number
  endPort?: number
}

export interface PolicyRule {
  peers: Peer[]
}

// NetworkSpec mirrors Kubernetes NetworkPolicy. Changing it needs app:write.
export interface NetworkSpec {
  ingress: PolicyRule[]
  egressRestricted: boolean
  egress: PolicyRule[]
}

// NetworkDestination is a named address, such as nexus.local, kept by an admin.
export interface NetworkDestination {
  id: string
  name: string
  description: string
  cidrs: string[]
  // exceptCidrs are blocks inside cidrs that stay closed, such as private ranges.
  exceptCidrs: string[]
  // defaultEgress puts the destination in the egress rules of every new app.
  defaultEgress: boolean
}

// SystemVariable is one variable the platform sets on an app by itself.
export interface SystemVariable {
  name: string
  value: string
  description: string
}

export interface App {
  id: string
  name: string
  latestRevision: number
  deployedRevision: number | null
  spec: AppSpec
  status: {
    // updated counts instances already on the latest revision; it trails desired mid-rollout.
    ready: number; updated: number; desired: number; phase: "healthy" | "progressing" | "degraded"; message: string
    // Live usage summed over running instances; null when the cluster has no metrics-server.
    usage: { cpuMillicores: number; cpuRequestedMillicores: number; memoryBytes: number; memoryLimitBytes: number } | null
    // One per pod. Empty until the cluster's agent reports pods.
    instances: Instance[]
    // How full each instance's volume is, fullest first. Empty until the agent reports it.
    volumes?: VolumeUsage[]
  } | null
  deployStatus: "" | "pending" | "applied" | "failed"
  deployError: string
  // rollout is set while the app runs on blue/green slots.
  rollout: Rollout | null
  // stoppedAt is when someone shut the app down: it runs no instances until started again.
  stoppedAt: string | null
  // systemVariables are set on the app automatically, from its latest settings.
  systemVariables?: SystemVariable[]
  fromRepo?: boolean
  tech?: string // What its image runs, such as laravel, once a scan has told
  source?: RepoSource
  // The latest build of a repo app; none until its first Deploy starts one.
  build?: LatestBuild
  // Its last deploy or rollback that succeeded: its own instances ran healthy, or its
  // blue/green candidate was ready to promote.
  liveRun?: LiveRun
  // How an image app follows newer tags; unset when it doesn't.
  autoDeploy?: AutoDeployStatus
  // What the scan of the deployed image found; unset when that image wasn't scanned.
  security?: ScanSummary
  // Its external endpoints that don't serve yet.
  endpointNotices?: EndpointNotice[]
  // Its open RED alerts.
  alerts?: AlertFlag[]
  // The template deploy the app came from, and its service in that template.
  templateInstance?: string | null
  templateService?: string
}

// TemplateInstance is one deploy of a template into an environment; its apps are grouped
// on the canvas.
export interface TemplateInstance {
  id: string
  version: number
  templateId: string
  templateName: string
  // The template's newest version, for the notice that one is available, unless people
  // dismissed it (dismissedVersion is the newest version they dismissed).
  latestVersion: number
  latestImportance: VersionImportance
  latestNotes: string
  dismissedVersion: number
}

export type VersionImportance = "normal" | "recommended" | "urgent"

// newerVersion is the version a deploy is told about, or 0 when it's up to date or dismissed.
export function newerVersion(i: TemplateInstance | undefined): number {
  if (!i || i.latestVersion <= i.version || i.dismissedVersion >= i.latestVersion) return 0
  return i.latestVersion
}

// UpgradeChange is one setting or variable an upgrade would change on an app.
export interface UpgradeChange {
  key: string
  label: string
  kind: "setting" | "add" | "update" | "remove"
  from: string
  to: string
  conflict: boolean // The app changed it too: people choose
  proposed: boolean // Taken unless people untick it
  secret?: boolean
  required?: boolean
  generated?: boolean
  description?: string
}

export interface UpgradePlan {
  instance: string
  template: string
  templateId: string
  from: number
  to: number
  importance: VersionImportance
  notes: string
  services: {
    key: string
    name: string
    appId?: string
    status: "existing" | "new" | "removed" | "missing"
    changes: UpgradeChange[]
    service?: TemplateService
  }[]
}

export interface TemplateDeploy {
  id: string
  version: number
  createdAt: string
  projectId: string
  projectName: string
  environmentId: string
  environmentName: string
  apps: number
}

// RepoSource is where a repo app builds from.
export interface RepoSource {
  url: string
  branch: string
  dockerfile: string
  // Each new commit waits for its CI checks to pass before it builds.
  waitForCi: boolean
  context?: string // The build context, relative to the repo root; "." is the root
  target?: string // The Dockerfile stage to build; empty builds the last one
  buildArgs?: Record<string, string> // The app's own build args, besides GIT_* and E_*
  builder?: "dockerfile" | "buildpacks" // With buildpacks, the Dockerfile and target aren't used
  staticSite?: StaticSite | null // Only with buildpacks
}

// StaticSite is a site a package.json script builds and a web server serves.
export interface StaticSite {
  script: string
  output: string // The folder the script writes, relative to the source folder
}

export interface LatestBuild {
  kind: BuildKind
  commitSha: string
  status: Build["status"]
  message: string
  createdAt: string
  // How the deploy of what it built went, and why it failed; empty when no deploy started.
  runStatus: RunStatus | ""
  runError: string
}

export interface LiveRun {
  id: string
  revision: number | null
}

// Rollout is where a blue/green app is. The active slot serves; the other runs the
// candidate before promotion, or the previous revision for a while after it.
export interface Rollout {
  phase: "entering" | "idle" | "deploying" | "ready" | "failed" | "promoted" | "leaving"
  activeSlot: "blue" | "green"
  liveRevision: number
  candidateRevision: number | null
  previousRevision: number | null
  phaseSince: string
  scaleDownAt: string | null
  message: string
  // Status of the slot that doesn't serve.
  other: { ready: number; updated: number; desired: number; phase: "healthy" | "progressing" | "degraded"; message: string; instances: Instance[] } | null
}

export interface SecretInfo {
  id: string
  name: string
  currentVersion: number
  updatedAt: string
  updatedByEmail: string | null
}

export interface Deployment {
  id: string
  appRevision: number
  status: string
  error: string
  message: string
  createdAt: string
  triggeredByEmail: string | null
  // For repo apps: the commit the deployed revision's image was built from. Empty for image
  // apps, and the message is empty for builds made before messages were recorded.
  commitSha: string
  commitMessage: string
  // The deploy run that tracked it, from start until it settled. Empty for deploys from
  // before runs and for default egress updates.
  runId: string
  kind: "" | DeployKind
  runStatus: "" | RunStatus
  // inPlace deploys leave the app's instances as they were, such as a route, network or
  // config file content change, so nothing rolls out.
  inPlace: boolean
  baseUpdate: boolean // It put a newer base image under the same code
  rebuild: boolean // aduana built the same commit again, to fix its language runtime
}

export type DeployKind = "deploy" | "rollback" | "restart" | "stop" | "start"

// RunStatus is where a deploy is: a repo app's build and the deploy of what it built are
// one run, which settles once the app is healthy, or fails, times out or is replaced.
export type RunStatus = "building" | "awaiting_approval" | "deploying" | "succeeded" | "failed" | "timed_out" | "superseded"

// DeployRun is a deploy that has no deployment: a build under way or waiting for approval,
// or one that ended before anything deployed.
export interface DeployRun {
  id: string
  kind: DeployKind
  status: RunStatus
  error: string
  startedAt: string
  finishedAt: string | null
  buildId: string | null
  // The build's own status: waiting, queued, dispatched, running, succeeded, failed or skipped.
  buildStatus: string
  triggeredByEmail: string | null
  commitSha: string
  commitMessage: string
  baseUpdate: boolean
  rebuild: boolean
}

// PendingBuild is a commit that hasn't started building: waiting for CI, or queued.
export interface PendingBuild {
  id: string
  status: "waiting" | "queued"
  message: string
  createdAt: string
  triggeredByEmail: string | null
  commitSha: string
  commitMessage: string
  baseUpdate: boolean
  rebuild: boolean
}

export interface DeploymentsResponse {
  deployments: Deployment[]
  runs: DeployRun[]
  builds: PendingBuild[]
}

// DeployStep is one thing a deploy goes through, such as its build, its scan, a webhook or
// its instances becoming healthy, with what happened in it.
export interface DeployStep {
  key: string
  label: string
  // warning: it happened, but not cleanly (a webhook failed, the scan found criticals);
  // the deploy goes on. skipped: it won't happen.
  state: "done" | "running" | "failed" | "warning" | "waiting" | "skipped"
  summary?: string
  startedAt?: string
  finishedAt?: string
  lines: { at?: string; level: "info" | "success" | "warn" | "error"; text: string; url?: string }[]
  log?: string // Raw output, such as a build's
}

export interface DeploySteps {
  status: RunStatus | ""
  open: boolean // Still going
  steps: DeployStep[]
}

export type Positions = Record<string, { x: number; y: number }>


export interface GitConnection {
  id: string
  name: string
  provider: string
  baseUrl: string
  pollSeconds: number
  skipTlsVerify: boolean
  anonymous: boolean // No token: only public repos can be read and built
  githubAppId: number | null // Set when it signs in as this GitHub App rather than with a token
  // Projects or organizations apps may build from. Empty allows all.
  allowedOwners: string[]
  appCount: number // Apps that build from it. While there are any, it can't be removed.
  webhookUrl: string // Where the Git server posts events. Not secret: only requests signed with the webhook secret count.
}

// GitOwner is a Bitbucket project, or a GitHub user or organization, a token can see.
export interface GitOwner {
  key: string
  name: string
  kind: "project" | "organization" | "user"
}

// GitSource is a Git connection as people adding a repo app see it: no secrets.
export interface GitSource {
  id: string
  name: string
  provider: "bitbucket_dc" | "github" | string
  server: string // The host people know, such as github.com
  authMethod: "app" | "token" | "none" // Without signing in, repos can't be listed
  allowedOwners: string[]
}

// GitRepoRef is a repo a Git connection can read, to pick from.
export interface GitRepoRef {
  path: string // PROJECT/name
  owner: string
  name: string
  private: boolean
  defaultBranch?: string // GitHub only
  url: string // A clone URL that finds this server again
}

// RegistrySource signs in to a registry for every image under its address. The secret is
// never returned.
export interface RegistrySource {
  id: string
  name: string
  provider: string
  address: string
  username: string
  insecure: boolean
  anonymous: boolean // Listed without credentials: its public images are allowed
  createdAt: string
  updatedAt: string
}

// PackageRegistry is a private registry that builds without a Dockerfile install packages
// from, or an internal certificate authority they trust. The secret is never returned.
export interface PackageRegistry {
  id: string
  name: string
  kind: "npm" | "maven" | "nuget" | "go" | "pypi" | "cargo" | "certificate"
  address: string
  scope: string // An npm scope, or the name repos give a Cargo registry
  username: string
  certificate: string
  createdAt: string
  updatedAt: string
}

// ImageUse is one app's use of an image: what it runs, or what waits for its next deploy.
export interface ImageUse {
  image: string // As typed in the app's settings
  ref: string
  registry: string
  repository: string
  tag: string
  digest: string
  state: "running" | "stopped" | "not_deployed"
  allowed: boolean
  built: boolean // Built by aduana from a repo
  sourceId: string
  sourceName: string
  sizeBytes: number | null // Compressed. Null until measured, or when it can't be
  layers: number
  platform: string
  sizeError: string
  appId: string
  appName: string
  environmentId: string
  environmentName: string
  projectId: string
  projectName: string
  clusterName: string
}

export interface RegistryAnalytics {
  registries: RegistrySource[]
  images: ImageUse[]
}

// Registry is where a cluster's builds push. sourceId names the image registry it uses;
// null for one set up with its own login before image registries existed.
export interface Registry {
  clusterId: string
  sourceId: string | null
  sourceName: string | null
  host: string // The image registry's address, under which images are pushed
  username: string // Only for the older kind
  insecure: boolean
}

// BuildKind is what a build is for. rebase: a base image update, without building the code.
// rebuild: the running commit built again by aduana, to fix its language runtime.
export type BuildKind = "build" | "rebase" | "rebuild"

export interface Build {
  id: string
  kind: BuildKind
  commitSha: string
  commitMessage: string
  // waiting: held until the commit's CI checks pass. skipped: never built, because a check
  // failed, CI never reported, a newer commit replaced it, or Build now built it instead.
  status: "waiting" | "queued" | "dispatched" | "running" | "succeeded" | "failed" | "skipped"
  imageDigest: string
  message: string
  log: string
  ciChecks?: CICheck[]
  createdAt: string
  triggeredByEmail: string | null
  // How the built image's scan went. Unset when it wasn't scanned: scanning is off, the
  // agent is older than 0.4.0, or the build didn't produce an image.
  scan?: ScanSummary
  // Set when the environment's security gate held the build's deploy. waiting: until its
  // scan is checked. passed: it deployed, or asked for approval. blocked: refused, the
  // message says why. dropped: a newer build replaced it.
  gate?: { status: "waiting" | "passed" | "blocked" | "dropped"; message: string }
}

// SecurityGate is an app's setting: with it on, a new image must be scanned before it
// deploys, and is refused for vulnerabilities at or above minSeverity or for secrets left in
// its files, leaving out findings the app ignores for now. available is false when scanning
// is off on the platform.
export interface SecurityGate {
  blockVulnerabilities: boolean
  minSeverity: "critical" | "high" | "medium" | "low"
  blockSecrets: boolean
  ignoreUnfixed: boolean // Vulnerabilities with no fix yet don't count
  available: boolean
}

// FindingIgnore is an app's active ignore of a finding: the gate skips the finding until
// expiresAt.
export interface FindingIgnore {
  id: string
  reason: string
  expiresAt: string
  createdAt: string
  by: string | null
}

// FindingIgnoreRecord is one ignore of an app's findings, as kept on record. removed: someone
// removed it, or a newer ignore of the same finding replaced it, before it expired.
export interface FindingIgnoreRecord {
  id: string
  kind: "vulnerability" | "secret"
  ruleId: string
  package: string
  reason: string
  expiresAt: string
  createdAt: string
  endedAt: string | null
  createdByEmail: string | null
  endedByEmail: string | null
  status: "active" | "expired" | "removed"
}

// AnalyticsIgnore is an ignore with where it applies, for reviewing reasons across projects.
// severity is the finding's in the app's deployed image, empty when it isn't there.
export interface AnalyticsIgnore extends FindingIgnoreRecord {
  appId: string
  appName: string
  environmentId: string
  environmentName: string
  projectId: string
  projectName: string
  severity: Severity | ""
}

export type Severity = "critical" | "high" | "medium" | "low" | "unknown"

export const severities: Severity[] = ["critical", "high", "medium", "low", "unknown"]

// ScanSummary counts an image's open vulnerabilities by severity.
export interface ScanSummary {
  // queued and scanning: the cluster hasn't listed the image's packages yet. pending and
  // matching: the list arrived and is being checked against the vulnerability database,
  // which also happens again every 6 hours for deployed images.
  status: "queued" | "scanning" | "pending" | "matching" | "succeeded" | "failed"
  message?: string
  finishedAt?: string
  counts: Record<Severity, number>
  fixable: number // Findings with a fixed version available
  secrets: number // Secrets found in the image's files; not counted in counts
  ignored: number // Findings the app ignores for now; left out of counts, fixable and secrets
  digest?: string // The image scanned, for an app's deployed image
}

// Finding is one known vulnerability in one installed package, or, with kind "secret", a
// secret found in one of the image's files: package is the file, installed the line.
export interface Finding {
  kind: "vulnerability" | "secret"
  ruleId: string
  package: string
  installed: string
  fixed: string // Empty when there's no fix yet
  severity: Severity
  title: string
  location: string
  url: string
  firstSeen: string
  ignore?: FindingIgnore // Set while the app ignores it
  // What fixes it, in an image built without a Dockerfile: the base image update on offer, a
  // later one, building again, a change to the app's own dependencies, or choosing another
  // version of its runtime. Unset when nothing
  // does yet, and for other images.
  fixedBy?: "base_update" | "base" | "rebuild" | "app" | "version"
  notBlocking?: "no_fix" | "helper" | "runtime" // Why the security gate passes over it although it's severe enough
}

// BaseUpdateMode is when an app moves to a new base image by itself.
export type BaseUpdateMode = "fixes" | "every" | "manual"

export interface AppBaseImage {
  baseImage: BaseImage | null
  mode: BaseUpdateMode
  runtime: AppRuntime | null
  rebuild: boolean // aduana may rebuild it by itself. Nothing comes by itself in manual mode
}

// AppRuntime is what's known about the vulnerabilities in the language runtime of an app that
// aduana can rebuild. It's null for any other app, and without scanning.
export interface AppRuntime {
  fixes: number // Vulnerabilities newer build tools could fix
  counts: Partial<Record<Severity, number>>
  runtimes: string[] // What has them, such as Node.js 22.10.0
  update?: PatchUpdate
  automatic: boolean
  skipped?: SkipReason
  paused?: boolean
  failed?: string // Why the last rebuild didn't go out
}

// PatchUpdate is an update of what runs, without new code, that is under way.
export interface PatchUpdate {
  buildId: string
  kind: "rebase" | "rebuild"
  state: "updating" | "scanning" | "approval"
}

// SkipReason is why an app leaves an update out, although its settings ask for it.
export type SkipReason = "rollback" | "unhealthy" | "not_applied" | "blocked" | "rejected" | "stopped"

// BaseImageStatus is the base image apps move to, for the people who run the platform.
export interface BaseImageStatus {
  image: string
  digest: string
  checkedAt: string
  changedAt: string | null
  pausedAt: string | null
  broken: { app: string; environment: string; project: string }[]
  stoppedProject?: string // All the broken apps are this one's, so only its updates stopped
}

// BaseImage is how the image under an app compares with the current one. Only apps built
// without a Dockerfile have one that aduana can update.
export interface BaseImage {
  status: "current" | "checking" | "available" | "rebuild" // rebuild: it's another OS version now
  compared: boolean // False when what the update fixes isn't known, such as without scanning
  fixes: number
  adds: number // Vulnerabilities the newer packages have and the old ones didn't
  counts: Partial<Record<Severity, number>>
  update?: PatchUpdate // Under way. A rebuild brings the current base image too
  automatic: boolean // It comes by itself
  // Why it won't, although the app's settings ask for it: this app skips it, or it's paused
  // for every app.
  skipped?: SkipReason
  paused?: boolean
  failed?: string // Why the last try didn't go out
  rebuildId?: string // The build to run again
}

// CICheck is one CI result on a commit, as the Git server reported it.
export interface CICheck {
  name: string
  state: "pending" | "success" | "failure"
  url?: string
}

export interface DeployRequest {
  id: string
  summary: string
  createdAt: string
  requestedBy: string | null
  requestedByEmail: string | null
}

export interface AnalyticsStats {
  days: number
  projects: number
  services: { online: number; total: number } // total counts apps deployed at least once
  deployTime: {
    avgSeconds: number | null // Build plus apply, per deploy
    avgBuildSeconds: number | null // Over the deploys that shipped a new build
    avgApplySeconds: number | null
    deploys: number
    builds: number
  }
  builds: { succeeded: number; failed: number } // Finished builds; skipped ones don't count
}

// AnalyticsSecurity sums up what scans found in the deployed images the caller can see.
export interface AnalyticsSecurity {
  services: {
    deployed: number
    scanned: number // With a scan result to show
    withCritical: number
    withHigh: number // High but no critical
    withSecrets: number // Run an image with secrets in its files
  }
  // Open secrets found in images' files, counted once per image.
  secrets: { total: number; images: number }
  // Open findings, counted once per image however many services run it.
  vulnerabilities: { counts: Record<Severity, number>; fixable: number; images: number }
  topServices: {
    projectId: string
    projectName: string
    environmentId: string
    environmentName: string
    appId: string
    appName: string
    counts: Record<Severity, number>
    fixable: number
    secrets: number
    checkedAt: string | null
  }[]
  topFindings: { ruleId: string; package: string; severity: Severity; title: string; url: string; fixable: boolean; services: number }[]
}

export interface AnalyticsDay {
  day: string // YYYY-MM-DD in the browser's time zone
  total: number
  failed: number
}

// Templates are groups of apps people deploy together from the marketplace.
export interface Template {
  id: string
  name: string
  description: string
  category: string
  iconUrl: string
  visibility: "everyone" | "restricted"
  latestVersion: number // 0 until the first publish
  archivedAt: string | null
  ownerEmail: string
  createdAt: string
  updatedAt: string
  canManage: boolean
  services: string[] // The latest version's services, or the draft's before a publish
  deploys: number
  environments: number
  // Finished deploys, for the template's health: succeeded / (succeeded + failed).
  succeeded: number
  failed: number
}

// TemplateVariable is one variable of a service. A value can be text, references to other
// services' variables (${{ service.NAME }}) and generated secrets (${{ secret(32) }}). Empty
// and not optional is a required input.
export interface TemplateVariable {
  name: string
  value: string
  description?: string
  optional?: boolean
  secret?: boolean
}

export interface TemplateService {
  key: string
  name: string
  source: "image" | "repo"
  image?: string
  tagInput?: boolean // People choose the image's tag when they deploy
  // An empty branch is asked for at deploy. The build options are checked then too.
  repo?: { url: string; branch: string; dockerfile: string; context?: string; target?: string; buildArgs?: Record<string, string>; builder?: "dockerfile" | "buildpacks"; staticSite?: StaticSite | null }
  spec: AppSpec // Its image, variables and routes aren't used
  variables: TemplateVariable[]
  position: { x: number; y: number }
}

export interface TemplateDoc {
  services: TemplateService[]
}

// TemplateProblem keeps a template from being published, on one service (by key) or on all.
export interface TemplateProblem {
  service?: string
  message: string
}

export interface TemplateVersion {
  version: number
  notes: string
  importance: VersionImportance
  publishedAt: string
  publishedBy: string
}

export interface TemplateDetail {
  template: Template
  published?: TemplateDoc
  draft?: TemplateDoc // Managers only
  problems?: TemplateProblem[]
  versions: TemplateVersion[]
}

export interface TemplateGrant {
  kind: "team" | "user"
  id: string
  name: string
  email?: string
  level: "use" | "manage"
}

// RedStats is the requests apps served over some time: how many, how many failed, and
// how long they took. Durations are in seconds, and null without requests.
export interface RedStats {
  requests: number
  errors: number
  p50: number | null
  p95: number | null
  p99: number | null
}

export interface RedPoint extends RedStats {
  t: string
}

// RED alerts: every app has one of each kind, with thresholds set per environment or app.
// storage, memory and cpu are judged on what the instances use, in percent: of the fullest
// volume, of the memory limits and of the CPU requests.
export type ResourceAlertKind = "storage" | "memory" | "cpu"
export type BuiltinAlertKind = "errors" | "duration" | "traffic" | ResourceAlertKind
export type AlertKind = BuiltinAlertKind | "custom" // custom: from a rule someone wrote
export const alertKinds: BuiltinAlertKind[] = ["errors", "duration", "traffic", "storage", "memory", "cpu"]
export const isResourceAlert = (k: AlertKind): k is ResourceAlertKind => k === "storage" || k === "memory" || k === "cpu"
export type AlertMeasure = "rate" | "error_rate" | "p50" | "p95" | "p99"

// AlertFlag is an open alert as the canvas shows it on an app's card.
export interface AlertFlag {
  id: string
  kind: AlertKind
  value: number // errors: percent failed; duration: p95 in ms; traffic: requests a minute before it stopped
  threshold: number
  openedAt: string
  name: string // A custom rule's, and its measure and comparison
  measure: AlertMeasure | ""
  comparison: "above" | "below" | ""
}

export interface Alert {
  id: string
  appId: string
  kind: AlertKind
  threshold: number
  windowMinutes: number
  value: number
  peak: number
  openedAt: string
  resolvedAt: string | null
  acknowledgedAt: string | null // Acknowledging closes it
  acknowledgedLabel: string
  ruleId: string | null // A custom rule's, while it exists; its name, measure and comparison are kept
  ruleName: string
  measure: AlertMeasure | ""
  comparison: "above" | "below" | ""
}

// AlertSilence is one app's alert turned off: from disabledFrom until disabledUntil, or
// with no end until someone turns it back on.
export interface AlertSilence {
  id: string
  appId: string
  kind: AlertKind
  ruleId: string | null
  ruleName: string
  disabledFrom: string
  disabledUntil: string | null
  createdLabel: string
}

// OffRange is a time a rule is off whatever enabled says. Both are set or neither.
export interface OffRange {
  disabledFrom: string | null
  disabledUntil: string | null
}

export interface Alerts {
  alerts: Alert[] // Open first, then resolved in the last 7 days
  silences: AlertSilence[] // In force or still to come
  status: { observed: boolean; checkedAt: string | null; error: string }
}

export interface AlertRule extends OffRange {
  kind: BuiltinAlertKind
  enabled: boolean
  threshold: number // errors: percent; duration: p95 in ms; traffic: unused; storage, memory, cpu: percent
  windowMinutes: number // storage, memory, cpu: how long usage stays over before it opens
  minRequests: number // errors and duration: requests needed to judge; traffic: requests the hour before needs
}

export interface AlertRules {
  defaults: AlertRule[]
  environment: AlertRule[]
  apps: (AlertRule & { appId: string })[]
  custom: CustomAlertRule[]
}

// CustomAlertRule is a rule someone wrote: a measure of the requests the filter matches,
// above or below a threshold over a window, for one app or each app of the environment.
export interface CustomAlertRuleInput extends OffRange {
  appId: string | null
  name: string
  enabled: boolean
  measure: AlertMeasure
  comparison: "above" | "below"
  threshold: number // rate: requests a minute; error_rate: percent; p50 to p99: ms
  windowMinutes: number
  minRequests: number
  route: string // Empty matches any
  method: string
  status: string // 503, or a class such as 5xx
}

export interface CustomAlertRule extends CustomAlertRuleInput {
  id: string
  updatedAt: string
}

// Advice is one advisory check's verdict on an app. severity is set when it fails; unknown
// means there isn't enough to tell yet, and summary says why.
export interface Advice {
  id: "no-shell" | "no-sudo" | "image-size" | "json-logs" | (string & {})
  title: string
  status: "pass" | "fail" | "unknown"
  severity?: Exclude<Severity, "unknown">
  summary: string
  detail?: string
  snippets?: { label: string; language: string; code: string }[]
  evidence?: Record<string, unknown>
}

// Advisory is the advice for an environment's deployed apps, or one of them.
export interface Advisory {
  apps: { appId: string; appName: string; advice: Advice[] }[]
  checkedAt: string
}

// AnalyticsAdvisory is the advice for every deployed app the caller can see.
export interface AnalyticsAdvisory {
  apps: { projectId: string; projectName: string; environmentId: string; environmentName: string; appId: string; appName: string; advice: Advice[] }[]
  checkedAt: string
}

export interface ObservabilityStatus {
  enabled: boolean // The environment's cluster is observed
  connected: boolean // Its agent is connected, so its telemetry can be read
  signals: { traces: boolean; logs: boolean; metrics: boolean }
}

export interface ObservabilityRed {
  from: string
  to: string
  stepSeconds: number
  by: "app" | "route" | "status" // With app, each group's key is an app's ID
  total: (RedStats & { points: RedPoint[] }) | null // Null without requests
  groups: (RedStats & { key: string; points: RedPoint[] })[] // Busiest first
  moreGroups: number // Groups with requests that aren't listed
  unavailable?: UnavailableEnvironment[] // Across projects only
}

// UnavailableEnvironment is an environment whose telemetry couldn't be read for a request
// across projects. The rest of the answer is still there.
export interface UnavailableEnvironment {
  projectId: string
  projectName: string
  environmentId: string
  environmentName: string
}

// ObservabilityScope is what the Observability page across projects can show: the
// environments whose telemetry the caller may read, by project, with their apps.
export interface ObservabilityScope {
  projects: {
    id: string
    name: string
    environments: {
      id: string
      name: string
      production: boolean // It is the prod environment
      pullRequest: boolean // A pull request's copy of another environment
      observed: boolean // Its cluster collects telemetry
      connected: boolean
      apps: { id: string; name: string }[]
    }[]
  }[]
}

// GlobalAlert is an open alert on the Observability page across projects, with where it fired.
export interface GlobalAlert extends Alert {
  projectId: string
  projectName: string
  environmentId: string
  environmentName: string
  appName: string
}

// ObservabilityUsage is the CPU, memory and network traffic of one app or several over a time
// range. Totals add up every instance; avg and max are the mean and the busiest instance.
// Values are null in a step without a reading, and avg across clusters.
// cpuRequestMillicores and memoryLimitBytes are what each instance of one app is given,
// once deployed.
export interface ObservabilityUsage {
  from: string
  to: string
  stepSeconds: number
  points: {
    t: string
    cpuTotal: number | null // Millicores
    cpuAvg: number | null
    cpuMax: number | null
    memoryTotal: number | null // Bytes
    memoryAvg: number | null
    memoryMax: number | null
    networkIn: number | null // Bytes per second
    networkOut: number | null
  }[]
  cpuRequestMillicores: number | null
  memoryLimitBytes: number | null
  unavailable?: UnavailableEnvironment[] // Across projects only
}

// DeployMarker is a deployment drawn on the Observability metrics charts.
export interface DeployMarker {
  id: string
  appId: string
  environmentId: string
  time: string
  revision: number
  author: string | null // Who triggered it
  kind: "" | DeployKind
  failed: boolean
  commit: string // Short SHA, for repo apps
  message: string
}

export interface ObservabilityLogs {
  lines: { time: string; cursor: string; appId: string; instance: string; severity: string; body: string; traceId?: string; spanId?: string }[]
  more: boolean
  // Only on the first page: what the filters could be narrowed to.
  levels?: Record<string, number>
  instances?: string[]
  fields?: string[] // Top-level properties of matching JSON lines, most common first
  unavailable?: UnavailableEnvironment[] // Across projects only
}

// TraceSummary is one request an app served: where its trace entered the environment.
export interface TraceSummary {
  traceId: string
  time: string
  cursor: string // The trace's start, in Unix nanoseconds
  appId: string
  instance: string
  name: string
  method: string
  route: string
  status: string // The HTTP or RPC status, when there is one
  error: boolean
  durationMs: number
}

export interface ObservabilityTraces {
  traces: TraceSummary[] // In the sort asked for, newest first by default
  more: boolean
  next?: string // Passed back as before to read the next page; absent on the last
  unavailable?: UnavailableEnvironment[] // Across projects only
}

export interface TraceSpan {
  spanId: string
  parentId: string
  appId: string
  instance: string
  name: string
  kind: string // Server, Client, Internal, Producer or Consumer
  start: string
  startNs: number
  durationMs: number
  status: string // Ok, Error or Unset
  message: string
  error: boolean
  attributes: Record<string, string>
}

export interface ObservabilityTrace {
  traceId: string
  spans: TraceSpan[] // In start order, only this environment's apps' (across projects, every app the caller may read)
  truncated: boolean
  unavailable?: UnavailableEnvironment[] // Across projects only
}
