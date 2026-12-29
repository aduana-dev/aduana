package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"sort"
	"strings"

	"github.com/google/uuid"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/authz"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

// Changes that aren't live yet, item by item, so people can review them all together and
// discard any of them before one deploy.

type changeItem struct {
	Key  string `json:"key"`  // var:NAME, secret:NAME, or setting:field
	Kind string `json:"kind"` // variable, secret, setting, or platform (set by an admin, can't be discarded)
	Op   string `json:"op"`   // add, change, or remove
	Name string `json:"name"`
	From string `json:"from"`
	To   string `json:"to"`
}

type appChanges struct {
	AppID string       `json:"appId"`
	Name  string       `json:"name"`
	New   bool         `json:"new"` // Never deployed
	Items []changeItem `json:"items"`
	// Fingerprint is what a deploy of only this app would ship; sent back with the deploy,
	// it makes sure nothing changed in between.
	Fingerprint string `json:"fingerprint"`
}

type settingField struct {
	key, label string
	get        func(render.AppSpec) any
}

var settingFields = []settingField{
	{key: "image", label: "Image", get: func(s render.AppSpec) any { return s.Image }},
	{key: "command", label: "Start command", get: func(s render.AppSpec) any { return s.Command }},
	{key: "port", label: "Port", get: func(s render.AppSpec) any {
		if !s.Networking() {
			return "Networking off"
		}
		return s.Port
	}},
	{key: "ports", label: "Extra ports", get: func(s render.AppSpec) any { return portList(s.Ports) }},
	{key: "resources", label: "Resources", get: func(s render.AppSpec) any { return s.Resources.Summary() }},
	{key: "instances", label: "Instances", get: func(s render.AppSpec) any { return s.Instances.Summary() }},
	{key: "deploy", label: "Deployment strategy", get: func(s render.AppSpec) any { return s.Deploy.Summary() }},
	{key: "volume", label: "Volume", get: func(s render.AppSpec) any { return s.Volume.Summary() }},
	{key: "configFiles", label: "Config files", get: func(s render.AppSpec) any { return render.ConfigFileList(s.ConfigFiles) }},
	{key: "health", label: "Health check", get: func(s render.AppSpec) any { return s.Health.Summary() }},
	{key: "routes", label: "Routes", get: func(s render.AppSpec) any { return routeList(s.Routes) }},
	{key: "appSecurity", label: "Security", get: func(s render.AppSpec) any { return s.AppSecurity.Summary() }},
	{key: "network", label: "Network policies", get: func(s render.AppSpec) any { return networkList(s.Network) }},
	delivery("autoDeploy", "Follow new image versions", func(d *render.Delivery) *string {
		return textIf(d.AutoDeploy != nil, d.AutoDeploy.Summary)
	}),
	delivery("branch", "Branch", func(d *render.Delivery) *string {
		return textIf(d.Repo != nil, func() string { return d.Repo.Branch })
	}),
	{key: "build", label: "Build settings", get: func(s render.AppSpec) any {
		if s.Delivery == nil || s.Delivery.Repo == nil {
			return (*render.RepoBuildOptions)(nil)
		}
		return &s.Delivery.Repo.RepoBuildOptions
	}},
	delivery("waitForCi", "Wait for CI", func(d *render.Delivery) *string {
		return textIf(d.Repo != nil, func() string { return onOff(d.Repo.WaitForCI) })
	}),
	delivery("baseUpdates", "Base image updates", func(d *render.Delivery) *string {
		return textIf(d.BaseUpdates != nil, func() string { return updateModes[d.BaseUpdates.Mode] })
	}),
	delivery("rebuild", "Rebuild to fix the language runtime", func(d *render.Delivery) *string {
		return textIf(d.BaseUpdates != nil, func() string { return onOff(d.BaseUpdates.Rebuild) })
	}),
}

// updateModes are the base image update modes as the settings name them.
var updateModes = map[string]string{modeFixes: "when it fixes vulnerabilities", modeEvery: "every update", modeManual: "manual"}

