package api

import (
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"aduana/backend/internal/render"
)

func TestAuditListFilters(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	worker := e.createApp(admin, c, "worker", render.AppSpec{Image: "nginx:1"})
	other := e.createProjectEnv(admin, c, "Other")
	admin.must(201, "POST", other+"/apps", createAppRequest{Name: "web", Spec: render.AppSpec{Image: "nginx:1"}})

	type appOption struct {
		ID              string `json:"id"`
		Name            string `json:"name"`
		EnvironmentName string `json:"environmentName"`
		ProjectName     string `json:"projectName"`
	}
	var opts struct {
		Actors   []auditActorOption `json:"actors"`
		Actions  []string           `json:"actions"`
		Projects []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"projects"`
		Apps []appOption `json:"apps"`
	}
	admin.must(200, "GET", "/audit/filters", nil).json(t, &opts)
	for _, a := range []string{"app.create", "project.create", "environment.create"} {
		if !slices.Contains(opts.Actions, a) {
			t.Errorf("actions miss %s: %v", a, opts.Actions)
		}
	}
	if !slices.IsSorted(opts.Actions) {
		t.Errorf("actions out of order: %v", opts.Actions)
	}
	var adminID string
	for _, a := range opts.Actors {
		if a.Type == "user" {
			adminID = a.ID
		}
	}
	if adminID == "" || !slices.ContainsFunc(opts.Actors, func(a auditActorOption) bool { return a.ID == "system" }) {
		t.Fatalf("actors: %+v", opts.Actors)
	}
	if len(opts.Projects) != 2 || opts.Projects[0].Name != "Other" || opts.Projects[1].Name != "Shop" {
		t.Errorf("projects: %+v", opts.Projects)
	}
	if !slices.ContainsFunc(opts.Apps, func(a appOption) bool {
		return a.ID == web.ID.String() && a.Name == "web" && a.EnvironmentName == "staging" && a.ProjectName == "Shop"
	}) || len(opts.Apps) != 3 {
		t.Errorf("apps: %+v", opts.Apps)
	}

	type row struct {
		Action     string  `json:"action"`
		TargetType string  `json:"targetType"`
		TargetID   string  `json:"targetId"`
		ProjectID  *string `json:"projectId"`
		ActorID    *string `json:"actorId"`
		Outcome    string  `json:"outcome"`
	}
	list := func(q url.Values) []row {
		t.Helper()
		var out struct {
			Events []row `json:"events"`
		}
		admin.must(200, "GET", "/audit?limit=200&"+q.Encode(), nil).json(t, &out)
		return out.Events
	}
	every := func(rows []row, ok func(row) bool) bool {
		return len(rows) > 0 && !slices.ContainsFunc(rows, func(r row) bool { return !ok(r) })
	}

	// Apps: each app's own records, and several apps at once.
	if rows := list(url.Values{"app": {web.ID.String()}}); !every(rows, func(r row) bool { return r.TargetID == web.ID.String() }) {
		t.Errorf("one app: %+v", rows)
	}
	both := list(url.Values{"app": {web.ID.String(), worker.ID.String()}, "action": {"app.create"}})
	if len(both) != 2 {
		t.Errorf("two apps: %+v", both)
	}

	// Projects: one, then both as a comma-separated list.
	shop := c.Project.ID.String()
	if rows := list(url.Values{"project": {shop}}); !every(rows, func(r row) bool { return r.ProjectID != nil && *r.ProjectID == shop }) {
		t.Errorf("one project: %+v", rows)
	}
	if rows := list(url.Values{"project": {shop + "," + opts.Projects[0].ID}, "action": {"app.create"}}); len(rows) != 3 {
		t.Errorf("two projects: %+v", rows)
	}

	// Actions: each matches itself and the actions under it, but not part of a name.
	if rows := list(url.Values{"action": {"app.create", "project.create"}}); !every(rows, func(r row) bool { return r.Action == "app.create" || r.Action == "project.create" }) || len(rows) != 5 {
		t.Errorf("two actions: %+v", rows)
	}
	if rows := list(url.Values{"action": {"app"}}); !every(rows, func(r row) bool { return strings.HasPrefix(r.Action, "app.") }) {
		t.Errorf("actions under app: %+v", rows)
	}
	if rows := list(url.Values{"action": {"app.cre", "environment."}}); !every(rows, func(r row) bool { return r.Action == "environment.create" }) {
		t.Errorf("action prefix: %+v", rows)
	}

	// Who: by ID, and aduana itself, which took none of these actions.
	if rows := list(url.Values{"actor": {adminID}, "action": {"app.create"}}); len(rows) != 3 {
		t.Errorf("by admin: %+v", rows)
	}
	if rows := list(url.Values{"actor": {"system"}, "action": {"app.create"}}); len(rows) != 0 {
		t.Errorf("by aduana: %+v", rows)
	}
	if rows := list(url.Values{"actor": {"system", adminID}, "action": {"app.create"}}); len(rows) != 3 {
		t.Errorf("by aduana or admin: %+v", rows)
	}

	// Outcomes and dates.
	if rows := list(url.Values{"outcome": {"success", "failed"}}); !every(rows, func(r row) bool { return r.Outcome != "denied" }) {
		t.Errorf("outcomes: %+v", rows)
	}
	now := time.Now().UTC()
	if rows := list(url.Values{"from": {now.Add(time.Hour).Format(time.RFC3339)}}); len(rows) != 0 {
		t.Errorf("future range: %+v", rows)
	}
	if rows := list(url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339)}, "to": {now.AddDate(0, 0, 2).Format(time.DateOnly)}, "action": {"app.create"}}); len(rows) != 3 {
		t.Errorf("current range: %+v", rows)
	}

	for _, bad := range []string{"outcome=maybe", "app=web", "from=yesterday", "from=2026-01-02&to=2026-01-01"} {
		admin.must(400, "GET", "/audit?"+bad, nil)
	}
}
