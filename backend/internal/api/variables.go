package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/authz"
	"aduana/backend/internal/render"
	"aduana/backend/internal/secretstore"
	"aduana/backend/internal/store"
	"aduana/backend/internal/tmpl"
)

// Variables and secrets are one list to people. Plain variables live in the app's spec;
// secrets live in the secret store. A sealed secret is never shown again.

type variableChange struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Secret bool   `json:"secret"`
	Sealed bool   `json:"sealed"`
}

type variablesRequest struct {
	Set    []variableChange `json:"set"`
	Delete []string         `json:"delete"`
}

// changeVariables applies a batch of changes as one new revision, so that pasting an
// env file is one step in the history and the audit log.
func (s *Server) changeVariables(w http.ResponseWriter, r *http.Request) {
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
	var req variablesRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if len(req.Set)+len(req.Delete) == 0 {
		s.fail(w, r, badRequest("there are no changes"))
		return
	}
	if len(req.Set) > 500 {
		s.fail(w, r, badRequest("change at most 500 variables at a time"))
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	seen := map[string]bool{}
	for i, c := range req.Set {
		// ${{ secret(32) }} is made into a random value once, now, so every instance and
		// every deploy gets the same one.
		generated, err := tmpl.Generate(c.Value)
		if err != nil {
			s.fail(w, r, badRequest(c.Name+": "+err.Error()))
			return
		}
		req.Set[i].Value, c.Value = generated, generated
		if err := render.ValidSecretName(c.Name); err != nil {
			s.fail(w, r, badRequest(fmt.Sprintf("%q: %s", c.Name, err.Error())))
			return
		}
		if seen[c.Name] {
			s.fail(w, r, badRequest(c.Name+" appears twice"))
			return
		}
		seen[c.Name] = true
		if c.Secret && render.HasRefs(c.Value) {
			s.fail(w, r, badRequest(c.Name+" references another app, so it must be a plain variable. The referenced value stays secret"))
			return
		}
		if c.Secret && (c.Value == "" || len(c.Value) > maxSecretBytes) {
			s.fail(w, r, badRequest("enter a value of up to 64 KB for "+c.Name))
			return
		}
	}

	var removed []uuid.UUID
	ev := audit.Event{Action: "app.variables_update", TargetType: "app", TargetID: app.ID.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		locked, err := q.GetAppForUpdate(ctx, store.GetAppForUpdateParams{ID: app.ID, EnvironmentID: env.ID})
		if err != nil {
			return err
		}
		raw, err := q.RevisionSpec(ctx, store.RevisionSpecParams{AppID: app.ID, Number: locked.LatestRevision})
		if err != nil {
			return err
		}
		var spec render.AppSpec
		if err := json.Unmarshal(raw, &spec); err != nil {
			return err
		}
		spec.Normalize()
		rows, err := q.ListAppSecrets(ctx, app.ID)
		if err != nil {
			return err
		}
		secrets := map[string]store.ListAppSecretsRow{}
		for _, row := range rows {
			secrets[row.Name] = row
		}

		touchesSecrets := false
		for _, c := range req.Set {
			_, isSecret := secrets[c.Name]
			touchesSecrets = touchesSecrets || c.Secret || isSecret
		}
		for _, name := range req.Delete {
			_, isSecret := secrets[name]
			touchesSecrets = touchesSecrets || isSecret
		}
		if touchesSecrets {
			perms, err := authz.Load(ctx, q, by)
			if err != nil {
				return err
			}
			if !perms.CanIn(authz.SecretWrite, env.ProjectID, env.Name) {
				return forbidden("you can change variables, but not secrets")
			}
		}

		var setVars, setSecrets, deleted []string
		for _, name := range req.Delete {
			if _, ok := spec.Variables[name]; ok {
				delete(spec.Variables, name)
				deleted = append(deleted, name)
				continue
			}
			if sec, ok := secrets[name]; ok {
				if _, err := q.DeleteSecret(ctx, store.DeleteSecretParams{AppID: app.ID, Name: name}); err != nil {
					return err
				}
				removed = append(removed, sec.ID)
				deleted = append(deleted, name)
				continue
			}
			return badRequest(name + " doesn't exist")
		}
		for _, c := range req.Set {
			if !c.Secret {
				if _, ok := secrets[c.Name]; ok {
					return badRequest(c.Name + " is a secret. Its value can only be changed as a secret")
				}
				spec.Variables[c.Name] = c.Value
				setVars = append(setVars, c.Name)
				continue
			}
			// A plain variable that becomes a secret moves out of the spec.
			delete(spec.Variables, c.Name)
			sec, err := q.UpsertSecret(ctx, store.UpsertSecretParams{AppID: app.ID, Name: c.Name, UpdatedBy: &by, Sealed: c.Sealed})
			if err != nil {
				return err
			}
			ref, err := s.secrets.Put(ctx, sec.ID, sec.CurrentVersion, []byte(c.Value))
			if err != nil {
				return err
			}
			if err := q.InsertSecretVersion(ctx, store.InsertSecretVersionParams{
				SecretID: sec.ID, Version: sec.CurrentVersion, Ciphertext: ref.Ciphertext, WrappedDek: ref.WrappedDEK, KekID: ref.KEKID,
				VaultPath: ref.VaultPath, VaultVersion: ref.VaultVersion,
			}); err != nil {
				return err
			}
			setSecrets = append(setSecrets, c.Name)
		}
		if err := s.checkSpec(ctx, q, env, app.ID, &spec); err != nil {
			return err
		}
		if err := checkReferences(ctx, q, env, app, spec); err != nil {
			return err
		}
		next, err := json.Marshal(spec)
		if err != nil {
			return err
		}
		// Plain values are recorded as before; secrets by name only.
		vals := map[string]string{}
		for _, n := range setVars {
			vals[n] = spec.Variables[n]
		}
		ev.Changes = map[string]any{"revision": locked.LatestRevision + 1, "variables": vals, "secrets": setSecrets, "deleted": deleted}
		return newRevision(ctx, q, app.ID, locked.LatestRevision+1, next, by)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	for _, id := range removed {
		if err := s.secrets.Delete(ctx, id); err != nil {
			slog.Error("secrets: removing from the store", "secret", id, "error", err)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// checkReferences makes sure every ${{ app.NAME }} points at something that exists now,
// so a typo shows up when it's typed rather than at deploy time.
func checkReferences(ctx context.Context, q *store.Queries, env store.Environment, self store.App, spec render.AppSpec) error {
	var refs []render.Ref
	from := map[render.Ref]string{}
	for name, v := range spec.Variables {
		for _, r := range render.Refs(v) {
			refs = append(refs, r)
			from[r] = name
		}
	}
	if len(refs) == 0 {
		return nil
	}
	apps, err := q.ListApps(ctx, env.ID)
	if err != nil {
		return err
	}
	byName := map[string]store.ListAppsRow{}
	for _, a := range apps {
		byName[a.Name] = a
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].App+refs[i].Name < refs[j].App+refs[j].Name })
	for _, r := range refs {
		target, ok := byName[r.App]
		if !ok {
			return badRequest(fmt.Sprintf("%s references %s.%s, but there's no app called %s in this environment", from[r], r.App, r.Name, r.App))
		}
		var tspec render.AppSpec
		if err := json.Unmarshal(target.Spec, &tspec); err != nil {
			return err
		}
		if target.ID == self.ID {
			tspec = spec
		}
		tspec.Normalize()
		if v, ok := tspec.Variables[r.Name]; ok {
			if render.HasRefs(v) {
				return badRequest(fmt.Sprintf("%s references %s.%s, which itself references another app. Reference the original instead", from[r], r.App, r.Name))
			}
			continue
		}
		secrets, err := q.ListAppSecrets(ctx, target.ID)
		if err != nil {
			return err
		}
		found := false
		for _, sec := range secrets {
			found = found || sec.Name == r.Name
		}
		if !found && render.IsSystemVariable(r.Name) {
			// Only the names matter here; which system variables an app has depends on its settings.
			for _, v := range render.SystemVariables(render.Environment{}, render.App{Name: target.Name, Spec: tspec}) {
				found = found || v.Name == r.Name
			}
			if !found {
				return badRequest(fmt.Sprintf("%s references %s.%s, which %s doesn't have: %s", from[r], r.App, r.Name, r.App, systemMissing(r.Name)))
			}
			continue
		}
		if !found {
			return badRequest(fmt.Sprintf("%s references %s.%s, but %s has no variable or secret called %s", from[r], r.App, r.Name, r.App, r.Name))
		}
	}
	return nil
}

func systemMissing(name string) string {
	if name == render.SysPublicDomain {
		return "it has no public routes"
	}
	return "its networking is off"
}

// revealSecrets returns the values of an app's secrets that aren't sealed. Each reveal
// is audited with the names it showed.
func (s *Server) revealSecrets(w http.ResponseWriter, r *http.Request) {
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
	only := r.URL.Query().Get("name")
	ctx := r.Context()
	rows, err := s.q.ListAppSecrets(ctx, app.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	values := map[string]string{}
	var names []string
	for _, row := range rows {
		if row.Sealed || (only != "" && row.Name != only) {
			continue
		}
		v, err := s.q.GetSecretVersion(ctx, store.GetSecretVersionParams{SecretID: row.ID, Version: row.CurrentVersion})
		if err != nil {
			s.internal(w, r, err)
			return
		}
		plain, err := s.secrets.Get(ctx, row.ID, v.Version, secretstore.Ref{
			Ciphertext: v.Ciphertext, WrappedDEK: v.WrappedDek, KEKID: v.KekID, VaultPath: v.VaultPath, VaultVersion: v.VaultVersion,
		})
		if err != nil {
			s.internal(w, r, err)
			return
		}
		values[row.Name] = string(plain)
		names = append(names, row.Name)
	}
	if only != "" && len(names) == 0 {
		s.fail(w, r, conflict("that secret is sealed or doesn't exist"))
		return
	}
	ev := audit.Event{Action: "secret.reveal", TargetType: "app", TargetID: app.ID.String(), ProjectID: &env.ProjectID,
		Changes: map[string]any{"secrets": names}}
	if err := s.audit.Mutate(ctx, ev, func(*store.Queries, *audit.Event) error { return nil }); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"values": values})
}

// sealSecret makes a secret write-only for good.
func (s *Server) sealSecret(w http.ResponseWriter, r *http.Request) {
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
	name := chi.URLParam(r, "name")
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	ev := audit.Event{Action: "secret.seal", TargetType: "app", TargetID: app.ID.String(), ProjectID: &env.ProjectID,
		Changes: map[string]any{"secret": name}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		n, err := q.SealSecret(ctx, store.SealSecretParams{AppID: app.ID, Name: name, UpdatedBy: &by})
		if err != nil {
			return err
		}
		if n == 0 {
			return errNotFound
		}
		return nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// checkNotReferenced stops an app from being deleted while another app reads its
// variables or secrets, in its latest settings or in what is running.
func checkNotReferenced(ctx context.Context, q *store.Queries, envID uuid.UUID, target store.App) error {
	apps, err := q.ListApps(ctx, envID)
	if err != nil {
		return err
	}
	var users []string
	for _, a := range apps {
		if a.ID == target.ID {
			continue
		}
		numbers := []int32{a.LatestRevision}
		if a.DeployedRevision != nil && *a.DeployedRevision != a.LatestRevision {
			numbers = append(numbers, *a.DeployedRevision)
		}
		found := ""
	revisions:
		for _, n := range numbers {
			raw, err := q.RevisionSpec(ctx, store.RevisionSpecParams{AppID: a.ID, Number: n})
			if err != nil {
				return err
			}
			var spec render.AppSpec
			if err := json.Unmarshal(raw, &spec); err != nil {
				return err
			}
			for name, v := range spec.Variables {
				for _, r := range render.Refs(v) {
					if r.App == target.Name {
						found = fmt.Sprintf("%s (%s uses %s.%s)", a.Name, name, r.App, r.Name)
						break revisions
					}
				}
			}
		}
		if found != "" {
			users = append(users, found)
		}
	}
	if len(users) == 0 {
		return nil
	}
	sort.Strings(users)
	return conflict(fmt.Sprintf("%s can't be deleted while other apps reference it: %s. Remove those references and deploy first", target.Name, strings.Join(users, ", ")))
}
