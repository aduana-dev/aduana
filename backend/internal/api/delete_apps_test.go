package api

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"aduana/backend/internal/render"
)

func TestAppsThatUseEachOtherAreDeletedAndRestoredTogether(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	spec := func(vars map[string]string) render.AppSpec {
		return render.AppSpec{Image: "nginx:1", Port: 8080, Variables: vars}
	}
	db := e.createApp(admin, c, "db", spec(map[string]string{"HOST": "db"}))
	api := e.createApp(admin, c, "api", spec(map[string]string{"DB": "${{ db.HOST }}", "NAME": "api"}))
	web := e.createApp(admin, c, "web", spec(map[string]string{"API": "${{ api.NAME }}"}))
	path := func(id uuid.UUID) string { return c.envPath() + "/apps/" + id.String() }
	for _, id := range []uuid.UUID{db.ID, api.ID, web.ID} {
		admin.must(202, "POST", path(id)+"/deploy", map[string]any{})
	}
	// db and api now use each other, so neither could go first.
	admin.must(204, "PUT", path(db.ID), updateAppRequest{Spec: spec(map[string]string{"HOST": "db", "PEER": "${{ api.NAME }}"})})
	admin.must(202, "POST", path(db.ID)+"/deploy", map[string]any{})

	names := func() string {
		var out struct {
			Apps []struct{ Name string } `json:"apps"`
		}
		admin.must(200, "GET", c.envPath()+"/apps", nil).json(t, &out)
		var list []string
		for _, a := range out.Apps {
			list = append(list, a.Name)
		}
		return strings.Join(list, ",")
	}
	// web isn't named and reads api, so nothing is deleted.
	r := admin.do("POST", c.envPath()+"/delete-apps", appIDsRequest{[]uuid.UUID{db.ID, api.ID}})
	if r.Status != 409 || !strings.Contains(string(r.Body), "web (API uses api.NAME)") || strings.Contains(string(r.Body), "db (PEER") {
		t.Fatalf("delete with a user left behind: %d %s", r.Status, r.Body)
	}
	if got := names(); got != "db,api,web" {
		t.Fatalf("apps after a refused delete: %s", got)
	}

	all := appIDsRequest{[]uuid.UUID{db.ID, api.ID, web.ID, web.ID}}
	admin.must(204, "POST", c.envPath()+"/delete-apps", all)
	if got := names(); got != "" {
		t.Fatalf("apps left: %s", got)
	}
	// Neither of two apps that use each other can come back alone. The list shows that they
	// were deleted together, by the same time on each.
	if r := admin.do("POST", c.envPath()+"/deleted-apps/"+db.ID.String()+"/restore", nil); r.Status < 400 {
		t.Fatalf("db restored without the app it reads: %d %s", r.Status, r.Body)
	}
	var deleted struct {
		Apps []struct {
			DeletedAt string `json:"deletedAt"`
		} `json:"apps"`
	}
	admin.must(200, "GET", c.envPath()+"/deleted-apps", nil).json(t, &deleted)
	if len(deleted.Apps) != 3 || deleted.Apps[0] != deleted.Apps[1] || deleted.Apps[1] != deleted.Apps[2] {
		t.Fatalf("deleted apps: %+v", deleted.Apps)
	}
	admin.must(200, "POST", c.envPath()+"/restore-apps", all)
	if got := names(); got != "db,api,web" {
		t.Fatalf("apps restored: %s", got)
	}
	for _, action := range []string{"app.delete", "app.restore"} {
		var n int
		if err := e.owner.QueryRow(t.Context(), "SELECT count(*) FROM audit_events WHERE action = $1 AND outcome = 'success'", action).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 3 {
			t.Fatalf("%s records: %d, want one for each app", action, n)
		}
	}
	admin.must(400, "POST", c.envPath()+"/delete-apps", appIDsRequest{})
}
