package mcpsrv

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Routes the read tools call.
const (
	routeProjects     = "GET /projects"
	routeEnvironments = "GET /projects/{projectID}/environments"
	routeApps         = "GET /projects/{projectID}/environments/{environmentID}/apps"
	routeChanges      = "GET /projects/{projectID}/environments/{environmentID}/changes"
)

// What the API returns, the fields the tools use.

type apiProjects struct {
	Projects []struct {
		ID           string `json:"id"`
		Name         string `json:"name"`
		Slug         string `json:"slug"`
		Environments []struct {
			Name       string `json:"name"`
			Production bool   `json:"production"`
			Apps       []struct {
				Name  string `json:"name"`
				State string `json:"state"`
			} `json:"apps"`
		} `json:"environments"`
	} `json:"projects"`
}

type apiEnvironment struct {
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	Namespace         string   `json:"namespace"`
	ClusterName       string   `json:"clusterName"`
	Production        bool     `json:"production"`
	RequireApproval   bool     `json:"requireApproval"`
	AllowSelfApproval bool     `json:"allowSelfApproval"`
	Connected         bool     `json:"connected"`
	Domains           []string `json:"domains"`
	DefaultDomain     string   `json:"defaultDomain"`
	ApprovalDomains   []string `json:"approvalDomains"`
	PullRequest       *struct {
		Number     int    `json:"number"`
		Title      string `json:"title"`
		URL        string `json:"url"`
		HeadBranch string `json:"headBranch"`
		BaseName   string `json:"baseName"`
	} `json:"pullRequest"`
}

type apiInstance struct {
	Name     string `json:"name"`
	State    string `json:"state"`
	Outdated bool   `json:"outdated"`
	Restarts int    `json:"restarts"`
	Message  string `json:"message"`
}

type apiApp struct {
	ID               string         `json:"id"`
	Name             string         `json:"name"`
	LatestRevision   int            `json:"latestRevision"`
	DeployedRevision *int           `json:"deployedRevision"`
	Spec             map[string]any `json:"spec"`
	Status           *struct {
		Ready     int           `json:"ready"`
		Updated   int           `json:"updated"`
		Desired   int           `json:"desired"`
		Phase     string        `json:"phase"`
		Message   string        `json:"message"`
		Instances []apiInstance `json:"instances"`
	} `json:"status"`
	DeployStatus    string      `json:"deployStatus"`
	DeployError     string      `json:"deployError"`
	Rollout         *apiRollout `json:"rollout"`
	StoppedAt       *time.Time  `json:"stoppedAt"`
	TemplateService string      `json:"templateService"`
}

type apiRepoSource struct {
	URL        string `json:"url"`
	Branch     string `json:"branch"`
	Dockerfile string `json:"dockerfile"`
	WaitForCI  bool   `json:"waitForCi"`
	Context    string `json:"context,omitempty"`
	Target     string `json:"target,omitempty"`
	Builder    string `json:"builder,omitempty"` // dockerfile or buildpacks; dockerfile then isn't used
	StaticSite *struct {
		Script string `json:"script"`
		Output string `json:"output"`
	} `json:"staticSite,omitempty"`
}

type apiBuild struct {
	CommitSha string    `json:"commitSha"`
	Status    string    `json:"status"`
	Message   string    `json:"message"`
	CreatedAt time.Time `json:"createdAt"`
	RunStatus string    `json:"runStatus"`
	RunError  string    `json:"runError"`
}

type apiAlert struct {
	Kind         string    `json:"kind"`
	Name         string    `json:"name"`
	Value        float64   `json:"value"`
	Threshold    float64   `json:"threshold"`
	OpenedAt     time.Time `json:"openedAt"`
	Acknowledged bool      `json:"acknowledged"`
}

type apiEndpointNotice struct {
	AppID  string `json:"appId"`
	Host   string `json:"host"`
	Path   string `json:"path"`
	Status string `json:"status"`
	Reason string `json:"reason"`
}

type apiApps struct {
	Apps        []apiApp                 `json:"apps"`
	RepoSources map[string]apiRepoSource `json:"repoSources"`
	Builds      map[string]apiBuild      `json:"builds"`
	Alerts      map[string][]apiAlert    `json:"alerts"`
	Endpoints   []apiEndpointNotice      `json:"endpoints"`
	SecretNames map[string][]string      `json:"secretNames"`
}

