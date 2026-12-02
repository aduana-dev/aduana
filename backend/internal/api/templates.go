package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/authz"
	"aduana/backend/internal/store"
	"aduana/backend/internal/tmpl"
)

// Template access levels.
const (
	levelUse    = "use"
	levelManage = "manage"
)

// templateAccess is what one person may do with templates: a level per template they were
// granted, plus whether they are an admin, who manages every template.
type templateAccess struct {
	user   uuid.UUID
	admin  bool
	grants map[uuid.UUID]string
}

func (s *Server) templateAccessFor(ctx context.Context, r *http.Request) (*templateAccess, error) {
	eff, err := s.effective(r)
	if err != nil {
		return nil, err
	}
	user := sessionFrom(ctx).UserID
	rows, err := s.q.UserTemplateGrants(ctx, user)
	if err != nil {
		return nil, err
	}
	a := &templateAccess{user: user, admin: eff.Role() == authz.RoleAdmin, grants: map[uuid.UUID]string{}}
	for _, g := range rows {
		if a.grants[g.TemplateID] != levelManage {
			a.grants[g.TemplateID] = g.Level
		}
	}
	return a, nil
}

// manages tells whether the person may edit, publish, share and archive the template.
func (a *templateAccess) manages(t store.Template) bool {
	return a.admin || (t.OwnerID != nil && *t.OwnerID == a.user) || a.grants[t.ID] == levelManage
}

// uses tells whether the person may see and deploy the template. Archived templates are
// left to their managers.
func (a *templateAccess) uses(t store.Template) bool {
	if a.manages(t) {
		return true
	}
	if t.ArchivedAt != nil || t.LatestVersion == 0 {
		return false
	}
	return t.Visibility == "everyone" || a.grants[t.ID] == levelUse
}

type templateView struct {
	ID            uuid.UUID  `json:"id"`
	Name          string     `json:"name"`
	Description   string     `json:"description"`
	Category      string     `json:"category"`
	IconURL       string     `json:"iconUrl"`
	Visibility    string     `json:"visibility"`
	LatestVersion int32      `json:"latestVersion"`
	ArchivedAt    *time.Time `json:"archivedAt"`
	OwnerEmail    string     `json:"ownerEmail"`
	CreatedAt     time.Time  `json:"createdAt"`
	UpdatedAt     time.Time  `json:"updatedAt"`
	CanManage     bool       `json:"canManage"`
	// Services are the names of the latest version's services, or the draft's before the
	// first publish.
	Services     []string `json:"services"`
	Deploys      int64    `json:"deploys"`
	Environments int64    `json:"environments"`
	// Succeeded and Failed count finished deploys, for the template's health: succeeded
	// divided by both. Deploys still going count in neither.
	Succeeded int64 `json:"succeeded"`
	Failed    int64 `json:"failed"`
}

func viewTemplate(t store.Template, ownerEmail string, canManage bool, doc []byte, deploys, envs int64, health ...int64) templateView {
	v := templateView{ID: t.ID, Name: t.Name, Description: t.Description, Category: t.Category, IconURL: t.IconUrl,
		Visibility: t.Visibility, LatestVersion: t.LatestVersion, ArchivedAt: t.ArchivedAt, OwnerEmail: ownerEmail,
		CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt, CanManage: canManage, Services: []string{}, Deploys: deploys, Environments: envs}
	if len(health) == 2 {
		v.Succeeded, v.Failed = health[0], health[1]
	}
	if len(doc) == 0 {
		doc = t.Draft
	}
	if d, err := tmpl.Decode(doc); err == nil {
		v.Services = d.ServiceNames()
	}
	return v
}

func (s *Server) listTemplates(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	access, err := s.templateAccessFor(ctx, r)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	rows, err := s.q.ListTemplates(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := []templateView{}
	for _, row := range rows {
		t := store.Template{ID: row.ID, Name: row.Name, Description: row.Description, Category: row.Category, IconUrl: row.IconUrl,
			OwnerID: row.OwnerID, Visibility: row.Visibility, Draft: row.Draft, LatestVersion: row.LatestVersion,
			ArchivedAt: row.ArchivedAt, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt}
		if !access.uses(t) {
			continue
		}
		out = append(out, viewTemplate(t, row.OwnerEmail, access.manages(t), row.LatestDoc, row.Deploys, row.Environments, row.Succeeded, row.Failed))
	}
	writeJSON(w, http.StatusOK, map[string]any{"templates": out})
}

type templateInfoRequest struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Category    string `json:"category"`
	IconURL     string `json:"iconUrl"`
}

