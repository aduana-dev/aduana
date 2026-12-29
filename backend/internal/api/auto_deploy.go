package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/authz"
	"aduana/backend/internal/imagewatch"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

// Auto-deploy: apps that run an image follow its newer tags. The watcher lists the image's
// tags every autoDeployInterval and, when its policy finds a newer one, makes a revision
// with that tag. The revision waits as a pending change unless the app deploys right away.
// Repo apps never auto-deploy this way: they deploy on every push already.
const (
	autoDeployTick     = 10 * time.Second // Shorter than the interval, so a check is never a whole tick late
	autoDeployInterval = 30 * time.Second
	maxCheckMatches    = 20
)

// autoDeployRequest is an app's auto-deploy policy as the UI sends it.
type autoDeployRequest struct {
	Enabled     bool   `json:"enabled"`
	Policy      string `json:"policy"`
	SemverLevel string `json:"semverLevel"`
	Prerelease  string `json:"prerelease"`
	TagFilter   string `json:"tagFilter"`
	// DeployNow ships a new tag at once (or asks for approval) instead of leaving it as a
	// pending change. It needs app:deploy, since nobody clicks Deploy.
	DeployNow bool `json:"deployNow"`
}

// audited is the request as the audit log records it.
func (r autoDeployRequest) audited() map[string]any {
	return map[string]any{"policy": r.Policy, "semverLevel": r.SemverLevel, "prerelease": r.Prerelease, "tagFilter": r.TagFilter, "deployNow": r.DeployNow}
}

func (r *autoDeployRequest) policy() (imagewatch.Policy, error) {
	r.Prerelease, r.TagFilter = strings.TrimSpace(r.Prerelease), strings.TrimSpace(r.TagFilter)
	if r.Policy == imagewatch.Semver && r.SemverLevel == "" {
		r.SemverLevel = imagewatch.Minor
	}
	p := imagewatch.Policy{Kind: r.Policy, Level: r.SemverLevel, Prerelease: r.Prerelease, Filter: r.TagFilter}
	if err := p.Validate(); err != nil {
		return p, badRequest(err.Error())
	}
	r.SemverLevel, r.Prerelease = p.Level, p.Prerelease
	if r.SemverLevel == "" {
		r.SemverLevel = imagewatch.Minor // The column's default; unused outside semver
	}
	return p, nil
}

// autoDeployView is an app's policy and what the watcher last found.
type autoDeployView struct {
	Policy         string     `json:"policy"`
	SemverLevel    string     `json:"semverLevel"`
	Prerelease     string     `json:"prerelease"`
	TagFilter      string     `json:"tagFilter"`
	DeployNow      bool       `json:"deployNow"`
	LastCheckedAt  *time.Time `json:"lastCheckedAt"`
	LastOfferedTag *string    `json:"lastOfferedTag"`
	LastError      *string    `json:"lastError"`
	Waiting        bool       `json:"waiting"` // This policy was saved but isn't deployed, so it isn't followed yet
}

func viewAutoDeploy(d store.AppAutoDeploy) autoDeployView {
	return autoDeployView{Policy: d.Policy, SemverLevel: d.SemverLevel, Prerelease: d.Prerelease, TagFilter: d.TagFilter,
		DeployNow: d.DeployNow, LastCheckedAt: d.LastCheckedAt, LastOfferedTag: d.LastOfferedTag, LastError: d.LastError}
}

func policyOf(d store.AppAutoDeploy) (imagewatch.Policy, error) {
	p := imagewatch.Policy{Kind: d.Policy, Level: d.SemverLevel, Prerelease: d.Prerelease, Filter: d.TagFilter}
	return p, p.Validate()
}