type apiChanges struct {
	Apps []struct {
		AppID string `json:"appId"`
		Name  string `json:"name"`
		New   bool   `json:"new"`
		Items []struct {
			Kind string `json:"kind"`
			Op   string `json:"op"`
			Name string `json:"name"`
			From string `json:"from"`
			To   string `json:"to"`
		} `json:"items"`
	} `json:"apps"`
}

// Resolving names.

type envRef struct {
	projectID, project, environmentID, environment string
}

func (e envRef) params() map[string]string {
	return map[string]string{"projectID": e.projectID, "environmentID": e.environmentID}
}

func (c *call) projects(ctx context.Context) (apiProjects, error) {
	var out apiProjects
	return out, c.get(ctx, routeProjects, nil, nil, &out)
}

// project finds a project by name, slug or ID. It asks for the projects without their
// environments and apps: every tool that names a project starts here.
func (c *call) project(ctx context.Context, name string) (string, string, error) {
	var ps apiProjects
	if err := c.get(ctx, routeProjects, nil, url.Values{"overview": {"false"}}, &ps); err != nil {
		return "", "", err
	}
	ids, names := make([]string, len(ps.Projects)), make([]string, len(ps.Projects))
	for i, p := range ps.Projects {
		ids[i], names[i] = p.ID, p.Name
	}
	i, ok := match(name, ids, names)
	if !ok {
		// A project's slug works too.
		for j, p := range ps.Projects {
			if p.Slug == name {
				i, ok = j, true
			}
		}
	}
	if !ok {
		return "", "", notFound("project", name, names)
	}
	return ps.Projects[i].ID, ps.Projects[i].Name, nil
}

func (c *call) environments(ctx context.Context, projectID string) ([]apiEnvironment, error) {
	var out struct {
		Environments []apiEnvironment `json:"environments"`
	}
	err := c.get(ctx, routeEnvironments, map[string]string{"projectID": projectID}, nil, &out)
	return out.Environments, err
}

func (c *call) environment(ctx context.Context, project, environment string) (envRef, apiEnvironment, error) {
	pid, pname, err := c.project(ctx, project)
	if err != nil {
		return envRef{}, apiEnvironment{}, err
	}
	envs, err := c.environments(ctx, pid)
	if err != nil {
		return envRef{}, apiEnvironment{}, err
	}
	ids, names := make([]string, len(envs)), make([]string, len(envs))
	for i, e := range envs {
		ids[i], names[i] = e.ID, e.Name
	}
	i, ok := match(environment, ids, names)
	if !ok {
		return envRef{}, apiEnvironment{}, notFound(fmt.Sprintf("environment in %s", pname), environment, names)
	}
	return envRef{projectID: pid, project: pname, environmentID: envs[i].ID, environment: envs[i].Name}, envs[i], nil
}

func (c *call) apps(ctx context.Context, ref envRef) (apiApps, error) {
	var out apiApps
	return out, c.get(ctx, routeApps, ref.params(), nil, &out)
}

func findApp(all apiApps, ref envRef, name string) (apiApp, error) {
	ids, names := make([]string, len(all.Apps)), make([]string, len(all.Apps))
	for i, a := range all.Apps {
		ids[i], names[i] = a.ID, a.Name
	}
	i, ok := match(name, ids, names)
	if !ok {
		return apiApp{}, notFound(fmt.Sprintf("app in %s/%s", ref.project, ref.environment), name, names)
	}
	return all.Apps[i], nil
}

// What the tools return.

type AppSummary struct {
	Name           string `json:"name"`
	Source         string `json:"source" jsonschema:"the image, or the repo and branch aduana builds from"`
	State          string `json:"state" jsonschema:"running, starting, degraded, failing, stopped, not deployed, or deploy failed"`
	Instances      string `json:"instances,omitempty" jsonschema:"ready of desired instances"`
	Problem        string `json:"problem,omitempty" jsonschema:"what is wrong, in plain words, when something is"`
	PendingChanges bool   `json:"pendingChanges" jsonschema:"saved changes that aren't deployed yet"`
	OpenAlerts     int    `json:"openAlerts,omitempty"`
}

