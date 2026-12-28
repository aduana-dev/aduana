package mcpsrv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"aduana/backend/internal/render"
)

// Creating templates, for people with template:create, and changing the ones they manage.
// A template starts as a draft only its managers see; publishing makes a version others
// with access can deploy. Who has access is set in the web app.

const (
	routeCreateTemplate  = "POST /templates"
	routeTemplateDraft   = "PUT /templates/{templateID}/draft"
	routePublishTemplate = "POST /templates/{templateID}/publish"
)

type TemplateServiceSpec struct {
	Key         string            `json:"key,omitempty" jsonschema:"a short stable id for the service; default from the name"`
	Name        string            `json:"name" jsonschema:"the app name it deploys as by default"`
	Image       string            `json:"image,omitempty" jsonschema:"the image, such as postgres:17"`
	TagInput    bool              `json:"tagInput,omitempty" jsonschema:"ask for the image tag at deploy"`
	Repo        *RepoIn           `json:"repo,omitempty" jsonschema:"build from a repo instead of an image"`
	Port        *int32            `json:"port,omitempty" jsonschema:"the port it listens on; 0 for a worker. Default 8080"`
	Command     []string          `json:"command,omitempty"`
	CPU         string            `json:"cpu,omitempty"`
	Memory      string            `json:"memory,omitempty"`
	Instances   int32             `json:"instances,omitempty"`
	Variables   []TemplateVarSpec `json:"variables,omitempty"`
	ConnectsTo  []ConnectionSpec  `json:"connectsTo,omitempty" jsonschema:"other services in the template this one calls; both sides' network rules are added"`
	Volume      *VolumeSpec       `json:"volume,omitempty" jsonschema:"persistent storage; makes the service stateful"`
	ConfigFiles []ConfigFileSpec  `json:"configFiles,omitempty"`
}

type TemplateVarSpec struct {
	Name        string `json:"name"`
	Value       string `json:"value,omitempty" jsonschema:"the default. Empty and not optional: asked for at deploy. ${{ secret(32) }} generates a value at deploy; ${{ other.NAME }} references another service's variable"`
	Description string `json:"description,omitempty" jsonschema:"shown to people deploying it"`
	Optional    bool   `json:"optional,omitempty"`
	Secret      bool   `json:"secret,omitempty"`
}

type ConnectionSpec struct {
	To    string   `json:"to" jsonschema:"the called service's name"`
	Ports []string `json:"ports,omitempty" jsonschema:"such as 5432 or 53/UDP; empty allows every port"`
}

type VolumeSpec struct {
	MountPath string `json:"mountPath"`
	SizeGi    int32  `json:"sizeGi"`
}

type ConfigFileSpec struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

type FromAppsIn struct {
	Project     string   `json:"project"`
	Environment string   `json:"environment"`
	Apps        []string `json:"apps" jsonschema:"apps to copy as services: their image, port, resources, command, health check, deploy settings, volume, config files, plain variables and the network rules between them. Secrets become generated values; nothing secret is copied"`
}

type CreateTemplateIn struct {
	Name        string                `json:"name" jsonschema:"the template's name, unique"`
	Description string                `json:"description,omitempty"`
	Category    string                `json:"category,omitempty" jsonschema:"such as Databases or Messaging"`
	FromApps    *FromAppsIn           `json:"fromApps,omitempty" jsonschema:"start from apps that exist in an environment"`
	Services    []TemplateServiceSpec `json:"services,omitempty" jsonschema:"services to add, or to replace the copied one with the same key"`
	Connections []TemplateConnection  `json:"connections,omitempty" jsonschema:"connections between any services of the template, copied or described: both sides' network rules are added"`
}

type TemplateConnection struct {
	From  string   `json:"from" jsonschema:"the calling service's name"`
	To    string   `json:"to" jsonschema:"the called service's name"`
	Ports []string `json:"ports,omitempty" jsonschema:"such as 5432; empty allows every port"`
}

type TemplateDraftIn struct {
	Template    string                `json:"template" jsonschema:"a template you manage"`
	FromApps    *FromAppsIn           `json:"fromApps,omitempty"`
	Services    []TemplateServiceSpec `json:"services,omitempty"`
	Connections []TemplateConnection  `json:"connections,omitempty"`
}

type PublishTemplateIn struct {
	Template   string `json:"template"`
	Notes      string `json:"notes,omitempty" jsonschema:"what this version changes, for the people who deployed earlier ones"`
	Importance string `json:"importance,omitempty" jsonschema:"normal (default), recommended or urgent: how strongly deploys of older versions are told to upgrade"`
}

