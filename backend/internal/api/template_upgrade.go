package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/google/uuid"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/authz"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
	"aduana/backend/internal/tmpl"
)

// An upgrade takes what a template changed between the version a deploy runs and a newer
// one, laid over each app's own settings: a change the app didn't make itself is proposed,
// one it did is a conflict for people to settle, and nothing happens on its own.

// upgradeFieldKeys are the settings an upgrade compares, in the order they're shown.
// Routes aren't in templates; security is filled in at deploy.
var upgradeFieldKeys = []string{"image", "command", "port", "ports", "resources", "instances", "deploy", "health", "volume", "configFiles", "network", "appSecurity"}

type upgradeChange struct {
	Key   string `json:"key"`   // A setting's key, or a variable's name
	Label string `json:"label"` // How people read it
	Kind  string `json:"kind"`  // setting, add, update or remove (variables)
	From  string `json:"from"`  // What the app has now
	To    string `json:"to"`    // What the newer version has
	// Conflict is a change the app made itself since it was deployed: both sides are
	// shown and people choose. Proposed changes are taken unless people untick them.
	Conflict bool `json:"conflict"`
	Proposed bool `json:"proposed"`
	Secret   bool `json:"secret,omitempty"`
	// Required is a new variable with no value, asked for as in a deploy.
	Required    bool   `json:"required,omitempty"`
	Generated   bool   `json:"generated,omitempty"`
	Description string `json:"description,omitempty"`
}

type upgradeService struct {
	Key     string          `json:"key"`
	Name    string          `json:"name"` // The app's name, or the template's for a new service
	AppID   *uuid.UUID      `json:"appId,omitempty"`
	Status  string          `json:"status"` // existing, new, removed (from the template) or missing (its app was deleted)
	Changes []upgradeChange `json:"changes"`
	// Service is the newer version's service, for a new one: its form is a deploy's.
	Service *tmpl.Service `json:"service,omitempty"`
}

type upgradePlan struct {
	Instance   uuid.UUID        `json:"instance"`
	Template   string           `json:"template"`
	TemplateID uuid.UUID        `json:"templateId"`
	From       int32            `json:"from"`
	To         int32            `json:"to"`
	Importance string           `json:"importance"`
	Notes      string           `json:"notes"`
	Services   []upgradeService `json:"services"`
}

// upgradeState is what planning and applying an upgrade both need.
type upgradeState struct {
	instance store.TemplateInstance
	template store.Template
	from, to tmpl.Doc // Renamed to the apps' names
	toVer    store.TemplateVersion
	apps     map[string]store.App // By service key
	specs    map[string]render.AppSpec
	secrets  map[string]map[string]bool
}

// templateSpec is a template service's settings as an app would have them.
func templateSpec(svc tmpl.Service) render.AppSpec {
	spec := svc.Spec
	if svc.Source == tmpl.SourceImage {
		spec.Image = svc.Image
	}
	spec.Network.EgressRestricted = true
	spec.Normalize()
	return spec
}

func (s *Server) loadUpgrade(ctx context.Context, q *store.Queries, env store.Environment, instanceID uuid.UUID, lock bool) (upgradeState, error) {
	var st upgradeState
	var err error
	if lock {
		st.instance, err = q.GetTemplateInstanceForUpdate(ctx, store.GetTemplateInstanceForUpdateParams{ID: instanceID, EnvironmentID: env.ID})
	} else {
		st.instance, err = q.GetTemplateInstance(ctx, store.GetTemplateInstanceParams{ID: instanceID, EnvironmentID: env.ID})
	}
	if err != nil {
		return st, err
	}
	if st.template, err = q.GetTemplate(ctx, st.instance.TemplateID); err != nil {
		return st, err
	}
	fromVer, err := q.GetTemplateVersion(ctx, store.GetTemplateVersionParams{TemplateID: st.template.ID, Version: st.instance.Version})
	if err != nil {
		return st, err
	}
	if st.toVer, err = q.GetTemplateVersion(ctx, store.GetTemplateVersionParams{TemplateID: st.template.ID, Version: st.template.LatestVersion}); err != nil {
		return st, err
	}
	rows, err := q.TemplateInstanceApps(ctx, &instanceID)
	if err != nil {
		return st, err
	}
	st.apps, st.specs, st.secrets = map[string]store.App{}, map[string]render.AppSpec{}, map[string]map[string]bool{}
	names := map[string]string{}
	for _, a := range rows {
		if a.TemplateService == nil {
			continue
		}
		key := *a.TemplateService
		st.apps[key], names[key] = a, a.Name
		spec, err := latestSpec(ctx, q, a.ID, a.LatestRevision)
		if err != nil {
			return st, err
		}
		spec.Normalize()
		st.specs[key] = spec
		secrets, err := q.ListAppSecrets(ctx, a.ID)
		if err != nil {
			return st, err
		}
		st.secrets[key] = map[string]bool{}
		for _, sec := range secrets {
			st.secrets[key][sec.Name] = true
		}
	}
	from, err := tmpl.Decode(fromVer.Doc)
	if err != nil {
		return st, err
	}
	to, err := tmpl.Decode(st.toVer.Doc)
	if err != nil {
		return st, err
	}
	// Versions published before keys were kept stable may have given a service another key.
	to = tmpl.KeepKeys(from, to)
	st.from, st.to = tmpl.Rename(from, names), tmpl.Rename(to, names)
	return st, nil
}

