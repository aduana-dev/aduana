package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	agentv1 "aduana/proto/agent/v1"

	"aduana/backend/internal/render"
	"aduana/backend/internal/tmpl"
)

// queueDoc is a broker and a worker that reaches it, with inputs of each kind.
func queueDoc() tmpl.Doc {
	return tmpl.Doc{Services: []tmpl.Service{
		{Key: "q", Name: "queue", Source: tmpl.SourceImage, Image: "rabbitmq:4-management", TagInput: true, Position: tmpl.Position{X: 400, Y: 100},
			Spec: render.AppSpec{Port: 5672, Network: render.NetworkSpec{Ingress: []render.PolicyRule{{Peers: []render.Peer{{Kind: render.PeerApp, App: "worker"}}}}}},
			Variables: []tmpl.Variable{
				{Name: "RABBITMQ_DEFAULT_USER", Description: "The admin user"},
				{Name: "RABBITMQ_DEFAULT_PASS", Value: "${{ secret(24) }}", Secret: true},
			}},
		{Key: "w", Name: "worker", Source: tmpl.SourceImage, Image: "acme/worker:1", Position: tmpl.Position{X: 0, Y: 140},
			Spec: render.AppSpec{Port: 0, Network: render.NetworkSpec{Egress: []render.PolicyRule{{Peers: []render.Peer{{Kind: render.PeerApp, App: "queue"}}}}}},
			Variables: []tmpl.Variable{
				{Name: "AMQP_URL", Value: "amqp://${{ queue.RABBITMQ_DEFAULT_USER }}@${{ queue.E_PRIVATE_DOMAIN }}:5672"},
			}},
	}}
}

