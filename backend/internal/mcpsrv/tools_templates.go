package mcpsrv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"aduana/backend/internal/render"
)

// Templates (groups of apps an admin or a team published), external endpoints (routes)
// and custom domains.

const (
	routeTemplates      = "GET /templates"
	routeTemplate       = "GET /templates/{templateID}"
	routeDeployTemplate = "POST /projects/{projectID}/environments/{environmentID}/templates/{templateID}/deploy"
	routeAddDomain      = "POST /projects/{projectID}/environments/{environmentID}/apps/{appID}/domains"
	routeVerifyDomain   = "POST /projects/{projectID}/environments/{environmentID}/apps/{appID}/domains/{domainID}/verify"
)

type apiTemplate struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Description   string   `json:"description"`
	Category      string   `json:"category"`
	LatestVersion int      `json:"latestVersion"`
	ArchivedAt    *string  `json:"archivedAt"`
	Services      []string `json:"services"`
	Deploys       int      `json:"deploys"`
}

type apiTemplateService struct {
	Key      string `json:"key"`
	Name     string `json:"name"`
	Source   string `json:"source"`
	Image    string `json:"image"`
	TagInput bool   `json:"tagInput"`
	Repo     *struct {
		URL    string `json:"url"`
		Branch string `json:"branch"`
	} `json:"repo"`
	Variables []struct {
		Name        string `json:"name"`
		Value       string `json:"value"`
		Description string `json:"description"`
		Optional    bool   `json:"optional"`
		Secret      bool   `json:"secret"`
	} `json:"variables"`
	Spec struct {
		Port    int                `json:"port"`
		Network render.NetworkSpec `json:"network"`
	} `json:"spec"`
}

func (c *call) templates(ctx context.Context) ([]apiTemplate, error) {
	var res struct {
		Templates []apiTemplate `json:"templates"`
	}
	return res.Templates, c.get(ctx, routeTemplates, nil, nil, &res)
}

// template finds a published template the person may use, by name or ID.
func (c *call) template(ctx context.Context, name string) (apiTemplate, error) {
	all, err := c.templates(ctx)
	if err != nil {
		return apiTemplate{}, err
	}
	var usable []apiTemplate
	for _, t := range all {
		if t.LatestVersion > 0 && t.ArchivedAt == nil {
			usable = append(usable, t)
		}
	}
	ids, names := make([]string, len(usable)), make([]string, len(usable))
	for i, t := range usable {
		ids[i], names[i] = t.ID, t.Name
	}
	i, ok := match(name, ids, names)
	if !ok {
		return apiTemplate{}, notFound("published template", name, names)
	}
	return usable[i], nil
}

// Outputs.

type TemplateOut struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Category    string   `json:"category,omitempty"`
	Version     int      `json:"version"`
	Apps        []string `json:"apps" jsonschema:"the services it deploys, each as an app"`
	Deploys     int      `json:"deploys"`
}

type TemplatesOut struct {
	Templates []TemplateOut `json:"templates"`
}

type TemplateServiceOut struct {
	Key       string           `json:"key" jsonschema:"what deploy_template's inputs are keyed by"`
	Name      string           `json:"name" jsonschema:"the app's default name"`
	Source    string           `json:"source"`
	TagInput  bool             `json:"tagInput,omitempty" jsonschema:"the image tag is asked for at deploy"`
	Inputs    []TemplateVarOut `json:"inputs,omitempty" jsonschema:"values that must be given at deploy"`
	Optional  []TemplateVarOut `json:"optional,omitempty" jsonschema:"values that may be given; the template's default is used otherwise"`
	Generated []string         `json:"generated,omitempty" jsonschema:"secrets aduana generates at deploy; nobody sees them"`
	Port      int              `json:"port"`
	Calls     []string         `json:"calls,omitempty" jsonschema:"other services this one may call, with ports"`
}

type TemplateVarOut struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Secret      bool   `json:"secret,omitempty"`
	Default     string `json:"default,omitempty"`
}

type TemplateDetailOut struct {
	TemplateOut
	Services []TemplateServiceOut `json:"services"`
}

type TemplateServiceIn struct {
	Key       string            `json:"key" jsonschema:"the service's key, from get_template"`
	Name      string            `json:"name,omitempty" jsonschema:"the app's name; default the template's"`
	Tag       string            `json:"tag,omitempty" jsonschema:"the image tag, when the template asks for one"`
	Branch    string            `json:"branch,omitempty" jsonschema:"for repo services: the branch, when not the template's"`
	Variables map[string]string `json:"variables,omitempty" jsonschema:"values for the service's inputs, by name"`
}

