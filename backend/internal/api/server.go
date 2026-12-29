// Package api serves the aduana REST API.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/authz"
	"aduana/backend/internal/config"
	"aduana/backend/internal/ecr"
	"aduana/backend/internal/imagewatch"
	"aduana/backend/internal/secretstore"
	"aduana/backend/internal/secure"
	"aduana/backend/internal/store"
	"aduana/obs"
)

const (
	sessionCookie = "aduana_session"
	maxBodyBytes  = 1 << 20
	sessionTTL    = 12 * time.Hour
)

type Server struct {
	cfg   config.Config
	pool  *pgxpool.Pool
	q     *store.Queries
	audit *audit.Recorder
	jobs  *audit.Jobs
	keys  *secure.Keys
	oidc  *oidcClient
	hub   *hub
	done  chan struct{}

	secrets     secretstore.Store
	listTags    func(context.Context, string, imagewatch.Auth) ([]string, error)
	imageDigest func(context.Context, string, imagewatch.Auth) (string, error)
	// What an image exists for, and its labels, to follow the base image of buildpack apps.
	imagePlatforms func(context.Context, string, imagewatch.Auth) (imagewatch.Platforms, error)
	imageLabels    func(context.Context, string, imagewatch.Auth) (map[string]string, error)
	imageSize      func(context.Context, string, imagewatch.Auth) (imagewatch.Size, error)
	checkLogin     func(context.Context, string, imagewatch.Auth) error
	getECRToken    func(ctx context.Context, host, accessKey, secretKey string) (ecr.Token, error)
	ecr            ecrTokens
	pins           digestCache // What the tags of build images point at
	runTrivy       func(ctx context.Context, args ...string) ([]byte, error)
	scanKick       chan struct{}
	tel            *telemetryState
	own            *ownTelemetry // What the backend measures about itself
	trivy          struct {
		sync.Mutex
		version string
	}

	advisoryFacts factsCache  // What images' SBOMs say, for the advisory
	masks         maskerCache // The rules that mask secrets in logs, as last read

	webhookHTTP *http.Client // Sends deliveries; refuses blocked addresses at dial time

	apiMux     *chi.Mux // The /api/v1 routes, which MCP tools call in-process
	limits     *limits  // Per-IP rate limits on the endpoints open to anyone
	routesOnce sync.Once
	routeIndex map[string]Route
}

func New(cfg config.Config, pool *pgxpool.Pool, rec *audit.Recorder, jobs *audit.Jobs, keys *secure.Keys) *Server {
	s := &Server{cfg: cfg, pool: pool, q: store.New(pool), audit: rec, jobs: jobs, keys: keys, hub: newHub(), done: make(chan struct{})}
	s.secrets = secretstore.Builtin{Keys: keys}
	s.listTags = imagewatch.ListTags
	s.imageDigest = imagewatch.Digest
	s.imagePlatforms = imagewatch.LookupPlatforms
	s.imageLabels = imagewatch.Labels
	s.imageSize = imagewatch.MeasureSize
	s.checkLogin = imagewatch.CheckLogin
	s.getECRToken = ecr.Client{}.GetToken
	s.runTrivy = s.execTrivy
	s.scanKick = make(chan struct{}, 1)
	s.tel = newTelemetryState()
	s.own = newOwnTelemetry(s)
	s.oidc = newOIDCClient(cfg)
	s.limits = newLimits()
	s.webhookHTTP = webhookClient(cfg.AllowInternalWebhooks)
	return s
}

// access says who may reach a route.
type access int

const (
	accessUnset   access = iota
	accessPublic         // No session needed
	accessSelf           // A full session; the handler limits results to what the caller may see
	accessPerm           // A full session holding Route.Perm
	accessProject        // A full session that can see Route.Project
)

// Route is one row of the route table. Every route must declare its access; tests
// walk this table and fail the build if a route is unprotected or skips the audit.
type Route struct {
	Method  string
	Path    string
	Access  access
	Perm    authz.Permission
	Project string // URL parameter naming the project that scopes Perm. An {environmentID} narrows it further.
	Handler http.HandlerFunc
	// MCP says whether MCP tools may call the route, and with which connections. Unset,
	// they can't. Tests keep the list of such routes written out.
	MCP mcpAccess
	// Form routes take application/x-www-form-urlencoded bodies (OAuth's token endpoint).
	Form bool
	// Limit names a per-IP rate limit (ratelimit.go): register, token or revoke.
	Limit string
}

const (
	envPath = "/projects/{projectID}/environments/{environmentID}"
	appPath = envPath + "/apps/{appID}"
)

