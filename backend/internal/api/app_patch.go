package api

import (
	"errors"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

// patchAppRequest changes some of an app's settings and keeps the rest. Unlike PUT, which
// replaces the whole spec, it starts from the latest revision inside the app's lock, so it
// can't undo a change saved meanwhile from the web app. MCP tools use it.
//
// It can attach a volume, move its mount path or grow it, but not detach it: detaching
// drops the volume's data once deployed, so that stays in the web app.
type patchAppRequest struct {
	Image       *string             `json:"image,omitempty"`
	Command     *[]string           `json:"command,omitempty"` // An empty list uses the image's own
	Port        *int32              `json:"port,omitempty"`    // 0 turns networking off
	Ports       *[]render.AppPort   `json:"ports,omitempty"`
	Instances   *patchInstances     `json:"instances,omitempty"`
	Resources   *patchResources     `json:"resources,omitempty"`
	Health      *render.HealthSpec  `json:"health,omitempty"`
	Deploy      *patchDeploy        `json:"deploy,omitempty"`
	Routes      *[]render.Route     `json:"routes,omitempty"`
	AppSecurity *render.AppSecurity `json:"appSecurity,omitempty"`
	Volume      *patchVolume        `json:"volume,omitempty"`
	ConfigFiles *patchConfigFiles   `json:"configFiles,omitempty"`
}

type patchInstances struct {
	Min                   *int32 `json:"min,omitempty"`
	Max                   *int32 `json:"max,omitempty"`
	Autoscale             *bool  `json:"autoscale,omitempty"`
	TargetCPU             *int32 `json:"targetCpu,omitempty"`
	TargetMemory          *int32 `json:"targetMemory,omitempty"`
	ScaleDownDelaySeconds *int32 `json:"scaleDownDelaySeconds,omitempty"`
}

type patchResources struct {
	CPU    *string `json:"cpu,omitempty"`
	Memory *string `json:"memory,omitempty"`
}

type patchDeploy struct {
	Workload   *string         `json:"workload,omitempty"`
	StartOrder *string         `json:"startOrder,omitempty"`
	Strategy   *string         `json:"strategy,omitempty"`
	Rolling    *patchRolling   `json:"rolling,omitempty"`
	BlueGreen  *patchBlueGreen `json:"blueGreen,omitempty"`
}

type patchRolling struct {
	MaxSurge       *string `json:"maxSurge,omitempty"`
	MaxUnavailable *string `json:"maxUnavailable,omitempty"`
}

// patchBlueGreen changes some blue/green settings. Preview is replaced whole: its fields
// depend on its mode, and the ones left out get their defaults.
type patchBlueGreen struct {
	AutoPromote           *bool               `json:"autoPromote,omitempty"`
	ScaleDownDelaySeconds *int32              `json:"scaleDownDelaySeconds,omitempty"`
	Preview               *render.PreviewSpec `json:"preview,omitempty"`
}

type patchVolume struct {
	MountPath string `json:"mountPath,omitempty"`
	SizeGi    int32  `json:"sizeGi,omitempty"`
}

type patchConfigFiles struct {
	Set    []render.ConfigFile `json:"set,omitempty"`    // Added, or replacing the file at the same path
	Remove []string            `json:"remove,omitempty"` // Paths
}

func setIf[T any](dst *T, v *T) {
	if v != nil {
		*dst = *v
	}
}

func (p patchAppRequest) apply(spec *render.AppSpec) {
	if p.Image != nil && *p.Image != spec.Image {
		spec.Image, spec.ImageBuilder = *p.Image, "" // How it was built went with the old image
	}
	setIf(&spec.Command, p.Command)
	setIf(&spec.Port, p.Port)
	setIf(&spec.Ports, p.Ports)
	if i := p.Instances; i != nil {
		setIf(&spec.Instances.Min, i.Min)
		setIf(&spec.Instances.Max, i.Max)
		setIf(&spec.Instances.Autoscale, i.Autoscale)
		setIf(&spec.Instances.TargetCPU, i.TargetCPU)
		setIf(&spec.Instances.TargetMemory, i.TargetMemory)
		setIf(&spec.Instances.ScaleDownDelaySeconds, i.ScaleDownDelaySeconds)
	}
	if r := p.Resources; r != nil {
		setIf(&spec.Resources.CPU, r.CPU)
		setIf(&spec.Resources.Memory, r.Memory)
	}
	setIf(&spec.Health, p.Health)
	if d := p.Deploy; d != nil {
		wasBlueGreen := spec.Deploy.IsBlueGreen()
		setIf(&spec.Deploy.Workload, d.Workload)
		setIf(&spec.Deploy.StartOrder, d.StartOrder)
		setIf(&spec.Deploy.Strategy, d.Strategy)
		if r := d.Rolling; r != nil {
			setIf(&spec.Deploy.Rolling.MaxSurge, r.MaxSurge)
			setIf(&spec.Deploy.Rolling.MaxUnavailable, r.MaxUnavailable)
		}
		if !wasBlueGreen && spec.Deploy.IsBlueGreen() {
			// As in the web app: an app moved onto blue/green keeps its previous revision a while.
			spec.Deploy.BlueGreen = render.BlueGreenSpec{ScaleDownDelaySeconds: render.DefaultBlueGreenDelay}
		}
		if b := d.BlueGreen; b != nil {
			setIf(&spec.Deploy.BlueGreen.AutoPromote, b.AutoPromote)
			setIf(&spec.Deploy.BlueGreen.ScaleDownDelaySeconds, b.ScaleDownDelaySeconds)
			setIf(&spec.Deploy.BlueGreen.Preview, b.Preview)
		}
	}
	setIf(&spec.Routes, p.Routes)
	setIf(&spec.AppSecurity, p.AppSecurity)
	if v := p.Volume; v != nil {
		next := render.Volume{} // A new one: checkVolume names it
		if spec.Volume != nil {
			next = *spec.Volume
		}
		if v.MountPath != "" {
			next.MountPath = v.MountPath
		}
		if v.SizeGi != 0 {
			next.SizeGi = v.SizeGi
		}
		spec.Volume = &next
	}
	if c := p.ConfigFiles; c != nil {
		files := slices.DeleteFunc(slices.Clone(spec.ConfigFiles), func(f render.ConfigFile) bool {
			return slices.Contains(c.Remove, f.Path) || slices.ContainsFunc(c.Set, func(n render.ConfigFile) bool { return n.Path == f.Path })
		})
		spec.ConfigFiles = append(files, c.Set...)
	}
}

// patchApp saves a new revision with some settings changed. It needs app:write.
func (s *Server) patchApp(w http.ResponseWriter, r *http.Request) {
	var req patchAppRequest
	env, app, ok := s.specPartRequest(w, r, &req)
	if !ok {
		return
	}
	ctx := r.Context()
	var before, after render.AppSpec
	ev := audit.Event{Action: "app.update", TargetType: "app", TargetID: app.ID.String(), ProjectID: &env.ProjectID}
	err := s.audit.Mutate(ctx, ev, s.replaceSpecPart(ctx, env, app, req, func(spec *render.AppSpec) {
		before = *spec
		req.apply(spec)
		after = *spec
	}, func(q *store.Queries) error {
		if before.Volume != nil && after.Volume == nil {
			return badRequest("a volume can't be detached here; use the web app")
		}
		// Settings for a strategy the app won't use would be dropped without a word.
		if d := req.Deploy; d != nil {
			if d.BlueGreen != nil && (after.Deploy.IsStateful() || !after.Deploy.IsBlueGreen()) {
				return badRequest("blue/green settings only apply to the blueGreen strategy")
			}
			if d.Rolling != nil && (after.Deploy.IsStateful() || after.Deploy.Strategy != render.StrategyRolling) {
				return badRequest("rolling settings only apply to the rolling strategy of a stateless app")
			}
		}
		if after.Image != before.Image {
			_, err := q.GetRepoLink(ctx, app.ID)
			switch {
			case err == nil:
				return badRequest("aduana builds this app's image from its repo, so the image can't be set")
			case !errors.Is(err, pgx.ErrNoRows):
				return err
			}
			if err := s.checkImageAllowed(ctx, q, app.Name, after.Image); err != nil {
				return err
			}
		}
		return checkReferences(ctx, q, env, app, after)
	}))
	s.finishSpecPart(w, r, err)
}