type TemplateDraftOut struct {
	Template string   `json:"template"`
	Services []string `json:"services"`
	Problems []string `json:"problems" jsonschema:"what keeps the draft from being published; empty means it can be"`
	Next     string   `json:"next"`
}

var keyClean = regexp.MustCompile(`[^a-z0-9]+`)

func serviceKey(name string) string {
	k := strings.Trim(keyClean.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if k == "" {
		k = "service"
	}
	return k
}

// templateDoc is the document the API stores, as JSON.
type templateDoc struct {
	Services []map[string]any `json:"services"`
}

func serviceFromSpec(s TemplateServiceSpec) (map[string]any, error) {
	if (s.Image == "") == (s.Repo == nil) {
		return nil, fmt.Errorf("service %s: give either image or repo", s.Name)
	}
	spec := map[string]any{"routes": []any{}}
	port := int32(8080)
	if s.Port != nil {
		port = *s.Port
	}
	spec["port"] = port
	n := s.Instances
	if n < 1 {
		n = 1
	}
	spec["instances"] = map[string]any{"min": n, "max": n}
	res := map[string]string{"cpu": firstNonEmpty(s.CPU, "100m"), "memory": firstNonEmpty(s.Memory, "256Mi")}
	spec["resources"] = res
	if len(s.Command) > 0 {
		spec["command"] = s.Command
	}
	if s.Volume != nil {
		spec["volume"] = map[string]any{"mountPath": s.Volume.MountPath, "sizeGi": s.Volume.SizeGi}
		spec["deploy"] = map[string]any{"workload": "stateful", "strategy": "rolling"}
	}
	if len(s.ConfigFiles) > 0 {
		spec["configFiles"] = s.ConfigFiles
	}
	vars := []map[string]any{}
	for _, v := range s.Variables {
		vars = append(vars, map[string]any{"name": v.Name, "value": v.Value, "description": v.Description, "optional": v.Optional, "secret": v.Secret})
	}
	out := map[string]any{"key": firstNonEmpty(s.Key, serviceKey(s.Name)), "name": s.Name, "spec": spec, "variables": vars}
	if s.Repo != nil {
		if err := checkStatic(s.Repo.Builder, s.Repo.StaticScript != "" || s.Repo.StaticOutput != ""); err != nil {
			return nil, fmt.Errorf("%s: %w", s.Name, err)
		}
		out["source"] = "repo"
		out["repo"] = s.Repo.builder(map[string]any{"url": s.Repo.URL, "branch": s.Repo.Branch, "dockerfile": firstNonEmpty(s.Repo.Dockerfile, "Dockerfile"),
			"context": s.Repo.Context, "target": s.Repo.Target})
	} else {
		out["source"] = "image"
		out["image"] = s.Image
		out["tagInput"] = s.TagInput
	}
	return out, nil
}

// servicesFromApps copies apps of an environment as template services.
func (c *call) servicesFromApps(ctx context.Context, in FromAppsIn) ([]map[string]any, error) {
	ref, _, err := c.environment(ctx, in.Project, in.Environment)
	if err != nil {
		return nil, err
	}
	all, err := c.apps(ctx, ref)
	if err != nil {
		return nil, err
	}
	picked := map[string]apiApp{}
	var order []apiApp
	for _, name := range in.Apps {
		a, err := findApp(all, ref, name)
		if err != nil {
			return nil, err
		}
		picked[a.Name] = a
		order = append(order, a)
	}
	if len(order) == 0 {
		return nil, errors.New("name at least one app to copy")
	}
	var out []map[string]any
	for _, a := range order {
		raw, err := json.Marshal(a.Spec)
		if err != nil {
			return nil, err
		}
		var spec render.AppSpec
		if err := json.Unmarshal(raw, &spec); err != nil {
			return nil, err
		}
		// Rules between copied apps become template rules by service name; anything else
		// (other apps, admin destinations) is left out: it may not exist where it's deployed.
		keep := func(rules []render.PolicyRule) []render.PolicyRule {
			var kept []render.PolicyRule
			for _, r := range rules {
				var peers []render.Peer
				for _, p := range r.Peers {
					if _, ok := picked[peerApp(p)]; ok {
						peers = append(peers, render.Peer{Kind: render.PeerApp, App: p.App, Ports: p.Ports})
					}
				}
				if len(peers) > 0 {
					kept = append(kept, render.PolicyRule{Peers: peers})
				}
			}
			return kept
		}
		spec.Network = render.NetworkSpec{Ingress: keep(spec.Network.Ingress), Egress: keep(spec.Network.Egress), EgressRestricted: true}
		image := spec.Image
		vars := []map[string]any{}
		for name, value := range spec.Variables {
			vars = append(vars, map[string]any{"name": name, "value": value})
		}
		for _, name := range all.SecretNames[a.ID] {
			vars = append(vars, map[string]any{"name": name, "value": "${{ secret(32) }}", "secret": true,
				"description": "Generated at deploy. In " + a.Name + " it was a secret, which isn't copied"})
		}
		spec.Image, spec.Variables, spec.Routes = "", nil, nil
		if spec.Volume != nil {
			spec.Volume.Name = "" // Each deploy names its own
		}
		specJSON, err := json.Marshal(spec)
		if err != nil {
			return nil, err
		}
		var specMap map[string]any
		_ = json.Unmarshal(specJSON, &specMap)
		svc := map[string]any{"key": serviceKey(a.Name), "name": a.Name, "spec": specMap, "variables": vars}
		if src, ok := all.RepoSources[a.ID]; ok {
			svc["source"] = "repo"
			svc["repo"] = map[string]any{"url": src.URL, "branch": src.Branch, "dockerfile": firstNonEmpty(src.Dockerfile, "Dockerfile"),
				"context": src.Context, "target": src.Target,
				"builder": src.Builder, "staticSite": src.StaticSite}
		} else {
			svc["source"] = "image"
			svc["image"] = image
		}
		out = append(out, svc)
	}
	return out, nil
}

// buildDoc puts together a draft from copied apps and described services, laid out in a row.
func (c *call) buildDoc(ctx context.Context, from *FromAppsIn, services []TemplateServiceSpec, connections []TemplateConnection) (templateDoc, error) {
	doc := templateDoc{Services: []map[string]any{}}
	if from != nil {
		copied, err := c.servicesFromApps(ctx, *from)
		if err != nil {
			return doc, err
		}
		doc.Services = copied
	}
	for _, s := range services {
		svc, err := serviceFromSpec(s)
		if err != nil {
			return doc, err
		}
		replaced := false
		for i, old := range doc.Services {
			if old["key"] == svc["key"] {
				doc.Services[i], replaced = svc, true
			}
		}
		if !replaced {
			doc.Services = append(doc.Services, svc)
		}
	}
	// connectsTo adds both sides of each connection by service name.
	find := func(name string) map[string]any {
		for _, s := range doc.Services {
			if s["name"] == name {
				return s
			}
		}
		return nil
	}
	addPeer := func(svc map[string]any, side, app string, ports []render.PolicyPort) {
		spec := svc["spec"].(map[string]any)
		net, _ := spec["network"].(map[string]any)
		if net == nil {
			net = map[string]any{"ingress": []any{}, "egress": []any{}, "egressRestricted": true}
			spec["network"] = net
		}
		rules, _ := net[side].([]any)
		net[side] = append(rules, map[string]any{"peers": []any{map[string]any{"kind": "app", "app": app, "ports": ports}}})
	}
	for _, s := range services {
		for _, conn := range s.ConnectsTo {
			connections = append(connections, TemplateConnection{From: s.Name, To: conn.To, Ports: conn.Ports})
		}
	}
	for _, conn := range connections {
		from, to := find(conn.From), find(conn.To)
		if from == nil || to == nil {
			return doc, fmt.Errorf("the connection from %s to %s names a service that isn't in the template", conn.From, conn.To)
		}
		ports, err := parsePorts(conn.Ports)
		if err != nil {
			return doc, err
		}
		addPeer(from, "egress", conn.To, ports)
		addPeer(to, "ingress", conn.From, ports)
	}
	for i, s := range doc.Services {
		s["position"] = map[string]float64{"x": float64(i) * 280, "y": 100}
	}
	return doc, nil
}

func (c *call) saveDraft(ctx context.Context, id, name string, doc templateDoc) (TemplateDraftOut, error) {
	var res struct {
		Problems []struct {
			Service string `json:"service"`
			Message string `json:"message"`
		} `json:"problems"`
	}
	if err := c.do(ctx, routeTemplateDraft, map[string]string{"templateID": id}, nil, map[string]any{"doc": doc}, &res); err != nil {
		return TemplateDraftOut{}, err
	}
	out := TemplateDraftOut{Template: name, Services: []string{}, Problems: []string{}}
	for _, s := range doc.Services {
		out.Services = append(out.Services, fmt.Sprint(s["name"]))
	}
	for _, p := range res.Problems {
		out.Problems = append(out.Problems, strings.TrimPrefix(fmt.Sprintf("%s: %s", p.Service, p.Message), ": "))
	}
	out.Next = "Saved as a draft only its managers see. Fix any problems with save_template_draft, then publish_template. Who may use it is set in the web app."
	return out, nil
}

// managedTemplate finds a template the person may change, published or not.
func (c *call) managedTemplate(ctx context.Context, name string) (string, string, error) {
	var res struct {
		Templates []struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			CanManage bool   `json:"canManage"`
		} `json:"templates"`
	}
	if err := c.get(ctx, routeTemplates, nil, nil, &res); err != nil {
		return "", "", err
	}
	var ids, names []string
	for _, t := range res.Templates {
		if t.CanManage {
			ids, names = append(ids, t.ID), append(names, t.Name)
		}
	}
	i, ok := match(name, ids, names)
	if !ok {
		return "", "", notFound("template you manage", name, names)
	}
	return ids[i], names[i], nil
}