func (s *Server) Routes() []Route {
	return []Route{
		{Method: "GET", Path: "/auth/config", Access: accessPublic, Handler: s.authConfig},
		{Method: "GET", Path: "/auth/oidc/start", Access: accessPublic, Handler: s.oidcStart},
		{Method: "GET", Path: "/auth/oidc/callback", Access: accessPublic, Handler: s.oidcCallback},

		{Method: "GET", Path: "/auth/me", Access: accessSelf, Handler: s.me},
		{Method: "POST", Path: "/auth/logout", Access: accessSelf, Handler: s.logout},
		{Method: "GET", Path: "/auth/profile", Access: accessSelf, Handler: s.profile},

		{Method: "GET", Path: "/permissions", Access: accessSelf, Handler: s.listPermissions},

		// aduana is the OAuth server for its MCP endpoint (oauth.go). The consent page needs a
		// session; the client-facing endpoints are public and check what they're sent.
		{Method: "GET", Path: "/oauth/authorize", Access: accessSelf, Handler: s.getAuthorize},
		{Method: "POST", Path: "/oauth/authorize", Access: accessSelf, Handler: s.postAuthorize},
		{Method: "POST", Path: "/oauth/register", Access: accessPublic, Limit: "register", Handler: s.registerClient}, // Stores nothing
		{Method: "POST", Path: "/oauth/token", Access: accessPublic, Form: true, Limit: "token", Handler: s.token},
		{Method: "POST", Path: "/oauth/revoke", Access: accessPublic, Form: true, Limit: "revoke", Handler: s.revokeToken},
		{Method: "GET", Path: "/oauth/grants", Access: accessSelf, Handler: s.listGrants},
		{Method: "DELETE", Path: "/oauth/grants/{grantID}", Access: accessSelf, Handler: s.deleteGrant},

		{Method: "GET", Path: "/users", Access: accessPerm, Perm: authz.UserManage, Handler: s.listUsers},
		{Method: "PATCH", Path: "/users/{userID}", Access: accessPerm, Perm: authz.UserManage, Handler: s.updateUser},
		{Method: "GET", Path: "/users/{userID}/oauth-grants", Access: accessPerm, Perm: authz.UserManage, Handler: s.listUserGrants},
		{Method: "DELETE", Path: "/users/{userID}/oauth-grants/{grantID}", Access: accessPerm, Perm: authz.UserManage, Handler: s.revokeUserGrant},
		{Method: "GET", Path: "/templates", Access: accessSelf, MCP: mcpRead, Handler: s.listTemplates}, // The ones the caller may use
		{Method: "POST", Path: "/templates", Access: accessPerm, Perm: authz.TemplateCreate, MCP: mcpWrite, Handler: s.createTemplate},
		{Method: "GET", Path: "/templates/{templateID}", Access: accessSelf, MCP: mcpRead, Handler: s.getTemplate},                     // The draft only for managers
		{Method: "PATCH", Path: "/templates/{templateID}", Access: accessSelf, Handler: s.updateTemplate},                              // Managers
		{Method: "PUT", Path: "/templates/{templateID}/draft", Access: accessSelf, MCP: mcpWrite, Handler: s.saveTemplateDraft},        // Managers
		{Method: "POST", Path: "/templates/{templateID}/publish", Access: accessSelf, MCP: mcpWrite, Handler: s.publishTemplate},       // Managers
		{Method: "GET", Path: "/templates/{templateID}/access", Access: accessSelf, Handler: s.getTemplateAccess},                      // Managers
		{Method: "PUT", Path: "/templates/{templateID}/access", Access: accessSelf, Handler: s.setTemplateAccess},                      // Managers
		{Method: "PUT", Path: "/templates/{templateID}/versions/{version}", Access: accessSelf, Handler: s.setVersionImportance},       // Managers
		{Method: "POST", Path: "/templates/{templateID}/versions/{version}/rollback", Access: accessSelf, Handler: s.rollbackTemplate}, // Managers
		{Method: "GET", Path: "/templates/{templateID}/manifests", Access: accessPerm, Perm: authz.ManifestRead, Handler: s.templateManifests},
		{Method: "GET", Path: "/templates/{templateID}/deploys", Access: accessSelf, Handler: s.templateDeploys}, // Managers

		// A template's managers pick its repos from the Git servers' lists, as people adding apps do.
		{Method: "GET", Path: "/templates/{templateID}/git-sources", Access: accessSelf, Handler: s.listTemplateGitSources},
		{Method: "GET", Path: "/templates/{templateID}/git-sources/{connectionID}/owners", Access: accessSelf, Handler: s.listTemplateGitSourceOwners},
		{Method: "GET", Path: "/templates/{templateID}/git-sources/{connectionID}/repos", Access: accessSelf, Handler: s.listTemplateGitSourceRepos},

		{Method: "POST", Path: "/templates/{templateID}/archive", Access: accessSelf, Handler: s.archiveTemplate},
		{Method: "POST", Path: "/templates/{templateID}/unarchive", Access: accessSelf, Handler: s.unarchiveTemplate},
		{Method: "GET", Path: "/user-directory", Access: accessSelf, Handler: s.userDirectory}, // Names only, to add team members

		{Method: "GET", Path: "/teams", Access: accessSelf, MCP: mcpRead, Handler: s.listTeams}, // Lists the caller's teams, or all with team:manage
		{Method: "POST", Path: "/teams", Access: accessPerm, Perm: authz.TeamCreate, Handler: s.createTeam},
		{Method: "GET", Path: "/teams/{teamID}", Access: accessSelf, Handler: s.getTeam}, // Members and team:manage only
		{Method: "PATCH", Path: "/teams/{teamID}", Access: accessSelf, Handler: s.renameTeam},
		{Method: "DELETE", Path: "/teams/{teamID}", Access: accessSelf, Handler: s.deleteTeam},
		{Method: "PUT", Path: "/teams/{teamID}/defaults", Access: accessSelf, Handler: s.setTeamDefaults},
		{Method: "POST", Path: "/teams/{teamID}/members", Access: accessSelf, Handler: s.addTeamMember},
		{Method: "PUT", Path: "/teams/{teamID}/members/{userID}", Access: accessSelf, Handler: s.updateTeamMember},
		{Method: "DELETE", Path: "/teams/{teamID}/members/{userID}", Access: accessSelf, Handler: s.removeTeamMember},

		{Method: "GET", Path: "/roles", Access: accessPerm, Perm: authz.UserManage, Handler: s.listRoles}, // To show and pick roles on the users page
		{Method: "POST", Path: "/roles", Access: accessPerm, Perm: authz.RoleManage, Handler: s.createRole},
		{Method: "PUT", Path: "/roles/{roleName}", Access: accessPerm, Perm: authz.RoleManage, Handler: s.updateRole},
		{Method: "DELETE", Path: "/roles/{roleName}", Access: accessPerm, Perm: authz.RoleManage, Handler: s.deleteRole},

		{Method: "GET", Path: "/oidc-mappings/teams", Access: accessPerm, Perm: authz.TeamManage, Handler: s.listOIDCTeamMappings},
		{Method: "POST", Path: "/oidc-mappings/teams", Access: accessPerm, Perm: authz.TeamManage, Handler: s.createOIDCTeamMapping},
		{Method: "DELETE", Path: "/oidc-mappings/teams/{mappingID}", Access: accessPerm, Perm: authz.TeamManage, Handler: s.deleteOIDCTeamMapping},

		{Method: "GET", Path: "/projects", Access: accessSelf, MCP: mcpRead, Handler: s.listProjects}, // Filters by project:read itself
		{Method: "POST", Path: "/projects", Access: accessPerm, Perm: authz.ProjectCreate, MCP: mcpWrite, Handler: s.createProject},
		{Method: "DELETE", Path: "/projects/{projectID}", Access: accessPerm, Perm: authz.ProjectDelete, Project: "projectID", Handler: s.deleteProject},
		{Method: "PUT", Path: "/projects/{projectID}/favorite", Access: accessProject, Project: "projectID", Handler: s.setFavorite},
		{Method: "DELETE", Path: "/projects/{projectID}/favorite", Access: accessProject, Project: "projectID", Handler: s.setFavorite},

		{Method: "GET", Path: "/analytics/stats", Access: accessPerm, Perm: authz.AnalyticsOverview, Handler: s.analyticsStats},              // Visible projects only
		{Method: "GET", Path: "/analytics/deployments", Access: accessPerm, Perm: authz.AnalyticsOverview, Handler: s.analyticsDeployments},  // Visible projects only
		{Method: "GET", Path: "/analytics/activity", Access: accessPerm, Perm: authz.AnalyticsActivity, Handler: s.analyticsActivity},        // Visible projects only
		{Method: "GET", Path: "/analytics/security", Access: accessPerm, Perm: authz.AnalyticsSecurity, Handler: s.analyticsSecurity},        // Visible projects only
		{Method: "GET", Path: "/analytics/security/ignores", Access: accessPerm, Perm: authz.AnalyticsSecurity, Handler: s.analyticsIgnores}, // Visible projects only
		{Method: "GET", Path: "/analytics/advisory", Access: accessPerm, Perm: authz.AnalyticsAdvisory, Handler: s.analyticsAdvisory},        // Visible projects only

		// Observability across projects: each handler keeps to the environments where the caller holds app:observability.
		{Method: "GET", Path: "/observability/scope", Access: accessSelf, Handler: s.observabilityScope},
		{Method: "GET", Path: "/observability/red", Access: accessSelf, Handler: s.globalObservabilityRed},
		{Method: "GET", Path: "/observability/usage", Access: accessSelf, Handler: s.globalObservabilityUsage},
		{Method: "GET", Path: "/observability/deployments", Access: accessSelf, Handler: s.globalObservabilityDeployments},
		{Method: "GET", Path: "/observability/logs", Access: accessSelf, Handler: s.globalObservabilityLogs},
		{Method: "GET", Path: "/observability/traces", Access: accessSelf, Handler: s.globalObservabilityTraces},
		{Method: "GET", Path: "/observability/traces/{traceID}", Access: accessSelf, Handler: s.globalObservabilityTrace},
		{Method: "GET", Path: "/observability/alerts", Access: accessSelf, Handler: s.globalObservabilityAlerts},

		{Method: "POST", Path: "/agent/enroll", Access: accessPublic, Handler: s.enroll},
		{Method: "GET", Path: "/agent/connect", Access: accessPublic, Handler: s.agentConnect},

		{Method: "POST", Path: "/git/webhook/{connectionID}", Access: accessPublic, Handler: s.gitWebhook},
		{Method: "GET", Path: "/git-connections", Access: accessPerm, Perm: authz.GitConnect, Handler: s.listGitConnections},
		{Method: "POST", Path: "/git-connections", Access: accessPerm, Perm: authz.GitConnect, Handler: s.createGitConnection},
		{Method: "POST", Path: "/git-connections/test", Access: accessPerm, Perm: authz.GitConnect, Handler: s.testGitConnection},
		{Method: "PUT", Path: "/git-connections/{connectionID}", Access: accessPerm, Perm: authz.GitConnect, Handler: s.updateGitConnection},
		{Method: "DELETE", Path: "/git-connections/{connectionID}", Access: accessPerm, Perm: authz.GitConnect, Handler: s.deleteGitConnection},
		{Method: "GET", Path: "/network-destinations", Access: accessSelf, MCP: mcpRead, Handler: s.listDestinations}, // Any signed-in user may pick one
		{Method: "POST", Path: "/network-destinations", Access: accessPerm, Perm: authz.NetworkDestinations, Handler: s.createDestination},
		{Method: "PUT", Path: "/network-destinations/{destinationID}", Access: accessPerm, Perm: authz.NetworkDestinations, Handler: s.updateDestination},
		{Method: "DELETE", Path: "/network-destinations/{destinationID}", Access: accessPerm, Perm: authz.NetworkDestinations, Handler: s.deleteDestination},
		{Method: "GET", Path: "/log-masking", Access: accessSelf, Handler: s.listLogMasking}, // Anyone may see why a line shows ***
		{Method: "POST", Path: "/log-masking/preview", Access: accessPerm, Perm: authz.LogMasking, Handler: s.previewLogMasking},
		{Method: "POST", Path: "/log-masking/rules", Access: accessPerm, Perm: authz.LogMasking, Handler: s.createLogMaskRule},
		{Method: "PUT", Path: "/log-masking/rules/{ruleID}", Access: accessPerm, Perm: authz.LogMasking, Handler: s.updateLogMaskRule},
		{Method: "DELETE", Path: "/log-masking/rules/{ruleID}", Access: accessPerm, Perm: authz.LogMasking, Handler: s.deleteLogMaskRule},
		{Method: "GET", Path: "/registry-sources", Access: accessPerm, Perm: authz.RegistryManage, Handler: s.listRegistrySources},
		{Method: "POST", Path: "/registry-sources", Access: accessPerm, Perm: authz.RegistryManage, Handler: s.createRegistrySource},
		{Method: "POST", Path: "/registry-sources/test", Access: accessPerm, Perm: authz.RegistryManage, Handler: s.testRegistrySource},
		{Method: "GET", Path: "/registry-sources/match", Access: accessSelf, Handler: s.registrySourceMatch}, // Names the source an image would use, never its credentials
		{Method: "GET", Path: "/registry-sources/analytics", Access: accessPerm, Perm: authz.AnalyticsImages, Handler: s.registryAnalytics},
		{Method: "PUT", Path: "/registry-sources/{sourceID}", Access: accessPerm, Perm: authz.RegistryManage, Handler: s.updateRegistrySource},
		{Method: "DELETE", Path: "/registry-sources/{sourceID}", Access: accessPerm, Perm: authz.RegistryManage, Handler: s.deleteRegistrySource},
		{Method: "GET", Path: "/registries", Access: accessPerm, Perm: authz.ClusterRead, Handler: s.listRegistries},
		{Method: "GET", Path: "/package-registries", Access: accessPerm, Perm: authz.RegistryManage, Handler: s.listPackageRegistries},
		{Method: "POST", Path: "/package-registries", Access: accessPerm, Perm: authz.RegistryManage, Handler: s.createPackageRegistry},
		{Method: "PUT", Path: "/package-registries/{registryID}", Access: accessPerm, Perm: authz.RegistryManage, Handler: s.updatePackageRegistry},
		{Method: "DELETE", Path: "/package-registries/{registryID}", Access: accessPerm, Perm: authz.RegistryManage, Handler: s.deletePackageRegistry},
		{Method: "PUT", Path: "/clusters/{clusterID}/registry", Access: accessPerm, Perm: authz.RegistryManage, Handler: s.setRegistry},

		{Method: "GET", Path: "/base-image", Access: accessPerm, Perm: authz.ClusterManage, Handler: s.getBaseImage},
		{Method: "POST", Path: "/base-image/resume", Access: accessPerm, Perm: authz.ClusterManage, Handler: s.resumeBaseUpdates},
		{Method: "POST", Path: "/builder/resume", Access: accessPerm, Perm: authz.ClusterManage, Handler: s.resumeRebuilds},
		{Method: "GET", Path: "/clusters", Access: accessPerm, Perm: authz.ClusterRead, Handler: s.listClusters},
		{Method: "POST", Path: "/clusters", Access: accessPerm, Perm: authz.ClusterManage, Handler: s.createCluster},
		{Method: "PATCH", Path: "/clusters/{clusterID}", Access: accessPerm, Perm: authz.ClusterManage, Handler: s.updateCluster},
		{Method: "GET", Path: "/clusters/{clusterID}/upgrade", Access: accessPerm, Perm: authz.ClusterManage, Handler: s.upgradeManifest},
		{Method: "DELETE", Path: "/clusters/{clusterID}", Access: accessPerm, Perm: authz.ClusterManage, Handler: s.deleteCluster},
		{Method: "PUT", Path: "/clusters/{clusterID}/telemetry", Access: accessPerm, Perm: authz.ClusterManage, Handler: s.setClusterTelemetry},
		{Method: "POST", Path: "/clusters/{clusterID}/telemetry/test", Access: accessPerm, Perm: authz.ClusterManage, Handler: s.testClusterTelemetry},
		{Method: "POST", Path: "/clusters/{clusterID}/reenroll", Access: accessPerm, Perm: authz.ClusterManage, Handler: s.reenrollCluster},
		{Method: "POST", Path: "/clusters/{clusterID}/domains", Access: accessPerm, Perm: authz.ClusterManage, Handler: s.addClusterDomain},
		{Method: "DELETE", Path: "/clusters/{clusterID}/domains/{domainID}", Access: accessPerm, Perm: authz.ClusterManage, Handler: s.deleteClusterDomain},

		{Method: "GET", Path: "/domains", Access: accessPerm, Perm: authz.DomainManage, Handler: s.listBaseDomains},
		{Method: "POST", Path: "/domains", Access: accessPerm, Perm: authz.DomainManage, Handler: s.createBaseDomain},
		{Method: "GET", Path: "/domains/analytics", Access: accessPerm, Perm: authz.AnalyticsDomains, Handler: s.domainAnalytics},
		{Method: "GET", Path: "/domains/requests", Access: accessPerm, Perm: authz.DomainManage, Handler: s.listEndpointRequests},
		{Method: "POST", Path: "/domains/requests/{endpointID}/approve", Access: accessPerm, Perm: authz.DomainManage, Handler: s.decideEndpoint},
		{Method: "POST", Path: "/domains/requests/{endpointID}/reject", Access: accessPerm, Perm: authz.DomainManage, Handler: s.decideEndpoint},
		{Method: "PUT", Path: "/domains/{domainID}", Access: accessPerm, Perm: authz.DomainManage, Handler: s.updateBaseDomain},
		{Method: "DELETE", Path: "/domains/{domainID}", Access: accessPerm, Perm: authz.DomainManage, Handler: s.deleteBaseDomain},

		{Method: "GET", Path: "/projects/{projectID}/activity", Access: accessProject, Project: "projectID", Handler: s.listActivity},
		{Method: "GET", Path: "/projects/{projectID}/activity/{eventID}/changes", Access: accessPerm, Perm: authz.AppRead, Project: "projectID", Handler: s.activityChanges},
		{Method: "GET", Path: "/projects/{projectID}/teams", Access: accessProject, Project: "projectID", Handler: s.listProjectTeams},
		{Method: "POST", Path: "/projects/{projectID}/teams", Access: accessPerm, Perm: authz.ProjectTeams, Project: "projectID", Handler: s.addProjectTeam},
		{Method: "DELETE", Path: "/projects/{projectID}/teams/{teamID}", Access: accessPerm, Perm: authz.ProjectTeams, Project: "projectID", Handler: s.removeProjectTeam},
		{Method: "GET", Path: envPath + "/webhooks", Access: accessPerm, Perm: authz.EnvironmentWebhooks, Project: "projectID", Handler: s.listWebhooks},
		{Method: "POST", Path: envPath + "/webhooks", Access: accessPerm, Perm: authz.EnvironmentWebhooks, Project: "projectID", Handler: s.createWebhook},
		{Method: "PATCH", Path: envPath + "/webhooks/{webhookID}", Access: accessPerm, Perm: authz.EnvironmentWebhooks, Project: "projectID", Handler: s.updateWebhook},
		{Method: "DELETE", Path: envPath + "/webhooks/{webhookID}", Access: accessPerm, Perm: authz.EnvironmentWebhooks, Project: "projectID", Handler: s.deleteWebhook},
		{Method: "POST", Path: envPath + "/webhooks/{webhookID}/rotate-secret", Access: accessPerm, Perm: authz.EnvironmentWebhooks, Project: "projectID", Handler: s.rotateWebhookSecret},
		{Method: "POST", Path: envPath + "/webhooks/{webhookID}/test", Access: accessPerm, Perm: authz.EnvironmentWebhooks, Project: "projectID", Handler: s.testWebhook},
		{Method: "GET", Path: envPath + "/webhooks/{webhookID}/deliveries", Access: accessPerm, Perm: authz.EnvironmentWebhooks, Project: "projectID", Handler: s.listDeliveries},
		{Method: "POST", Path: envPath + "/webhooks/{webhookID}/deliveries/{deliveryID}/redeliver", Access: accessPerm, Perm: authz.EnvironmentWebhooks, Project: "projectID", Handler: s.redeliverWebhook},
		{Method: "GET", Path: envPath + "/access", Access: accessProject, Project: "projectID", Handler: s.environmentAccess},
		{Method: "PUT", Path: envPath + "/access/teams/{teamID}", Access: accessPerm, Perm: authz.ProjectTeams, Project: "projectID", Handler: s.setEnvironmentTeamAccess},
		{Method: "DELETE", Path: envPath + "/access/teams/{teamID}", Access: accessPerm, Perm: authz.ProjectTeams, Project: "projectID", Handler: s.removeEnvironmentTeamAccess},
		{Method: "PUT", Path: envPath + "/access/users/{userID}", Access: accessPerm, Perm: authz.ProjectTeams, Project: "projectID", Handler: s.setEnvironmentUserAccess},
		{Method: "DELETE", Path: envPath + "/access/users/{userID}", Access: accessPerm, Perm: authz.ProjectTeams, Project: "projectID", Handler: s.removeEnvironmentUserAccess},
		{Method: "GET", Path: "/projects/{projectID}/environments", Access: accessProject, Project: "projectID", MCP: mcpRead, Handler: s.listEnvironments},
		{Method: "GET", Path: "/projects/{projectID}/clusters", Access: accessPerm, Perm: authz.EnvironmentManage, Project: "projectID", MCP: mcpRead, Handler: s.environmentClusters},
		{Method: "POST", Path: "/projects/{projectID}/environments", Access: accessPerm, Perm: authz.EnvironmentManage, Project: "projectID", MCP: mcpWrite, Handler: s.createEnvironment},
		{Method: "DELETE", Path: envPath, Access: accessPerm, Perm: authz.EnvironmentManage, Project: "projectID", Handler: s.deleteEnvironment},
		{Method: "PUT", Path: envPath + "/layout", Access: accessPerm, Perm: authz.AppWrite, Project: "projectID", Handler: s.saveLayout},
		{Method: "GET", Path: envPath + "/events", Access: accessPerm, Perm: authz.AppRead, Project: "projectID", Handler: s.environmentEvents},
		{Method: "GET", Path: envPath + "/changes", Access: accessPerm, Perm: authz.AppRead, Project: "projectID", MCP: mcpRead, Handler: s.listChanges},
		{Method: "POST", Path: appPath + "/discard", Access: accessPerm, Perm: authz.AppWrite, Project: "projectID", MCP: mcpWrite, Handler: s.discardChanges},
		// The whole Observability view takes app:observability: its logs and spans can carry request data.
		{Method: "GET", Path: envPath + "/observability/status", Access: accessPerm, Perm: authz.AppObservability, Project: "projectID", MCP: mcpRead, Handler: s.observabilityStatus},
		{Method: "GET", Path: envPath + "/observability/red", Access: accessPerm, Perm: authz.AppObservability, Project: "projectID", MCP: mcpRead, Handler: s.observabilityRed},
		{Method: "GET", Path: envPath + "/observability/deployments", Access: accessPerm, Perm: authz.AppObservability, Project: "projectID", Handler: s.observabilityDeployments},
		{Method: "GET", Path: envPath + "/observability/logs", Access: accessPerm, Perm: authz.AppObservability, Project: "projectID", MCP: mcpRead, Handler: s.observabilityLogs},
		{Method: "GET", Path: envPath + "/observability/usage", Access: accessPerm, Perm: authz.AppObservability, Project: "projectID", Handler: s.observabilityUsage}, // ?app=&range=
		{Method: "GET", Path: envPath + "/observability/traces", Access: accessPerm, Perm: authz.AppObservability, Project: "projectID", MCP: mcpRead, Handler: s.observabilityTraces},
		{Method: "GET", Path: envPath + "/observability/traces/{traceID}", Access: accessPerm, Perm: authz.AppObservability, Project: "projectID", MCP: mcpRead, Handler: s.observabilityTrace},
		// Alerts are read with the view; acknowledging and tuning them takes app:alerts-write, which app:write includes.
		{Method: "GET", Path: envPath + "/alerts", Access: accessPerm, Perm: authz.AppObservability, Project: "projectID", MCP: mcpRead, Handler: s.listAlerts},
		{Method: "POST", Path: envPath + "/alerts/{alertID}/acknowledge", Access: accessPerm, Perm: authz.AppAlertsWrite, Project: "projectID", MCP: mcpWrite, Handler: s.acknowledgeAlert},
		{Method: "POST", Path: envPath + "/alerts/{alertID}/disable", Access: accessPerm, Perm: authz.AppAlertsWrite, Project: "projectID", Handler: s.disableAlert},
		{Method: "DELETE", Path: envPath + "/alert-silences/{silenceID}", Access: accessPerm, Perm: authz.AppAlertsWrite, Project: "projectID", Handler: s.enableAlert},
		{Method: "GET", Path: envPath + "/alert-rules", Access: accessPerm, Perm: authz.AppObservability, Project: "projectID", Handler: s.getAlertRules},
		{Method: "PUT", Path: envPath + "/alert-rules", Access: accessPerm, Perm: authz.AppAlertsWrite, Project: "projectID", Handler: s.setAlertRules},
		{Method: "POST", Path: envPath + "/alert-rules/custom", Access: accessPerm, Perm: authz.AppAlertsWrite, Project: "projectID", Handler: s.createCustomAlertRule},
		{Method: "PUT", Path: envPath + "/alert-rules/custom/{ruleID}", Access: accessPerm, Perm: authz.AppAlertsWrite, Project: "projectID", Handler: s.updateCustomAlertRule},
		{Method: "DELETE", Path: envPath + "/alert-rules/custom/{ruleID}", Access: accessPerm, Perm: authz.AppAlertsWrite, Project: "projectID", Handler: s.deleteCustomAlertRule},
		{Method: "POST", Path: envPath + "/deploy", Access: accessPerm, Perm: authz.AppDeploy, Project: "projectID", MCP: mcpWrite, Handler: s.deployEnvironment},
		{Method: "DELETE", Path: envPath + "/held-deploys/{heldID}", Access: accessPerm, Perm: authz.AppDeploy, Project: "projectID", Handler: s.cancelHeldDeploy}, // Calls off a deploy that waits for a scan
		{Method: "GET", Path: appPath + "/manifests", Access: accessPerm, Perm: authz.ManifestRead, Project: "projectID", Handler: s.appManifests},
		{Method: "GET", Path: envPath + "/apps", Access: accessPerm, Perm: authz.AppRead, Project: "projectID", MCP: mcpRead, Handler: s.listApps},
		{Method: "POST", Path: envPath + "/templates/{templateID}/deploy", Access: accessPerm, Perm: authz.AppWrite, Project: "projectID", MCP: mcpWrite, Handler: s.deployTemplate}, // And the template's use grant
		{Method: "GET", Path: envPath + "/template-instances/{instanceID}/upgrade", Access: accessPerm, Perm: authz.AppRead, Project: "projectID", Handler: s.templateUpgrade},
		{Method: "POST", Path: envPath + "/template-instances/{instanceID}/upgrade", Access: accessPerm, Perm: authz.AppWrite, Project: "projectID", Handler: s.upgradeTemplate},
		{Method: "POST", Path: envPath + "/template-instances/{instanceID}/dismiss", Access: accessPerm, Perm: authz.AppWrite, Project: "projectID", Handler: s.dismissTemplateNotice},
		{Method: "POST", Path: envPath + "/template-instances/{instanceID}/ungroup", Access: accessPerm, Perm: authz.AppWrite, Project: "projectID", Handler: s.ungroupTemplateInstance},
		{Method: "POST", Path: envPath + "/apps", Access: accessPerm, Perm: authz.AppWrite, Project: "projectID", MCP: mcpWrite, Handler: s.createApp},
		// The Git servers, projects and repos to pick from when adding a repo app. Never their secrets.
		{Method: "GET", Path: envPath + "/git-sources", Access: accessPerm, Perm: authz.AppWrite, Project: "projectID", Handler: s.listGitSources},
		{Method: "GET", Path: envPath + "/git-sources/{connectionID}/owners", Access: accessPerm, Perm: authz.AppWrite, Project: "projectID", Handler: s.listGitSourceOwners},
		{Method: "GET", Path: envPath + "/git-sources/{connectionID}/repos", Access: accessPerm, Perm: authz.AppWrite, Project: "projectID", Handler: s.listGitSourceRepos},
		{Method: "GET", Path: envPath + "/git-sources/{connectionID}/dockerfile", Access: accessPerm, Perm: authz.AppWrite, Project: "projectID", Handler: s.checkGitSourceDockerfile},
		{Method: "PUT", Path: appPath, Access: accessPerm, Perm: authz.AppWrite, Project: "projectID", Handler: s.updateApp},
		{Method: "PATCH", Path: appPath, Access: accessPerm, Perm: authz.AppWrite, Project: "projectID", MCP: mcpWrite, Handler: s.patchApp}, // Some settings; keeps the rest
		{Method: "POST", Path: appPath + "/duplicate", Access: accessPerm, Perm: authz.AppWrite, Project: "projectID", Handler: s.duplicateApp},
		{Method: "PUT", Path: envPath + "/connections", Access: accessPerm, Perm: authz.AppWrite, Project: "projectID", Handler: s.setConnection}, // Both apps' network rules at once
		{Method: "DELETE", Path: envPath + "/connections", Access: accessPerm, Perm: authz.AppWrite, Project: "projectID", Handler: s.removeConnection},
		{Method: "PUT", Path: appPath + "/network", Access: accessPerm, Perm: authz.AppWrite, Project: "projectID", MCP: mcpWrite, Handler: s.updateAppNetwork},
		{Method: "DELETE", Path: appPath, Access: accessPerm, Perm: authz.AppDelete, Project: "projectID", Handler: s.deleteApp},
		{Method: "GET", Path: envPath + "/deleted-apps", Access: accessPerm, Perm: authz.AppRead, Project: "projectID", Handler: s.listDeletedApps},
		{Method: "POST", Path: envPath + "/deleted-apps/{appID}/restore", Access: accessPerm, Perm: authz.AppDelete, Project: "projectID", Handler: s.restoreApp},
		{Method: "POST", Path: envPath + "/delete-apps", Access: accessPerm, Perm: authz.AppDelete, Project: "projectID", Handler: s.deleteApps},
		{Method: "POST", Path: envPath + "/restore-apps", Access: accessPerm, Perm: authz.AppDelete, Project: "projectID", Handler: s.restoreApps},
		{Method: "POST", Path: appPath + "/deploy", Access: accessPerm, Perm: authz.AppDeploy, Project: "projectID", MCP: mcpWrite, Handler: s.deployApp},
		{Method: "GET", Path: appPath + "/deployments", Access: accessPerm, Perm: authz.AppRead, Project: "projectID", MCP: mcpRead, Handler: s.listDeployments},
		{Method: "GET", Path: appPath + "/deployments/{deploymentID}/diff", Access: accessPerm, Perm: authz.AppRead, Project: "projectID", Handler: s.deploymentDiff},
		{Method: "GET", Path: appPath + "/volume/usage", Access: accessPerm, Perm: authz.AppRead, Project: "projectID", Handler: s.volumeUsage},               // ?range=1h|3h|24h|7d
		{Method: "GET", Path: appPath + "/deploy-steps", Access: accessPerm, Perm: authz.AppRead, Project: "projectID", MCP: mcpRead, Handler: s.deploySteps}, // ?deployment=, ?run= or ?build=
		{Method: "GET", Path: appPath + "/builds", Access: accessPerm, Perm: authz.AppRead, Project: "projectID", MCP: mcpRead, Handler: s.listBuilds},
		{Method: "PUT", Path: appPath + "/repo", Access: accessPerm, Perm: authz.AppWrite, Project: "projectID", MCP: mcpWrite, Handler: s.updateRepo},
		{Method: "PUT", Path: appPath + "/auto-deploy", Access: accessPerm, Perm: authz.AppWrite, Project: "projectID", Handler: s.setAutoDeploy},
		{Method: "GET", Path: appPath + "/auto-deploy/check", Access: accessPerm, Perm: authz.AppWrite, Project: "projectID", Handler: s.checkAutoDeployNow},
		{Method: "POST", Path: appPath + "/builds", Access: accessPerm, Perm: authz.AppDeploy, Project: "projectID", Handler: s.startBuild},
		{Method: "GET", Path: appPath + "/base-update", Access: accessPerm, Perm: authz.AppRead, Project: "projectID", MCP: mcpRead, Handler: s.getBaseUpdate},
		{Method: "PUT", Path: appPath + "/base-update", Access: accessPerm, Perm: authz.AppWrite, Project: "projectID", Handler: s.setBaseUpdate}, // When updates come by themselves
		{Method: "PUT", Path: appPath + "/automatic-rebuild", Access: accessPerm, Perm: authz.AppWrite, Project: "projectID", Handler: s.setAutomaticRebuild},
		{Method: "POST", Path: appPath + "/base-update", Access: accessPerm, Perm: authz.AppDeploy, Project: "projectID", MCP: mcpWrite, Handler: s.startBaseUpdate}, // Replaces the OS packages under the running image
		{Method: "GET", Path: appPath + "/security", Access: accessPerm, Perm: authz.AppRead, Project: "projectID", Handler: s.appSecurity},
		{Method: "GET", Path: appPath + "/security/gate", Access: accessPerm, Perm: authz.AppRead, Project: "projectID", Handler: s.appGateCheck},
		{Method: "GET", Path: appPath + "/security-gate", Access: accessPerm, Perm: authz.AppRead, Project: "projectID", Handler: s.getSecurityGate},
		{Method: "PUT", Path: appPath + "/security-gate", Access: accessPerm, Perm: authz.EnvironmentSecurity, Project: "projectID", Handler: s.setSecurityGate},
		{Method: "GET", Path: appPath + "/security/ignores", Access: accessPerm, Perm: authz.AppRead, Project: "projectID", Handler: s.listFindingIgnores},
		{Method: "POST", Path: appPath + "/security/ignores", Access: accessPerm, Perm: authz.EnvironmentSecurity, Project: "projectID", Handler: s.ignoreFinding},
		{Method: "DELETE", Path: appPath + "/security/ignores/{ignoreID}", Access: accessPerm, Perm: authz.EnvironmentSecurity, Project: "projectID", Handler: s.unignoreFinding},
		{Method: "POST", Path: appPath + "/security/scan", Access: accessPerm, Perm: authz.AppDeploy, Project: "projectID", Handler: s.scanAppNow},
		{Method: "GET", Path: appPath + "/builds/{buildID}/findings", Access: accessPerm, Perm: authz.AppRead, Project: "projectID", Handler: s.listBuildFindings},
		{Method: "POST", Path: appPath + "/builds/{buildID}/stop", Access: accessPerm, Perm: authz.AppDeploy, Project: "projectID", Handler: s.stopBuild},
		{Method: "POST", Path: appPath + "/builds/{buildID}/restart", Access: accessPerm, Perm: authz.AppDeploy, Project: "projectID", Handler: s.restartBuild},
		{Method: "GET", Path: appPath + "/logs", Access: accessPerm, Perm: authz.AppObservability, Project: "projectID", Handler: s.appLogs},
		{Method: "GET", Path: appPath + "/logs/tail", Access: accessPerm, Perm: authz.AppObservability, Project: "projectID", MCP: mcpRead, Handler: s.appLogsTail}, // The latest lines, not a stream
		{Method: "POST", Path: appPath + "/rollout/promote", Access: accessPerm, Perm: authz.AppDeploy, Project: "projectID", MCP: mcpWrite, Handler: s.promoteRollout},
		{Method: "POST", Path: appPath + "/rollout/abort", Access: accessPerm, Perm: authz.AppDeploy, Project: "projectID", Handler: s.abortRollout},
		{Method: "POST", Path: appPath + "/rollback", Access: accessPerm, Perm: authz.AppDeploy, Project: "projectID", MCP: mcpWrite, Handler: s.rollback},
		{Method: "POST", Path: appPath + "/restart", Access: accessPerm, Perm: authz.AppDeploy, Project: "projectID", MCP: mcpWrite, Handler: s.restartApp},
		{Method: "POST", Path: appPath + "/stop", Access: accessPerm, Perm: authz.AppDeploy, Project: "projectID", MCP: mcpWrite, Handler: s.stopApp},
		{Method: "POST", Path: appPath + "/start", Access: accessPerm, Perm: authz.AppDeploy, Project: "projectID", MCP: mcpWrite, Handler: s.startApp},
		{Method: "GET", Path: envPath + "/requests", Access: accessPerm, Perm: authz.AppRead, Project: "projectID", MCP: mcpRead, Handler: s.listDeployRequests},
		{Method: "POST", Path: envPath + "/requests/{requestID}/approve", Access: accessPerm, Perm: authz.AppApprove, Project: "projectID", Handler: s.approveDeploy},
		{Method: "POST", Path: envPath + "/requests/{requestID}/reject", Access: accessPerm, Perm: authz.AppApprove, Project: "projectID", Handler: s.rejectDeploy},
		{Method: "PUT", Path: envPath + "/approval", Access: accessPerm, Perm: authz.EnvironmentManage, Project: "projectID", Handler: s.setApproval},
		{Method: "GET", Path: envPath + "/advisory", Access: accessPerm, Perm: authz.AppRead, Project: "projectID", Handler: s.environmentAdvisory},
		{Method: "GET", Path: envPath + "/pr-environments", Access: accessPerm, Perm: authz.AppRead, Project: "projectID", Handler: s.getPRRule},
		{Method: "PUT", Path: envPath + "/pr-environments", Access: accessPerm, Perm: authz.EnvironmentManage, Project: "projectID", Handler: s.setPRRule},
		{Method: "PATCH", Path: appPath + "/variables", Access: accessPerm, Perm: authz.AppWrite, Project: "projectID", MCP: mcpWrite, Handler: s.changeVariables},
		{Method: "GET", Path: appPath + "/secrets", Access: accessPerm, Perm: authz.AppRead, Project: "projectID", Handler: s.listSecrets},
		{Method: "PUT", Path: appPath + "/secrets/{name}", Access: accessPerm, Perm: authz.SecretWrite, Project: "projectID", Handler: s.putSecret},
		{Method: "DELETE", Path: appPath + "/secrets/{name}", Access: accessPerm, Perm: authz.SecretWrite, Project: "projectID", Handler: s.deleteSecret},

		{Method: "GET", Path: "/audit", Access: accessPerm, Perm: authz.AuditRead, Handler: s.listAudit},
		{Method: "GET", Path: "/audit/integrity", Access: accessPerm, Perm: authz.AuditRead, Handler: s.auditIntegrity},
		{Method: "GET", Path: "/audit/filters", Access: accessPerm, Perm: authz.AuditRead, Handler: s.auditFilters},
	}
}

