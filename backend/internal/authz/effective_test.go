package authz

import (
	"testing"

	"github.com/google/uuid"
)

func newEffective() *Effective {
	return &Effective{role: RoleUser, global: map[Permission]bool{}, owned: map[uuid.UUID]bool{},
		projects: map[uuid.UUID]*projectReach{}, teams: map[uuid.UUID]bool{}}
}

func in(envs ...string) *envSet {
	s := &envSet{names: map[string]struct{}{}}
	s.add(envs)
	return s
}

func TestNoGrantsMeansNoAccess(t *testing.T) {
	e, project := newEffective(), uuid.New()
	for _, d := range Catalog {
		if e.Can(d.Name, nil) || e.Can(d.Name, &project) || e.CanIn(d.Name, project, "staging") {
			t.Errorf("%s held without any grant", d.Name)
		}
	}
	if e.CanSee(project) || e.SeesEnvironment(project, "staging") {
		t.Error("sees a project without any grant")
	}
	e.external = true
	if p := Permission("made:up"); e.Can(p, nil) || e.Can(p, &project) || e.CanIn(p, project, "staging") {
		t.Error("an unknown permission was allowed")
	}
}

// Owning a project gives everything in it, and nothing elsewhere or on the platform.
func TestOwnersStayInTheirProject(t *testing.T) {
	e, mine, other := newEffective(), uuid.New(), uuid.New()
	e.owned[mine] = true
	for _, d := range Catalog {
		if d.Scope == ScopeGlobal {
			if e.Can(d.Name, &mine) {
				t.Errorf("owning a project gave %s", d.Name)
			}
			continue
		}
		if !e.CanIn(d.Name, mine, "production") {
			t.Errorf("owner lacks %s", d.Name)
		}
		if e.Can(d.Name, &other) || e.CanIn(d.Name, other, "production") {
			t.Errorf("owner of one project holds %s in another", d.Name)
		}
	}
}

func TestTeamGrantsStayInTheirEnvironments(t *testing.T) {
	e, project, other := newEffective(), uuid.New(), uuid.New()
	team := e.reach(project).team(uuid.New())
	team.onProject = true
	team.grants[AppDeploy] = in("staging")
	team.grants[AppWrite] = in()

	for _, c := range []struct {
		p    Permission
		env  string
		want bool
	}{
		{AppDeploy, "staging", true},
		{AppDeploy, "staging-pr-7", true},
		{AppDeploy, "production", false},
		{AppWrite, "production", true},
		{AppAlertsWrite, "production", true}, // Comes with app:write
		{SecretWrite, "staging", false},
		{AppApprove, "staging", false},
	} {
		if got := e.CanIn(c.p, project, c.env); got != c.want {
			t.Errorf("%s in %s: %v", c.p, c.env, got)
		}
	}
	if !e.Can(AppDeploy, &project) || !e.Can(AppDeploy, nil) {
		t.Error("held in one environment should count as held somewhere")
	}
	if e.Can(AppDeploy, &other) || e.Can(ProjectDelete, &project) {
		t.Error("a grant reached further than it says")
	}

	// A team that stops working on the project gives nothing.
	team.onProject = false
	if e.Can(AppDeploy, &project) || e.CanIn(AppDeploy, project, "staging") || e.CanSee(project) {
		t.Error("grants outlived the team's work on the project")
	}
}

// Access an environment sets replaces what teams give there, also to take it away, and
// what it sets for the user wins over what it sets for a team.
func TestEnvironmentAccessReplacesGrants(t *testing.T) {
	e, project := newEffective(), uuid.New()
	r := e.reach(project)
	team := r.team(uuid.New())
	team.onProject = true
	team.grants[AppDeploy] = in()
	team.envs["production"] = []Permission{AppRead}
	if e.CanIn(AppDeploy, project, "production") || !e.CanIn(AppRead, project, "production") {
		t.Error("production's access for the team didn't replace its grants")
	}
	if !e.CanIn(AppDeploy, project, "staging") {
		t.Error("production's access changed staging")
	}
	r.own["production"] = []Permission{AppApprove}
	if !e.CanIn(AppApprove, project, "production") || e.CanIn(AppRead, project, "production") {
		t.Error("the user's own access didn't replace the team's")
	}
	r.own["production"] = []Permission{}
	if e.SeesEnvironment(project, "production") {
		t.Error("an empty list for the user should close the environment")
	}
}

func TestOnlyAdminHoldsReservedPermissions(t *testing.T) {
	if Assignable(string(RoleManage)) {
		t.Error("role:manage can be given to a role")
	}
	for _, d := range Catalog {
		if d.Scope == ScopeProject && Assignable(string(d.Name)) {
			t.Errorf("project permission %s can be given to a role", d.Name)
		}
	}
}
