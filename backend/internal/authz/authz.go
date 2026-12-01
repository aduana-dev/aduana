// Package authz defines roles and the permission catalog, and answers access questions.
//
// Access has two layers. A user's role decides what they may do in Aduana itself, such as
// managing clusters. Admins define roles; admin and user are built in. Teams decide project access: a project
// has teams, and each member of a team holds their own project permissions in that
// team's projects, each optionally limited to some environments by name. A role may
// reach every project, and whoever created a project holds every project
// permission in it.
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

	// Project permissions, granted to team members.
	ProjectDelete       Permission = "project:delete"
	ProjectTeams        Permission = "project:teams"
	ProjectWebhooks     Permission = "project:webhooks"
	EnvironmentManage   Permission = "environment:manage"
	EnvironmentSecurity Permission = "environment:security"
	AppRead             Permission = "app:read"
	AppWrite            Permission = "app:write"
	AppDelete           Permission = "app:delete"
	AppDeploy           Permission = "app:deploy"
	AppApprove          Permission = "app:approve"
	AppObservability    Permission = "app:observability"
	AppAlertsWrite      Permission = "app:alerts-write"
	AppManifests        Permission = "app:manifests"
	SecretWrite         Permission = "secret:write"
	DomainCustom        Permission = "domain:custom"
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

	{ProjectDelete, ScopeProject, false, "Delete the project"},
	{ProjectTeams, ScopeProject, false, "Choose which teams work on the project"},
	{ProjectWebhooks, ScopeProject, false, "Manage the project's deploy webhooks"},
	{EnvironmentManage, ScopeProject, true, "Create and delete environments, and set approvals"},
	{EnvironmentSecurity, ScopeProject, true, "Turn an environment's security gate on or off"},
	{AppRead, ScopeProject, true, "See apps"},
	{AppWrite, ScopeProject, true, "Create and change apps, including their network policies"},
	{AppDelete, ScopeProject, true, "Delete apps"},
	{AppDeploy, ScopeProject, true, "Deploy apps"},
	{AppApprove, ScopeProject, true, "Approve deploy requests"},
	{AppObservability, ScopeProject, true, "Read apps' live logs, and see the Observability view: metrics, stored logs and traces"},
	{AppAlertsWrite, ScopeProject, true, "Acknowledge alerts and change alert rules (app:write includes this)"},
	{AppManifests, ScopeProject, true, "View rendered manifests"},
	{SecretWrite, ScopeProject, true, "Set app secrets"},
	{DomainCustom, ScopeProject, true, "Add custom domains"},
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

// Effective is what one user may do.
type Effective struct {
	role     Role
	global   map[Permission]bool
	owned    map[uuid.UUID]bool
	member   map[uuid.UUID]bool // Projects reached through a team
	grants   map[uuid.UUID]map[Permission]*envSet
	teams    map[uuid.UUID]bool // Team memberships, true for a maintainer
	external bool               // The role reaches every project
}

// Load computes a user's effective permissions.
func Load(ctx context.Context, q *store.Queries, userID uuid.UUID) (*Effective, error) {
	u, err := q.GetUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	created, err := q.ProjectsCreatedBy(ctx, &userID)
	if err != nil {
		return nil, err
	}
	memberships, err := q.UserTeams(ctx, userID)
	if err != nil {
		return nil, err
	}
	reach, err := q.UserTeamProjects(ctx, userID)
	if err != nil {
		return nil, err
	}
	rows, err := q.UserProjectGrants(ctx, userID)
	if err != nil {
		return nil, err
	}
	e := &Effective{
		global: map[Permission]bool{}, owned: map[uuid.UUID]bool{}, member: map[uuid.UUID]bool{},
		grants: map[uuid.UUID]map[Permission]*envSet{}, teams: map[uuid.UUID]bool{},
	}
	if u.Role == nil {
		return e, nil // No role, no access: the IdP maps none of their groups
	}
	roleRow, err := q.GetRole(ctx, *u.Role)
	if err != nil {
		return nil, err
	}
	e = &Effective{
		role: Role(*u.Role), global: map[Permission]bool{}, owned: map[uuid.UUID]bool{}, member: map[uuid.UUID]bool{},
		grants: map[uuid.UUID]map[Permission]*envSet{}, teams: map[uuid.UUID]bool{},
		external: RoleReachesAll(roleRow),
	}
	for _, p := range RolePermissions(roleRow) {
		e.global[p] = true
	}
	for _, id := range created {
		e.owned[id] = true
	}
	for _, m := range memberships {
		e.teams[m.TeamID] = m.Maintainer
	}
	for _, id := range reach {
		e.member[id] = true
	}
	for _, r := range rows {
		p := Permission(r.Permission)
		if !ProjectPermission(r.Permission) {
			continue // A permission removed from code grants nothing.
		}
		byPerm := e.grants[r.ProjectID]
		if byPerm == nil {
			byPerm = map[Permission]*envSet{}
			e.grants[r.ProjectID] = byPerm
		}
		set := byPerm[p]
		if set == nil {
			set = &envSet{names: map[string]struct{}{}}
			byPerm[p] = set
		}
		if EnvScoped(p) {
			set.add(r.Environments)
		} else {
			set.all = true
		}
	}
	return e, nil
}

// Role is the user's role.
func (e *Effective) Role() Role { return e.role }

// full reports whether the user holds every project permission in the project.
func (e *Effective) full(project uuid.UUID) bool { return e.external || e.owned[project] }

// Can answers for one permission. For a project permission, a nil project asks whether
// the user holds it in any project, and an environment limit counts as holding it.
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
		for _, byPerm := range e.grants {
			if byPerm[p] != nil {
				return true
			}
		}
		return false
	}
	return e.full(*project) || e.grants[*project][p] != nil
}

// CanIn answers for a project permission in one environment of the project.
func (e *Effective) CanIn(p Permission, project uuid.UUID, env string) bool {
	if wider, ok := includedIn[p]; ok && e.CanIn(wider, project, env) {
		return true
	}
	if e.full(project) {
		return e.Can(p, &project)
	}
	set := e.grants[project][p]
	return set != nil && (!EnvScoped(p) || set.covers(env))
}

// CanSee reports whether the user may see a project at all.
func (e *Effective) CanSee(project uuid.UUID) bool {
	return e.full(project) || e.member[project]
}

// SeesEnvironment reports whether any of the user's permissions apply to an environment.
func (e *Effective) SeesEnvironment(project uuid.UUID, env string) bool {
	if e.full(project) {
		return true
	}
	for p, set := range e.grants[project] {
		if EnvScoped(p) && set.covers(env) {
			return true
		}
	}
	return false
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
	Permissions []ProjectGrant `json:"permissions"`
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
	for id := range e.member {
		ids[id] = true
	}
	for id := range ids {
		pa := ProjectAccess{ID: id, Owner: e.owned[id], Permissions: []ProjectGrant{}}
		for _, d := range Catalog {
			set := e.grants[id][d.Name]
			if d.Scope != ScopeProject || set == nil {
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