// delivery is a setting of render.Delivery. A revision that says nothing about it shows no
// change: the app keeps what it has.
func delivery(key, label string, get func(*render.Delivery) *string) settingField {
	return settingField{key: key, label: label, get: func(s render.AppSpec) any {
		if s.Delivery == nil {
			return (*string)(nil)
		}
		return get(s.Delivery)
	}}
}

func textIf(ok bool, text func() string) *string {
	if !ok {
		return nil
	}
	v := text()
	return &v
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

func showSetting(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case *string:
		if x == nil {
			return ""
		}
		return *x
	case int32:
		return fmt.Sprint(x)
	case []string:
		return strings.Join(x, ", ")
	}
	raw, _ := json.Marshal(v)
	return string(raw)
}

func sameSetting(a, b any) bool {
	// An empty list and a missing one mean the same.
	if x, ok := a.([]string); ok && len(x) == 0 {
		a = []string(nil)
	}
	if x, ok := b.([]string); ok && len(x) == 0 {
		b = []string(nil)
	}
	if x, ok := a.(*render.RepoBuildOptions); ok {
		y, _ := b.(*render.RepoBuildOptions)
		return x == nil || y == nil || x.Same(*y)
	}
	if x, ok := a.(*string); ok && x == nil {
		return true
	}
	if x, ok := b.(*string); ok && x == nil {
		return true
	}
	return reflect.DeepEqual(a, b)
}

type revisionState struct {
	spec    render.AppSpec
	secrets map[string]revisionSecret
}

func loadRevision(ctx context.Context, q *store.Queries, appID uuid.UUID, number int32) (revisionState, error) {
	rev, err := q.GetRevision(ctx, store.GetRevisionParams{AppID: appID, Number: number})
	if err != nil {
		return revisionState{}, err
	}
	st := revisionState{secrets: map[string]revisionSecret{}}
	if err := json.Unmarshal(rev.Spec, &st.spec); err != nil {
		return st, err
	}
	st.spec.Normalize()
	var pins []revisionSecret
	if err := json.Unmarshal(rev.Secrets, &pins); err != nil {
		return st, err
	}
	for _, p := range pins {
		st.secrets[p.Name] = p
	}
	return st, nil
}

// diffRevisions lists what changes going from the deployed state to the latest one.
// Secret values are never included, only whether one was added, replaced, or removed.
func diffRevisions(from, to revisionState) []changeItem {
	items := []changeItem{} // Never null: the canvas reads its length
	for _, f := range settingFields {
		a, b := f.get(from.spec), f.get(to.spec)
		if sameSetting(a, b) {
			continue
		}
		it := changeItem{Key: "setting:" + f.key, Kind: "setting", Op: "change", Name: f.label}
		if was, ok := a.(*render.RepoBuildOptions); ok {
			now := b.(*render.RepoBuildOptions)
			it.From, it.To = was.Summary(now, false), now.Summary(was, true)
		} else {
			it.From, it.To = showSetting(a), showSetting(b)
		}
		items = append(items, it)
	}
	names := map[string]bool{}
	for k := range from.spec.Variables {
		names[k] = true
	}
	for k := range to.spec.Variables {
		names[k] = true
	}
	for k := range from.secrets {
		names[k] = true
	}
	for k := range to.secrets {
		names[k] = true
	}
	sorted := make([]string, 0, len(names))
	for k := range names {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)
	for _, k := range sorted {
		va, inA := from.spec.Variables[k]
		vb, inB := to.spec.Variables[k]
		sa, secA := from.secrets[k]
		sb, secB := to.secrets[k]
		switch {
		case inA && inB && va != vb:
			items = append(items, changeItem{Key: "var:" + k, Kind: "variable", Op: "change", Name: k, From: va, To: vb})
		case !inA && inB:
			items = append(items, changeItem{Key: "var:" + k, Kind: "variable", Op: "add", Name: k, To: vb})
		case inA && !inB && !secB:
			items = append(items, changeItem{Key: "var:" + k, Kind: "variable", Op: "remove", Name: k, From: va})
		}
		switch {
		case secA && secB && (sa.ID != sb.ID || sa.Version != sb.Version):
			items = append(items, changeItem{Key: "secret:" + k, Kind: "secret", Op: "change", Name: k, From: "secret", To: "new value"})
		case !secA && secB:
			from := ""
			if inA {
				from = va // A plain variable that became a secret
			}
			items = append(items, changeItem{Key: "secret:" + k, Kind: "secret", Op: "add", Name: k, From: from, To: "secret"})
		case secA && !secB && !inB:
			items = append(items, changeItem{Key: "secret:" + k, Kind: "secret", Op: "remove", Name: k, From: "secret"})
		}
	}
	return items
}

