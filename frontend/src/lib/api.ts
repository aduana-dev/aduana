export class ApiError extends Error {
  status: number
  code: string
  constructor(status: number, code: string, message: string) {
    super(message)
    this.status = status
    this.code = code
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

export type Next = "" | "change_password" | "enroll_mfa" | "verify_mfa"

export interface Grant {
  permission: string
  allProjects: boolean
  projectIds: string[]
}

export interface Me {
  user: { id: string; email: string; displayName: string; isLocal: boolean }
  stage: "setup" | "mfa" | "full"
  next: Next
  csrfToken: string
  permissions: Grant[]
}

export interface AuthConfig {
  oidcEnabled: boolean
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
  apps: ProjectApp[]
}

export interface ProjectApp {
  id: string
  name: string
  image: string
  fromRepo: boolean
  state: "online" | "deploying" | "failing" | "new"
}

export interface User {
  id: string
  email: string
  displayName: string
  isLocal: boolean
  disabledAt: string | null
  lastLoginAt: string | null
  groupNames: string[]
}

export interface Group {
  id: string
  name: string
  isSystem: boolean
  allProjects: boolean
  memberCount?: number
}

export interface GroupMember {
  id: string
  email: string
  displayName: string
  disabledAt: string | null
  source: "manual" | "oidc"
}

export interface GroupDetail {
  group: Group
  permissions: string[]
  projectIds: string[]
  members: GroupMember[]
}

export interface PermissionDef {
  name: string
  scope: "project" | "global"
  description: string
}

export interface OIDCMapping {
  id: string
  claimValue: string
  groupId: string
  groupName: string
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
  outdated: boolean
  domains: ClusterDomain[] | null
}

export interface Environment {
  id: string
  projectId: string
  name: string
  domains: string[]
  defaultDomain: string
  connected: boolean
}

// Route sends requests for a host, under a path prefix, to an app.
export interface Route {
  host: string
  path: string
  stripPrefix?: boolean
}

export function routeURL(r: Route) {
  return r.path === "/" ? r.host : `${r.host}${r.path}`
}

export interface AppSpec {
  image: string
  port: number
  instances: { min: number; max: number }
  command?: string[]
  size: "small" | "medium" | "large"
  variables: Record<string, string>
  routes: Route[]
  healthCheck: string
}

export interface App {
  id: string
  name: string
  latestRevision: number
  deployedRevision: number | null
  spec: AppSpec
  status: { ready: number; desired: number; phase: "healthy" | "progressing" | "degraded"; message: string } | null
  deployStatus: "" | "pending" | "applied" | "failed"
  deployError: string
  fromRepo?: boolean
  source?: { url: string; branch: string; dockerfile: string }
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
}

export type Positions = Record<string, { x: number; y: number }>

export interface Connection {
  id: string
  fromAppId: string
  toAppId: string
  state: "added" | "live" | "removing"
  fromName: string
  toName: string
}

export interface GitConnection {
  id: string
  name: string
  provider: string
  baseUrl: string
  pollSeconds: number
  skipTlsVerify: boolean
}

export interface Registry {
  clusterId: string
  host: string
  username: string
  insecure: boolean
}

export interface Build {
  id: string
  commitSha: string
  status: "queued" | "dispatched" | "running" | "succeeded" | "failed"
  imageDigest: string
  message: string
  log: string
  createdAt: string
  triggeredByEmail: string | null
}

export interface DeployRequest {
  id: string
  summary: string
  createdAt: string
  requestedBy: string | null
  requestedByEmail: string | null
}

export interface CustomDomain {
  id: string
  host: string
  target: string
  verified: boolean
}