// Run does background work until ctx ends, then closes agent connections.
func (s *Server) Run(ctx context.Context) {
	go s.RefreshClusterBundles(ctx)
	go s.CleanSessions(ctx)
	go s.RunBuilds(ctx)
	go s.RunScans(ctx)
	go s.RunRollouts(ctx)
	go s.RunDeployRuns(ctx)
	go s.RunWebhooks(ctx)
	go s.RunAutoDeploy(ctx)
	go s.RunRegistryRefresh(ctx)
	go s.RunImageSizes(ctx)
	go s.RunBaseImages(ctx)
	go s.PurgeDeletedApps(ctx)
	go s.RunPREnvironments(ctx)
	go s.RunAlerts(ctx)
	s.hub.listen(ctx, s.pool)
	close(s.done)
}

func (s *Server) Handler() http.Handler {
	r := chi.NewRouter()
	r.Use(s.requestContext)
	r.Get("/healthz", func(w http.ResponseWriter, req *http.Request) {
		if err := s.pool.Ping(req.Context()); err != nil {
			writeError(w, http.StatusServiceUnavailable, "unavailable", "database is unreachable")
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	api := chi.NewRouter()
	api.NotFound(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "not found")
	})
	for _, rt := range s.Routes() {
		api.Method(rt.Method, rt.Path, s.guard(rt))
	}
	s.apiMux = api
	r.Mount("/api/v1", api)
	s.mountMCP(r)
	return r
}

func (s *Server) requestContext(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := uuid.NewString()
		w.Header().Set("X-Request-Id", id)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
		ua := r.UserAgent()
		if strings.HasPrefix(strings.ToLower(ua), "mcp/") {
			ua = "claimed " + ua // "mcp/" marks records made through an MCP connection; only dispatch sets it
		}
		client := s.clientIP(r)
		ctx := audit.WithMeta(r.Context(), audit.Meta{RequestID: id, IP: client, UserAgent: truncate(ua, 512)})
		// Every line logged with this context carries the request's ID.
		ctx, info := withRequestInfo(obs.WithRequestID(ctx, id))
		r = r.WithContext(ctx)
		stream := isStream(r)
		var span trace.Span
		if !stream && r.URL.Path != "/healthz" {
			ctx, span = s.startRequest(r, false)
			span.SetAttributes(attribute.String("aduana.request.id", id))
			r = r.WithContext(ctx)
		}
		if isEventStream(r) {
			s.own.eventStreams.Add(ctx, 1)
			defer s.own.eventStreams.Add(context.WithoutCancel(ctx), -1)
		}
		sw := &statusWriter{ResponseWriter: w}
		started := time.Now()
		defer func() {
			s.endRequest(r, span, sw, started, stream)
			logRequest(r, sw, info, client, started)
		}()
		next.ServeHTTP(sw, r)
	})
}