func serviceByKey(d tmpl.Doc, key string) (tmpl.Service, bool) {
	for _, s := range d.Services {
		if s.Key == key {
			return s, true
		}
	}
	return tmpl.Service{}, false
}

func fieldByKey(key string) settingField {
	for _, f := range settingFields {
		if f.key == key {
			return f
		}
	}
	return settingField{}
}

// imageName is an image without its tag or digest.
func imageName(image string) string {
	if i := strings.Index(image, "@"); i >= 0 {
		image = image[:i]
	}
	if i := strings.LastIndex(image, ":"); i > strings.LastIndex(image, "/") {
		image = image[:i]
	}
	return image
}

// plan works out what an upgrade would change.
func (st upgradeState) plan() upgradePlan {
	p := upgradePlan{Instance: st.instance.ID, Template: st.template.Name, TemplateID: st.template.ID, From: st.instance.Version,
		To: st.template.LatestVersion, Importance: st.toVer.Importance, Notes: st.toVer.Notes, Services: []upgradeService{}}
	for _, svc := range st.to.Services {
		old, inFrom := serviceByKey(st.from, svc.Key)
		app, hasApp := st.apps[svc.Key]
		switch {
		case !inFrom && !hasApp:
			s := svc
			p.Services = append(p.Services, upgradeService{Key: svc.Key, Name: svc.Name, Status: "new", Changes: []upgradeChange{}, Service: &s})
		case !hasApp:
			p.Services = append(p.Services, upgradeService{Key: svc.Key, Name: svc.Name, Status: "missing", Changes: []upgradeChange{}})
		default:
			id := app.ID
			p.Services = append(p.Services, upgradeService{Key: svc.Key, Name: app.Name, AppID: &id, Status: "existing",
				Changes: st.changes(old, svc, st.specs[svc.Key], st.secrets[svc.Key])})
		}
	}
	for _, svc := range st.from.Services {
		if _, ok := serviceByKey(st.to, svc.Key); ok {
			continue
		}
		name := svc.Name
		var id *uuid.UUID
		if app, ok := st.apps[svc.Key]; ok {
			name, id = app.Name, &app.ID
		}
		p.Services = append(p.Services, upgradeService{Key: svc.Key, Name: name, AppID: id, Status: "removed", Changes: []upgradeChange{}})
	}
	return p
}

