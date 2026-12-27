package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/scan"
	"aduana/backend/internal/store"
)

// An app can ignore a finding of its images until a date, with a reason: a vulnerability
// by rule and package, a secret by rule and file. While the ignore is active the security
// gate doesn't count the finding, and the app's counts leave it out. Once the date passes
// the gate counts it again, without anyone having to act. Every ignore stays on record,
// so the security team can review the reasons later.

const (
	// maxIgnoreDays is how far ahead an ignore may end.
	maxIgnoreDays = 30
	// ignoreGrace lets an end date picked as "the end of the 30th day" in any time zone through.
	ignoreGrace     = 26 * time.Hour
	maxIgnoreReason = 1000
)

// findingView is an open finding of an image, with the app's active ignore of it.
type findingView struct {
	Kind      string              `json:"kind"`
	RuleID    string              `json:"ruleId"`
	Package   string              `json:"package"`
	Installed string              `json:"installed"`
	Fixed     string              `json:"fixed"`
	Severity  string              `json:"severity"`
	Title     string              `json:"title"`
	Location  string              `json:"location"`
	URL       string              `json:"url"`
	FirstSeen time.Time           `json:"firstSeen"`
	Ignore    *findingIgnoreBrief `json:"ignore,omitempty"`
	// FixedBy is what fixes it, in an image buildpacks made: base_update, base, rebuild or
	// app. Empty when nothing does yet, and for other images.
	FixedBy string `json:"fixedBy,omitempty"`
	// NotBlocking says why the app's security gate passes over it although it's severe
	// enough: no_fix or helper.
	NotBlocking string `json:"notBlocking,omitempty"`

	origin  string // os, library or helper
	runtime bool   // Came with the language's runtime rather than with the app
}

type findingIgnoreBrief struct {
	ID        uuid.UUID `json:"id"`
	Reason    string    `json:"reason"`
	ExpiresAt time.Time `json:"expiresAt"`
	CreatedAt time.Time `json:"createdAt"`
	By        *string   `json:"by"`
}

func findingViews(rows []store.SubjectFindingsRow) []findingView {
	out := make([]findingView, len(rows))
	for i, f := range rows {
		out[i] = findingView{Kind: f.Kind, RuleID: f.RuleID, Package: f.Package, Installed: f.Installed, Fixed: f.Fixed,
			Severity: f.Severity, Title: f.Title, Location: f.Location, URL: f.Url, FirstSeen: f.FirstSeen,
			origin: f.Origin, runtime: scan.FromBuildpack(f.Package, f.Location)}
		if f.IgnoreID != nil && f.IgnoreReason != nil && f.IgnoreExpiresAt != nil && f.IgnoreCreatedAt != nil {
			out[i].Ignore = &findingIgnoreBrief{ID: *f.IgnoreID, Reason: *f.IgnoreReason, ExpiresAt: *f.IgnoreExpiresAt,
				CreatedAt: *f.IgnoreCreatedAt, By: f.IgnoredByEmail}
		}
	}
	return out
}

func buildFindingViews(rows []store.BuildFindingsRow) []findingView {
	conv := make([]store.SubjectFindingsRow, len(rows))
	for i, f := range rows {
		conv[i] = store.SubjectFindingsRow(f)
	}
	return findingViews(conv)
}

// copyAppSecurity gives a copied app the original's security gate and the ignores that
// are still active, which end when the originals do.
func copyAppSecurity(ctx context.Context, q *store.Queries, from, to uuid.UUID, by *uuid.UUID) error {
	if err := q.CopyAppSecurityGate(ctx, store.CopyAppSecurityGateParams{ToAppID: to, UpdatedBy: by, FromAppID: from}); err != nil {
		return err
	}
	return q.CopyActiveFindingIgnores(ctx, store.CopyActiveFindingIgnoresParams{ToAppID: to, FromAppID: from})
}

