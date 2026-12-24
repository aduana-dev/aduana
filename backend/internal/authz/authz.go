// Package authz defines roles and the permission catalog, and answers access questions.
//
// Access has two layers. A user's role decides what they may do in Aduana itself, such as
// managing clusters. Admins define roles; admin and user are built in. Teams decide project access: a project
// has teams, and each member of a team holds their own project permissions in that
// team's projects, each optionally limited to some environments by name. An environment
// may set the permissions a team or one person holds in it, replacing what they'd hold
// there otherwise. A role may reach every project, and whoever created a project holds
// every project permission in it.
package authz

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"aduana/backend/internal/store"
)

type Permission string

const (
	// Global permissions, granted by role.
	ProjectCreate       Permission = "project:create"
	TeamCreate          Permission = "team:create"
	TeamManage          Permission = "team:manage"
	GitConnect          Permission = "git:connect"
	ClusterRead         Permission = "cluster:read"
	ClusterManage       Permission = "cluster:manage"
	RegistryManage      Permission = "registry:manage"
	NetworkDestinations Permission = "network:destinations"
	AuditRead           Permission = "audit:read"
	UserManage          Permission = "user:manage"
	RoleManage          Permission = "role:manage"
	TemplateCreate      Permission = "template:create"
	DomainManage        Permission = "domain:manage"
	ManifestRead        Permission = "manifest:read"
	AnalyticsOverview   Permission = "analytics:overview"
	AnalyticsSecurity   Permission = "analytics:security"
	AnalyticsAdvisory   Permission = "analytics:advisory"
	AnalyticsActivity   Permission = "analytics:activity"
	AnalyticsImages     Permission = "analytics:images"
	AnalyticsDomains    Permission = "analytics:domains"
	LogMasking          Permission = "logs:masking"
	FeedbackManage      Permission = "feedback:manage"

	// Project permissions, granted to team members.
	ProjectDelete       Permission = "project:delete"
	ProjectTeams        Permission = "project:teams"
	EnvironmentManage   Permission = "environment:manage"
	EnvironmentSecurity Permission = "environment:security"
	EnvironmentWebhooks Permission = "environment:webhooks"
	AppRead             Permission = "app:read"
	AppWrite            Permission = "app:write"
	AppDelete           Permission = "app:delete"
	AppDeploy           Permission = "app:deploy"
	AppApprove          Permission = "app:approve"
	AppObservability    Permission = "app:observability"
	AppAlertsWrite      Permission = "app:alerts-write"
	SecretWrite         Permission = "secret:write"
)

type Scope string

const (
	ScopeProject Scope = "project"
	ScopeGlobal  Scope = "global"
)

type Definition struct {
	Name  Permission `json:"name"`
	Scope Scope      `json:"scope"`
	// EnvScoped project permissions may be limited to some environments.
	EnvScoped   bool   `json:"envScoped"`
	Description string `json:"description"`
}

