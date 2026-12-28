package mcpsrv

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Routes the change and deploy tools call.
const (
	routeCreateApp   = "POST /projects/{projectID}/environments/{environmentID}/apps"
	routePatchApp    = "PATCH /projects/{projectID}/environments/{environmentID}/apps/{appID}"
	routeUpdateRepo  = "PUT /projects/{projectID}/environments/{environmentID}/apps/{appID}/repo"
	routeVariables   = "PATCH /projects/{projectID}/environments/{environmentID}/apps/{appID}/variables"
	routeDiscard     = "POST /projects/{projectID}/environments/{environmentID}/apps/{appID}/discard"
	routeDeployEnv   = "POST /projects/{projectID}/environments/{environmentID}/deploy"
	routeDeployApp   = "POST /projects/{projectID}/environments/{environmentID}/apps/{appID}/deploy"
	routeRollback    = "POST /projects/{projectID}/environments/{environmentID}/apps/{appID}/rollback"
	routeRestart     = "POST /projects/{projectID}/environments/{environmentID}/apps/{appID}/restart"
	routeStop        = "POST /projects/{projectID}/environments/{environmentID}/apps/{appID}/stop"
	routeStart       = "POST /projects/{projectID}/environments/{environmentID}/apps/{appID}/start"
	routeDeployments = "GET /projects/{projectID}/environments/{environmentID}/apps/{appID}/deployments"
	routeDeploySteps = "GET /projects/{projectID}/environments/{environmentID}/apps/{appID}/deploy-steps"
	routeBuilds      = "GET /projects/{projectID}/environments/{environmentID}/apps/{appID}/builds"
	routeBaseUpdate  = "GET /projects/{projectID}/environments/{environmentID}/apps/{appID}/base-update"
	routeRebase      = "POST /projects/{projectID}/environments/{environmentID}/apps/{appID}/base-update"
	routeRequests    = "GET /projects/{projectID}/environments/{environmentID}/requests"
)

// Every tool that names an app resolves it through these.
var appRoutes = []string{routeProjects, routeEnvironments, routeApps}

func with(routes ...string) []string { return append(append([]string{}, appRoutes...), routes...) }

// appRef is an app resolved from its names.
type appRef struct {
	env envRef
	app apiApp
	all apiApps
}

func (a appRef) params() map[string]string {
	p := a.env.params()
	p["appID"] = a.app.ID
	return p
}

func (c *call) resolveApp(ctx context.Context, in AppIn) (appRef, error) {
	ref, _, err := c.environment(ctx, in.Project, in.Environment)
	if err != nil {
		return appRef{}, err
	}
	all, err := c.apps(ctx, ref)
	if err != nil {
		return appRef{}, err
	}
	a, err := findApp(all, ref, in.App)
	if err != nil {
		return appRef{}, err
	}
	return appRef{env: ref, app: a, all: all}, nil
}

// changes reads the environment's pending changes, with the fingerprints deploys check.
type pendingChanges struct {
	Apps []struct {
		AppID       string `json:"appId"`
		Name        string `json:"name"`
		New         bool   `json:"new"`
		Fingerprint string `json:"fingerprint"`
		Items       []struct {
			Kind string `json:"kind"`
			Op   string `json:"op"`
			Name string `json:"name"`
			From string `json:"from"`
			To   string `json:"to"`
		} `json:"items"`
	} `json:"apps"`
	Fingerprint     string `json:"fingerprint"`
	RequireApproval bool   `json:"requireApproval"`
	Held            []struct {
		Status string `json:"status"`
		Reason string `json:"reason"`
		Apps   []struct {
			Name string `json:"name"`
		} `json:"apps"`
	} `json:"held"`
}

func (c *call) pending(ctx context.Context, ref envRef) (pendingChanges, error) {
	var out pendingChanges
	return out, c.get(ctx, routeChanges, ref.params(), nil, &out)
}

// What the change tools return.

type AppChanges struct {
	App           string        `json:"app"`
	NeverDeployed bool          `json:"neverDeployed,omitempty"`
	Changes       []PendingItem `json:"changes"`
}

type SavedOut struct {
	Saved   string        `json:"saved"`
	Pending []PendingItem `json:"pendingChanges" jsonschema:"everything about this app that isn't deployed yet"`
	Next    string        `json:"next"`
}

const savedNext = "Saved, not deployed. Use deploy when the person wants these changes live."

func toItems(items []struct {
	Kind string `json:"kind"`
	Op   string `json:"op"`
	Name string `json:"name"`
	From string `json:"from"`
	To   string `json:"to"`
}) []PendingItem {
	out := make([]PendingItem, 0, len(items))
	for _, it := range items {
		out = append(out, PendingItem{Kind: it.Kind, Op: it.Op, Name: it.Name, From: it.From, To: it.To})
	}
	return out
}

// saved reports an app's pending changes after a save.
func (c *call) saved(ctx context.Context, ref envRef, appID, what string) (SavedOut, error) {
	p, err := c.pending(ctx, ref)
	if err != nil {
		return SavedOut{}, err
	}
	out := SavedOut{Saved: what, Pending: []PendingItem{}, Next: savedNext}
	for _, a := range p.Apps {
		if a.AppID == appID {
			out.Pending = toItems(a.Items)
		}
	}
	return out, nil
}

// Inputs.

type CreateAppIn struct {
	Project     string            `json:"project" jsonschema:"project name"`
	Environment string            `json:"environment" jsonschema:"environment name"`
	Name        string            `json:"name" jsonschema:"the new app's name: lowercase letters, digits and dashes"`
	Image       string            `json:"image,omitempty" jsonschema:"the container image to run, such as nginx:1.27. Leave empty for an app built from a repo"`
	Repo        *RepoIn           `json:"repo,omitempty" jsonschema:"build the app from a git repo instead of running an image"`
	Port        *int32            `json:"port,omitempty" jsonschema:"the port the app listens on; 0 for a worker that serves nothing. Default 8080"`
	Command     []string          `json:"command,omitempty" jsonschema:"replaces the image's entrypoint and arguments, in exec form"`
	CPU         string            `json:"cpu,omitempty" jsonschema:"CPU per instance: 50m, 100m, 250m, 500m, 1, 1500m, 2, 2500m, 3 or 4"`
	Memory      string            `json:"memory,omitempty" jsonschema:"memory per instance: 64Mi, 128Mi, 256Mi, 512Mi, 1Gi, 1536Mi, 2Gi, 2560Mi, 3Gi, 4Gi, 6Gi or 8Gi"`
	Instances   int32             `json:"instances,omitempty" jsonschema:"how many instances run; default 1"`
	Variables   map[string]string `json:"variables,omitempty" jsonschema:"plain environment variables. For secrets use set_variables afterwards"`
}

type RepoIn struct {
	URL        string `json:"url" jsonschema:"the repo's clone URL, or owner/name"`
	Branch     string `json:"branch" jsonschema:"the branch to build and follow"`
	Dockerfile string `json:"dockerfile,omitempty" jsonschema:"path of the Dockerfile in the repo; default Dockerfile. Not needed with buildpacks"`
	Context    string `json:"context,omitempty" jsonschema:"build context folder relative to the repo root; default ."`
	Target     string `json:"target,omitempty" jsonschema:"the Dockerfile stage to build; default the last one"`
	WaitForCI  bool   `json:"waitForCi,omitempty" jsonschema:"build each commit only after its CI checks pass"`
	Builder    string `json:"builder,omitempty" jsonschema:"dockerfile (the default), or buildpacks for a repo that has no Dockerfile: the language is detected. Buildpacks can't build an app of a pnpm workspace"`
	// Static site settings only apply with buildpacks.
	StaticScript string `json:"staticScript,omitempty" jsonschema:"with buildpacks, for a static site such as a Vite app: the package.json script that builds it"`
	StaticOutput string `json:"staticOutput,omitempty" jsonschema:"with buildpacks, for a static site: the folder the script writes, such as dist. Setting either one makes the app a static site"`
}

