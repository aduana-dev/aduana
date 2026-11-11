// Package authz defines the permission catalog and answers access questions.
package authz

import (
	"context"

	"github.com/google/uuid"

	"aduana/backend/internal/store"
)

type Permission string

const (
	ProjectRead         Permission = "project:read"
	ProjectCreate       Permission = "project:create"
	ProjectDelete       Permission = "project:delete"
	EnvironmentManage   Permission = "environment:manage"
	AppRead             Permission = "app:read"
	AppWrite            Permission = "app:write"
	AppDelete           Permission = "app:delete"
	AppDeploy           Permission = "app:deploy"
	AppApprove          Permission = "app:approve"
	AppLogs             Permission = "app:logs"
	AppManifests        Permission = "app:manifests"
	AppSecurity         Permission = "app:security"
	AppNetworkPolicies  Permission = "app:network_policies"
	SecretWrite         Permission = "secret:write"
	DomainCustom        Permission = "domain:custom"
	GitConnect          Permission = "git:connect"
	ClusterRead         Permission = "cluster:read"
	ClusterManage       Permission = "cluster:manage"
	RegistryManage      Permission = "registry:manage"
	NetworkDestinations Permission = "network:destinations"
	AuditRead           Permission = "audit:read"
	UserManage          Permission = "user:manage"
	GroupManage         Permission = "group:manage"
)

type Scope string

const (
	ScopeProject Scope = "project"
	ScopeGlobal  Scope = "global"
)

type Definition struct {
	Name        Permission `json:"name"`
	Scope       Scope      `json:"scope"`
	Description string     `json:"description"`
}

// Catalog lists every permission. It lives in code because each one must be enforced by code.
var Catalog = []Definition{
	{ProjectRead, ScopeProject, "See a project"},
	{ProjectCreate, ScopeGlobal, "Create projects"},
	{ProjectDelete, ScopeProject, "Delete a project"},
	{EnvironmentManage, ScopeProject, "Manage a project's environments"},
	{AppRead, ScopeProject, "See apps"},
	{AppWrite, ScopeProject, "Create and change apps"},
	{AppDelete, ScopeProject, "Delete apps"},
	{AppDeploy, ScopeProject, "Deploy apps"},
	{AppApprove, ScopeProject, "Approve deploy requests"},
	{AppLogs, ScopeProject, "Read app logs"},
	{AppManifests, ScopeProject, "View rendered manifests"},
	{AppSecurity, ScopeProject, "Edit app security settings"},
	{AppNetworkPolicies, ScopeProject, "Edit app network policies"},
	{SecretWrite, ScopeProject, "Set app secrets"},
	{DomainCustom, ScopeProject, "Add custom domains"},
	{GitConnect, ScopeGlobal, "Connect Git repositories"},
	{ClusterRead, ScopeGlobal, "See clusters"},
	{ClusterManage, ScopeGlobal, "Register and manage clusters"},
	{RegistryManage, ScopeGlobal, "Manage container registries"},
	{NetworkDestinations, ScopeGlobal, "Manage named network destinations"},
	{AuditRead, ScopeGlobal, "Read the audit log"},
	{UserManage, ScopeGlobal, "Manage users"},
	{GroupManage, ScopeGlobal, "Manage groups and permissions"},
}

// Known reports whether name is in the catalog.
func Known(name string) bool {
	for _, d := range Catalog {
		if string(d.Name) == name {
			return true
		}
	}
	return false
}

func scopeOf(p Permission) Scope {
	for _, d := range Catalog {
		if d.Name == p {
			return d.Scope
		}
	}
	return ScopeProject
}

// Grant is what a user holds for one permission.
type Grant struct {
	Permission  Permission  `json:"permission"`
	AllProjects bool        `json:"allProjects"`
	ProjectIDs  []uuid.UUID `json:"projectIds"`
}

// Effective is the union of a user's groups, each limited to its project scope.
type Effective struct {
	grants map[Permission]*grant
}

type grant struct {
	all      bool
	projects map[uuid.UUID]struct{}
}

// Load computes a user's effective permissions.
func Load(ctx context.Context, q *store.Queries, userID uuid.UUID) (*Effective, error) {
	rows, err := q.UserGrants(ctx, userID)
	if err != nil {
		return nil, err
	}
	scopes, err := q.UserGroupScopes(ctx, userID)
	if err != nil {
		return nil, err
	}
	byGroup := map[uuid.UUID][]uuid.UUID{}
	for _, s := range scopes {
		byGroup[s.GroupID] = append(byGroup[s.GroupID], s.ProjectID)
	}
	e := &Effective{grants: map[Permission]*grant{}}
	for _, r := range rows {
		p := Permission(r.Permission)
		if !Known(r.Permission) {
			continue // A permission removed from code grants nothing.
		}
		g := e.grants[p]
		if g == nil {
			g = &grant{projects: map[uuid.UUID]struct{}{}}
			e.grants[p] = g
		}
		if r.AllProjects || scopeOf(p) == ScopeGlobal {
			g.all = true
		}
		if !r.AllProjects {
			for _, id := range byGroup[r.GroupID] {
				g.projects[id] = struct{}{}
			}
		}
	}
	return e, nil
}

// Can answers for one permission. A nil project asks about the global scope, or for
// project permissions, whether the user holds it anywhere.
func (e *Effective) Can(p Permission, project *uuid.UUID) bool {
	g := e.grants[p]
	if g == nil {
		return false
	}
	if g.all {
		return true
	}
	if project == nil {
		return len(g.projects) > 0
	}
	_, ok := g.projects[*project]
	return ok
}

// Grants lists what the user holds, for the UI to hide unavailable actions.
func (e *Effective) Grants() []Grant {
	out := make([]Grant, 0, len(e.grants))
	for _, d := range Catalog {
		g := e.grants[d.Name]
		if g == nil || (!g.all && len(g.projects) == 0) {
			continue
		}
		ids := make([]uuid.UUID, 0, len(g.projects))
		for id := range g.projects {
			ids = append(ids, id)
		}
		out = append(out, Grant{Permission: d.Name, AllProjects: g.all, ProjectIDs: ids})
	}
	return out
}