// Catalog lists every permission. It lives in code because each one must be enforced by code.
var Catalog = []Definition{
	{ProjectCreate, ScopeGlobal, false, "Create projects"},
	{TeamCreate, ScopeGlobal, false, "Create teams"},
	{TeamManage, ScopeGlobal, false, "Manage every team"},
	{GitConnect, ScopeGlobal, false, "Connect Git repositories"},
	{ClusterRead, ScopeGlobal, false, "See clusters"},
	{ClusterManage, ScopeGlobal, false, "Register and manage clusters"},
	{RegistryManage, ScopeGlobal, false, "Manage container registries"},
	{NetworkDestinations, ScopeGlobal, false, "Manage named network destinations"},
	{AuditRead, ScopeGlobal, false, "Read the audit log"},
	{UserManage, ScopeGlobal, false, "Enable and disable users"},
	{RoleManage, ScopeGlobal, false, "Define roles and change who holds them (admin only)"},
	{TemplateCreate, ScopeGlobal, false, "Create templates in the marketplace"},
	{DomainManage, ScopeGlobal, false, "Manage domains and approve endpoints on them"},
	{ManifestRead, ScopeGlobal, false, "See the Kubernetes objects aduana deploys for an app, in projects the role reaches"},
	{AnalyticsOverview, ScopeGlobal, false, "See the Analytics overview: project stats and deployments, for projects you can see"},
	{AnalyticsSecurity, ScopeGlobal, false, "See Analytics › Security: vulnerabilities, secrets and ignored findings, for projects you can see"},
	{AnalyticsAdvisory, ScopeGlobal, false, "See Analytics › Advisory, for projects you can see"},
	{AnalyticsActivity, ScopeGlobal, false, "See Analytics › Activity, for projects you can see"},
	{AnalyticsImages, ScopeGlobal, false, "See Analytics › Images: which images every project's apps run, and their sizes"},
	{AnalyticsDomains, ScopeGlobal, false, "See Analytics › Domains: every project's endpoints under each domain"},
	{LogMasking, ScopeGlobal, false, "Add and change the patterns that mask secrets in every app's logs"},
	{FeedbackManage, ScopeGlobal, false, "Move feedback between Open, Planned and Done, decline it, or delete it"},

	{ProjectDelete, ScopeProject, false, "Delete the project"},
	{ProjectTeams, ScopeProject, false, "Choose which teams work on the project, and who has access to each environment"},
	{EnvironmentManage, ScopeProject, true, "Create and delete environments, and set approvals"},
	{EnvironmentSecurity, ScopeProject, true, "Change apps' security gates and ignore their findings"},
	{EnvironmentWebhooks, ScopeProject, true, "Manage an environment's deploy webhooks"},
	{AppRead, ScopeProject, true, "See apps"},
	{AppWrite, ScopeProject, true, "Create and change apps, including their network policies"},
	{AppDelete, ScopeProject, true, "Delete apps"},
	{AppDeploy, ScopeProject, true, "Deploy apps"},
	{AppApprove, ScopeProject, true, "Approve deploy requests"},
	{AppObservability, ScopeProject, true, "Read apps' live logs, and see the Observability view: metrics, stored logs and traces"},
	{AppAlertsWrite, ScopeProject, true, "Acknowledge alerts and change alert rules (app:write includes this)"},
	{SecretWrite, ScopeProject, true, "Set app secrets"},
}

type Role string

// Two roles are fixed by code. Every other role, platform included, is defined in the
// database by admins.
const (
	// RoleAdmin holds every permission and reaches every project, whatever its row says.
	RoleAdmin Role = "admin"
	// RoleUser is the base role: own projects and their teams' projects.
	RoleUser Role = "user"
)

// includedIn names the permission that carries another along: whoever may change apps
// may also tune their alerts.
var includedIn = map[Permission]Permission{AppAlertsWrite: AppWrite}

// Reserved permissions belong to admin alone and can't be given to another role, so no
// role but admin can grant itself more.
func Reserved(p Permission) bool { return p == RoleManage }

// Assignable reports whether a role may be given p.
func Assignable(name string) bool {
	d, ok := define(Permission(name))
	return ok && d.Scope == ScopeGlobal && !Reserved(d.Name)
}

// RolePermissions is what a role row grants: its assignable permissions in catalog
// order, or every global permission for admin.
func RolePermissions(r store.Role) []Permission {
	out := []Permission{}
	for _, d := range Catalog {
		if d.Scope != ScopeGlobal {
			continue
		}
		if Role(r.Name) == RoleAdmin || (Assignable(string(d.Name)) && slices.Contains(r.Permissions, string(d.Name))) {
			out = append(out, d.Name)
		}
	}
	return out
}

// RoleReachesAll reports whether a role reaches every project with every project permission.
func RoleReachesAll(r store.Role) bool { return Role(r.Name) == RoleAdmin || r.AllProjects }

func define(p Permission) (Definition, bool) {
	for _, d := range Catalog {
		if d.Name == p {
			return d, true
		}
	}
	return Definition{}, false
}

// Denied is the message shown when a user lacks p.
func Denied(p Permission) string {
	if d, ok := define(p); ok {
		return fmt.Sprintf("you don't have permission to do this: it needs %q (%s)", d.Description, p)
	}
	return "you don't have permission to do this"
}

// Known reports whether name is in the catalog.
func Known(name string) bool {
	_, ok := define(Permission(name))
	return ok
}

// ProjectPermission reports whether name is a permission a team member may hold.
func ProjectPermission(name string) bool {
	d, ok := define(Permission(name))
	return ok && d.Scope == ScopeProject
}