// parseIP reads an X-Forwarded-For entry, which some proxies write with a port. It returns
// "" when the entry isn't an address.
func parseIP(s string) string {
	s = strings.TrimSpace(s)
	if a, err := netip.ParseAddr(s); err == nil {
		return a.WithZone("").String()
	}
	if a, err := netip.ParseAddrPort(s); err == nil {
		return a.Addr().WithZone("").String()
	}
	return ""
}

// clientIP is the address the outermost trusted proxy saw. Each of our proxies adds one
// entry on the right, so with two of them it's the second from the right. Anything further
// left came from the client, who can write what they like there. A request with fewer
// entries skipped a proxy, and its first entry was still added by one of ours.
func (s *Server) clientIP(r *http.Request) string {
	if s.cfg.TrustProxyHeaders {
		if xff := strings.Join(r.Header.Values("X-Forwarded-For"), ","); xff != "" {
			parts := strings.Split(xff, ",")
			// Whoever skipped the outer proxy wrote this entry, so it may not be an address.
			// The last one always is: the proxy next to us added it.
			for _, i := range []int{max(0, len(parts)-max(1, s.cfg.TrustedProxyCount)), len(parts) - 1} {
				if ip := parseIP(parts[i]); ip != "" {
					return ip
				}
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

type session struct {
	store.Session
	Token string
	User  store.User
}

type sessionKey struct{}

func sessionFrom(ctx context.Context) *session {
	v, _ := ctx.Value(sessionKey{}).(*session)
	return v
}

func actorFor(u store.User) audit.Actor {
	id := u.ID
	return audit.Actor{Type: "user", ID: &id, Label: fmt.Sprintf("%s <%s>", u.DisplayName, u.Email)}
}

// loadSession resolves the cookie to a live session for an enabled user, or nil.
func (s *Server) loadSession(r *http.Request) (*session, error) {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return nil, nil
	}
	row, err := s.q.GetSessionByHash(r.Context(), secure.HashToken(c.Value))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	u, err := s.q.GetUser(r.Context(), row.UserID)
	if err != nil {
		return nil, err
	}
	if !liveUser(u) {
		return nil, nil // Disabled, or no role since the IdP stopped mapping one
	}
	return &session{Session: row, Token: c.Value, User: u}, nil
}

// guard applies a route's access rule. It is the only way a route reaches a handler.
func (s *Server) guard(rt Route) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mutating := r.Method != http.MethodGet && r.Method != http.MethodHead
		want, what := "application/json", "send JSON"
		if rt.Form {
			want, what = "application/x-www-form-urlencoded", "send a form"
		}
		if mutating && r.ContentLength != 0 && !strings.HasPrefix(r.Header.Get("Content-Type"), want) {
			writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", what)
			return
		}
		if p := principalFrom(r.Context()); p != nil {
			s.guardMCP(w, r, rt, p)
			return
		}
		if rt.Limit != "" && !s.limitAllows(rt.Limit, r) {
			s.tooMany(w)
			return
		}
		if rt.Access == accessPublic {
			rt.Handler(w, r)
			return
		}
		sess, err := s.loadSession(r)
		if err != nil {
			s.internal(w, r, err)
			return
		}
		if sess == nil {
			writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in to continue")
			return
		}
		ctx := audit.WithActor(context.WithValue(r.Context(), sessionKey{}, sess), actorFor(sess.User))
		noteUser(ctx, sess.User.ID.String())
		r = r.WithContext(ctx)
		if mutating && !s.keys.CheckCSRF(sess.Token, r.Header.Get("X-CSRF-Token")) {
			writeError(w, http.StatusForbidden, "csrf", "missing or invalid CSRF token")
			return
		}
		if (rt.Access == accessPerm || rt.Access == accessProject) && !s.permitted(w, r, rt, sess) {
			return
		}
		rt.Handler(w, r)
	})
}