// checkAutoDeploy validates a policy against the image it would follow and the caller's
// permissions. It returns the prepared policy.
func checkAutoDeploy(ctx context.Context, q *store.Queries, env store.Environment, appID uuid.UUID, image string, req *autoDeployRequest) (imagewatch.Policy, error) {
	if appID != uuid.Nil {
		if _, err := q.GetRepoLink(ctx, appID); err == nil {
			return imagewatch.Policy{}, badRequest("auto-deploy is for apps that run an image. Apps built from a repo deploy on every push already")
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return imagewatch.Policy{}, err
		}
	}
	p, err := req.policy()
	if err != nil {
		return p, err
	}
	_, tag, err := imagewatch.SplitImage(image)
	if err != nil {
		return p, badRequest(err.Error())
	}
	if err := p.Check(tag); err != nil {
		return p, badRequest(err.Error())
	}
	if req.DeployNow {
		eff, err := authz.Load(ctx, q, sessionFrom(ctx).UserID)
		if err != nil {
			return p, err
		}
		if !eff.CanIn(authz.AppDeploy, env.ProjectID, env.Name) {
			return p, forbidden("deploying new versions right away needs permission to deploy. Add them as pending changes instead")
		}
	}
	return p, nil
}

func saveAutoDeploy(ctx context.Context, q *store.Queries, appID uuid.UUID, req autoDeployRequest, by uuid.UUID) error {
	return q.UpsertAutoDeploy(ctx, store.UpsertAutoDeployParams{
		AppID: appID, Policy: req.Policy, SemverLevel: req.SemverLevel, Prerelease: req.Prerelease, TagFilter: req.TagFilter,
		DeployNow: req.DeployNow, UpdatedBy: &by,
	})
}