type DeployTemplateIn struct {
	Project     string              `json:"project"`
	Environment string              `json:"environment"`
	Template    string              `json:"template"`
	Version     int                 `json:"version,omitempty" jsonschema:"default the latest"`
	Services    []TemplateServiceIn `json:"services,omitempty" jsonschema:"inputs per service; services left out use their defaults"`
}

type TemplateDeployedOut struct {
	Created []string     `json:"created" jsonschema:"the apps created, not deployed yet"`
	Pending []AppChanges `json:"pendingChanges"`
	Next    string       `json:"next"`
}

func templateOut(t apiTemplate) TemplateOut {
	apps := t.Services
	if apps == nil {
		apps = []string{}
	}
	return TemplateOut{Name: t.Name, Description: t.Description, Category: t.Category, Version: t.LatestVersion, Apps: apps, Deploys: t.Deploys}
}

// Routes and domains.

type RouteIn struct {
	Host        string `json:"host" jsonschema:"a host under one of the environment's domains (list_environments), such as shop.apps.example.com"`
	Path        string `json:"path,omitempty" jsonschema:"a path prefix, default /"`
	StripPrefix bool   `json:"stripPrefix,omitempty" jsonschema:"remove the path before the request reaches the app"`
	Port        string `json:"port,omitempty" jsonschema:"the name of an extra port that serves it; default the app's main port"`
}

type RoutesIn struct {
	Project     string    `json:"project"`
	Environment string    `json:"environment"`
	App         string    `json:"app"`
	Routes      []RouteIn `json:"routes" jsonschema:"every external endpoint the app should have: this replaces the list. get_app shows the current one; an empty list removes them all"`
}

type DomainIn struct {
	Project     string `json:"project"`
	Environment string `json:"environment"`
	App         string `json:"app"`
	Host        string `json:"host" jsonschema:"the custom domain, such as www.example.com"`
}

type DomainOut struct {
	Host     string `json:"host"`
	Target   string `json:"target" jsonschema:"what the domain's CNAME record must point at"`
	Verified bool   `json:"verified"`
}

type DomainsOut struct {
	App     string      `json:"app"`
	Domains []DomainOut `json:"domains"`
	Next    string      `json:"next,omitempty"`
}

type apiDomain struct {
	ID       string `json:"id"`
	Host     string `json:"host"`
	Target   string `json:"target"`
	Verified bool   `json:"verified"`
}

func (c *call) appDomains(ctx context.Context, a appRef) ([]apiDomain, error) {
	var res struct {
		Domains []apiDomain `json:"domains"`
	}
	return res.Domains, c.get(ctx, routeAppDomains, a.params(), nil, &res)
}

func domainsOut(app string, ds []apiDomain) DomainsOut {
	out := DomainsOut{App: app, Domains: []DomainOut{}}
	for _, d := range ds {
		out.Domains = append(out.Domains, DomainOut{Host: d.Host, Target: d.Target, Verified: d.Verified})
	}
	return out
}