// changes compares one service across versions with its app.
func (st upgradeState) changes(old, svc tmpl.Service, app render.AppSpec, secrets map[string]bool) []upgradeChange {
	out := []upgradeChange{}
	base, theirs := templateSpec(old), templateSpec(svc)
	for _, key := range upgradeFieldKeys {
		f := fieldByKey(key)
		b, t, o := f.get(base), f.get(theirs), f.get(app)
		if key == "image" {
			if svc.Source != tmpl.SourceImage {
				continue
			}
			// A tag people chose when deploying stays, unless the image itself changed.
			if svc.TagInput && imageName(old.Image) == imageName(svc.Image) {
				continue
			}
		}
		if sameSetting(b, t) || sameSetting(o, t) {
			continue
		}
		mine := !sameSetting(o, b)
		out = append(out, upgradeChange{Key: key, Label: f.label, Kind: "setting", From: showSetting(o), To: showSetting(t), Conflict: mine, Proposed: !mine})
	}
	oldVars := map[string]tmpl.Variable{}
	for _, v := range old.Variables {
		oldVars[v.Name] = v
	}
	newVars := map[string]bool{}
	for _, v := range svc.Variables {
		newVars[v.Name] = true
		was, existed := oldVars[v.Name]
		current, plain := app.Variables[v.Name]
		has := plain || secrets[v.Name]
		generated := len(tmpl.Generators(v.Value)) > 0
		switch {
		case !existed && !has:
			if strings.TrimSpace(v.Value) == "" && v.Optional {
				continue
			}
			c := upgradeChange{Key: v.Name, Label: v.Name, Kind: "add", Proposed: true, Secret: v.Secret, Generated: generated,
				Required: strings.TrimSpace(v.Value) == "", Description: v.Description}
			if !v.Secret && !generated {
				c.To = v.Value
			}
			out = append(out, c)
		case existed && was.Value != v.Value && plain && !v.Secret && !secrets[v.Name]:
			// Secrets are never overwritten, and generated values never made again.
			if generated || current == v.Value {
				continue
			}
			mine := current != was.Value
			out = append(out, upgradeChange{Key: v.Name, Label: v.Name, Kind: "update", From: current, To: v.Value, Conflict: mine, Proposed: !mine,
				Description: v.Description})
		}
	}
	for _, v := range old.Variables {
		if newVars[v.Name] {
			continue
		}
		if current, ok := app.Variables[v.Name]; ok {
			out = append(out, upgradeChange{Key: v.Name, Label: v.Name, Kind: "remove", From: current})
		}
	}
	return out
}