// setAutoDeploy changes how an app follows new tags. On an app that runs, the change waits
// for a deploy, so no tag is picked while someone is still choosing a policy.
func (s *Server) setAutoDeploy(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id, err := pathUUID(r, "appID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req autoDeployRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	ev := audit.Event{Action: "app.auto_deploy.set", TargetType: "app", TargetID: id.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		app, err := q.GetAppForUpdate(ctx, store.GetAppForUpdateParams{ID: id, EnvironmentID: env.ID})
		if err != nil {
			return err
		}
		next := &render.AutoDeploy{}
		var after any
		if req.Enabled {
			spec, err := latestSpec(ctx, q, app.ID, app.LatestRevision)
			if err != nil {
				return err
			}
			if _, err := checkAutoDeploy(ctx, q, env, app.ID, spec.Image, &req); err != nil {
				return err
			}
			next = &render.AutoDeploy{Enabled: true, Policy: req.Policy, SemverLevel: req.SemverLevel, Prerelease: req.Prerelease, TagFilter: req.TagFilter, DeployNow: req.DeployNow}
			after = req.audited()
		}
		return saveDelivery(ctx, q, app, by, ev, func(d *render.Delivery) error {
			if d.AutoDeploy == nil {
				return nil // A repo app, which has none to turn off
			}
			var before any
			if d.AutoDeploy.Enabled {
				before = d.AutoDeploy
			}
			ev.Changes = map[string]any{"app": app.Name, "before": before, "after": after}
			d.AutoDeploy = next
			return nil
		})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// autoDeployCheck is a dry run of a policy, so people can see what it would pick.
type autoDeployCheck struct {
	Current  string   `json:"current"`
	Picked   string   `json:"picked"`   // Empty when there's nothing newer
	Matching []string `json:"matching"` // Tags the policy may move to, newest first
	Error    string   `json:"error"`
}

func (s *Server) checkAutoDeployNow(w http.ResponseWriter, r *http.Request) {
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
	// The policy comes in the query, so a policy can be tried before it's saved.
	v := r.URL.Query()
	req := autoDeployRequest{Enabled: true, Policy: v.Get("policy"), SemverLevel: v.Get("semverLevel"), Prerelease: v.Get("prerelease"), TagFilter: v.Get("tagFilter")}
	ctx := r.Context()
	spec, err := latestSpec(ctx, s.q, app.ID, app.LatestRevision)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	p, err := checkAutoDeploy(ctx, s.q, env, app.ID, spec.Image, &req)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	repo, tag, _ := imagewatch.SplitImage(spec.Image)
	out := autoDeployCheck{Current: tag, Matching: []string{}}
	tags, err := s.imageTags(ctx, env.ClusterID, repo)
	if err != nil {
		out.Error = err.Error()
		writeJSON(w, http.StatusOK, out)
		return
	}
	ranked := p.Rank(tag, tags)
	out.Matching = ranked[:min(len(ranked), maxCheckMatches)]
	out.Picked, _ = p.Pick(tag, tags)
	writeJSON(w, http.StatusOK, out)
}

// imageTags lists a repository's tags. A registry source covering the image signs in;
// without one, the cluster's own registry is reached with its credentials and any other
// registry anonymously.
func (s *Server) imageTags(ctx context.Context, clusterID uuid.UUID, repo string) ([]string, error) {
	auth, err := s.pullAuth(ctx, s.q, clusterID, repo)
	if err != nil {
		return nil, err
	}
	tags, err := s.listTags(ctx, repo, auth)
	if err != nil {
		return nil, fmt.Errorf("we couldn't list the tags of %s: %w", repo, err)
	}
	return tags, nil
}

// RunAutoDeploy checks watched images until ctx ends.
func (s *Server) RunAutoDeploy(ctx context.Context) {
	ctx = audit.WithActor(ctx, audit.System)
	t := time.NewTicker(autoDeployTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.tick(ctx, "auto_deploy", s.pollImages)
		}
	}
}

func (s *Server) pollImages(ctx context.Context) {
	rows, err := s.q.DueAutoDeploys(ctx, int32(autoDeployInterval/time.Second))
	if err != nil {
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "auto-deploy: listing apps", "error", err)
		}
		return
	}
	type listed struct {
		tags []string
		err  error
	}
	cache := map[string]listed{} // Apps on the same image share one request per check.
	for _, row := range rows {
		if err := s.q.MarkAutoDeployChecked(ctx, row.AppID); err != nil {
			slog.ErrorContext(ctx, "auto-deploy: marking check", "error", err)
			continue
		}
		d := store.AppAutoDeploy{AppID: row.AppID, Policy: row.Policy, SemverLevel: row.SemverLevel, Prerelease: row.Prerelease,
			TagFilter: row.TagFilter, DeployNow: row.DeployNow, LastOfferedTag: row.LastOfferedTag}
		picked, err := func() (string, error) {
			p, err := policyOf(d)
			if err != nil {
				return "", err
			}
			app, err := s.q.GetApp(ctx, store.GetAppParams{ID: row.AppID, EnvironmentID: row.EnvironmentID})
			if err != nil {
				return "", err
			}
			spec, err := latestSpec(ctx, s.q, app.ID, app.LatestRevision)
			if err != nil {
				return "", err
			}
			if followChangeWaits(d, spec.Delivery) {
				return "", nil
			}
			repo, tag, err := imagewatch.SplitImage(spec.Image)
			if err != nil {
				return "", err
			}
			if err := p.Check(tag); err != nil {
				return "", err
			}
			envRow, err := s.q.GetEnvironmentByID(ctx, row.EnvironmentID)
			if err != nil {
				return "", err
			}
			key := envRow.ClusterID.String() + "|" + repo
			l, ok := cache[key]
			if !ok {
				l.tags, l.err = s.imageTags(ctx, envRow.ClusterID, repo)
				cache[key] = l
			}
			if l.err != nil {
				return "", l.err
			}
			best, _ := p.Pick(tag, l.tags)
			return best, nil
		}()
		var msg *string
		if err != nil {
			m := truncate(err.Error(), 500)
			msg = &m
		}
		if err := s.q.SetAutoDeployError(ctx, store.SetAutoDeployErrorParams{AppID: row.AppID, LastError: msg}); err != nil {
			slog.ErrorContext(ctx, "auto-deploy: saving result", "error", err)
		}
		if picked == "" || (row.LastOfferedTag != nil && *row.LastOfferedTag == picked) {
			continue
		}
		if err := s.offerTag(ctx, row.EnvironmentID, d, picked); err != nil && !errors.Is(err, audit.ErrNoChange) {
			slog.ErrorContext(ctx, "auto-deploy: updating app", "app", row.AppID, "tag", picked, "error", err)
		}
	}
}