// EnvScoped reports whether p may be limited to some environments.
func EnvScoped(p Permission) bool {
	d, _ := define(p)
	return d.EnvScoped
}

// envSet is where a permission applies: every environment, or the named ones.
type envSet struct {
	all   bool
	names map[string]struct{}
}

func (s *envSet) add(names []string) {
	if len(names) == 0 {
		s.all = true
		return
	}
	for _, n := range names {
		s.names[n] = struct{}{}
	}
}

// covers reports whether the set reaches env. A PR environment is covered wherever its
// base environment is.
func (s *envSet) covers(env string) bool {
	if s.all {
		return true
	}
	if _, ok := s.names[env]; ok {
		return true
	}
	base, ok := PRBase(env)
	if !ok {
		return false
	}
	_, ok = s.names[base]
	return ok
}

// PRBase reads which environment a PR environment copies from its name: staging's PR
// environment for #12 is staging-pr-12. Only the system names environments that way, so
// the name can be trusted.
func PRBase(env string) (string, bool) {
	for i := 1; i < len(env); i++ {
		if strings.HasPrefix(env[i:], "-pr-") && len(env) > i+4 && env[i+4] >= '0' && env[i+4] <= '9' {
			return env[:i], true
		}
	}
	return "", false
}

// teamReach is what one of the user's teams gives them in one project.
type teamReach struct {
	onProject bool                    // The team works on the project
	grants    map[Permission]*envSet  // The user's own permissions in the team, while it works on the project
	envs      map[string][]Permission // Access the project's environments set for the team, by name
}

// projectReach is how the user reaches one project through teams and environment access.
type projectReach struct {
	teams map[uuid.UUID]*teamReach
	own   map[string][]Permission // Access environments set for the user, by name
}

func (r *projectReach) team(id uuid.UUID) *teamReach {
	t := r.teams[id]
	if t == nil {
		t = &teamReach{grants: map[Permission]*envSet{}, envs: map[string][]Permission{}}
		r.teams[id] = t
	}
	return t
}

// Effective is what one user may do.
type Effective struct {
	role     Role
	global   map[Permission]bool
	owned    map[uuid.UUID]bool
	projects map[uuid.UUID]*projectReach
	teams    map[uuid.UUID]bool // Team memberships, true for a maintainer
	external bool               // The role reaches every project
}

func (e *Effective) reach(project uuid.UUID) *projectReach {
	r := e.projects[project]
	if r == nil {
		r = &projectReach{teams: map[uuid.UUID]*teamReach{}, own: map[string][]Permission{}}
		e.projects[project] = r
	}
	return r
}

// EnvPermissions keeps the environment-scoped project permissions among names, in
// catalog order. Others grant nothing in an environment's access.
func EnvPermissions(names []string) []Permission {
	out := []Permission{}
	for _, d := range Catalog {
		if d.Scope == ScopeProject && d.EnvScoped && slices.Contains(names, string(d.Name)) {
			out = append(out, d.Name)
		}
	}
	return out
}

// Load computes a user's effective permissions.
func Load(ctx context.Context, q *store.Queries, userID uuid.UUID) (*Effective, error) {
	u, err := q.GetUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	e := &Effective{global: map[Permission]bool{}, owned: map[uuid.UUID]bool{}, projects: map[uuid.UUID]*projectReach{},
		teams: map[uuid.UUID]bool{}}
	if u.Role == nil {
		return e, nil // No role, no access: the IdP maps none of their groups
	}
	created, err := q.ProjectsCreatedBy(ctx, &userID)
	if err != nil {
		return nil, err
	}
	memberships, err := q.UserTeams(ctx, userID)
	if err != nil {
		return nil, err
	}
	onProjects, err := q.UserTeamProjects(ctx, userID)
	if err != nil {
		return nil, err
	}
	rows, err := q.UserProjectGrants(ctx, userID)
	if err != nil {
		return nil, err
	}
	envRows, err := q.UserEnvironmentAccess(ctx, userID)
	if err != nil {
		return nil, err
	}
	roleRow, err := q.GetRole(ctx, *u.Role)
	if err != nil {
		return nil, err
	}
	e.role = Role(*u.Role)
	e.external = RoleReachesAll(roleRow)
	for _, p := range RolePermissions(roleRow) {
		e.global[p] = true
	}
	for _, id := range created {
		e.owned[id] = true
	}
	for _, m := range memberships {
		e.teams[m.TeamID] = m.Maintainer
	}
	for _, r := range onProjects {
		e.reach(r.ProjectID).team(r.TeamID).onProject = true
	}
	for _, r := range rows {
		p := Permission(r.Permission)
		if !ProjectPermission(r.Permission) {
			continue // A permission removed from code grants nothing.
		}
		grants := e.reach(r.ProjectID).team(r.TeamID).grants
		set := grants[p]
		if set == nil {
			set = &envSet{names: map[string]struct{}{}}
			grants[p] = set
		}
		if EnvScoped(p) {
			set.add(r.Environments)
		} else {
			set.all = true
		}
	}
	for _, r := range envRows {
		pr := e.reach(r.ProjectID)
		if r.TeamID == nil {
			pr.own[r.Environment] = EnvPermissions(r.Permissions)
		} else {
			pr.team(*r.TeamID).envs[r.Environment] = EnvPermissions(r.Permissions)
		}
	}
	return e, nil
}