func (req *templateInfoRequest) check() error {
	req.Name, req.Description = strings.TrimSpace(req.Name), strings.TrimSpace(req.Description)
	req.Category, req.IconURL = strings.TrimSpace(req.Category), strings.TrimSpace(req.IconURL)
	switch {
	case req.Name == "" || len(req.Name) > 60:
		return badRequest("enter a name of up to 60 characters")
	case len(req.Description) > 2000:
		return badRequest("the description can have at most 2000 characters")
	case len(req.Category) > 40:
		return badRequest("the category can have at most 40 characters")
	case req.IconURL != "" && (len(req.IconURL) > 500 || !(strings.HasPrefix(req.IconURL, "https://") || strings.HasPrefix(req.IconURL, "http://"))):
		return badRequest("the icon must be an http or https image URL")
	}
	return nil
}

func (s *Server) createTemplate(w http.ResponseWriter, r *http.Request) {
	var req templateInfoRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := req.check(); err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	var created store.Template
	ev := audit.Event{Action: "template.create", TargetType: "template", Changes: map[string]any{"name": req.Name}}
	err := s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		t, err := q.CreateTemplate(ctx, store.CreateTemplateParams{Name: req.Name, Description: req.Description,
			Category: req.Category, IconUrl: req.IconURL, OwnerID: &by})
		if err != nil {
			return err
		}
		created, ev.TargetID = t, t.ID.String()
		return nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, viewTemplate(created, "", true, nil, 0, 0))
}

func validImportance(s string) bool { return s == "normal" || s == "recommended" || s == "urgent" }

type templateVersionView struct {
	Version     int32     `json:"version"`
	Notes       string    `json:"notes"`
	Importance  string    `json:"importance"`
	PublishedAt time.Time `json:"publishedAt"`
	PublishedBy string    `json:"publishedBy"`
}

// templateFrom loads the template in the path and what the caller may do with it. A
// template the caller can't use doesn't exist for them.
func (s *Server) templateFrom(r *http.Request) (store.Template, *templateAccess, error) {
	id, err := pathUUID(r, "templateID")
	if err != nil {
		return store.Template{}, nil, err
	}
	ctx := r.Context()
	t, err := s.q.GetTemplate(ctx, id)
	if err != nil {
		return t, nil, err
	}
	access, err := s.templateAccessFor(ctx, r)
	if err != nil {
		return t, nil, err
	}
	if !access.uses(t) {
		return t, nil, errNotFound
	}
	return t, access, nil
}

// managedTemplate is templateFrom for changes, which need manage rights.
func (s *Server) managedTemplate(r *http.Request) (store.Template, error) {
	t, access, err := s.templateFrom(r)
	if err != nil {
		return t, err
	}
	if !access.manages(t) {
		return t, forbidden("only the template's owner and its managers can change it")
	}
	return t, nil
}