func init() {
	define(&mcp.Tool{Name: "list_templates", Title: "List templates",
		Description: "Templates the person may deploy: published groups of apps (a database with its admin UI, a service with its worker…) that deploy_template adds to an environment in one go."},
		false, []string{routeTemplates}, func(ctx context.Context, c *call, _ struct{}) (TemplatesOut, error) {
			all, err := c.templates(ctx)
			if err != nil {
				return TemplatesOut{}, err
			}
			out := TemplatesOut{Templates: []TemplateOut{}}
			for _, t := range all {
				if t.LatestVersion > 0 && t.ArchivedAt == nil {
					out.Templates = append(out.Templates, templateOut(t))
				}
			}
			return out, nil
		})

	define(&mcp.Tool{Name: "get_template", Title: "Read a template",
		Description: "A template's apps and what deploying it asks for: required values, optional ones with their defaults, image tags, and the secrets aduana generates."},
		false, []string{routeTemplates, routeTemplate}, func(ctx context.Context, c *call, in struct {
			Template string `json:"template" jsonschema:"template name"`
		}) (TemplateDetailOut, error) {
			t, err := c.template(ctx, in.Template)
			if err != nil {
				return TemplateDetailOut{}, err
			}
			var res struct {
				Published *struct {
					Services []apiTemplateService `json:"services"`
				} `json:"published"`
			}
			if err := c.get(ctx, routeTemplate, map[string]string{"templateID": t.ID}, nil, &res); err != nil {
				return TemplateDetailOut{}, err
			}
			out := TemplateDetailOut{TemplateOut: templateOut(t), Services: []TemplateServiceOut{}}
			if res.Published == nil {
				return out, nil
			}
			for _, s := range res.Published.Services {
				so := TemplateServiceOut{Key: s.Key, Name: s.Name, TagInput: s.TagInput, Source: "image " + s.Image, Port: s.Spec.Port}
				for _, r := range s.Spec.Network.Egress {
					for _, p := range r.Peers {
						if name := peerApp(p); name != "" {
							so.Calls = append(so.Calls, fmt.Sprintf("%s on %s", name, portsText(p.Ports)))
						}
					}
				}
				if s.Repo != nil {
					so.Source = fmt.Sprintf("repo %s, branch %s", s.Repo.URL, s.Repo.Branch)
				}
				for _, v := range s.Variables {
					vo := TemplateVarOut{Name: v.Name, Description: v.Description, Secret: v.Secret}
					switch {
					case strings.Contains(v.Value, "${{ secret("):
						so.Generated = append(so.Generated, v.Name)
					case v.Value == "" && !v.Optional:
						so.Inputs = append(so.Inputs, vo)
					default:
						if !v.Secret {
							vo.Default = v.Value
						}
						so.Optional = append(so.Optional, vo)
					}
				}
				out.Services = append(out.Services, so)
			}
			return out, nil
		})

	safe := false
	define(&mcp.Tool{Name: "deploy_template", Title: "Add a template's apps",
		Description: "Adds a template's apps to an environment, with the values it asks for (get_template lists them). The apps are created, connected as the template says, and saved, not deployed: use deploy afterwards. App names already used in the environment must be changed.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &safe}},
		true, with(routeTemplates, routeDeployTemplate, routeChanges), func(ctx context.Context, c *call, in DeployTemplateIn) (TemplateDeployedOut, error) {
			ref, _, err := c.environment(ctx, in.Project, in.Environment)
			if err != nil {
				return TemplateDeployedOut{}, err
			}
			t, err := c.template(ctx, in.Template)
			if err != nil {
				return TemplateDeployedOut{}, err
			}
			services := map[string]map[string]any{}
			for _, s := range in.Services {
				vars := s.Variables
				if vars == nil {
					vars = map[string]string{}
				}
				services[s.Key] = map[string]any{"name": s.Name, "tag": s.Tag, "branch": s.Branch, "variables": vars}
			}
			params := ref.params()
			params["templateID"] = t.ID
			var res struct {
				Apps map[string]string `json:"apps"` // Service key to app ID
			}
			err = c.do(ctx, routeDeployTemplate, params, nil, map[string]any{"version": in.Version, "services": services}, &res)
			var ae *apiError
			if errors.As(err, &ae) && len(ae.body) > 0 {
				var detail struct {
					Inputs struct {
						Missing []struct{ Service, Name string } `json:"missing"`
						Invalid []struct{ Service, Name string } `json:"invalid"`
						Taken   []string                         `json:"taken"`
					} `json:"inputs"`
				}
				if json.Unmarshal(ae.body, &detail) == nil {
					var parts []string
					for _, m := range detail.Inputs.Missing {
						parts = append(parts, fmt.Sprintf("service %s needs %s", m.Service, m.Name))
					}
					for _, m := range detail.Inputs.Invalid {
						parts = append(parts, fmt.Sprintf("service %s has an invalid %s", m.Service, m.Name))
					}
					for _, k := range detail.Inputs.Taken {
						parts = append(parts, fmt.Sprintf("service %s: an app with that name already exists here; give it another name", k))
					}
					if len(parts) > 0 {
						return TemplateDeployedOut{}, fmt.Errorf("%s. Nothing was created. %s", ae.message, strings.Join(parts, "; "))
					}
				}
			}
			if err != nil {
				return TemplateDeployedOut{}, err
			}
			created := map[string]bool{}
			for _, id := range res.Apps {
				created[id] = true
			}
			p, err := c.pending(ctx, ref)
			if err != nil {
				return TemplateDeployedOut{}, err
			}
			out := TemplateDeployedOut{Created: []string{}, Pending: []AppChanges{}, Next: savedNext}
			for _, a := range p.Apps {
				if created[a.AppID] {
					out.Created = append(out.Created, a.Name)
					out.Pending = append(out.Pending, AppChanges{App: a.Name, NeverDeployed: a.New, Changes: toItems(a.Items)})
				}
			}
			return out, nil
		})

	define(&mcp.Tool{Name: "set_routes", Title: "Set an app's external endpoints",
		Description: "Sets the external endpoints (routes) that reach an app from outside: host and path pairs under the environment's domains. This replaces the app's list. A host and path can only belong to one app; some domains need an admin to approve a new endpoint before it serves. Saved, not deployed.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &safe, IdempotentHint: true}},
		true, with(routePatchApp, routeChanges), func(ctx context.Context, c *call, in RoutesIn) (SavedOut, error) {
			a, err := c.resolveApp(ctx, AppIn{in.Project, in.Environment, in.App})
			if err != nil {
				return SavedOut{}, err
			}
			routes := make([]map[string]any, 0, len(in.Routes))
			for _, r := range in.Routes {
				path := r.Path
				if path == "" {
					path = "/"
				}
				routes = append(routes, map[string]any{"host": strings.ToLower(strings.TrimSpace(r.Host)), "path": path, "stripPrefix": r.StripPrefix, "port": r.Port})
			}
			if err := c.do(ctx, routePatchApp, a.params(), nil, map[string]any{"routes": routes}, nil); err != nil {
				return SavedOut{}, err
			}
			return c.saved(ctx, a.env, a.app.ID, fmt.Sprintf("%d external endpoints for %s", len(routes), a.app.Name))
		})

	define(&mcp.Tool{Name: "list_domains", Title: "List an app's custom domains",
		Description: "An app's custom domains (names outside the platform's domains, verified by a CNAME record) and whether each is verified."},
		false, with(routeAppDomains), func(ctx context.Context, c *call, in AppIn) (DomainsOut, error) {
			a, err := c.resolveApp(ctx, in)
			if err != nil {
				return DomainsOut{}, err
			}
			ds, err := c.appDomains(ctx, a)
			if err != nil {
				return DomainsOut{}, err
			}
			return domainsOut(a.app.Name, ds), nil
		})

	define(&mcp.Tool{Name: "add_domain", Title: "Add a custom domain",
		Description: "Adds a custom domain to an app that has an external endpoint. It serves once its DNS has a CNAME record pointing at the target this returns and verify_domain succeeds. Removing a custom domain is only done in the web app.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &safe}},
		true, with(routeAddDomain, routeAppDomains), func(ctx context.Context, c *call, in DomainIn) (DomainsOut, error) {
			a, err := c.resolveApp(ctx, AppIn{in.Project, in.Environment, in.App})
			if err != nil {
				return DomainsOut{}, err
			}
			var d apiDomain
			if err := c.do(ctx, routeAddDomain, a.params(), nil, map[string]string{"host": strings.ToLower(strings.TrimSpace(in.Host))}, &d); err != nil {
				return DomainsOut{}, err
			}
			ds, err := c.appDomains(ctx, a)
			if err != nil {
				return DomainsOut{}, err
			}
			out := domainsOut(a.app.Name, ds)
			out.Next = fmt.Sprintf("Create a CNAME record for %s pointing at %s, then call verify_domain.", d.Host, d.Target)
			return out, nil
		})

	define(&mcp.Tool{Name: "verify_domain", Title: "Verify a custom domain",
		Description: "Checks that a custom domain's CNAME record points where add_domain said, and marks it verified so it serves. DNS changes can take a while to show.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &safe, IdempotentHint: true}},
		true, with(routeAppDomains, routeVerifyDomain), func(ctx context.Context, c *call, in DomainIn) (DomainsOut, error) {
			a, err := c.resolveApp(ctx, AppIn{in.Project, in.Environment, in.App})
			if err != nil {
				return DomainsOut{}, err
			}
			ds, err := c.appDomains(ctx, a)
			if err != nil {
				return DomainsOut{}, err
			}
			host := strings.ToLower(strings.TrimSpace(in.Host))
			for _, d := range ds {
				if d.Host == host {
					params := a.params()
					params["domainID"] = d.ID
					if err := c.do(ctx, routeVerifyDomain, params, nil, map[string]any{}, nil); err != nil {
						return DomainsOut{}, err
					}
					ds, err := c.appDomains(ctx, a)
					return domainsOut(a.app.Name, ds), err
				}
			}
			names := make([]string, len(ds))
			for i, d := range ds {
				names[i] = d.Host
			}
			return DomainsOut{}, notFound("custom domain on "+a.app.Name, in.Host, names)
		})
}