// builder is how the repo is built, as the API takes it.
func (r RepoIn) builder(into map[string]any) map[string]any {
	if r.Builder != "" {
		into["builder"] = r.Builder
	}
	if r.StaticScript != "" || r.StaticOutput != "" {
		into["staticSite"] = map[string]any{"script": r.StaticScript, "output": r.StaticOutput}
	}
	return into
}

// UpdateBuildIn changes how a repo app is built. What it leaves out, or leaves empty, stays
// as it is: clients may fill in settings they don't mean to change with empty values.
type UpdateBuildIn struct {
	Project      string   `json:"project"`
	Environment  string   `json:"environment"`
	App          string   `json:"app"`
	Builder      string   `json:"builder,omitempty" jsonschema:"dockerfile, or buildpacks to build without a Dockerfile: the language is detected. Buildpacks can't build an app of a pnpm workspace"`
	Branch       string   `json:"branch,omitempty" jsonschema:"the branch to build and follow"`
	Dockerfile   string   `json:"dockerfile,omitempty" jsonschema:"path of the Dockerfile in the repo"`
	Context      string   `json:"context,omitempty" jsonschema:"build context folder relative to the repo root; . for the root"`
	Target       string   `json:"target,omitempty" jsonschema:"the Dockerfile stage to build"`
	WaitForCI    *bool    `json:"waitForCi,omitempty" jsonschema:"build each commit only after its CI checks pass"`
	StaticScript string   `json:"staticScript,omitempty" jsonschema:"with buildpacks, for a static site: the package.json script that builds it"`
	StaticOutput string   `json:"staticOutput,omitempty" jsonschema:"with buildpacks, for a static site: the folder the script writes, such as dist"`
	Clear        []string `json:"clear,omitempty" jsonschema:"settings to remove: target builds the Dockerfile's last stage again, staticSite stops treating the app as a static site"`
}

// body is the change as the API takes it, on top of how the app is built now.
func (in UpdateBuildIn) body(now apiRepoSource) (map[string]any, error) {
	static := in.StaticScript != "" || in.StaticOutput != ""
	if in.Builder == "" && in.Branch == "" && in.Dockerfile == "" && in.Context == "" && in.Target == "" && in.WaitForCI == nil && !static && len(in.Clear) == 0 {
		return nil, errors.New("name at least one build setting to change")
	}
	for _, c := range in.Clear {
		switch {
		case c != "target" && c != "staticSite":
			return nil, fmt.Errorf("%q can't be cleared, only target and staticSite", c)
		case c == "target" && in.Target != "", c == "staticSite" && static:
			return nil, fmt.Errorf("either set %s or clear it, not both", c)
		}
	}
	builder := firstNonEmpty(in.Builder, now.Builder)
	if builder == builderBuildpacks && (in.Dockerfile != "" || in.Target != "") {
		return nil, errors.New("dockerfile and target only apply to Dockerfile builds. Set builder to dockerfile as well, or leave them out")
	}
	if err := checkStatic(builder, static); err != nil {
		return nil, err
	}
	// The API reads an empty branch as unchanged, but an empty Dockerfile path as the
	// default one, so the path is always sent.
	body := map[string]any{"branch": in.Branch, "dockerfile": firstNonEmpty(in.Dockerfile, now.Dockerfile)}
	if in.Context != "" {
		body["context"] = in.Context
	}
	if in.Target != "" || slices.Contains(in.Clear, "target") {
		body["target"] = in.Target
	}
	if in.WaitForCI != nil {
		body["waitForCi"] = *in.WaitForCI
	}
	clearStatic := slices.Contains(in.Clear, "staticSite")
	if in.Builder == "" && !static && !clearStatic {
		return body, nil
	}
	// The API takes the builder and the static site together.
	body["builder"] = builder
	if builder != builderBuildpacks || clearStatic || (!static && now.StaticSite == nil) {
		return body, nil
	}
	script, output := in.StaticScript, in.StaticOutput
	if now.StaticSite != nil {
		script, output = firstNonEmpty(script, now.StaticSite.Script), firstNonEmpty(output, now.StaticSite.Output)
	}
	body["staticSite"] = map[string]any{"script": script, "output": output}
	return body, nil
}

const builderBuildpacks = "buildpacks"

// checkStatic refuses static site settings the API would drop without a word.
func checkStatic(builder string, static bool) error {
	if static && builder != builderBuildpacks {
		return errors.New("static site settings only apply with buildpacks. Set builder to buildpacks as well, or leave them out")
	}
	return nil
}

// buildpacksHint tells a client refused for a missing Dockerfile that it may do without.
func buildpacksHint(err error) error {
	var refused *apiError
	if errors.As(err, &refused) && refused.code() == "no_dockerfile" {
		return fmt.Errorf("%w. Check the branch and the path. Only if the repo has no Dockerfile at all, set builder to buildpacks to build it without one (not for an app of a pnpm workspace)", err)
	}
	return err
}

type InstancesIn struct {
	Min          *int32 `json:"min,omitempty" jsonschema:"instances that always run"`
	Max          *int32 `json:"max,omitempty" jsonschema:"the most instances autoscaling may run"`
	Autoscale    *bool  `json:"autoscale,omitempty"`
	TargetCPU    *int32 `json:"targetCpu,omitempty" jsonschema:"autoscaling's CPU target, percent of the request"`
	TargetMemory *int32 `json:"targetMemory,omitempty" jsonschema:"autoscaling's memory target, percent"`
}

type HealthIn struct {
	Type                string   `json:"type" jsonschema:"http, tcp or exec; empty turns the check off"`
	Path                string   `json:"path,omitempty" jsonschema:"for http: the path to request, starting with /"`
	Port                int32    `json:"port,omitempty" jsonschema:"the port to check; default the app's port"`
	Command             []string `json:"command,omitempty" jsonschema:"for exec: the command to run"`
	InitialDelaySeconds *int32   `json:"initialDelaySeconds,omitempty"`
}

type DeployIn struct {
	Workload   *string      `json:"workload,omitempty" jsonschema:"stateless or stateful. A volume needs stateful"`
	StartOrder *string      `json:"startOrder,omitempty" jsonschema:"for stateful apps: empty starts instances one at a time, parallel starts them together"`
	Strategy   *string      `json:"strategy,omitempty" jsonschema:"rolling, recreate or blueGreen"`
	Rolling    *RollingIn   `json:"rolling,omitempty" jsonschema:"for the rolling strategy: how far an update may go above and below the number of instances"`
	BlueGreen  *BlueGreenIn `json:"blueGreen,omitempty" jsonschema:"for the blueGreen strategy; settings left out are kept"`
}

type RollingIn struct {
	MaxSurge       *string `json:"maxSurge,omitempty" jsonschema:"extra instances during an update: a count such as 1 or a share such as 25%"`
	MaxUnavailable *string `json:"maxUnavailable,omitempty" jsonschema:"instances that may be down during an update: a count or a share"`
}