// permitted checks a route's permission. Within a project, someone who can't see the
// project gets a 404, so project IDs don't leak. When the URL names an environment, a
// permission limited to some environments must cover it.
func (s *Server) permitted(w http.ResponseWriter, r *http.Request, rt Route, sess *session) bool {
	var project *uuid.UUID
	if rt.Project != "" {
		id, err := uuid.Parse(chi.URLParam(r, rt.Project))
		if err != nil {
			writeError(w, http.StatusNotFound, "not_found", "not found")
			return false
		}
		project = &id // Scope comes from the resource in the URL, never from the body.
	}
	ctx := r.Context()
	eff, err := authz.Load(ctx, s.q, sess.UserID)
	if err != nil {
		s.internal(w, r, err)
		return false
	}
	allowed, hidden := false, false
	switch {
	case project == nil:
		allowed = eff.Can(rt.Perm, nil)
	case !eff.CanSee(*project):
		hidden = true
	case rt.Access == accessProject:
		allowed = true
	case authz.EnvScoped(rt.Perm) && chi.URLParam(r, "environmentID") != "":
		envID, err := uuid.Parse(chi.URLParam(r, "environmentID"))
		if err != nil {
			writeError(w, http.StatusNotFound, "not_found", "not found")
			return false
		}
		name, err := s.q.EnvironmentName(ctx, store.EnvironmentNameParams{ID: envID, ProjectID: *project})
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "not_found", "not found")
			return false
		}
		if err != nil {
			s.internal(w, r, err)
			return false
		}
		allowed = eff.CanIn(rt.Perm, *project, name)
	default:
		allowed = eff.Can(rt.Perm, project)
	}
	if allowed {
		return true
	}
	ev := audit.Event{
		Action: "access.denied", TargetType: "route", TargetID: rt.Method + " " + rt.Path, ProjectID: project,
		Changes: map[string]any{"permission": rt.Perm},
	}
	if err := s.audit.Deny(ctx, ev); err != nil {
		s.internal(w, r, err)
		return false
	}
	if hidden {
		writeError(w, http.StatusNotFound, "not_found", "not found")
	} else {
		writeError(w, http.StatusForbidden, "forbidden", authz.Denied(rt.Perm))
	}
	return false
}

