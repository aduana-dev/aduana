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

func TestTemplateRollbackPublishesAnEarlierVersionAgain(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	dev, _ := e.addUser("dev@test.local")
	var created templateView
	admin.must(201, "POST", "/templates", templateInfoRequest{Name: "RabbitMQ"}).json(t, &created)
	path := "/templates/" + created.ID.String()

	admin.must(200, "PUT", path+"/draft", map[string]any{"doc": rabbitDoc()})
	admin.must(201, "POST", path+"/publish", map[string]string{"notes": "First"})
	v2 := rabbitDoc()
	v2.Services[0].Image = "rabbitmq:5-management"
	admin.must(200, "PUT", path+"/draft", map[string]any{"doc": v2})
	admin.must(201, "POST", path+"/publish", map[string]string{"notes": "Broken"})

	// Only managers roll back, only to a version that isn't the current one.
	dev.must(404, "POST", path+"/versions/1/rollback", map[string]string{})
	admin.must(409, "POST", path+"/versions/2/rollback", map[string]string{})
	admin.must(404, "POST", path+"/versions/9/rollback", map[string]string{})
	admin.must(400, "POST", path+"/versions/1/rollback", map[string]string{"importance": "loud"})

	var out struct {
		Version int32 `json:"version"`
	}
	admin.must(201, "POST", path+"/versions/1/rollback", map[string]string{}).json(t, &out)
	if out.Version != 3 {
		t.Fatalf("rollback published version %d", out.Version)
	}
	var got struct {
		Template  templateView          `json:"template"`
		Published *tmpl.Doc             `json:"published"`
		Draft     *tmpl.Doc             `json:"draft"`
		Versions  []templateVersionView `json:"versions"`
	}
	admin.must(200, "GET", path, nil).json(t, &got)
	if got.Template.LatestVersion != 3 || len(got.Versions) != 3 || got.Published.Services[0].Image != "rabbitmq:4-management" {
		t.Fatalf("after rollback: latest %d, %d versions, published %+v", got.Template.LatestVersion, len(got.Versions), got.Published)
	}
	if got.Versions[0].Importance != "recommended" || !strings.Contains(got.Versions[0].Notes, "version 1") {
		t.Fatalf("rollback version: %+v", got.Versions[0])
	}
	if got.Draft.Services[0].Image != "rabbitmq:5-management" {
		t.Fatalf("the rollback replaced the draft: %+v", got.Draft)
	}
	if events := admin.audit("&action=template.rollback"); !hasEvent(events, "template.rollback", "success") || !hasEvent(events, "template.rollback", "failed") {
		t.Fatalf("audit: %+v", events)
	}
}

func TestRebuiltDraftKeepsPublishedServiceKeys(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	var created templateView
	admin.must(201, "POST", "/templates", templateInfoRequest{Name: "RabbitMQ"}).json(t, &created)
	path := "/templates/" + created.ID.String()
	admin.must(200, "PUT", path+"/draft", map[string]any{"doc": rabbitDoc()})
	admin.must(201, "POST", path+"/publish", map[string]string{"notes": "First"})

	// A draft rebuilt elsewhere with another key for the same service.
	rebuilt := rabbitDoc()
	rebuilt.Services[0].Key = "rabbitmq"
	admin.must(200, "PUT", path+"/draft", map[string]any{"doc": rebuilt})
	var got struct {
		Draft *tmpl.Doc `json:"draft"`
	}
	admin.must(200, "GET", path, nil).json(t, &got)
	if got.Draft.Services[0].Key != "s1" {
		t.Fatalf("the service's key changed to %q", got.Draft.Services[0].Key)
	}
}