type BlueGreenIn struct {
	AutoPromote           *bool      `json:"autoPromote,omitempty" jsonschema:"move traffic to the new version as soon as it is healthy. When false the new version waits until someone promotes it in the web app; set a preview to try it meanwhile"`
	ScaleDownDelaySeconds *int32     `json:"scaleDownDelaySeconds,omitempty" jsonschema:"seconds to keep the previous version running after promotion, so rolling back is instant; 0 to 3600"`
	Preview               *PreviewIn `json:"preview,omitempty" jsonschema:"how to reach the new version before it gets traffic; replaces the current preview settings"`
}

type PreviewIn struct {
	Mode        string `json:"mode" jsonschema:"none; header (requests to the app's own addresses that carry a header reach the new version); or subdomain (each address a.example.com gets a preview at a-<suffix>.example.com). Header and subdomain need the app to have an address"`
	HeaderName  string `json:"headerName,omitempty" jsonschema:"for header: the header to send; default X-Aduana-Preview"`
	HeaderValue string `json:"headerValue,omitempty" jsonschema:"for header: its value; default true"`
	Suffix      string `json:"suffix,omitempty" jsonschema:"for subdomain: lowercase letters, numbers and dashes, up to 20; default preview"`
}

type AppSecurityIn struct {
	User                   *int64 `json:"user,omitempty" jsonschema:"the user ID the app runs as, at least 100. Required when the image does not set a non-root user itself, because containers cannot run as root (for example 1000 or 999)"`
	Group                  *int64 `json:"group,omitempty" jsonschema:"the group ID the app runs as"`
	FSGroup                *int64 `json:"fsGroup,omitempty" jsonschema:"the group that owns mounted volumes"`
	ReadOnlyRootFilesystem bool   `json:"readOnlyRootFilesystem,omitempty"`
}

type PortIn struct {
	Name     string `json:"name" jsonschema:"a short lowercase name"`
	Port     int32  `json:"port"`
	Protocol string `json:"protocol,omitempty" jsonschema:"TCP or UDP; default TCP"`
}

type UpdateSettingsIn struct {
	Project     string         `json:"project"`
	Environment string         `json:"environment"`
	App         string         `json:"app"`
	Image       *string        `json:"image,omitempty" jsonschema:"a new image, such as nginx:1.28. Not for apps built from a repo"`
	Command     *[]string      `json:"command,omitempty" jsonschema:"replaces the image's entrypoint and arguments; an empty list uses the image's own"`
	Port        *int32         `json:"port,omitempty" jsonschema:"the main port; 0 turns networking off"`
	Ports       *[]PortIn      `json:"ports,omitempty" jsonschema:"extra ports besides the main one; replaces the list"`
	Instances   *InstancesIn   `json:"instances,omitempty"`
	CPU         *string        `json:"cpu,omitempty" jsonschema:"CPU per instance, one of 50m 100m 250m 500m 1 1500m 2 2500m 3 4"`
	Memory      *string        `json:"memory,omitempty" jsonschema:"memory per instance, one of 64Mi 128Mi 256Mi 512Mi 1Gi 1536Mi 2Gi 2560Mi 3Gi 4Gi 6Gi 8Gi"`
	Health      *HealthIn      `json:"health,omitempty" jsonschema:"the readiness check; replaces the current one"`
	Deploy      *DeployIn      `json:"deploy,omitempty"`
	AppSecurity *AppSecurityIn `json:"appSecurity,omitempty" jsonschema:"who the app runs as; replaces the current settings"`
}

type VariablesIn struct {
	Project     string     `json:"project"`
	Environment string     `json:"environment"`
	App         string     `json:"app"`
	Set         []Variable `json:"set,omitempty" jsonschema:"variables to add or change"`
	Remove      []string   `json:"remove,omitempty" jsonschema:"names of variables or secrets to remove"`
}

type Variable struct {
	Name   string `json:"name"`
	Value  string `json:"value" jsonschema:"the value. ${{ app.NAME }} references another app's variable; ${{ secret(32) }} makes aduana generate a random value, which nobody sees"`
	Secret bool   `json:"secret,omitempty" jsonschema:"store it as a secret: write-only, never shown again"`
}

type VolumeIn struct {
	Project     string `json:"project"`
	Environment string `json:"environment"`
	App         string `json:"app"`
	MountPath   string `json:"mountPath,omitempty" jsonschema:"where the volume is mounted, such as /data. Required when attaching"`
	SizeGi      int32  `json:"sizeGi,omitempty" jsonschema:"size in GiB, 1 to 100. A volume can grow but never shrink. Required when attaching"`
}

type ConfigFileIn struct {
	Project     string `json:"project"`
	Environment string `json:"environment"`
	App         string `json:"app"`
	Path        string `json:"path" jsonschema:"absolute path of the file inside the container, such as /etc/app/config.yaml"`
	Content     string `json:"content" jsonschema:"the whole file, UTF-8 text"`
}

type ConfigFilePathIn struct {
	Project     string `json:"project"`
	Environment string `json:"environment"`
	App         string `json:"app"`
	Path        string `json:"path"`
}

type DeployToolIn struct {
	Project      string `json:"project"`
	Environment  string `json:"environment"`
	App          string `json:"app,omitempty" jsonschema:"the app to deploy. Leave empty to deploy every pending change in the environment, including other people's"`
	Message      string `json:"message,omitempty" jsonschema:"a note for the deploy history; only for a whole-environment deploy"`
	Confirmation string `json:"confirmation,omitempty" jsonschema:"the code from the plan, after the person agreed to it. Leave empty to get the plan"`
}

type RollbackIn struct {
	Project      string `json:"project"`
	Environment  string `json:"environment"`
	App          string `json:"app"`
	Revision     int32  `json:"revision" jsonschema:"the revision to go back to; list_deployments shows them"`
	Confirmation string `json:"confirmation,omitempty" jsonschema:"the code from the plan, after the person agreed to it. Leave empty to get the plan"`
}

type BaseUpdateIn struct {
	Project      string `json:"project"`
	Environment  string `json:"environment"`
	App          string `json:"app"`
	Confirmation string `json:"confirmation,omitempty" jsonschema:"the code from the plan, after the person agreed to it. Leave empty to get the plan"`
}

type StatusIn struct {
	Project     string `json:"project"`
	Environment string `json:"environment"`
	App         string `json:"app"`
	WaitSeconds int    `json:"waitSeconds,omitempty" jsonschema:"wait up to this many seconds (at most 45) for a deploy under way to finish"`
}

type BuildLogIn struct {
	Project     string `json:"project"`
	Environment string `json:"environment"`
	App         string `json:"app"`
	Commit      string `json:"commit,omitempty" jsonschema:"a commit SHA or its start; default the latest build"`
}

// Outputs.

type PendingOut struct {
	Project          string       `json:"project"`
	Environment      string       `json:"environment"`
	RequiresApproval bool         `json:"requiresApproval"`
	Apps             []AppChanges `json:"apps"`
	Notes            []string     `json:"notes,omitempty" jsonschema:"deploys that wait for an image to be scanned, or that didn't go out after one"`
}

type PlanOut struct {
	Status           string       `json:"status" jsonschema:"needs_confirmation, deploying, scanning (its images are being scanned first, then it deploys by itself), requested (waiting for approval in the web app) or plan_changed"`
	Instructions     string       `json:"instructions,omitempty"`
	Confirmation     string       `json:"confirmation,omitempty"`
	Environment      string       `json:"environment"`
	RequiresApproval bool         `json:"requiresApproval"`
	Plan             []AppChanges `json:"plan,omitempty"`
	Notes            []string     `json:"notes,omitempty"`
	Deploying        []string     `json:"deploying,omitempty"`
	Building         []string     `json:"building,omitempty" jsonschema:"repo apps whose build started; they deploy themselves once built"`
	Scanning         []string     `json:"scanning,omitempty" jsonschema:"apps whose new image is being scanned before the deploy goes out"`
	Next             string       `json:"next,omitempty"`
}