func (s *Server) getTemplate(w http.ResponseWriter, r *http.Request) {
	t, access, err := s.templateFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	canManage := access.manages(t)
	out := map[string]any{}
	var latest []byte
	if t.LatestVersion > 0 {
		v, err := s.q.GetTemplateVersion(ctx, store.GetTemplateVersionParams{TemplateID: t.ID, Version: t.LatestVersion})
		if err != nil {
			s.internal(w, r, err)
			return
		}
		latest = v.Doc
		d, _ := tmpl.Decode(v.Doc)
		out["published"] = d
	}
	if canManage {
		d, err := tmpl.Decode(t.Draft)
		if err != nil {
			s.internal(w, r, err)
			return
		}
		out["draft"] = d
		out["problems"] = nonNil(d.Validate())
	}
	rows, err := s.q.ListTemplateVersions(ctx, t.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	versions := make([]templateVersionView, len(rows))
	for i, v := range rows {
		versions[i] = templateVersionView{v.Version, v.Notes, v.Importance, v.PublishedAt, v.PublishedByEmail}
	}
	out["versions"] = versions
	owner := ""
	if t.OwnerID != nil {
		if u, err := s.q.GetUser(ctx, *t.OwnerID); err == nil {
			owner = u.Email
		}
	}
	var deploys, envs, succeeded, failed int64
	if all, err := s.q.ListTemplates(ctx); err == nil {
		for _, row := range all {
			if row.ID == t.ID {
				deploys, envs, succeeded, failed = row.Deploys, row.Environments, row.Succeeded, row.Failed
			}
		}
	}
	out["template"] = viewTemplate(t, owner, canManage, latest, deploys, envs, succeeded, failed)
	writeJSON(w, http.StatusOK, out)
}

func nonNil(p []tmpl.Problem) []tmpl.Problem {
	if p == nil {
		return []tmpl.Problem{}
	}
	return p
}

func (s *Server) updateTemplate(w http.ResponseWriter, r *http.Request) {
	t, err := s.managedTemplate(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req templateInfoRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := req.check(); err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "template.update", TargetType: "template", TargetID: t.ID.String(),
		Changes: map[string]any{"name": req.Name, "category": req.Category}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		return q.UpdateTemplateInfo(ctx, store.UpdateTemplateInfoParams{ID: t.ID, Name: req.Name, Description: req.Description,
			Category: req.Category, IconUrl: req.IconURL})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// saveTemplateDraft keeps the editor's work. A draft may have problems; they are returned
// so the editor can show them, and only block publishing.
func (s *Server) saveTemplateDraft(w http.ResponseWriter, r *http.Request) {
	t, err := s.managedTemplate(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req struct {
		Doc json.RawMessage `json:"doc"`
	}
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if len(req.Doc) > tmpl.MaxSize {
		s.fail(w, r, badRequest(tmpl.ErrTooLarge.Error()))
		return
	}
	d, err := tmpl.Decode(req.Doc)
	if err != nil {
		s.fail(w, r, badRequest("the template is not valid"))
		return
	}
	if len(d.Services) > tmpl.MaxServices {
		s.fail(w, r, badRequest(fmt.Sprintf("a template can have at most %d services", tmpl.MaxServices)))
		return
	}
	// A service keeps the key it was published under, even if the draft was rebuilt.
	if t.LatestVersion > 0 {
		if v, err := s.q.GetTemplateVersion(r.Context(), store.GetTemplateVersionParams{TemplateID: t.ID, Version: t.LatestVersion}); err == nil {
			if prev, err := tmpl.Decode(v.Doc); err == nil {
				d = tmpl.KeepKeys(prev, d)
			}
		}
	}
	raw, err := json.Marshal(d)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "template.draft_save", TargetType: "template", TargetID: t.ID.String(),
		Changes: map[string]any{"services": d.ServiceNames()}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		return q.SaveTemplateDraft(ctx, store.SaveTemplateDraftParams{ID: t.ID, Draft: raw})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"problems": nonNil(d.Validate())})
}

// publishTemplate makes the draft the next version, if nothing keeps it from being deployed.
func (s *Server) publishTemplate(w http.ResponseWriter, r *http.Request) {
	t, err := s.managedTemplate(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req struct {
		Notes      string `json:"notes"`
		Importance string `json:"importance"` // normal (the default), recommended or urgent
	}
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if req.Importance == "" {
		req.Importance = "normal"
	}
	if !validImportance(req.Importance) {
		s.fail(w, r, badRequest("importance is normal, recommended or urgent"))
		return
	}
	req.Notes = strings.TrimSpace(req.Notes)
	if len(req.Notes) > 2000 {
		s.fail(w, r, badRequest("notes can have at most 2000 characters"))
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	var problems []tmpl.Problem
	version := int32(0)
	ev := audit.Event{Action: "template.publish", TargetType: "template", TargetID: t.ID.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		locked, err := q.GetTemplateForUpdate(ctx, t.ID)
		if err != nil {
			return err
		}
		d, err := tmpl.Decode(locked.Draft)
		if err != nil {
			return err
		}
		problems = d.Validate()
		if len(problems) > 0 {
			return audit.ErrNoChange
		}
		raw, err := json.Marshal(d)
		if err != nil {
			return err
		}
		version = locked.LatestVersion + 1
		if err := q.PublishTemplateVersion(ctx, store.PublishTemplateVersionParams{TemplateID: t.ID, Version: version, Doc: raw,
			Notes: req.Notes, PublishedBy: &by, Importance: req.Importance}); err != nil {
			return err
		}
		ev.Changes = map[string]any{"name": locked.Name, "version": version, "services": d.ServiceNames(), "importance": req.Importance}
		return q.SetTemplateLatestVersion(ctx, store.SetTemplateLatestVersionParams{ID: t.ID, Version: version})
	})
	if len(problems) > 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid",
			"message": "fix the template's problems before publishing it"}, "problems": problems})
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"version": version})
}

