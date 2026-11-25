package api

import (
	"testing"

	"github.com/google/uuid"

	"aduana/backend/internal/render"
	"aduana/backend/internal/tmpl"
)

func TestUpgradingATemplateDeploy(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	var tv templateView
	admin.must(201, "POST", "/templates", templateInfoRequest{Name: "Queue"}).json(t, &tv)
	tpath := "/templates/" + tv.ID.String()
	v1 := queueDoc()
	v1.Services[1].Variables = append(v1.Services[1].Variables, tmpl.Variable{Name: "LOG_LEVEL", Value: "info"}, tmpl.Variable{Name: "OLD_FLAG", Value: "1"})
	admin.must(200, "PUT", tpath+"/draft", map[string]any{"doc": v1})
	admin.must(201, "POST", tpath+"/publish", map[string]string{"notes": ""})
	var done struct {
		Instance uuid.UUID            `json:"instance"`
		Apps     map[string]uuid.UUID `json:"apps"`
	}
	admin.must(201, "POST", c.envPath()+"/templates/"+tv.ID.String()+"/deploy", map[string]any{"services": map[string]any{
		"q": map[string]any{"name": "broker", "variables": map[string]string{"RABBITMQ_DEFAULT_USER": "admin"}},
	}}).json(t, &done)
	broker := c.envPath() + "/apps/" + done.Apps["q"].String()

	// People give the broker more memory themselves.
	var edited struct {
		Apps []struct {
			ID   uuid.UUID      `json:"id"`
			Spec render.AppSpec `json:"spec"`
		} `json:"apps"`
	}
	admin.must(200, "GET", c.envPath()+"/apps", nil).json(t, &edited)
	spec := edited.Apps[0].Spec
	for _, a := range edited.Apps {
		if a.ID == done.Apps["q"] {
			spec = a.Spec
		}
	}
	spec.Resources.Memory = "1Gi"
	admin.must(204, "PUT", broker, updateAppRequest{spec})

	// Version 2 changes resources and the command, a variable, adds and drops some, and a service.
	v2 := v1
	v2.Services = append([]tmpl.Service{}, v1.Services...)
	q := v2.Services[0]
	q.Spec.Resources = render.Resources{CPU: "500m", Memory: "2Gi"}
	q.Spec.Command = []string{"rabbitmq-server"}
	q.Variables = append(append([]tmpl.Variable{}, q.Variables...),
		tmpl.Variable{Name: "COOKIE", Value: "${{ secret(16) }}", Secret: true},
		tmpl.Variable{Name: "CLUSTER_NAME", Description: "Shown in the UI"})
	v2.Services[0] = q
	w := v2.Services[1]
	w.Variables = []tmpl.Variable{w.Variables[0], {Name: "LOG_LEVEL", Value: "debug"}}
	v2.Services[1] = w
	v2.Services = append(v2.Services, tmpl.Service{Key: "m", Name: "monitor", Source: tmpl.SourceImage, Image: "acme/monitor:1", Spec: render.AppSpec{Port: 0}})
	admin.must(200, "PUT", tpath+"/draft", map[string]any{"doc": v2})
	admin.must(201, "POST", tpath+"/publish", map[string]string{"notes": "Faster", "importance": "urgent"})

	upgrade := c.envPath() + "/template-instances/" + done.Instance.String() + "/upgrade"
	var plan upgradePlan
	admin.must(200, "GET", upgrade, nil).json(t, &plan)
	if plan.From != 1 || plan.To != 2 || plan.Importance != "urgent" || plan.Notes != "Faster" {
		t.Fatalf("plan: %+v", plan)
	}
	changes := map[string]map[string]upgradeChange{}
	status := map[string]string{}
	for _, s := range plan.Services {
		status[s.Key] = s.Status
		changes[s.Key] = map[string]upgradeChange{}
		for _, c := range s.Changes {
			changes[s.Key][c.Key] = c
		}
	}
	if status["m"] != "new" || status["q"] != "existing" {
		t.Fatalf("statuses: %v", status)
	}
	if c := changes["q"]["resources"]; !c.Conflict || c.Proposed {
		t.Fatalf("resources people changed must be a conflict: %+v", c)
	}
	if c := changes["q"]["command"]; c.Conflict || !c.Proposed {
		t.Fatalf("command: %+v", c)
	}
	if c := changes["q"]["COOKIE"]; c.Kind != "add" || !c.Generated || !c.Secret {
		t.Fatalf("cookie: %+v", c)
	}
	if c := changes["q"]["CLUSTER_NAME"]; !c.Required {
		t.Fatalf("cluster name: %+v", c)
	}
	if c := changes["w"]["LOG_LEVEL"]; c.Kind != "update" || c.From != "info" || c.To != "debug" || !c.Proposed {
		t.Fatalf("log level: %+v", c)
	}
	if c := changes["w"]["OLD_FLAG"]; c.Kind != "remove" || c.Proposed {
		t.Fatalf("old flag: %+v", c)
	}

	// A required value left empty is reported.
	take := map[string][]string{"q": {"command", "COOKIE", "CLUSTER_NAME"}, "w": {"LOG_LEVEL", "OLD_FLAG"}}
	admin.must(400, "POST", upgrade, upgradeRequest{To: 2, Take: take})
	admin.must(204, "POST", upgrade, upgradeRequest{To: 2, Take: take, Inputs: map[string]tmpl.Inputs{
		"q": {Variables: map[string]string{"CLUSTER_NAME": "orders"}},
	}})

	var after struct {
		Apps []struct {
			ID               uuid.UUID      `json:"id"`
			Name             string         `json:"name"`
			Spec             render.AppSpec `json:"spec"`
			TemplateInstance *uuid.UUID     `json:"templateInstance"`
		} `json:"apps"`
		TemplateInstances []struct {
			Version       int32 `json:"version"`
			LatestVersion int32 `json:"latestVersion"`
		} `json:"templateInstances"`
	}
	admin.must(200, "GET", c.envPath()+"/apps", nil).json(t, &after)
	byName := map[string]render.AppSpec{}
	grouped := 0
	for _, a := range after.Apps {
		byName[a.Name] = a.Spec
		if a.TemplateInstance != nil && *a.TemplateInstance == done.Instance {
			grouped++
		}
	}
	b := byName["broker"]
	if b.Resources.Memory != "1Gi" || len(b.Command) != 1 || b.Variables["CLUSTER_NAME"] != "orders" {
		t.Fatalf("broker: %+v", b)
	}
	if wk := byName["worker"]; wk.Variables["LOG_LEVEL"] != "debug" || wk.Variables["OLD_FLAG"] != "" {
		t.Fatalf("worker: %+v", wk.Variables)
	}
	if _, ok := byName["monitor"]; !ok || grouped != 3 {
		t.Fatalf("the new service wasn't added to the group: %v %d", byName, grouped)
	}
	if len(after.TemplateInstances) != 1 || after.TemplateInstances[0].Version != 2 {
		t.Fatalf("instance: %+v", after.TemplateInstances)
	}
	var secrets struct {
		Secrets []struct {
			Name string `json:"name"`
		} `json:"secrets"`
	}
	admin.must(200, "GET", broker+"/secrets", nil).json(t, &secrets)
	if len(secrets.Secrets) != 2 {
		t.Fatalf("secrets: %+v", secrets)
	}
	admin.must(409, "POST", upgrade, upgradeRequest{To: 2, Take: take})

	var deploys struct {
		Deploys []templateDeployView `json:"deploys"`
	}
	admin.must(200, "GET", tpath+"/deploys", nil).json(t, &deploys)
	if len(deploys.Deploys) != 1 || deploys.Deploys[0].Version != 2 {
		t.Fatalf("deploys: %+v", deploys)
	}
	admin.must(204, "PUT", tpath+"/versions/1", map[string]string{"importance": "recommended"})
	admin.must(400, "POST", c.envPath()+"/template-instances/"+done.Instance.String()+"/dismiss", map[string]int{"version": 2})
}