// Role is the user's role.
func (e *Effective) Role() Role { return e.role }

// full reports whether the user holds every project permission in the project.
func (e *Effective) full(project uuid.UUID) bool { return e.external || e.owned[project] }

// accessKey is the name environment access is set under for env: a PR environment
// follows its base environment's.
func accessKey(env string) string {
	if base, ok := PRBase(env); ok {
		return base
	}
	return env
}

// inEnvironment is what the user holds in one environment of a project they don't fully
// hold, among environment-scoped permissions. Access set for the user there replaces
// everything else; otherwise each team gives what the environment sets for it, or, when
// it sets nothing and the team works on the project, the user's own permissions in it.
func (e *Effective) inEnvironment(project uuid.UUID, env string) map[Permission]bool {
	out := map[Permission]bool{}
	r := e.projects[project]
	if r == nil {
		return out
	}
	key := accessKey(env)
	if own, ok := r.own[key]; ok {
		for _, p := range own {
			out[p] = true
		}
		return out
	}
	for _, t := range r.teams {
		if set, ok := t.envs[key]; ok {
			for _, p := range set {
				out[p] = true
			}
			continue
		}
		if !t.onProject {
			continue
		}
		for p, set := range t.grants {
			if EnvScoped(p) && set.covers(env) {
				out[p] = true
			}
		}
	}
	return out
}

// holds reports whether the user holds a project permission somewhere in a project they
// don't fully hold: anywhere for an environment-scoped one.
func (e *Effective) holds(p Permission, project uuid.UUID) bool {
	r := e.projects[project]
	if r == nil {
		return false
	}
	for _, t := range r.teams {
		if t.onProject && t.grants[p] != nil {
			return true
		}
		if !EnvScoped(p) {
			continue
		}
		for _, set := range t.envs {
			if slices.Contains(set, p) {
				return true
			}
		}
	}
	if EnvScoped(p) {
		for _, set := range r.own {
			if slices.Contains(set, p) {
				return true
			}
		}
	}
	return false
}

// Can answers for one permission. For a project permission, a nil project asks whether
// the user holds it in any project, and holding it in some environment counts.
func (e *Effective) Can(p Permission, project *uuid.UUID) bool {
	if wider, ok := includedIn[p]; ok && e.Can(wider, project) {
		return true
	}
	d, ok := define(p)
	if !ok {
		return false
	}
	if d.Scope == ScopeGlobal {
		return e.global[p]
	}
	if project == nil {
		if e.external || len(e.owned) > 0 {
			return true
		}
		for id := range e.projects {
			if e.holds(p, id) {
				return true
			}
		}
		return false
	}
	return e.full(*project) || e.holds(p, *project)
}

// CanIn answers for a project permission in one environment of the project.
func (e *Effective) CanIn(p Permission, project uuid.UUID, env string) bool {
	if wider, ok := includedIn[p]; ok && e.CanIn(wider, project, env) {
		return true
	}
	if e.full(project) || !EnvScoped(p) {
		return e.Can(p, &project)
	}
	return e.inEnvironment(project, env)[p]
}