func source(a apiApp, all apiApps) string {
	if src, ok := all.RepoSources[a.ID]; ok {
		return fmt.Sprintf("repo %s, branch %s", src.URL, src.Branch)
	}
	img, _ := a.Spec["image"].(string)
	return "image " + img
}

// summarize says how an app is doing in a few words.
func summarize(a apiApp, all apiApps) AppSummary {
	s := AppSummary{Name: a.Name, Source: source(a, all), OpenAlerts: len(all.Alerts[a.ID]),
		PendingChanges: a.DeployedRevision == nil || *a.DeployedRevision != a.LatestRevision}
	if a.Status != nil {
		s.Instances = fmt.Sprintf("%d/%d ready", a.Status.Ready, a.Status.Desired)
	}
	switch {
	case a.StoppedAt != nil:
		s.State = "stopped"
	case a.DeployedRevision == nil:
		s.State = "not deployed"
		if b, ok := all.Builds[a.ID]; ok && (b.Status == "failed" || b.RunStatus == "failed") {
			s.State, s.Problem = "deploy failed", firstNonEmpty(b.RunError, b.Message, "the build failed")
		}
	case a.DeployStatus == "failed":
		s.State, s.Problem = "deploy failed", a.DeployError
	case a.Status == nil:
		s.State = "starting"
	case a.Status.Phase == "healthy":
		s.State = "running"
	case a.Status.Phase == "progressing":
		s.State = "starting"
	default:
		s.State = "degraded"
		if a.Status.Ready == 0 && a.Status.Desired > 0 {
			s.State = "failing"
		}
		s.Problem = a.Status.Message
		for _, in := range a.Status.Instances {
			if s.Problem == "" && in.Message != "" {
				s.Problem = in.Message
			}
		}
	}
	return s
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

// Tools.

type WhoamiOut struct {
	Name              string    `json:"name"`
	Email             string    `json:"email"`
	Role              string    `json:"role"`
	Client            string    `json:"client" jsonschema:"the MCP client this connection was allowed for"`
	CanMakeChanges    bool      `json:"canMakeChanges" jsonschema:"false when the connection is read only"`
	ConnectionEndsAt  time.Time `json:"connectionEndsAt" jsonschema:"after this the person signs in and allows the client again"`
	AduanaURL         string    `json:"aduanaUrl"`
	PermissionSummary any       `json:"permissions" jsonschema:"the person's role permissions and their permissions per project"`
}

type ProjectIn struct {
	Project string `json:"project" jsonschema:"project name"`
}

type EnvironmentIn struct {
	Project     string `json:"project" jsonschema:"project name"`
	Environment string `json:"environment" jsonschema:"environment name, such as dev or prod"`
}

type AppIn struct {
	Project     string `json:"project" jsonschema:"project name"`
	Environment string `json:"environment" jsonschema:"environment name, such as dev or prod"`
	App         string `json:"app" jsonschema:"app name"`
}

type ProjectsOut struct {
	Projects []ProjectOut `json:"projects"`
}

type ProjectOut struct {
	Name         string           `json:"name"`
	Environments []EnvironmentApp `json:"environments"`
}

type EnvironmentApp struct {
	Name       string         `json:"name"`
	Production bool           `json:"production,omitempty"`
	Apps       int            `json:"apps"`
	ByState    map[string]int `json:"appsByState,omitempty"`
}

type EnvironmentsOut struct {
	Project      string           `json:"project"`
	Environments []EnvironmentOut `json:"environments"`
}

type EnvironmentOut struct {
	Name             string   `json:"name"`
	Cluster          string   `json:"cluster"`
	ClusterConnected bool     `json:"clusterConnected" jsonschema:"whether the cluster's agent is connected; deploys and logs need it"`
	Namespace        string   `json:"namespace"`
	Production       bool     `json:"production"`
	RequiresApproval bool     `json:"requiresApproval" jsonschema:"deploys become requests that someone approves in the web app"`
	SelfApproval     bool     `json:"selfApprovalAllowed,omitempty"`
	Domains          []string `json:"domains" jsonschema:"domains apps here may use for external endpoints"`
	DefaultDomain    string   `json:"defaultDomain,omitempty"`
	ApprovalDomains  []string `json:"approvalDomains,omitempty" jsonschema:"domains whose new endpoints wait for an admin's approval"`
	PullRequest      string   `json:"pullRequest,omitempty" jsonschema:"set on an environment made for a pull request"`
}

type AppsOut struct {
	Project     string       `json:"project"`
	Environment string       `json:"environment"`
	Apps        []AppSummary `json:"apps"`
}

type AppOut struct {
	AppSummary
	ID               string           `json:"id"`
	Repo             *apiRepoSource   `json:"repo,omitempty"`
	LatestBuild      *apiBuild        `json:"latestBuild,omitempty"`
	Settings         map[string]any   `json:"settings" jsonschema:"the latest saved settings, deployed or not"`
	DeployedRevision *int             `json:"deployedRevision"`
	LatestRevision   int              `json:"latestRevision"`
	InstanceDetails  []apiInstance    `json:"instanceDetails,omitempty"`
	Secrets          []string         `json:"secrets" jsonschema:"secret names; values are never shown"`
	Pending          []PendingItem    `json:"pendingChangeDetails,omitempty"`
	Alerts           []apiAlert       `json:"alerts,omitempty"`
	EndpointNotices  []EndpointNotice `json:"endpointNotices,omitempty" jsonschema:"external endpoints that don't serve yet"`
	FromTemplate     string           `json:"fromTemplate,omitempty"`
	Rollout          *RolloutOut      `json:"rollout,omitempty" jsonschema:"for a blue/green app: which version serves, and the new one while it waits"`
	BaseImage        string           `json:"baseImage,omitempty" jsonschema:"for an app built with buildpacks: whether an update of its operating system packages is available, and what it fixes"`
	Runtime          string           `json:"runtime,omitempty" jsonschema:"for an app built with buildpacks: the known vulnerabilities in its language runtime, and whether aduana rebuilds the app to fix them"`
}

// apiBaseImage is how an app's base image stands next to the current one.
type apiBaseImage struct {
	Status   string         `json:"status"`
	Compared bool           `json:"compared"`
	Fixes    int            `json:"fixes"`
	Adds     int            `json:"adds"`
	Counts   map[string]int `json:"counts"`
	Target   string         `json:"target"`
	Failed   string         `json:"failed"`
	Auto     bool           `json:"automatic"`
	Skipped  string         `json:"skipped"`
	Paused   bool           `json:"paused"`
	Update   *struct {
		Kind  string `json:"kind"`
		State string `json:"state"`
	} `json:"update"`
}

// apiRuntime is what's wrong with an app's language runtime.
type apiRuntime struct {
	Fixes    int      `json:"fixes"`
	Runtimes []string `json:"runtimes"`
	Auto     bool     `json:"automatic"`
	Failed   string   `json:"failed"`
}

func (r apiRuntime) summary() string {
	if r.Fixes == 0 {
		return ""
	}
	out := fmt.Sprintf("Its language runtime (%s) has %d known vulnerabilities with a fix.", strings.Join(r.Runtimes, ", "), r.Fixes)
	if r.Auto {
		out += " aduana rebuilds it by itself when newer build tools are out."
	} else {
		out += " Building the app again may fix them."
	}
	if r.Failed != "" {
		out += " The last rebuild didn't go out: " + r.Failed
	}
	return out
}

func (b apiBaseImage) summary() string {
	if b.Update != nil && b.Update.Kind == "rebuild" {
		return map[string]string{"updating": "aduana is rebuilding it to fix its language runtime.", "scanning": "Its rebuild is being scanned; it deploys by itself after that if it fixes anything.",
			"approval": "A rebuild that fixes its language runtime is waiting for approval in the web app."}[b.Update.State]
	}
	if b.Update != nil {
		return map[string]string{"scanning": "An update of its base image is being scanned; it deploys by itself after that.",
			"approval": "An update of its base image is waiting for approval in the web app."}[b.Update.State] + map[bool]string{true: "Its base image is being updated."}[b.Update.State == "updating"]
	}
	switch b.Status {
	case "current":
		return "It runs on the latest base image."
	case "checking":
		return "A new base image is being checked."
	case "rebuild":
		return "The new base image is another OS version: build the app again in the web app to move to it."
	}
	out := "A base image update is available."
	if b.Compared && b.Fixes == 0 {
		out += " It fixes no known vulnerabilities."
	} else if b.Compared {
		var parts []string
		for _, sev := range []string{"critical", "high", "medium", "low", "unknown"} {
			if n := b.Counts[sev]; n > 0 {
				parts = append(parts, fmt.Sprintf("%d %s", n, sev))
			}
		}
		out += fmt.Sprintf(" It fixes %d known vulnerabilities (%s).", b.Fixes, strings.Join(parts, ", "))
	}
	if b.Compared && b.Adds > 0 {
		out += fmt.Sprintf(" The newer packages have %d of their own.", b.Adds)
	}
	switch {
	case b.Skipped != "":
		out += " It won't come by itself, because this app skips it (" + strings.ReplaceAll(b.Skipped, "_", " ") + ")."
	case b.Paused:
		out += " Automatic updates to it are paused, because it broke other apps."
	case b.Auto:
		out += " It comes by itself."
	}
	if b.Failed != "" {
		out += " The last try didn't go out: " + b.Failed
	}
	return out
}

func (c *call) baseImage(ctx context.Context, a appRef) (*apiBaseImage, *apiRuntime, error) {
	var res struct {
		BaseImage *apiBaseImage `json:"baseImage"`
		Runtime   *apiRuntime   `json:"runtime"`
	}
	err := c.get(ctx, routeBaseUpdate, a.params(), nil, &res)
	return res.BaseImage, res.Runtime, err
}

type PendingItem struct {
	Kind string `json:"kind" jsonschema:"variable, secret, setting, or platform"`
	Op   string `json:"op" jsonschema:"add, change, or remove"`
	Name string `json:"name"`
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
}

type EndpointNotice struct {
	Host   string `json:"host"`
	Path   string `json:"path"`
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

func environmentOut(e apiEnvironment) EnvironmentOut {
	eo := EnvironmentOut{Name: e.Name, Cluster: e.ClusterName, ClusterConnected: e.Connected, Namespace: e.Namespace,
		Production: e.Production, RequiresApproval: e.RequireApproval, SelfApproval: e.AllowSelfApproval,
		Domains: e.Domains, DefaultDomain: e.DefaultDomain, ApprovalDomains: e.ApprovalDomains}
	if eo.Domains == nil {
		eo.Domains = []string{}
	}
	if pr := e.PullRequest; pr != nil {
		eo.PullRequest = fmt.Sprintf("#%d %s (%s, from %s) %s", pr.Number, pr.Title, pr.HeadBranch, pr.BaseName, pr.URL)
	}
	return eo
}

func init() {
	define(&mcp.Tool{Name: "whoami", Title: "Who am I",
		Description: "Who this connection acts as, whether it may make changes, when it ends, and the person's permissions."},
		false, nil, func(ctx context.Context, c *call, _ struct{}) (WhoamiOut, error) {
			id, err := c.b.Identity(ctx, c.token)
			if err != nil {
				return WhoamiOut{}, err
			}
			return WhoamiOut{Name: id.Name, Email: id.Email, Role: id.Role, Client: id.Client, CanMakeChanges: id.CanChange,
				ConnectionEndsAt: id.ConnectionEnds, AduanaURL: id.URL, PermissionSummary: id.Access}, nil
		})

	define(&mcp.Tool{Name: "list_projects", Title: "List projects",
		Description: "The projects the person can see, with their environments and how many apps each runs. Start here to learn the names other tools take."},
		false, []string{routeProjects}, func(ctx context.Context, c *call, _ struct{}) (ProjectsOut, error) {
			ps, err := c.projects(ctx)
			if err != nil {
				return ProjectsOut{}, err
			}
			out := ProjectsOut{Projects: []ProjectOut{}}
			for _, p := range ps.Projects {
				po := ProjectOut{Name: p.Name, Environments: []EnvironmentApp{}}
				for _, e := range p.Environments {
					ea := EnvironmentApp{Name: e.Name, Production: e.Production, Apps: len(e.Apps), ByState: map[string]int{}}
					for _, a := range e.Apps {
						ea.ByState[a.State]++
					}
					po.Environments = append(po.Environments, ea)
				}
				out.Projects = append(out.Projects, po)
			}
			return out, nil
		})

	define(&mcp.Tool{Name: "list_environments", Title: "List environments",
		Description: "A project's environments: the cluster each runs on, whether deploys there need approval, and the domains its apps may use."},
		false, []string{routeProjects, routeEnvironments}, func(ctx context.Context, c *call, in ProjectIn) (EnvironmentsOut, error) {
			pid, pname, err := c.project(ctx, in.Project)
			if err != nil {
				return EnvironmentsOut{}, err
			}
			envs, err := c.environments(ctx, pid)
			if err != nil {
				return EnvironmentsOut{}, err
			}
			out := EnvironmentsOut{Project: pname, Environments: []EnvironmentOut{}}
			for _, e := range envs {
				out.Environments = append(out.Environments, environmentOut(e))
			}
			return out, nil
		})

	define(&mcp.Tool{Name: "list_apps", Title: "List apps",
		Description: "The apps in an environment, each with its source, whether it runs, what's wrong when something is, and whether it has changes that aren't deployed."},
		false, []string{routeProjects, routeEnvironments, routeApps}, func(ctx context.Context, c *call, in EnvironmentIn) (AppsOut, error) {
			ref, _, err := c.environment(ctx, in.Project, in.Environment)
			if err != nil {
				return AppsOut{}, err
			}
			all, err := c.apps(ctx, ref)
			if err != nil {
				return AppsOut{}, err
			}
			out := AppsOut{Project: ref.project, Environment: ref.environment, Apps: []AppSummary{}}
			for _, a := range all.Apps {
				out.Apps = append(out.Apps, summarize(a, all))
			}
			return out, nil
		})

	define(&mcp.Tool{Name: "get_app", Title: "Get an app",
		Description: "One app in full: its settings, source, latest build, instances, secret names, base image updates, changes waiting to be deployed, open alerts, and endpoints or custom domains."},
		false, []string{routeProjects, routeEnvironments, routeApps, routeChanges, routeBaseUpdate},
		func(ctx context.Context, c *call, in AppIn) (AppOut, error) {
			ref, _, err := c.environment(ctx, in.Project, in.Environment)
			if err != nil {
				return AppOut{}, err
			}
			all, err := c.apps(ctx, ref)
			if err != nil {
				return AppOut{}, err
			}
			a, err := findApp(all, ref, in.App)
			if err != nil {
				return AppOut{}, err
			}
			out := AppOut{AppSummary: summarize(a, all), ID: a.ID, Settings: a.Spec, DeployedRevision: a.DeployedRevision,
				LatestRevision: a.LatestRevision, Secrets: all.SecretNames[a.ID], Alerts: all.Alerts[a.ID], FromTemplate: a.TemplateService,
				Rollout: rollout(a)}
			if out.Secrets == nil {
				out.Secrets = []string{}
			}
			if src, ok := all.RepoSources[a.ID]; ok {
				out.Repo = &src
				if src.Builder == "buildpacks" {
					base, runtime, err := c.baseImage(ctx, appRef{env: ref, app: a})
					if err != nil {
						return AppOut{}, err
					}
					if base != nil {
						out.BaseImage = base.summary()
					}
					if runtime != nil {
						out.Runtime = runtime.summary()
					}
				}
			}
			if b, ok := all.Builds[a.ID]; ok {
				out.LatestBuild = &b
			}
			if a.Status != nil {
				out.InstanceDetails = a.Status.Instances
			}
			for _, n := range all.Endpoints {
				if n.AppID == a.ID {
					out.EndpointNotices = append(out.EndpointNotices, EndpointNotice{Host: n.Host, Path: n.Path, Status: n.Status, Reason: n.Reason})
				}
			}
			var changes apiChanges
			if err := c.get(ctx, routeChanges, ref.params(), nil, &changes); err != nil {
				return AppOut{}, err
			}
			for _, ac := range changes.Apps {
				if ac.AppID != a.ID {
					continue
				}
				for _, it := range ac.Items {
					out.Pending = append(out.Pending, PendingItem{Kind: it.Kind, Op: it.Op, Name: it.Name, From: it.From, To: it.To})
				}
			}
			return out, nil
		})
}