// offerTag makes a revision of the app's latest settings with the new tag. It ships it
// when the app deploys right away and nothing else is pending; otherwise it waits as a
// pending change, so nobody's unfinished edits go live without them.
func (s *Server) offerTag(ctx context.Context, envID uuid.UUID, d store.AppAutoDeploy, picked string) error {
	env, err := s.q.GetEnvironmentByID(ctx, envID)
	if err != nil {
		return err
	}
	ev := audit.Event{Action: "app.auto_deploy.update", TargetType: "app", TargetID: d.AppID.String(), ProjectID: &env.ProjectID}
	return s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		locked, err := q.GetEnvironmentForUpdate(ctx, store.GetEnvironmentForUpdateParams{ID: env.ID, ProjectID: env.ProjectID})
		if err != nil {
			return err
		}
		app, err := q.GetAppForUpdate(ctx, store.GetAppForUpdateParams{ID: d.AppID, EnvironmentID: env.ID})
		if err != nil {
			return err
		}
		p, err := policyOf(d)
		if err != nil {
			return err
		}
		spec, err := latestSpec(ctx, q, app.ID, app.LatestRevision)
		if err != nil {
			return err
		}
		// Someone may be changing the policy since the tags were listed.
		if live, err := q.GetAutoDeploy(ctx, app.ID); errors.Is(err, pgx.ErrNoRows) {
			return audit.ErrNoChange
		} else if err != nil {
			return err
		} else if *autoDeployOf(live) != *autoDeployOf(d) || followChangeWaits(live, spec.Delivery) {
			return audit.ErrNoChange
		}
		repo, current, err := imagewatch.SplitImage(spec.Image)
		if err != nil {
			return err
		}
		if err := q.SetOfferedTag(ctx, store.SetOfferedTagParams{AppID: app.ID, LastOfferedTag: &picked}); err != nil {
			return err
		}
		// Someone may have changed the image since the tags were listed.
		if !p.Newer(current, picked) {
			ev.Changes = map[string]any{"app": app.Name, "tag": picked, "skipped": "the image changed meanwhile"}
			return nil
		}
		spec.Image = repo + ":" + picked
		raw, err := json.Marshal(spec)
		if err != nil {
			return err
		}
		pending := app.DeployedRevision == nil || *app.DeployedRevision != app.LatestRevision
		if pending && app.DeployedRevision != nil {
			// An earlier tag still being scanned, or refused, gives way to this one.
			own, err := q.AutoDeployHeld(ctx, store.AutoDeployHeldParams{AppID: app.ID, Revision: app.LatestRevision})
			if err != nil {
				return err
			}
			pending = !own
		}
		number := app.LatestRevision + 1
		if err := newRevisionBy(ctx, q, app.ID, number, raw, nil); err != nil {
			return err
		}
		app.LatestRevision = number
		changes := map[string]any{"app": app.Name, "from": current, "to": picked, "revision": number}
		ev.Changes = changes
		message := fmt.Sprintf("Auto-deploy %s → %s", current, picked)
		// A new tag the security gate refuses waits as a change instead. One it has scanned
		// first deploys by itself after that.
		gated, scanning := "", false
		if d.DeployNow && !pending && app.StoppedAt == nil {
			if _, err := s.gateDeploy(ctx, q, locked, []store.App{app}); err != nil {
				var refused *apiError
				if !errors.As(err, &refused) {
					return err
				}
				gated = refused.Message
				_, scanning = waitsForScan(err)
			}
		}
		switch {
		case !d.DeployNow:
			changes["outcome"] = "pending"
		case pending:
			changes["outcome"] = "pending"
			changes["reason"] = "the app has other changes that aren't deployed yet"
		case app.StoppedAt != nil:
			changes["outcome"] = "pending"
			changes["reason"] = "the app is stopped"
		case scanning:
			changes["outcome"] = "scanning"
			if locked.RequireApproval {
				message = fmt.Sprintf("Auto-deploy %s %s → %s", app.Name, current, picked)
			}
			return holdDeploy(ctx, q, locked, heldRequest{only: &app.ID, apps: []store.App{app}, message: message, automatic: true})
		case gated != "":
			changes["outcome"] = "pending"
			changes["reason"] = gated
		case locked.RequireApproval:
			changes["outcome"] = "requested"
			return requestApp(ctx, q, locked, app, fmt.Sprintf("Auto-deploy %s %s → %s", app.Name, current, picked), nil)
		default:
			changes["outcome"] = "deployed"
			_, err := s.shipApp(ctx, q, locked, app, nil, message)
			return err
		}
		return notifyAgent(ctx, q, agentEvent{Env: env.ID}) // Canvases show the new change
	})
}