func (s *Server) listChanges(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	apps, err := s.q.ListApps(ctx, env.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	egress, err := pendingDefaultEgress(ctx, s.q, env)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	// A repo app whose first build already started deploys itself once built, so it
	// has nothing left to apply. One whose first build failed never will, and one whose
	// build settings changed since waits for a person: applying either starts a build.
	built, err := s.q.EnvironmentLatestBuilds(ctx, env.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	building := map[uuid.UUID]bool{}
	for _, b := range built {
		building[b.AppID] = b.Status != buildFailed && !b.Held
	}
	out := []appChanges{}
	for _, a := range apps {
		if a.DeployedRevision == nil && building[a.ID] {
			continue
		}
		c := appChanges{AppID: a.ID.String(), Name: a.Name, Items: []changeItem{}, Fingerprint: fmt.Sprintf("app:%s:%d", a.ID, a.LatestRevision)}
		if a.DeployedRevision == nil || *a.DeployedRevision != a.LatestRevision {
			latest, err := loadRevision(ctx, s.q, a.ID, a.LatestRevision)
			if err != nil {
				s.internal(w, r, err)
				return
			}
			if a.DeployedRevision == nil {
				c.New = true
				c.Items = diffRevisions(revisionState{secrets: map[string]revisionSecret{}}, latest)
			} else {
				deployed, err := loadRevision(ctx, s.q, a.ID, *a.DeployedRevision)
				if err != nil {
					s.internal(w, r, err)
					return
				}
				c.Items = diffRevisions(deployed, latest)
			}
		}
		if _, ok := egress.reaches(a.ID); ok && !c.New {
			c.Items = append(c.Items, changeItem{Key: "platform:defaultEgress", Kind: "platform", Op: "change", Name: "Default egress",
				From: strings.Join(egress.From, ", "), To: strings.Join(egress.To, ", ")})
		}
		// Newer revisions with the same settings have nothing to apply.
		if c.New || len(c.Items) > 0 {
			out = append(out, c)
		}
	}
	// What a deploy of the whole environment would ship, for the same check.
	fingerprint, _, err := environmentFingerprint(ctx, s.q, env.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	held, err := heldDeploys(ctx, s.q, env.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"apps": out, "fingerprint": fingerprint, "requireApproval": env.RequireApproval, "held": held})
}

type discardRequest struct {
	Keys []string `json:"keys"` // Empty discards every change to the app
}

// discardChanges returns an app, or chosen parts of it, to what is deployed.
func (s *Server) discardChanges(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	app, err := s.appFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req discardRequest
	if r.ContentLength != 0 {
		if err := decode(r, &req); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	var erased []uuid.UUID
	ev := audit.Event{Action: "app.discard", TargetType: "app", TargetID: app.ID.String(), ProjectID: &env.ProjectID,
		Changes: map[string]any{"keys": req.Keys}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		locked, err := q.GetAppForUpdate(ctx, store.GetAppForUpdateParams{ID: app.ID, EnvironmentID: env.ID})
		if err != nil {
			return err
		}
		if locked.DeployedRevision == nil {
			// Never deployed, so the app itself is the change: discarding it removes the app.
			// Nothing runs in the cluster yet, so there's no bundle to send.
			if len(req.Keys) > 0 {
				return conflict(locked.Name + " hasn't been deployed yet. Discard the whole app, or change its settings")
			}
			if err := checkNotReferenced(ctx, q, env.ID, locked, nil); err != nil {
				return err
			}
			if erased, err = q.AppSecretIDs(ctx, app.ID); err != nil {
				return err
			}
			ev.Changes = map[string]any{"app": locked.Name, "removedApp": true}
			return q.DeleteApp(ctx, app.ID)
		}
		if *locked.DeployedRevision == locked.LatestRevision {
			return conflict("there are no changes to discard")
		}
		deployed, err := loadRevision(ctx, q, app.ID, *locked.DeployedRevision)
		if err != nil {
			return err
		}
		latest, err := loadRevision(ctx, q, app.ID, locked.LatestRevision)
		if err != nil {
			return err
		}
		want := map[string]bool{}
		for _, k := range req.Keys {
			want[k] = true
		}
		all := len(want) == 0
		pick := func(key string) bool { return all || want[key] }

		// Start from the latest state and put back what was picked.
		spec := latest.spec
		for _, f := range settingFields {
			if pick("setting:" + f.key) {
				restoreSetting(&spec, deployed.spec, f.key)
			}
		}
		vars := map[string]string{}
		for k, v := range spec.Variables {
			vars[k] = v
		}
		rows, err := q.ListAppSecrets(ctx, app.ID)
		if err != nil {
			return err
		}
		current := map[string]store.ListAppSecretsRow{}
		for _, row := range rows {
			current[row.Name] = row
		}
		items := diffRevisions(deployed, latest)
		for _, item := range items {
			_, wasSecret := deployed.secrets[item.Name]
			touchesSecret := item.Kind == "secret" || item.Kind == "variable" && wasSecret
			if touchesSecret && pick(item.Key) {
				perms, err := authz.Load(ctx, q, by)
				if err != nil {
					return err
				}
				if !perms.CanIn(authz.SecretWrite, env.ProjectID, env.Name) {
					return forbidden("discarding includes secret changes, which you can't make")
				}
				break
			}
		}
		for _, item := range items {
			if !pick(item.Key) {
				continue
			}
			switch item.Kind {
			case "variable":
				if v, ok := deployed.spec.Variables[item.Name]; ok {
					vars[item.Name] = v
					continue
				}
				delete(vars, item.Name)
				if pin, ok := deployed.secrets[item.Name]; ok { // It was a secret before
					revived, err := reviveSecret(ctx, q, app.ID, pin, by)
					if err != nil {
						return err
					}
					if !revived {
						return errSecretGone(item.Name)
					}
				}
			case "secret":
				pin, wasSecret := deployed.secrets[item.Name]
				row, isSecret := current[item.Name]
				switch {
				case wasSecret && isSecret && row.ID.String() == pin.ID:
					if err := q.SetSecretVersion(ctx, store.SetSecretVersionParams{ID: row.ID, CurrentVersion: pin.Version, UpdatedBy: &by}); err != nil {
						return err
					}
				case wasSecret:
					// Deleted since, and maybe set again as another secret, which goes.
					if isSecret {
						if _, err := q.DeleteSecret(ctx, store.DeleteSecretParams{AppID: app.ID, Name: item.Name}); err != nil {
							return err
						}
					}
					revived, err := reviveSecret(ctx, q, app.ID, pin, by)
					if err != nil {
						return err
					}
					if !revived {
						return errSecretGone(item.Name)
					}
				case isSecret:
					if _, err := q.DeleteSecret(ctx, store.DeleteSecretParams{AppID: app.ID, Name: item.Name}); err != nil {
						return err
					}
					if v, ok := deployed.spec.Variables[item.Name]; ok {
						vars[item.Name] = v // It was a plain variable before
					}
				}
			}
		}
		spec.Variables = vars
		raw, err := json.Marshal(spec)
		if err != nil {
			return err
		}
		if err := newRevision(ctx, q, app.ID, locked.LatestRevision+1, raw, by); err != nil {
			return err
		}
		// If that brought everything back, drop the undeployed revisions so the app is
		// simply up to date again.
		now, err := loadRevision(ctx, q, app.ID, locked.LatestRevision+1)
		if err != nil {
			return err
		}
		if len(diffRevisions(deployed, now)) == 0 {
			if err := q.DropRevisionsAfter(ctx, store.DropRevisionsAfterParams{AppID: app.ID, Number: *locked.DeployedRevision}); err != nil {
				return err
			}
			if err := q.SetLatestRevision(ctx, store.SetLatestRevisionParams{ID: app.ID, LatestRevision: *locked.DeployedRevision}); err != nil {
				return err
			}
			// Secrets that only the discarded revisions had are gone for good.
			if erased, err = q.EraseUnusedSecrets(ctx, app.ID); err != nil {
				return err
			}
			return reconcileApp(ctx, q, app.ID, &by)
		}
		return nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	for _, id := range erased {
		if err := s.secrets.Delete(ctx, id); err != nil {
			slog.ErrorContext(ctx, "secrets: removing from the store", "secret", id, "error", err)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// errSecretGone is for secrets deleted by versions of aduana that didn't keep the value.
func errSecretGone(name string) error {
	return conflict(name + "'s old value is gone, so it can't be restored. Set it again instead")
}

// reviveSecret brings back a deleted secret as a revision pins it. It reports false if
// there was nothing to bring back.
func reviveSecret(ctx context.Context, q *store.Queries, appID uuid.UUID, pin revisionSecret, by uuid.UUID) (bool, error) {
	id, err := uuid.Parse(pin.ID)
	if err != nil {
		return false, err
	}
	n, err := q.ReviveSecret(ctx, store.ReviveSecretParams{ID: id, AppID: appID, Version: pin.Version, UpdatedBy: &by})
	return n > 0, err
}

func restoreSetting(spec *render.AppSpec, from render.AppSpec, key string) {
	switch key {
	case "image":
		spec.Image, spec.ImageBuilder = from.Image, from.ImageBuilder
	case "command":
		spec.Command = from.Command
	case "port":
		spec.Port = from.Port
	case "ports":
		spec.Ports = from.Ports
	case "resources":
		spec.Resources = from.Resources
	case "instances":
		spec.Instances = from.Instances
	case "deploy":
		spec.Deploy = from.Deploy
		if spec.Volume != nil && !spec.Deploy.IsStateful() {
			spec.Volume = from.Volume // A volume needs a stateful app
		}
	case "volume":
		spec.Volume = from.Volume
	case "configFiles":
		spec.ConfigFiles = from.ConfigFiles
	case "health":
		spec.Health = from.Health
	case "routes":
		spec.Routes = from.Routes
	case "appSecurity":
		spec.AppSecurity = from.AppSecurity
	case "network":
		spec.Network = from.Network
	default:
		restoreDelivery(spec, from.Delivery, key)
	}
}

func restoreDelivery(spec *render.AppSpec, from *render.Delivery, key string) {
	if spec.Delivery == nil || from == nil {
		return
	}
	to, from := spec.Delivery.Clone(), from.Clone()
	repo := to.Repo != nil && from.Repo != nil
	updates := to.BaseUpdates != nil && from.BaseUpdates != nil
	switch {
	case key == "autoDeploy" && from.AutoDeploy != nil:
		to.AutoDeploy = from.AutoDeploy
	case key == "branch" && repo:
		to.Repo.Branch = from.Repo.Branch
	case key == "build" && repo:
		to.Repo.RepoBuildOptions = from.Repo.RepoBuildOptions
	case key == "waitForCi" && repo:
		to.Repo.WaitForCI = from.Repo.WaitForCI
	case key == "baseUpdates" && updates:
		to.BaseUpdates.Mode = from.BaseUpdates.Mode
	case key == "rebuild" && updates:
		to.BaseUpdates.Rebuild = from.BaseUpdates.Rebuild
	}
	spec.Delivery = to
}

// routeList shows routes as text, in a stable order.
func routeList(routes []render.Route) []string {
	out := make([]string, 0, len(routes))
	for _, r := range routes {
		u := r.URL()
		if r.StripPrefix {
			u += " (prefix removed)"
		}
		if r.Port != "" {
			u += " -> port " + r.Port
		}
		out = append(out, u)
	}
	sort.Strings(out)
	return out
}

func portList(ports []render.AppPort) []string {
	out := make([]string, 0, len(ports))
	for _, p := range ports {
		out = append(out, fmt.Sprintf("%s %d/%s", p.Name, p.Port, p.Protocol))
	}
	sort.Strings(out)
	return out
}