type ActionOut struct {
	Status string `json:"status"`
	Next   string `json:"next,omitempty"`
}

type StepOut struct {
	Step    string   `json:"step"`
	State   string   `json:"state" jsonschema:"done, running, failed, warning, waiting or skipped"`
	Summary string   `json:"summary,omitempty"`
	Details []string `json:"details,omitempty"`
	Log     string   `json:"log,omitempty" jsonschema:"the end of a failed step's log"`
}

type DeployStatusOut struct {
	App     string      `json:"app"`
	Status  string      `json:"status" jsonschema:"building, awaiting_approval, deploying, succeeded, failed, timed_out, superseded, or none"`
	Done    bool        `json:"done"`
	Steps   []StepOut   `json:"steps,omitempty"`
	Waited  int         `json:"waitedSeconds,omitempty"`
	Running string      `json:"running" jsonschema:"how the app's instances are doing now"`
	Rollout *RolloutOut `json:"rollout,omitempty" jsonschema:"for a blue/green app: which version serves, and the new one while it waits to be promoted"`
}

type DeploymentOut struct {
	Revision int       `json:"revision,omitempty"`
	Kind     string    `json:"kind,omitempty" jsonschema:"deploy, rollback, restart, stop or start"`
	Status   string    `json:"status"`
	Error    string    `json:"error,omitempty"`
	Message  string    `json:"message,omitempty"`
	Commit   string    `json:"commit,omitempty"`
	By       string    `json:"by,omitempty"`
	At       time.Time `json:"at"`
}

type DeploymentsOut struct {
	App              string          `json:"app"`
	DeployedRevision *int            `json:"deployedRevision"`
	LatestRevision   int             `json:"latestRevision"`
	Deployments      []DeploymentOut `json:"deployments"`
}

type BuildLogOut struct {
	Commit    string    `json:"commit"`
	Subject   string    `json:"subject,omitempty"`
	Status    string    `json:"status"`
	Message   string    `json:"message,omitempty"`
	StartedAt time.Time `json:"startedAt"`
	Log       string    `json:"log" jsonschema:"the end of the build log"`
}

// API shapes the deploy tools read.

type apiDeployResult struct {
	Status    string   `json:"status"`
	Deploying []string `json:"deploying"`
	Building  []string `json:"building"`
	Scanning  []string `json:"scanning"`
}

type apiDeployments struct {
	Deployments []struct {
		ID               string    `json:"id"`
		AppRevision      int       `json:"appRevision"`
		Status           string    `json:"status"`
		Error            string    `json:"error"`
		Message          string    `json:"message"`
		CreatedAt        time.Time `json:"createdAt"`
		TriggeredByEmail *string   `json:"triggeredByEmail"`
		CommitSha        string    `json:"commitSha"`
		CommitMessage    string    `json:"commitMessage"`
		RunID            string    `json:"runId"`
		Kind             string    `json:"kind"`
		RunStatus        string    `json:"runStatus"`
	} `json:"deployments"`
	Runs []struct {
		ID               string     `json:"id"`
		Kind             string     `json:"kind"`
		Status           string     `json:"status"`
		Error            string     `json:"error"`
		StartedAt        time.Time  `json:"startedAt"`
		FinishedAt       *time.Time `json:"finishedAt"`
		TriggeredByEmail *string    `json:"triggeredByEmail"`
		CommitSha        string     `json:"commitSha"`
		CommitMessage    string     `json:"commitMessage"`
	} `json:"runs"`
	Builds []struct {
		ID            string    `json:"id"`
		Status        string    `json:"status"`
		Message       string    `json:"message"`
		CreatedAt     time.Time `json:"createdAt"`
		CommitSha     string    `json:"commitSha"`
		CommitMessage string    `json:"commitMessage"`
	} `json:"builds"`
}

