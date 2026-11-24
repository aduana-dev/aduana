package api

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"aduana/backend/internal/render"
	"aduana/backend/internal/tmpl"
)

type templateList struct {
	Templates []templateView `json:"templates"`
}

func (c *client) templateNames(t *testing.T) []string {
	t.Helper()
	var l templateList
	c.must(200, "GET", "/templates", nil).json(t, &l)
	var out []string
	for _, tv := range l.Templates {
		out = append(out, tv.Name)
	}
	return out
}

func rabbitDoc() tmpl.Doc {
	return tmpl.Doc{Services: []tmpl.Service{{
		Key: "s1", Name: "rabbitmq", Source: tmpl.SourceImage, Image: "rabbitmq:4-management",
		Spec: render.AppSpec{Port: 5672, Deploy: render.DeploySpec{Workload: render.WorkloadStateful},
			Volume: &render.Volume{MountPath: "/var/lib/rabbitmq", SizeGi: 10}},
		Variables: []tmpl.Variable{
			{Name: "RABBITMQ_DEFAULT_USER", Description: "The admin user"},
			{Name: "RABBITMQ_ERLANG_COOKIE", Value: "${{ secret(32) }}", Secret: true},
		},
	}}}
}

func TestTemplatesArePublishedAndShared(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	platform, _ := e.addUser("platform@test.local", "Platform")
	dev, devID := e.addUser("dev@test.local")
	other, _ := e.addUser("other@test.local")

	dev.must(403, "POST", "/templates", templateInfoRequest{Name: "Mine"})
	var created templateView
	platform.must(201, "POST", "/templates", templateInfoRequest{Name: "RabbitMQ (HA)", Description: "Queues", Category: "Messaging"}).json(t, &created)
	path := "/templates/" + created.ID.String()

	// An empty draft can't be published, and nobody else sees an unpublished template.
	var refused struct {
		Problems []tmpl.Problem `json:"problems"`
	}
	platform.must(400, "POST", path+"/publish", map[string]string{"notes": ""}).json(t, &refused)
	if len(refused.Problems) == 0 {
		t.Fatal("published an empty template")
	}
	var saved struct {
		Problems []tmpl.Problem `json:"problems"`
	}
	platform.must(200, "PUT", path+"/draft", map[string]any{"doc": rabbitDoc()}).json(t, &saved)
	if len(saved.Problems) != 0 {
		t.Fatalf("problems: %+v", saved.Problems)
	}
	dev.must(404, "GET", path, nil)
	dev.must(404, "PUT", path+"/draft", map[string]any{"doc": rabbitDoc()})
	platform.must(201, "POST", path+"/publish", map[string]string{"notes": "First version"})

	// Restricted by default: only grants see it. Admins manage everything.
	if names := dev.templateNames(t); len(names) != 0 {
		t.Fatalf("dev sees %v", names)
	}
	if names := admin.templateNames(t); len(names) != 1 {
		t.Fatalf("admin sees %v", names)
	}
	team := e.addTeam(admin, "Payments", nil, devID)
	platform.must(204, "PUT", path+"/access", map[string]any{"visibility": "restricted",
		"grants": []map[string]any{{"kind": "team", "id": team, "level": "use"}}})
	if names := dev.templateNames(t); len(names) != 1 {
		t.Fatalf("dev in the team sees %v", names)
	}
	if names := other.templateNames(t); len(names) != 0 {
		t.Fatalf("someone outside the team sees %v", names)
	}
	var got struct {
		Template  templateView `json:"template"`
		Published *tmpl.Doc    `json:"published"`
		Draft     *tmpl.Doc    `json:"draft"`
	}
	dev.must(200, "GET", path, nil).json(t, &got)
	if got.Published == nil || got.Draft != nil || got.Template.CanManage || got.Template.LatestVersion != 1 {
		t.Fatalf("a user sees %+v", got)
	}
	dev.must(403, "PUT", path+"/draft", map[string]any{"doc": rabbitDoc()})

	// A manage grant lets a person edit it; everyone makes it visible to all.
	platform.must(204, "PUT", path+"/access", map[string]any{"visibility": "everyone",
		"grants": []map[string]any{{"kind": "user", "id": devID, "level": "manage"}}})
	dev.must(200, "PUT", path+"/draft", map[string]any{"doc": rabbitDoc()})
	if names := other.templateNames(t); len(names) != 1 {
		t.Fatalf("visible to everyone, other sees %v", names)
	}
	platform.must(400, "PUT", path+"/access", map[string]any{"visibility": "everyone",
		"grants": []map[string]any{{"kind": "user", "id": uuid.New(), "level": "use"}}})

	// Archived templates leave the marketplace, except for their managers.
	platform.must(204, "POST", path+"/archive", nil)
	if names := other.templateNames(t); len(names) != 0 {
		t.Fatalf("archived, other sees %v", names)
	}
	if names := platform.templateNames(t); len(names) != 1 {
		t.Fatalf("archived, its owner sees %v", names)
	}
	var entries []auditEntry = admin.audit("&action=template.publish")
	if len(entries) != 1 || !strings.Contains(string(entries[0].Changes), "rabbitmq") {
		t.Fatalf("audit: %+v", entries)
	}
}