func (s *Server) templateUpgrade(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id, err := pathUUID(r, "instanceID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	st, err := s.loadUpgrade(r.Context(), s.q, env, id, false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, st.plan())
}

type upgradeRequest struct {
	// To is the version the plan was made for; the upgrade is refused if a newer one was
	// published meanwhile, so people take what they reviewed.
	To int32 `json:"to"`
	// Take lists, by service key, the settings and variables people chose.
	Take map[string][]string `json:"take"`
	// Inputs holds values for new required variables, and the form of new services.
	Inputs map[string]tmpl.Inputs `json:"inputs"`
}

// upgradeTemplate saves the chosen changes as pending changes, adds the template's new
// services as new apps, and records the newer version on the deploy.
func (s *Server) upgradeTemplate(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id, err := pathUUID(r, "instanceID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req upgradeRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	eff, err := s.effective(r)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	var missing []tmpl.Missing
	ev := audit.Event{Action: "template.upgrade", TargetType: "environment", TargetID: env.ID.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		locked, err := q.GetEnvironmentForUpdate(ctx, store.GetEnvironmentForUpdateParams{ID: env.ID, ProjectID: env.ProjectID})
		if err != nil {
			return err
		}
		st, err := s.loadUpgrade(ctx, q, locked, id, true)
		if err != nil {
			return err
		}
		if st.template.LatestVersion != req.To {
			return conflict("a newer version was published while you reviewed this one. Review it again")
		}
		if st.instance.Version >= req.To {
			return conflict("these apps already run this version")
		}
		plan := st.plan()
		taken := map[string]map[string]bool{}
		for key, names := range req.Take {
			taken[key] = map[string]bool{}
			for _, n := range names {
				taken[key][n] = true
			}
		}
		touched := []uuid.UUID{}
		summary := map[string]any{}
		for _, ps := range plan.Services {
			svc, _ := serviceByKey(st.to, ps.Key)
			switch ps.Status {
			case "existing":
				app := st.apps[ps.Key]
				spec := st.specs[ps.Key]
				theirs := templateSpec(svc)
				newSecrets := map[string]string{}
				var chosen []string
				for _, c := range ps.Changes {
					if !taken[ps.Key][c.Key] {
						continue
					}
					chosen = append(chosen, c.Key)
					switch c.Kind {
					case "setting":
						restoreSetting(&spec, theirs, c.Key)
					case "update":
						spec.Variables[c.Key] = variableOf(svc, c.Key).Value
					case "remove":
						delete(spec.Variables, c.Key)
					case "add":
						v := variableOf(svc, c.Key)
						value := v.Value
						if typed := req.Inputs[ps.Key].Variables[v.Name]; typed != "" {
							value = typed
						}
						if strings.TrimSpace(value) == "" {
							missing = append(missing, tmpl.Missing{Service: ps.Key, Name: v.Name})
							continue
						}
						one := svc
						one.Variables = []tmpl.Variable{{Name: v.Name, Value: value, Secret: v.Secret, Optional: true}}
						res, _ := tmpl.Resolve(one, tmpl.Inputs{})
						for k, x := range res.Variables {
							spec.Variables[k] = x
						}
						for k, x := range res.Secrets {
							newSecrets[k] = x
						}
					}
				}
				if len(chosen) == 0 {
					continue
				}
				if len(newSecrets) > 0 && !eff.CanIn(authz.SecretWrite, locked.ProjectID, locked.Name) {
					return forbidden("this version adds secrets, which you can't set in this environment")
				}
				lockedApp, err := q.GetAppForUpdate(ctx, store.GetAppForUpdateParams{ID: app.ID, EnvironmentID: locked.ID})
				if err != nil {
					return err
				}
				spec.Security = render.SecuritySpec{}
				if err := s.checkSpec(ctx, q, locked, app.ID, &spec); err != nil {
					return withApp(app.Name, err)
				}
				names := make([]string, 0, len(newSecrets))
				for n := range newSecrets {
					names = append(names, n)
				}
				sort.Strings(names)
				for _, n := range names {
					if err := s.storeSecret(ctx, q, app.ID, n, newSecrets[n], by); err != nil {
						return withApp(app.Name, err)
					}
				}
				raw, err := json.Marshal(spec)
				if err != nil {
					return err
				}
				if err := newRevision(ctx, q, app.ID, lockedApp.LatestRevision+1, raw, by); err != nil {
					return err
				}
				touched = append(touched, app.ID)
				summary[app.Name] = chosen
			case "new":
				in := req.Inputs[ps.Key]
				name := strings.TrimSpace(in.Name)
				if name == "" {
					name = svc.Name
				}
				svc.Name = name
				res, miss := tmpl.Resolve(svc, in)
				if len(miss) > 0 {
					missing = append(missing, miss...)
					continue
				}
				if len(res.Secrets) > 0 && !eff.CanIn(authz.SecretWrite, locked.ProjectID, locked.Name) {
					return forbidden("this version adds secrets, which you can't set in this environment")
				}
				app, err := s.createTemplateApp(ctx, q, locked, svc, res, by)
				if err != nil {
					return withApp(name, err)
				}
				key := ps.Key
				if err := q.SetAppTemplate(ctx, store.SetAppTemplateParams{ID: app.ID, InstanceID: &st.instance.ID, Service: &key}); err != nil {
					return err
				}
				touched = append(touched, app.ID)
				summary[name] = "added"
			}
		}
		if len(missing) > 0 {
			return audit.ErrNoChange
		}
		for _, appID := range touched {
			app, err := q.GetApp(ctx, store.GetAppParams{ID: appID, EnvironmentID: locked.ID})
			if err != nil {
				return err
			}
			spec, err := latestSpec(ctx, q, app.ID, app.LatestRevision)
			if err != nil {
				return err
			}
			if err := checkReferences(ctx, q, locked, app, spec); err != nil {
				return withApp(app.Name, err)
			}
		}
		if err := q.SetTemplateInstanceVersion(ctx, store.SetTemplateInstanceVersionParams{ID: st.instance.ID, Version: req.To}); err != nil {
			return err
		}
		ev.Changes = map[string]any{"template": st.template.Name, "instance": st.instance.ID, "from": st.instance.Version, "to": req.To, "apps": summary}
		return nil
	})
	if len(missing) > 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid",
			"message": "fill in every new required value"}, "inputs": templateInputError{Missing: missing}})
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func variableOf(svc tmpl.Service, name string) tmpl.Variable {
	for _, v := range svc.Variables {
		if v.Name == name {
			return v
		}
	}
	return tmpl.Variable{Name: name}
}

func withApp(name string, err error) error {
	var ae *apiError
	if errors.As(err, &ae) {
		return &apiError{ae.Status, ae.Code, name + ": " + ae.Message}
	}
	return err
}

// dismissTemplateNotice hides the notice of a newer version for one deploy, until a later
// version is published.
func (s *Server) dismissTemplateNotice(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id, err := pathUUID(r, "instanceID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req struct {
		Version int32 `json:"version"`
	}
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "template.notice_dismiss", TargetType: "environment", TargetID: env.ID.String(), ProjectID: &env.ProjectID,
		Changes: map[string]any{"instance": id, "version": req.Version}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		inst, err := q.GetTemplateInstanceForUpdate(ctx, store.GetTemplateInstanceForUpdateParams{ID: id, EnvironmentID: env.ID})
		if err != nil {
			return err
		}
		if req.Version <= inst.Version {
			return badRequest(fmt.Sprintf("these apps already run version %d", inst.Version))
		}
		return q.DismissTemplateInstance(ctx, store.DismissTemplateInstanceParams{ID: id, Version: req.Version})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