type apiSteps struct {
	Status string `json:"status"`
	Open   bool   `json:"open"`
	Steps  []struct {
		Key     string `json:"key"`
		Label   string `json:"label"`
		State   string `json:"state"`
		Summary string `json:"summary"`
		Lines   []struct {
			Level string `json:"level"`
			Text  string `json:"text"`
		} `json:"lines"`
		Log string `json:"log"`
	} `json:"steps"`
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "…" + s[len(s)-n:]
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// running says in a few words how an app's instances are doing.
func running(a apiApp, all apiApps) string {
	s := summarize(a, all)
	out := s.State
	if s.Instances != "" {
		out += ", " + s.Instances
	}
	if s.Problem != "" {
		out += ": " + s.Problem
	}
	return out
}

// latestDeploy picks what get_deploy_status reports on: a deploy still under way, else
// the newest one.
func latestDeploy(d apiDeployments) (url.Values, bool) {
	for _, r := range d.Runs {
		if r.FinishedAt == nil {
			return url.Values{"run": {r.ID}}, true
		}
	}
	var newest time.Time
	var q url.Values
	for _, r := range d.Runs {
		if r.StartedAt.After(newest) {
			newest, q = r.StartedAt, url.Values{"run": {r.ID}}
		}
	}
	if len(d.Deployments) > 0 && d.Deployments[0].CreatedAt.After(newest) {
		dep := d.Deployments[0]
		newest = dep.CreatedAt
		if dep.RunID != "" {
			q = url.Values{"run": {dep.RunID}}
		} else {
			q = url.Values{"deployment": {dep.ID}}
		}
	}
	for _, b := range d.Builds {
		if b.CreatedAt.After(newest) {
			newest, q = b.CreatedAt, url.Values{"build": {b.ID}}
		}
	}
	return q, q != nil
}

func init() {
	destructive, safe := true, false

	define(&mcp.Tool{Name: "list_pending_changes", Title: "List changes waiting to deploy",
		Description: "Everything saved in an environment that isn't deployed yet, app by app, with the old and new value of each setting and variable. Secret values are never shown."},
		false, []string{routeProjects, routeEnvironments, routeChanges}, func(ctx context.Context, c *call, in EnvironmentIn) (PendingOut, error) {
			ref, _, err := c.environment(ctx, in.Project, in.Environment)
			if err != nil {
				return PendingOut{}, err
			}
			p, err := c.pending(ctx, ref)
			if err != nil {
				return PendingOut{}, err
			}
			out := PendingOut{Project: ref.project, Environment: ref.environment, RequiresApproval: p.RequireApproval, Apps: []AppChanges{}}
			for _, a := range p.Apps {
				out.Apps = append(out.Apps, AppChanges{App: a.Name, NeverDeployed: a.New, Changes: toItems(a.Items)})
			}
			for _, h := range p.Held {
				names := make([]string, len(h.Apps))
				for i, a := range h.Apps {
					names[i] = a.Name
				}
				if h.Status == "waiting" {
					out.Notes = append(out.Notes, "A deploy of "+strings.Join(names, ", ")+" waits for an image to be scanned, and then goes out by itself.")
				} else {
					out.Notes = append(out.Notes, "The last deploy of "+strings.Join(names, ", ")+" didn't go out: "+h.Reason)
				}
			}
			return out, nil
		})

	define(&mcp.Tool{Name: "create_app", Title: "Create an app",
		Description: "Adds an app to an environment, from an image or from a git repo. A repo needs no Dockerfile: if it has none, set repo.builder to buildpacks. The app is saved, not deployed: deploy starts it (a repo app's first deploy starts its first build, and it deploys itself when that succeeds). Images must come from a registry the platform allows. Containers never run as root: if the image doesn't set a non-root user itself, set the app's user ID explicitly (for example 1000 or 999), or it won't start.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &safe}},
		true, with(routeCreateApp, routeChanges), func(ctx context.Context, c *call, in CreateAppIn) (SavedOut, error) {
			ref, _, err := c.environment(ctx, in.Project, in.Environment)
			if err != nil {
				return SavedOut{}, err
			}
			if (in.Image == "") == (in.Repo == nil) {
				return SavedOut{}, errors.New("give either image or repo")
			}
			if r := in.Repo; r != nil {
				if err := checkStatic(r.Builder, r.StaticScript != "" || r.StaticOutput != ""); err != nil {
					return SavedOut{}, err
				}
			}
			spec := map[string]any{"image": in.Image, "routes": []any{}}
			port := int32(8080)
			if in.Port != nil {
				port = *in.Port
			}
			spec["port"] = port
			n := in.Instances
			if n < 1 {
				n = 1
			}
			spec["instances"] = map[string]any{"min": n, "max": n}
			res := map[string]string{"cpu": "100m", "memory": "256Mi"}
			if in.CPU != "" {
				res["cpu"] = in.CPU
			}
			if in.Memory != "" {
				res["memory"] = in.Memory
			}
			spec["resources"] = res
			if len(in.Command) > 0 {
				spec["command"] = in.Command
			}
			vars := in.Variables
			if vars == nil {
				vars = map[string]string{}
			}
			spec["variables"] = vars
			body := map[string]any{"name": in.Name, "spec": spec}
			if r := in.Repo; r != nil {
				dockerfile := r.Dockerfile
				if dockerfile == "" {
					dockerfile = "Dockerfile"
				}
				body["repo"] = r.builder(map[string]any{"repo": r.URL, "branch": r.Branch, "dockerfile": dockerfile, "waitForCi": r.WaitForCI,
					"context": r.Context, "target": r.Target})
			}
			var created struct {
				ID string `json:"id"`
			}
			if err := c.do(ctx, routeCreateApp, ref.params(), nil, body, &created); err != nil {
				return SavedOut{}, buildpacksHint(err)
			}
			return c.saved(ctx, ref, created.ID, "created "+in.Name)
		})

	define(&mcp.Tool{Name: "update_app_settings", Title: "Change an app's settings",
		Description: "Changes some of an app's settings and keeps the rest: image, command, ports, instances and autoscaling, CPU and memory, health check, deploy strategy (including blue/green promotion and how to preview the new version before it gets traffic) and who the app runs as. Saved, not deployed.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &safe, IdempotentHint: true}},
		true, with(routePatchApp, routeChanges), func(ctx context.Context, c *call, in UpdateSettingsIn) (SavedOut, error) {
			a, err := c.resolveApp(ctx, AppIn{in.Project, in.Environment, in.App})
			if err != nil {
				return SavedOut{}, err
			}
			body := map[string]any{}
			if in.Image != nil {
				body["image"] = *in.Image
			}
			if in.Command != nil {
				body["command"] = *in.Command
			}
			if in.Port != nil {
				body["port"] = *in.Port
			}
			if in.Ports != nil {
				body["ports"] = *in.Ports
			}
			if in.Instances != nil {
				body["instances"] = in.Instances
			}
			if in.CPU != nil || in.Memory != nil {
				body["resources"] = map[string]*string{"cpu": in.CPU, "memory": in.Memory}
			}
			if in.Health != nil {
				body["health"] = in.Health
			}
			if in.Deploy != nil {
				body["deploy"] = in.Deploy
			}
			if in.AppSecurity != nil {
				body["appSecurity"] = in.AppSecurity
			}
			if len(body) == 0 {
				return SavedOut{}, errors.New("name at least one setting to change")
			}
			if err := c.do(ctx, routePatchApp, a.params(), nil, body, nil); err != nil {
				return SavedOut{}, err
			}
			return c.saved(ctx, a.env, a.app.ID, "settings of "+a.app.Name)
		})

	define(&mcp.Tool{Name: "update_app_build", Title: "Change how a repo app is built",
		Description: "Changes how an app built from a git repo is built and keeps what you leave out: with its Dockerfile or with buildpacks (no Dockerfile needed), the branch, Dockerfile path, context folder, target stage, static site settings and whether to wait for CI. Saved, not deployed: deploying builds the branch's latest commit this way. get_app shows the current settings.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &safe, IdempotentHint: true}},
		true, with(routeUpdateRepo, routeChanges), func(ctx context.Context, c *call, in UpdateBuildIn) (SavedOut, error) {
			a, err := c.resolveApp(ctx, AppIn{in.Project, in.Environment, in.App})
			if err != nil {
				return SavedOut{}, err
			}
			now, ok := a.all.RepoSources[a.app.ID]
			if !ok {
				return SavedOut{}, fmt.Errorf("%s isn't built from a repo: it runs an image", a.app.Name)
			}
			body, err := in.body(now)
			if err != nil {
				return SavedOut{}, err
			}
			if err := c.do(ctx, routeUpdateRepo, a.params(), nil, body, nil); err != nil {
				return SavedOut{}, buildpacksHint(err)
			}
			return c.saved(ctx, a.env, a.app.ID, "build settings of "+a.app.Name)
		})

	define(&mcp.Tool{Name: "set_variables", Title: "Set variables and secrets",
		Description: "Adds, changes or removes an app's environment variables and secrets, as one change. Secrets are write-only: once saved their value is never shown again. Prefer ${{ secret(32) }} for passwords and keys, so the value is generated by aduana and never passes through this conversation. Saved, not deployed.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &safe, IdempotentHint: true}},
		true, with(routeVariables, routeChanges), func(ctx context.Context, c *call, in VariablesIn) (SavedOut, error) {
			a, err := c.resolveApp(ctx, AppIn{in.Project, in.Environment, in.App})
			if err != nil {
				return SavedOut{}, err
			}
			if len(in.Set) == 0 && len(in.Remove) == 0 {
				return SavedOut{}, errors.New("name variables to set or remove")
			}
			set := in.Set
			if set == nil {
				set = []Variable{}
			}
			remove := in.Remove
			if remove == nil {
				remove = []string{}
			}
			if err := c.do(ctx, routeVariables, a.params(), nil, map[string]any{"set": set, "delete": remove}, nil); err != nil {
				return SavedOut{}, err
			}
			return c.saved(ctx, a.env, a.app.ID, "variables of "+a.app.Name)
		})

	define(&mcp.Tool{Name: "set_volume", Title: "Attach or grow a volume",
		Description: "Gives an app persistent storage, moves where it's mounted, or makes it bigger. A volume makes the app stateful. It can grow but never shrink, and it can't be detached here: that loses its data, so it's done in the web app. Saved, not deployed.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &safe, IdempotentHint: true}},
		true, with(routePatchApp, routeChanges), func(ctx context.Context, c *call, in VolumeIn) (SavedOut, error) {
			a, err := c.resolveApp(ctx, AppIn{in.Project, in.Environment, in.App})
			if err != nil {
				return SavedOut{}, err
			}
			if in.MountPath == "" && in.SizeGi == 0 {
				return SavedOut{}, errors.New("give mountPath, sizeGi, or both")
			}
			stateful := "stateful"
			body := map[string]any{"volume": map[string]any{"mountPath": in.MountPath, "sizeGi": in.SizeGi},
				"deploy": map[string]any{"workload": stateful}}
			if err := c.do(ctx, routePatchApp, a.params(), nil, body, nil); err != nil {
				return SavedOut{}, err
			}
			return c.saved(ctx, a.env, a.app.ID, "volume of "+a.app.Name)
		})

	define(&mcp.Tool{Name: "set_config_file", Title: "Add or replace a config file",
		Description: "Mounts a text file read-only into every instance of an app, at its path, replacing any file already set there. Other files are kept. At most 20 files and 256 KiB per app. Saved, not deployed.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &safe, IdempotentHint: true}},
		true, with(routePatchApp, routeChanges), func(ctx context.Context, c *call, in ConfigFileIn) (SavedOut, error) {
			a, err := c.resolveApp(ctx, AppIn{in.Project, in.Environment, in.App})
			if err != nil {
				return SavedOut{}, err
			}
			body := map[string]any{"configFiles": map[string]any{"set": []map[string]string{{"path": in.Path, "content": in.Content}}}}
			if err := c.do(ctx, routePatchApp, a.params(), nil, body, nil); err != nil {
				return SavedOut{}, err
			}
			return c.saved(ctx, a.env, a.app.ID, "config file "+in.Path)
		})

	define(&mcp.Tool{Name: "remove_config_file", Title: "Remove a config file",
		Description: "Stops mounting one config file into an app. Saved, not deployed: until then the running app keeps it.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &safe, IdempotentHint: true}},
		true, with(routePatchApp, routeChanges), func(ctx context.Context, c *call, in ConfigFilePathIn) (SavedOut, error) {
			a, err := c.resolveApp(ctx, AppIn{in.Project, in.Environment, in.App})
			if err != nil {
				return SavedOut{}, err
			}
			body := map[string]any{"configFiles": map[string]any{"remove": []string{in.Path}}}
			if err := c.do(ctx, routePatchApp, a.params(), nil, body, nil); err != nil {
				return SavedOut{}, err
			}
			return c.saved(ctx, a.env, a.app.ID, "removed config file "+in.Path)
		})

	define(&mcp.Tool{Name: "discard_changes", Title: "Discard an app's pending changes",
		Description: "Returns an app to what is deployed, dropping every change saved since. Not for an app that was never deployed: discarding that deletes it, which is only done in the web app.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &destructive}},
		true, with(routeChanges, routeDiscard), func(ctx context.Context, c *call, in AppIn) (SavedOut, error) {
			a, err := c.resolveApp(ctx, in)
			if err != nil {
				return SavedOut{}, err
			}
			p, err := c.pending(ctx, a.env)
			if err != nil {
				return SavedOut{}, err
			}
			found := false
			for _, pa := range p.Apps {
				if pa.AppID == a.app.ID {
					found = true
					if pa.New {
						return SavedOut{}, errors.New("this app was never deployed, so discarding its changes would delete it. Delete it in the aduana web app if that's what the person wants")
					}
				}
			}
			if !found {
				return SavedOut{Saved: "nothing to discard", Pending: []PendingItem{}}, nil
			}
			if err := c.do(ctx, routeDiscard, a.params(), nil, map[string]any{"keys": []string{}}, nil); err != nil {
				return SavedOut{}, err
			}
			return SavedOut{Saved: "discarded every pending change of " + a.app.Name, Pending: []PendingItem{}}, nil
		})

	define(&mcp.Tool{Name: "deploy", Title: "Deploy",
		Description: "Ships pending changes: one app's, or every pending change in the environment when no app is named. The first call deploys nothing and returns the plan with a confirmation code; show the plan to the person, and only once they agree call again with the code. If the environment requires approval, the deploy becomes a request someone approves in the web app.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &destructive}},
		true, with(routeChanges, routeDeployApp, routeDeployEnv), func(ctx context.Context, c *call, in DeployToolIn) (PlanOut, error) {
			ref, _, err := c.environment(ctx, in.Project, in.Environment)
			if err != nil {
				return PlanOut{}, err
			}
			p, err := c.pending(ctx, ref)
			if err != nil {
				return PlanOut{}, err
			}
			out := PlanOut{Environment: ref.project + "/" + ref.environment, RequiresApproval: p.RequireApproval}
			fingerprint, target, appID := p.Fingerprint, "environment", ""
			for _, a := range p.Apps {
				if in.App != "" && !strings.EqualFold(a.Name, in.App) && a.AppID != in.App {
					continue
				}
				out.Plan = append(out.Plan, AppChanges{App: a.Name, NeverDeployed: a.New, Changes: toItems(a.Items)})
				if in.App != "" {
					fingerprint, target, appID = a.Fingerprint, "app:"+a.AppID, a.AppID
				}
			}
			if len(out.Plan) == 0 {
				if in.App != "" {
					// Named but nothing pending: make sure the app exists, for a clearer error.
					all, err := c.apps(ctx, ref)
					if err != nil {
						return PlanOut{}, err
					}
					if _, err := findApp(all, ref, in.App); err != nil {
						return PlanOut{}, err
					}
					return PlanOut{}, fmt.Errorf("%s has no changes waiting to deploy. To run it again unchanged, use restart", in.App)
				}
				return PlanOut{}, errors.New("nothing in this environment is waiting to deploy")
			}
			if in.App != "" && in.Message != "" {
				out.Notes = append(out.Notes, "A message is only kept for a whole-environment deploy; this one is ignored.")
			}
			if in.App == "" {
				out.Notes = append(out.Notes, "This ships every app listed, including changes other people saved.")
			}
			if p.RequireApproval {
				out.Notes = append(out.Notes, "This environment requires approval: confirming files a request that someone approves in the web app.")
			}
			code := confirmationCode("deploy", target, fingerprint)
			if in.Confirmation != code {
				out.Status, out.Confirmation, out.Instructions = "needs_confirmation", code, confirmIntro
				if in.Confirmation != "" {
					out.Status = "plan_changed"
					out.Instructions = "The pending changes are different from the plan that code was for, so nothing was deployed. " + confirmIntro
				}
				return out, nil
			}
			var res apiDeployResult
			if appID != "" {
				params := ref.params()
				params["appID"] = appID
				err = c.do(ctx, routeDeployApp, params, nil, map[string]string{"fingerprint": fingerprint}, &res)
			} else {
				err = c.do(ctx, routeDeployEnv, ref.params(), nil, map[string]string{"fingerprint": fingerprint, "message": in.Message}, &res)
			}
			if err != nil {
				return PlanOut{}, err
			}
			out.Plan, out.Notes = nil, nil
			out.Status, out.Deploying, out.Building, out.Scanning = res.Status, res.Deploying, res.Building, res.Scanning
			if res.Status == "requested" {
				out.Next = "Waiting for someone to approve it in the aduana web app."
			} else if res.Status == "scanning" {
				out.Next = "Nothing else to do: once the scan passes, usually within a few minutes, it " + map[bool]string{true: "asks for approval", false: "deploys"}[p.RequireApproval] +
					" by itself. Saving more changes to these apps before that calls it off. list_pending_changes says whether it's still waiting, or why it didn't go out."
			} else {
				out.Next = "Use get_deploy_status with waitSeconds to follow it."
			}
			if waiting := c.waitForPromotion(ctx, ref, append(slices.Clone(out.Deploying), out.Building...)); len(waiting) > 0 {
				out.Next += " The new version of " + strings.Join(waiting, ", ") + " won't get traffic until it's promoted: once it's ready, " +
					"show the person how to preview it (get_deploy_status shows it under rollout) and use promote when they agree."
			}
			return out, nil
		})

	define(&mcp.Tool{Name: "rollback", Title: "Roll back an app",
		Description: "Runs an earlier revision of an app again, as a new revision. The first call returns the plan with a confirmation code; show it to the person and call again with the code once they agree. Changes saved but not deployed are replaced by the old revision. The volume that runs now is kept.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &destructive}},
		true, with(routeChanges, routeDeployments, routeRollback), func(ctx context.Context, c *call, in RollbackIn) (PlanOut, error) {
			a, err := c.resolveApp(ctx, AppIn{in.Project, in.Environment, in.App})
			if err != nil {
				return PlanOut{}, err
			}
			if a.app.DeployedRevision != nil && *a.app.DeployedRevision == int(in.Revision) {
				return PlanOut{}, fmt.Errorf("revision %d is the one running now", in.Revision)
			}
			var hist apiDeployments
			if err := c.get(ctx, routeDeployments, a.params(), nil, &hist); err != nil {
				return PlanOut{}, err
			}
			p, err := c.pending(ctx, a.env)
			if err != nil {
				return PlanOut{}, err
			}
			out := PlanOut{Environment: a.env.project + "/" + a.env.environment, RequiresApproval: p.RequireApproval}
			running := "nothing"
			if a.app.DeployedRevision != nil {
				running = fmt.Sprintf("revision %d", *a.app.DeployedRevision)
			}
			target := fmt.Sprintf("Roll %s back from %s to revision %d.", a.app.Name, running, in.Revision)
			for _, d := range hist.Deployments {
				if d.AppRevision == int(in.Revision) {
					target += fmt.Sprintf(" Revision %d was deployed %s by %s", d.AppRevision, d.CreatedAt.Format(time.RFC3339), firstNonEmpty(deref(d.TriggeredByEmail), "aduana"))
					if d.CommitSha != "" {
						target += fmt.Sprintf(", commit %s %s", short(d.CommitSha), d.CommitMessage)
					}
					target += "."
					break
				}
			}
			out.Notes = append(out.Notes, target)
			fingerprint := fmt.Sprintf("app:%s:%d", a.app.ID, a.app.LatestRevision)
			for _, pa := range p.Apps {
				if pa.AppID == a.app.ID {
					fingerprint = pa.Fingerprint
					if len(pa.Items) > 0 {
						out.Plan = []AppChanges{{App: pa.Name, Changes: toItems(pa.Items)}}
						out.Notes = append(out.Notes, "These saved changes aren't deployed and will be replaced by the old revision.")
					}
				}
			}
			if p.RequireApproval {
				out.Notes = append(out.Notes, "This environment requires approval: confirming files a request that someone approves in the web app.")
			}
			code := confirmationCode("rollback", a.app.ID, fmt.Sprint(in.Revision), fingerprint)
			if in.Confirmation != code {
				out.Status, out.Confirmation, out.Instructions = "needs_confirmation", code, confirmIntro
				if in.Confirmation != "" {
					out.Status = "plan_changed"
					out.Instructions = "The app changed since that code was made, so nothing was rolled back. " + confirmIntro
				}
				return out, nil
			}
			var res apiDeployResult
			if err := c.do(ctx, routeRollback, a.params(), nil, map[string]any{"revision": in.Revision, "fingerprint": fingerprint}, &res); err != nil {
				return PlanOut{}, err
			}
			out.Plan, out.Notes = nil, nil
			out.Status, out.Deploying = res.Status, []string{a.app.Name}
			if res.Status == "requested" {
				out.Next, out.Deploying = "Waiting for someone to approve it in the aduana web app.", nil
			} else {
				out.Next = "Use get_deploy_status with waitSeconds to follow it."
			}
			return out, nil
		})

	define(&mcp.Tool{Name: "update_base_image", Title: "Update an app's base image",
		Description: "Replaces the operating system packages under an app that was built with buildpacks by the latest ones, without building its code again. get_app says when an update is available and what it fixes. Only what runs is patched: changes saved but not deployed stay pending. The first call does nothing and returns the plan with a confirmation code; show it to the person and call again with the code once they agree.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &destructive}},
		true, with(routeBaseUpdate, routeRebase, routeChanges), func(ctx context.Context, c *call, in BaseUpdateIn) (PlanOut, error) {
			a, err := c.resolveApp(ctx, AppIn{in.Project, in.Environment, in.App})
			if err != nil {
				return PlanOut{}, err
			}
			base, _, err := c.baseImage(ctx, a)
			if err != nil {
				return PlanOut{}, err
			}
			if base == nil {
				return PlanOut{}, fmt.Errorf("%s has no base image aduana can update: only apps it built with buildpacks, and that run, have one", a.app.Name)
			}
			if base.Update != nil || base.Status != "available" {
				return PlanOut{}, errors.New(base.summary())
			}
			p, err := c.pending(ctx, a.env)
			if err != nil {
				return PlanOut{}, err
			}
			out := PlanOut{Environment: a.env.project + "/" + a.env.environment, RequiresApproval: p.RequireApproval}
			out.Notes = append(out.Notes, "Update the base image of "+a.app.Name+". "+base.summary(),
				"Its instances are replaced by new ones on the patched image. Its code and settings stay as they are, and changes that aren't deployed stay pending.")
			if p.RequireApproval {
				out.Notes = append(out.Notes, "This environment requires approval: once the new image is ready and scanned, a request is filed that someone approves in the web app.")
			}
			running := 0
			if a.app.DeployedRevision != nil {
				running = *a.app.DeployedRevision
			}
			code := confirmationCode("update_base_image", a.app.ID, base.Target, fmt.Sprint(running))
			if in.Confirmation != code {
				out.Status, out.Confirmation, out.Instructions = "needs_confirmation", code, confirmIntro
				if in.Confirmation != "" {
					out.Status = "plan_changed"
					out.Instructions = "The app or the base image changed since that code was made, so nothing was updated. " + confirmIntro
				}
				return out, nil
			}
			if err := c.do(ctx, routeRebase, a.params(), nil, map[string]any{}, nil); err != nil {
				return PlanOut{}, err
			}
			out.Notes = nil
			out.Status, out.Building, out.Next = "deploying", []string{a.app.Name}, "Use get_deploy_status with waitSeconds to follow it. It deploys by itself once its image is scanned."
			return out, nil
		})

	simple := func(name, title, desc, route, verb string, destructiveHint bool) {
		hint := destructiveHint
		define(&mcp.Tool{Name: name, Title: title, Description: desc, Annotations: &mcp.ToolAnnotations{DestructiveHint: &hint}},
			true, with(route), func(ctx context.Context, c *call, in AppIn) (ActionOut, error) {
				a, err := c.resolveApp(ctx, in)
				if err != nil {
					return ActionOut{}, err
				}
				var res struct {
					Status string `json:"status"`
				}
				if err := c.do(ctx, route, a.params(), nil, map[string]any{}, &res); err != nil {
					return ActionOut{}, err
				}
				return ActionOut{Status: firstNonEmpty(res.Status, verb), Next: "Use get_deploy_status to follow it."}, nil
			})
	}
	simple("restart", "Restart an app", "Replaces every instance of an app, one at a time, with the same settings. No approval is needed.", routeRestart, "restarting", true)
	simple("stop", "Shut an app down", "Stops every instance of an app until it is started again. Its settings, variables and volume are kept. No approval is needed.", routeStop, "stopping", true)
	simple("start", "Start an app", "Starts an app that was shut down, with the settings it had.", routeStart, "starting", false)

	define(&mcp.Tool{Name: "get_deploy_status", Title: "Follow a deploy",
		Description: "How an app's latest deploy is going, step by step (CI, build, scan, approval, apply, healthy instances), with the failing step's details or log when one failed. Set waitSeconds to wait for a deploy under way to finish."},
		false, with(routeDeployments, routeDeploySteps), func(ctx context.Context, c *call, in StatusIn) (DeployStatusOut, error) {
			a, err := c.resolveApp(ctx, AppIn{in.Project, in.Environment, in.App})
			if err != nil {
				return DeployStatusOut{}, err
			}
			wait := min(max(in.WaitSeconds, 0), 45)
			start := time.Now()
			var steps apiSteps
			for {
				var hist apiDeployments
				if err := c.get(ctx, routeDeployments, a.params(), nil, &hist); err != nil {
					return DeployStatusOut{}, err
				}
				q, ok := latestDeploy(hist)
				if !ok {
					return DeployStatusOut{App: a.app.Name, Status: "none", Done: true, Running: running(a.app, a.all)}, nil
				}
				if err := c.get(ctx, routeDeploySteps, a.params(), q, &steps); err != nil {
					return DeployStatusOut{}, err
				}
				if !steps.Open || time.Since(start) >= time.Duration(wait)*time.Second {
					break
				}
				select {
				case <-ctx.Done():
					return DeployStatusOut{}, ctx.Err()
				case <-time.After(3 * time.Second):
				}
			}
			// The app's state as of now, not as of the start of the wait.
			if fresh, err := c.apps(ctx, a.env); err == nil {
				if app, err := findApp(fresh, a.env, a.app.ID); err == nil {
					a.app, a.all = app, fresh
				}
			}
			out := DeployStatusOut{App: a.app.Name, Status: steps.Status, Done: !steps.Open, Waited: int(time.Since(start).Seconds()), Running: running(a.app, a.all),
				Rollout: rollout(a.app)}
			for _, st := range steps.Steps {
				so := StepOut{Step: st.Label, State: st.State, Summary: st.Summary}
				for _, l := range st.Lines {
					so.Details = append(so.Details, l.Text)
				}
				if st.State == "failed" && st.Log != "" {
					so.Log = tail(st.Log, 4000)
				}
				out.Steps = append(out.Steps, so)
			}
			return out, nil
		})

	define(&mcp.Tool{Name: "list_deployments", Title: "List an app's deploys",
		Description: "An app's recent deploys, rollbacks, restarts, stops and starts, newest first, with the revision, how each ended, the commit for repo apps, and who did it. Use it to pick a revision for rollback."},
		false, with(routeDeployments), func(ctx context.Context, c *call, in AppIn) (DeploymentsOut, error) {
			a, err := c.resolveApp(ctx, in)
			if err != nil {
				return DeploymentsOut{}, err
			}
			var hist apiDeployments
			if err := c.get(ctx, routeDeployments, a.params(), nil, &hist); err != nil {
				return DeploymentsOut{}, err
			}
			out := DeploymentsOut{App: a.app.Name, DeployedRevision: a.app.DeployedRevision, LatestRevision: a.app.LatestRevision, Deployments: []DeploymentOut{}}
			for _, r := range hist.Runs {
				out.Deployments = append(out.Deployments, DeploymentOut{Kind: r.Kind, Status: r.Status, Error: r.Error,
					Commit: strings.TrimSpace(short(r.CommitSha) + " " + r.CommitMessage), By: deref(r.TriggeredByEmail), At: r.StartedAt})
			}
			for _, d := range hist.Deployments {
				status := firstNonEmpty(d.RunStatus, d.Status)
				out.Deployments = append(out.Deployments, DeploymentOut{Revision: d.AppRevision, Kind: d.Kind, Status: status, Error: d.Error,
					Message: d.Message, Commit: strings.TrimSpace(short(d.CommitSha) + " " + d.CommitMessage), By: deref(d.TriggeredByEmail), At: d.CreatedAt})
			}
			return out, nil
		})

	define(&mcp.Tool{Name: "get_build_log", Title: "Read a build's log",
		Description: "The log of a repo app's latest build, or of the build of a given commit, with how it ended."},
		false, with(routeBuilds), func(ctx context.Context, c *call, in BuildLogIn) (BuildLogOut, error) {
			a, err := c.resolveApp(ctx, AppIn{in.Project, in.Environment, in.App})
			if err != nil {
				return BuildLogOut{}, err
			}
			var res struct {
				Builds []struct {
					CommitSha     string    `json:"commitSha"`
					CommitMessage string    `json:"commitMessage"`
					Status        string    `json:"status"`
					Message       string    `json:"message"`
					Log           string    `json:"log"`
					CreatedAt     time.Time `json:"createdAt"`
				} `json:"builds"`
			}
			if err := c.get(ctx, routeBuilds, a.params(), nil, &res); err != nil {
				return BuildLogOut{}, err
			}
			for _, b := range res.Builds {
				if in.Commit == "" || strings.HasPrefix(b.CommitSha, in.Commit) {
					subject, _, _ := strings.Cut(b.CommitMessage, "\n")
					return BuildLogOut{Commit: b.CommitSha, Subject: subject, Status: b.Status, Message: b.Message,
						StartedAt: b.CreatedAt, Log: tail(b.Log, 20000)}, nil
				}
			}
			if in.Commit != "" {
				return BuildLogOut{}, fmt.Errorf("no recent build of %s for commit %s", a.app.Name, in.Commit)
			}
			return BuildLogOut{}, fmt.Errorf("%s has no builds: it runs an image, or its first deploy hasn't started one", a.app.Name)
		})

	define(&mcp.Tool{Name: "list_deploy_requests", Title: "List deploys waiting for approval",
		Description: "Deploy requests in an environment that wait for someone to approve them in the web app."},
		false, []string{routeProjects, routeEnvironments, routeRequests}, func(ctx context.Context, c *call, in EnvironmentIn) (RequestsOut, error) {
			ref, _, err := c.environment(ctx, in.Project, in.Environment)
			if err != nil {
				return RequestsOut{}, err
			}
			var res struct {
				Requests []struct {
					Summary          string    `json:"summary"`
					Message          string    `json:"message"`
					Status           string    `json:"status"`
					RequestedByEmail *string   `json:"requestedByEmail"`
					CreatedAt        time.Time `json:"createdAt"`
				} `json:"requests"`
			}
			if err := c.get(ctx, routeRequests, ref.params(), nil, &res); err != nil {
				return RequestsOut{}, err
			}
			out := RequestsOut{Requests: []RequestOut{}}
			for _, r := range res.Requests {
				out.Requests = append(out.Requests, RequestOut{Summary: r.Summary, Message: r.Message, Status: r.Status, By: deref(r.RequestedByEmail), At: r.CreatedAt})
			}
			return out, nil
		})
}

type RequestsOut struct {
	Requests []RequestOut `json:"requests"`
}

type RequestOut struct {
	Summary string    `json:"summary"`
	Message string    `json:"message,omitempty"`
	Status  string    `json:"status"`
	By      string    `json:"by,omitempty"`
	At      time.Time `json:"at"`
}