// rollbackTemplate publishes an earlier version's content again as the next version.
// Versions are never rewritten or removed, because deploys record the one they run and
// upgrades only move forward; a rollback is a new version, so deploys that took the bad
// one are offered it as an upgrade. The draft is left alone, so work in progress isn't lost.
func (s *Server) rollbackTemplate(w http.ResponseWriter, r *http.Request) {
	t, err := s.managedTemplate(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	target, err := strconv.Atoi(chi.URLParam(r, "version"))
	if err != nil {
		s.fail(w, r, errNotFound)
		return
	}
	var req struct {
		Notes      string `json:"notes"`
		Importance string `json:"importance"` // recommended (the default), normal or urgent
	}
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if req.Importance == "" {
		req.Importance = "recommended"
	}
	if !validImportance(req.Importance) {
		s.fail(w, r, badRequest("importance is normal, recommended or urgent"))
		return
	}
	req.Notes = strings.TrimSpace(req.Notes)
	if len(req.Notes) > 2000 {
		s.fail(w, r, badRequest("notes can have at most 2000 characters"))
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	var problems []tmpl.Problem
	version := int32(0)
	ev := audit.Event{Action: "template.rollback", TargetType: "template", TargetID: t.ID.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		locked, err := q.GetTemplateForUpdate(ctx, t.ID)
		if err != nil {
			return err
		}
		if int32(target) == locked.LatestVersion {
			return conflict("this is already the current version")
		}
		old, err := q.GetTemplateVersion(ctx, store.GetTemplateVersionParams{TemplateID: t.ID, Version: int32(target)})
		if err != nil {
			return err
		}
		d, err := tmpl.Decode(old.Doc)
		if err != nil {
			return err
		}
		// What was valid then may not be now.
		problems = d.Validate()
		if len(problems) > 0 {
			return audit.ErrNoChange
		}
		raw, err := json.Marshal(d)
		if err != nil {
			return err
		}
		notes := req.Notes
		if notes == "" {
			notes = fmt.Sprintf("Rolled back to version %d", target)
		}
		version = locked.LatestVersion + 1
		if err := q.PublishTemplateVersion(ctx, store.PublishTemplateVersionParams{TemplateID: t.ID, Version: version, Doc: raw,
			Notes: notes, PublishedBy: &by, Importance: req.Importance}); err != nil {
			return err
		}
		ev.Changes = map[string]any{"name": locked.Name, "version": version, "rolledBackTo": target, "from": locked.LatestVersion,
			"services": d.ServiceNames(), "importance": req.Importance}
		return q.SetTemplateLatestVersion(ctx, store.SetTemplateLatestVersionParams{ID: t.ID, Version: version})
	})
	if len(problems) > 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid",
			"message": "that version no longer passes the template's checks, so it can't be published again"}, "problems": problems})
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"version": version})
}

type templateGrantView struct {
	Kind  string    `json:"kind"` // team or user
	ID    uuid.UUID `json:"id"`
	Name  string    `json:"name"`
	Email string    `json:"email,omitempty"`
	Level string    `json:"level"` // use or manage
}