// apiError is an expected failure with a message safe to show the user.
type apiError struct {
	Status  int
	Code    string
	Message string
}

func (e *apiError) Error() string { return e.Message }

func badRequest(msg string) *apiError { return &apiError{http.StatusBadRequest, "invalid", msg} }
func conflict(msg string) *apiError   { return &apiError{http.StatusConflict, "conflict", msg} }
func forbidden(msg string) *apiError  { return &apiError{http.StatusForbidden, "forbidden", msg} }

var errNotFound = &apiError{http.StatusNotFound, "not_found", "not found"}

// fail writes err as a response, mapping known database errors.
func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	var ae *apiError
	var he *gateAppError
	var pe *pgconn.PgError
	switch {
	case errors.As(err, &he):
		writeJSON(w, http.StatusConflict, map[string]any{"error": map[string]string{
			"code": "security_gate", "reason": he.reason, "appId": he.appID.String(), "message": he.apiError.Message}})
	case errors.As(err, &ae):
		writeError(w, ae.Status, ae.Code, ae.Message)
	case errors.Is(err, pgx.ErrNoRows):
		writeError(w, http.StatusNotFound, "not_found", "not found")
	case errors.As(err, &pe) && pe.Code == "23505":
		writeError(w, http.StatusConflict, "conflict", "that name is already taken")
	case errors.As(err, &pe) && (pe.Code == "23503" || pe.Code == "23001"):
		writeError(w, http.StatusConflict, "conflict", "other items still depend on this. Delete them first")
	default:
		s.internal(w, r, err)
	}
}

func (s *Server) internal(w http.ResponseWriter, r *http.Request, err error) {
	slog.ErrorContext(r.Context(), "request failed", "method", r.Method, "path", r.URL.Path, "error", err)
	writeError(w, http.StatusInternalServerError, "internal", "something went wrong")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}

func decode(r *http.Request, v any) error {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return badRequest("the request body is not valid")
	}
	return nil
}

func pathUUID(r *http.Request, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, name))
	if err != nil {
		return uuid.Nil, errNotFound
	}
	return id, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