// CanSee reports whether the user may see a project at all: one of their teams works on
// it, or one of its environments gives them or their team something.
func (e *Effective) CanSee(project uuid.UUID) bool {
	if e.full(project) {
		return true
	}
	r := e.projects[project]
	if r == nil {
		return false
	}
	for _, t := range r.teams {
		if t.onProject {
			return true
		}
		for _, set := range t.envs {
			if len(set) > 0 {
				return true
			}
		}
	}
	for _, set := range r.own {
		if len(set) > 0 {
			return true
		}
	}
	return false
}

// SeesEnvironment reports whether any of the user's permissions apply to an environment.
func (e *Effective) SeesEnvironment(project uuid.UUID, env string) bool {
	return e.full(project) || len(e.inEnvironment(project, env)) > 0
}

// InTeam reports whether the user belongs to a team.
func (e *Effective) InTeam(team uuid.UUID) bool {
	_, ok := e.teams[team]
	return ok
}

// ManagesTeam reports whether the user may change a team's name, members and permissions.
func (e *Effective) ManagesTeam(team uuid.UUID) bool {
	return e.global[TeamManage] || e.teams[team]
}

// ProjectGrant is one permission a user holds in a project, for the UI.
type ProjectGrant struct {
	Name Permission `json:"name"`
	// Environments the permission is limited to. Empty means every environment.
	Environments []string `json:"environments"`
}

// ProjectAccess is what the user holds in one project, for the UI.
type ProjectAccess struct {
	ID          uuid.UUID      `json:"id"`
	Owner       bool           `json:"owner"`
	Permissions []ProjectGrant `json:"permissions"` // From the teams that work on the project
	// What the user holds in the environments whose access settings name them or one of
	// their teams, replacing Permissions there. PR environments follow their base's.
	Environments map[string][]Permission `json:"environments"`
}

// Access is what the UI needs to hide unavailable actions.
type Access struct {
	Role        Role            `json:"role"`
	Permissions []Permission    `json:"permissions"` // Global
	AllProjects bool            `json:"allProjects"`
	Projects    []ProjectAccess `json:"projects"`
	Teams       []uuid.UUID     `json:"teams"`
	Maintains   []uuid.UUID     `json:"maintains"`
}

// Access lists what the user holds.
func (e *Effective) Access() Access {
	a := Access{Role: e.role, Permissions: []Permission{}, AllProjects: e.external, Projects: []ProjectAccess{},
		Teams: []uuid.UUID{}, Maintains: []uuid.UUID{}}
	for _, d := range Catalog {
		if e.global[d.Name] {
			a.Permissions = append(a.Permissions, d.Name)
		}
	}
	ids := map[uuid.UUID]bool{}
	for id := range e.owned {
		ids[id] = true
	}
	for id := range e.projects {
		if e.CanSee(id) {
			ids[id] = true
		}
	}
	for id := range ids {
		pa := ProjectAccess{ID: id, Owner: e.owned[id], Permissions: []ProjectGrant{}, Environments: map[string][]Permission{}}
		r := e.projects[id]
		if r == nil {
			a.Projects = append(a.Projects, pa)
			continue
		}
		for _, d := range Catalog {
			if d.Scope != ScopeProject {
				continue
			}
			var set *envSet
			for _, t := range r.teams {
				if g := t.grants[d.Name]; t.onProject && g != nil {
					if set == nil {
						set = &envSet{names: map[string]struct{}{}}
					}
					set.all = set.all || g.all
					for n := range g.names {
						set.names[n] = struct{}{}
					}
				}
			}
			if set == nil {
				continue
			}
			g := ProjectGrant{Name: d.Name, Environments: []string{}}
			if !set.all {
				for n := range set.names {
					g.Environments = append(g.Environments, n)
				}
				slices.Sort(g.Environments)
			}
			pa.Permissions = append(pa.Permissions, g)
		}
		envs := map[string]bool{}
		for name := range r.own {
			envs[name] = true
		}
		for _, t := range r.teams {
			for name := range t.envs {
				envs[name] = true
			}
		}
		for name := range envs {
			held := []Permission{}
			in := e.inEnvironment(id, name)
			for _, d := range Catalog {
				if in[d.Name] {
					held = append(held, d.Name)
				}
			}
			pa.Environments[name] = held
		}
		a.Projects = append(a.Projects, pa)
	}
	for id, maintainer := range e.teams {
		a.Teams = append(a.Teams, id)
		if maintainer {
			a.Maintains = append(a.Maintains, id)
		}
	}
	return a
}