func init() {
	safe := false
	define(&mcp.Tool{Name: "create_template", Title: "Create a template",
		Description: "Creates a template, a group of apps others can add to their environments in one go, for people allowed to create templates. Build it from apps that already run in an environment (fromApps), from services described here, or both. It starts as a draft; publish_template makes it available.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &safe}},
		true, with(routeCreateTemplate, routeTemplateDraft), func(ctx context.Context, c *call, in CreateTemplateIn) (TemplateDraftOut, error) {
			if in.FromApps == nil && len(in.Services) == 0 {
				return TemplateDraftOut{}, errors.New("give fromApps, services, or both")
			}
			doc, err := c.buildDoc(ctx, in.FromApps, in.Services, in.Connections)
			if err != nil {
				return TemplateDraftOut{}, err
			}
			var created struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			}
			if err := c.do(ctx, routeCreateTemplate, nil, nil, map[string]string{"name": in.Name, "description": in.Description, "category": in.Category, "iconUrl": ""}, &created); err != nil {
				return TemplateDraftOut{}, err
			}
			return c.saveDraft(ctx, created.ID, created.Name, doc)
		})

	define(&mcp.Tool{Name: "save_template_draft", Title: "Replace a template's draft",
		Description: "Replaces the draft of a template you manage with services copied from apps and/or described here. Published versions don't change until the draft is published.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &safe, IdempotentHint: true}},
		true, []string{routeProjects, routeEnvironments, routeApps, routeTemplates, routeTemplateDraft}, func(ctx context.Context, c *call, in TemplateDraftIn) (TemplateDraftOut, error) {
			if in.FromApps == nil && len(in.Services) == 0 {
				return TemplateDraftOut{}, errors.New("give fromApps, services, or both")
			}
			id, name, err := c.managedTemplate(ctx, in.Template)
			if err != nil {
				return TemplateDraftOut{}, err
			}
			doc, err := c.buildDoc(ctx, in.FromApps, in.Services, in.Connections)
			if err != nil {
				return TemplateDraftOut{}, err
			}
			return c.saveDraft(ctx, id, name, doc)
		})

	define(&mcp.Tool{Name: "publish_template", Title: "Publish a template",
		Description: "Publishes a template's draft as its next version, so people with access can deploy it, and environments running an older version are told it's available.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &safe}},
		true, []string{routeTemplates, routePublishTemplate}, func(ctx context.Context, c *call, in PublishTemplateIn) (ActionOut, error) {
			id, name, err := c.managedTemplate(ctx, in.Template)
			if err != nil {
				return ActionOut{}, err
			}
			importance := firstNonEmpty(in.Importance, "normal")
			var res struct {
				Version int `json:"version"`
			}
			err = c.do(ctx, routePublishTemplate, map[string]string{"templateID": id}, nil, map[string]string{"notes": in.Notes, "importance": importance}, &res)
			var ae *apiError
			if errors.As(err, &ae) {
				var detail struct {
					Problems []struct{ Service, Message string } `json:"problems"`
				}
				if json.Unmarshal(ae.body, &detail) == nil && len(detail.Problems) > 0 {
					var parts []string
					for _, p := range detail.Problems {
						parts = append(parts, strings.TrimPrefix(p.Service+": "+p.Message, ": "))
					}
					return ActionOut{}, fmt.Errorf("%s: %s", ae.message, strings.Join(parts, "; "))
				}
			}
			if err != nil {
				return ActionOut{}, err
			}
			return ActionOut{Status: fmt.Sprintf("published %s version %d", name, res.Version), Next: "People with access can now deploy it with deploy_template. Who has access is set in the web app."}, nil
		})
}