// listFindingIgnores lists every ignore of an app's findings, active, expired and removed.
func (s *Server) listFindingIgnores(w http.ResponseWriter, r *http.Request) {
	app, err := s.appFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	rows, err := s.q.AppFindingIgnores(r.Context(), app.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ignores": rows})
}

type ignoreRequest struct {
	Kind      string    `json:"kind"`
	RuleID    string    `json:"ruleId"`
	Package   string    `json:"package"`
	Reason    string    `json:"reason"`
	ExpiresAt time.Time `json:"expiresAt"`
}

func (req *ignoreRequest) check(now time.Time) error {
	req.Reason = strings.TrimSpace(req.Reason)
	req.RuleID = strings.TrimSpace(req.RuleID)
	switch {
	case req.Kind != "vulnerability" && req.Kind != "secret":
		return badRequest("only a vulnerability or a secret can be ignored")
	case req.RuleID == "" || req.Package == "":
		return badRequest("say which finding to ignore")
	case req.Reason == "":
		return badRequest("give a reason, so the security team can review it")
	case utf8.RuneCountInString(req.Reason) > maxIgnoreReason:
		return badRequest("the reason can be at most 1000 characters")
	case !req.ExpiresAt.After(now):
		return badRequest("the end date must be in the future")
	case req.ExpiresAt.After(now.Add(maxIgnoreDays*24*time.Hour + ignoreGrace)):
		return badRequest("a finding can be ignored for at most 30 days")
	}
	return nil
}

// ignoreFinding ignores one of an app's findings until a date. An active ignore of the same
// finding ends and the new one takes its place, so the old reason stays on record.
func (s *Server) ignoreFinding(w http.ResponseWriter, r *http.Request) {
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
	var req ignoreRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := req.check(time.Now()); err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	id := uuid.New()
	ev := audit.Event{Action: "app.finding.ignore", TargetType: "app", TargetID: app.ID.String(), ProjectID: &env.ProjectID,
		Changes: map[string]any{"app": app.Name, "environment": env.Name, "kind": req.Kind, "ruleId": req.RuleID, "package": req.Package,
			"reason": req.Reason, "expiresAt": req.ExpiresAt.UTC().Format(time.RFC3339)}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		if err := q.EndFindingIgnore(ctx, store.EndFindingIgnoreParams{EndedBy: &by, AppID: app.ID, Kind: req.Kind, RuleID: req.RuleID, Package: req.Package}); err != nil {
			return err
		}
		if err := q.CreateFindingIgnore(ctx, store.CreateFindingIgnoreParams{ID: id, AppID: app.ID, Kind: req.Kind, RuleID: req.RuleID,
			Package: req.Package, Reason: req.Reason, ExpiresAt: req.ExpiresAt, CreatedBy: &by}); err != nil {
			return err
		}
		return notifyAgent(ctx, q, agentEvent{Env: env.ID}) // Its canvas card's counts change
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": id})
}

// unignoreFinding removes an ignore before its date, so the gate counts the finding again.
func (s *Server) unignoreFinding(w http.ResponseWriter, r *http.Request) {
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
	id, err := uuid.Parse(chi.URLParam(r, "ignoreID"))
	if err != nil {
		s.fail(w, r, errNotFound)
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	ev := audit.Event{Action: "app.finding.unignore", TargetType: "app", TargetID: app.ID.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		ig, err := q.GetFindingIgnoreForUpdate(ctx, store.GetFindingIgnoreForUpdateParams{ID: id, AppID: app.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errNotFound
		}
		if err != nil {
			return err
		}
		if ig.EndedAt != nil || !ig.ExpiresAt.After(time.Now()) {
			return audit.ErrNoChange // Already over
		}
		ev.Changes = map[string]any{"app": app.Name, "environment": env.Name, "kind": ig.Kind, "ruleId": ig.RuleID, "package": ig.Package, "reason": ig.Reason}
		if err := q.RemoveFindingIgnore(ctx, store.RemoveFindingIgnoreParams{ID: id, EndedBy: &by}); err != nil {
			return err
		}
		return notifyAgent(ctx, q, agentEvent{Env: env.ID})
	})
	if err != nil && !errors.Is(err, audit.ErrNoChange) {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