func TestDeployingATemplateCreatesItsApps(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	var tv templateView
	admin.must(201, "POST", "/templates", templateInfoRequest{Name: "Queue"}).json(t, &tv)
	tpath := "/templates/" + tv.ID.String()
	admin.must(200, "PUT", tpath+"/draft", map[string]any{"doc": queueDoc()})
	admin.must(201, "POST", tpath+"/publish", map[string]string{"notes": ""})
	deploy := c.envPath() + "/templates/" + tv.ID.String() + "/deploy"

	// Required inputs are reported by field.
	var refused struct {
		Inputs templateInputError `json:"inputs"`
	}
	admin.must(400, "POST", deploy, map[string]any{"services": map[string]any{}}).json(t, &refused)
	if len(refused.Inputs.Missing) != 1 || refused.Inputs.Missing[0].Name != "RABBITMQ_DEFAULT_USER" {
		t.Fatalf("missing: %+v", refused.Inputs)
	}
	// A name already used in the environment is refused, and nothing is created.
	e.createApp(admin, c, "worker", render.AppSpec{Image: "nginx:1"})
	inputs := map[string]any{"q": map[string]any{"name": "broker", "tag": "4.1-management", "variables": map[string]string{"RABBITMQ_DEFAULT_USER": "admin"}}}
	admin.must(409, "POST", deploy, map[string]any{"services": inputs}).json(t, &refused)
	if len(refused.Inputs.Taken) != 1 || refused.Inputs.Taken[0] != "w" {
		t.Fatalf("taken: %+v", refused.Inputs)
	}
	inputs["w"] = map[string]any{"name": "consumer"}
	var done struct {
		Instance uuid.UUID            `json:"instance"`
		Apps     map[string]uuid.UUID `json:"apps"`
	}
	admin.must(201, "POST", deploy, map[string]any{"services": inputs, "position": map[string]float64{"x": 1000, "y": 500}}).json(t, &done)

	var list struct {
		Apps []struct {
			ID               uuid.UUID      `json:"id"`
			Name             string         `json:"name"`
			Spec             render.AppSpec `json:"spec"`
			DeployedRevision *int32         `json:"deployedRevision"`
			TemplateInstance *uuid.UUID     `json:"templateInstance"`
			TemplateService  string         `json:"templateService"`
		} `json:"apps"`
		TemplateInstances []struct {
			ID           uuid.UUID `json:"id"`
			TemplateName string    `json:"templateName"`
		} `json:"templateInstances"`
		Positions map[string]struct{ X, Y float64 } `json:"positions"`
	}
	admin.must(200, "GET", c.envPath()+"/apps", nil).json(t, &list)
	byName := map[string]int{}
	for i, a := range list.Apps {
		byName[a.Name] = i
	}
	broker, consumer := list.Apps[byName["broker"]], list.Apps[byName["consumer"]]
	if broker.Spec.Image != "rabbitmq:4.1-management" || broker.Spec.Variables["RABBITMQ_DEFAULT_USER"] != "admin" || broker.DeployedRevision != nil {
		t.Fatalf("broker: %+v", broker)
	}
	if got := consumer.Spec.Variables["AMQP_URL"]; got != "amqp://${{ broker.RABBITMQ_DEFAULT_USER }}@${{ broker.E_PRIVATE_DOMAIN }}:5672" {
		t.Fatalf("references weren't renamed: %s", got)
	}
	if p := broker.Spec.Network.Ingress[0].Peers[0]; p.App != "consumer" {
		t.Fatalf("network rule: %+v", p)
	}
	if broker.TemplateInstance == nil || *broker.TemplateInstance != done.Instance || broker.TemplateService != "q" ||
		len(list.TemplateInstances) != 1 || list.TemplateInstances[0].TemplateName != "Queue" {
		t.Fatalf("template origin: %+v %+v", broker, list.TemplateInstances)
	}
	// The group keeps the template's layout, its corner where people asked.
	if p, q := list.Positions[consumer.ID.String()], list.Positions[broker.ID.String()]; p.X != 1000 || p.Y != 540 || q.X != 1400 || q.Y != 500 {
		t.Fatalf("positions: %+v %+v", p, q)
	}
	var secrets struct {
		Secrets []struct {
			Name string `json:"name"`
		} `json:"secrets"`
	}
	admin.must(200, "GET", c.envPath()+"/apps/"+broker.ID.String()+"/secrets", nil).json(t, &secrets)
	if len(secrets.Secrets) != 1 || secrets.Secrets[0].Name != "RABBITMQ_DEFAULT_PASS" {
		t.Fatalf("secrets: %+v", secrets)
	}

	// Once every app's first deploy is healthy, the template counts a success.
	admin.must(202, "POST", c.envPath()+"/deploy", map[string]any{})
	nudge := agent.mustRead().GetRevisionAvailable()
	agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_ApplyResult{ApplyResult: &agentv1.ApplyResult{Scope: nudge.Scope, Revision: nudge.Revision, Ok: true}}})
	var ws []*agentv1.WorkloadStatus
	for _, a := range []uuid.UUID{broker.ID, consumer.ID} {
		ws = append(ws, &agentv1.WorkloadStatus{AppId: a.String(), Desired: 1, Ready: 1, Updated: 1, Phase: "healthy"})
	}
	agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_StatusUpdate{StatusUpdate: &agentv1.StatusUpdate{Workloads: ws}}})
	e.eventually("template health", func() bool {
		var l templateList
		admin.must(200, "GET", "/templates", nil).json(t, &l)
		return len(l.Templates) == 1 && l.Templates[0].Succeeded == 1 && l.Templates[0].Deploys == 1
	})

	// Ungrouping keeps the apps and forgets the template.
	admin.must(204, "POST", c.envPath()+"/template-instances/"+done.Instance.String()+"/ungroup", nil)
	var origin *uuid.UUID
	_ = e.app.QueryRow(context.Background(), "SELECT template_instance_id FROM apps WHERE id = $1", broker.ID).Scan(&origin)
	if origin != nil {
		t.Fatal("still grouped")
	}
	entries := admin.audit("&action=template.deploy")
	if len(entries) != 1 || !strings.Contains(string(entries[0].Changes), "broker") {
		raw, _ := json.Marshal(entries)
		t.Fatalf("audit: %s", raw)
	}
}