func (s *Server) getTemplateAccess(w http.ResponseWriter, r *http.Request) {
	t, err := s.managedTemplate(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	rows, err := s.q.ListTemplateGrants(r.Context(), t.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	grants := make([]templateGrantView, len(rows))
	for i, g := range rows {
		grants[i] = templateGrantView{g.SubjectKind, g.SubjectID, g.SubjectName, g.SubjectEmail, g.Level}
	}
	writeJSON(w, http.StatusOK, map[string]any{"visibility": t.Visibility, "grants": grants})
}

type templateAccessRequest struct {
	Visibility string `json:"visibility"`
	Grants     []struct {
		Kind  string    `json:"kind"`
		ID    uuid.UUID `json:"id"`
		Level string    `json:"level"`
	} `json:"grants"`
}

// setTemplateAccess replaces who may use and manage the template.
func (s *Server) setTemplateAccess(w http.ResponseWriter, r *http.Request) {
	t, err := s.managedTemplate(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req templateAccessRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if req.Visibility != "everyone" && req.Visibility != "restricted" {
		s.fail(w, r, badRequest("visibility is everyone or restricted"))
		return
	}
	if len(req.Grants) > 200 {
		s.fail(w, r, badRequest("a template can have at most 200 grants"))
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "template.access_update", TargetType: "template", TargetID: t.ID.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		if err := q.DeleteTemplateGrants(ctx, t.ID); err != nil {
			return err
		}
		seen := map[string]bool{}
		changes := []string{}
		for _, g := range req.Grants {
			if g.Level != levelUse && g.Level != levelManage {
				return badRequest("a grant's level is use or manage")
			}
			var exists bool
			var err error
			switch g.Kind {
			case "team":
				exists, err = q.TeamExists(ctx, g.ID)
			case "user":
				exists, err = q.ActiveUserExists(ctx, g.ID)
			default:
				return badRequest("a grant is for a team or a user")
			}
			if err != nil {
				return err
			}
			if !exists {
				return badRequest("one of the teams or people no longer exists")
			}
			if seen[g.Kind+g.ID.String()] {
				return badRequest("a team or person is listed twice")
			}
			seen[g.Kind+g.ID.String()] = true
			if err := q.AddTemplateGrant(ctx, store.AddTemplateGrantParams{TemplateID: t.ID, SubjectKind: g.Kind, SubjectID: g.ID, Level: g.Level}); err != nil {
				return err
			}
			changes = append(changes, g.Kind+":"+g.ID.String()+":"+g.Level)
		}
		ev.Changes = map[string]any{"visibility": req.Visibility, "grants": changes}
		return q.SetTemplateVisibility(ctx, store.SetTemplateVisibilityParams{ID: t.ID, Visibility: req.Visibility})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// archiveTemplate hides a template from the marketplace. Apps already deployed from it keep
// running: they are copies.
func (s *Server) archiveTemplate(w http.ResponseWriter, r *http.Request) {
	t, err := s.managedTemplate(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "template.archive", TargetType: "template", TargetID: t.ID.String(), Changes: map[string]any{"name": t.Name}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		return q.SetTemplateArchived(ctx, store.SetTemplateArchivedParams{ID: t.ID, Archived: true})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// unarchiveTemplate brings an archived template back to the marketplace.
func (s *Server) unarchiveTemplate(w http.ResponseWriter, r *http.Request) {
	t, err := s.managedTemplate(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "template.unarchive", TargetType: "template", TargetID: t.ID.String(), Changes: map[string]any{"name": t.Name}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		return q.SetTemplateArchived(ctx, store.SetTemplateArchivedParams{ID: t.ID, Archived: false})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// setVersionImportance marks a published version normal, recommended or urgent, which
// decides how loudly deploys on older versions are told about it.
func (s *Server) setVersionImportance(w http.ResponseWriter, r *http.Request) {
	t, err := s.managedTemplate(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	version, err := strconv.Atoi(chi.URLParam(r, "version"))
	if err != nil {
		s.fail(w, r, errNotFound)
		return
	}
	var req struct {
		Importance string `json:"importance"`
	}
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if !validImportance(req.Importance) {
		s.fail(w, r, badRequest("importance is normal, recommended or urgent"))
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "template.version_update", TargetType: "template", TargetID: t.ID.String(),
		Changes: map[string]any{"name": t.Name, "version": version, "importance": req.Importance}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		n, err := q.SetTemplateVersionImportance(ctx, store.SetTemplateVersionImportanceParams{TemplateID: t.ID, Version: int32(version), Importance: req.Importance})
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

type templateDeployView struct {
	ID              uuid.UUID `json:"id"`
	Version         int32     `json:"version"`
	CreatedAt       time.Time `json:"createdAt"`
	ProjectID       uuid.UUID `json:"projectId"`
	ProjectName     string    `json:"projectName"`
	EnvironmentID   uuid.UUID `json:"environmentId"`
	EnvironmentName string    `json:"environmentName"`
	Apps            int64     `json:"apps"`
}

// templateDeploys lists where a template runs, for its managers to see who is on an old version.
func (s *Server) templateDeploys(w http.ResponseWriter, r *http.Request) {
	t, err := s.managedTemplate(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	rows, err := s.q.TemplateDeploys(r.Context(), t.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := make([]templateDeployView, len(rows))
	for i, d := range rows {
		out[i] = templateDeployView{d.ID, d.Version, d.CreatedAt, d.ProjectID, d.ProjectName, d.EnvironmentID, d.EnvironmentName, d.Apps}
	}
	writeJSON(w, http.StatusOK, map[string]any{"deploys": out})
}
