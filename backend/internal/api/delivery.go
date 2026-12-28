package api

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

// An app's delivery settings: the tags it follows, the branch it builds and how, and the
// updates that come by themselves. The watchers and builds act on app_auto_deploy,
// repo_links and app_base_updates. Editing a running app doesn't touch those: the edit is
// saved in a revision like any other setting, and a deploy brings the tables in line. So
// nothing starts to follow, build or update while someone is still choosing.

// liveDelivery reads the settings the platform acts on now.
func liveDelivery(ctx context.Context, q *store.Queries, appID uuid.UUID) (*render.Delivery, error) {
	out := &render.Delivery{}
	link, err := q.GetRepoLink(ctx, appID)
	switch {
	case err == nil:
		out.Repo = repoBuildOf(link)
	case !errors.Is(err, pgx.ErrNoRows):
		return nil, err
	default:
		d, err := q.GetAutoDeploy(ctx, appID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		out.AutoDeploy = &render.AutoDeploy{}
		if err == nil {
			out.AutoDeploy = autoDeployOf(d)
		}
	}
	set, err := baseUpdateMode(ctx, q, appID)
	if err != nil {
		return nil, err
	}
	out.BaseUpdates = &render.BaseUpdates{Mode: set.Mode, Rebuild: set.Rebuild}
	return out, nil
}

func autoDeployOf(d store.AppAutoDeploy) *render.AutoDeploy {
	return &render.AutoDeploy{Enabled: true, Policy: d.Policy, SemverLevel: d.SemverLevel, Prerelease: d.Prerelease, TagFilter: d.TagFilter, DeployNow: d.DeployNow}
}

func repoBuildOf(l store.RepoLink) *render.RepoBuild {
	return &render.RepoBuild{Branch: l.Branch, WaitForCI: l.WaitForCi, RepoBuildOptions: buildOptionsOf(
		linkBuilder(l.Builder, l.StaticSite, l.StaticScript, l.StaticOutput), l.DockerfilePath, linkOptions(l.BuildContext, l.BuildTarget, l.BuildArgs))}
}

func buildOptionsOf(how builderOptions, dockerfile string, opts buildOptions) render.RepoBuildOptions {
	out := render.RepoBuildOptions{Builder: how.Builder, Dockerfile: dockerfile, Context: opts.Context, Target: opts.Target, BuildArgs: opts.BuildArgs}
	if how.StaticSite != nil {
		out.Static = &render.StaticBuild{Script: how.StaticSite.Script, Output: how.StaticSite.Output}
	}
	return out
}

// asLink splits build options back into the forms requests and repo links use.
func asLink(o render.RepoBuildOptions) (builderOptions, buildOptions) {
	how := builderOptions{Builder: o.Builder}
	if o.Static != nil {
		how.StaticSite = &staticSite{Script: o.Static.Script, Output: o.Static.Output}
	}
	args := o.BuildArgs
	if args == nil {
		args = map[string]string{}
	}
	return how, buildOptions{Context: o.Context, Target: o.Target, BuildArgs: args}
}

// sameDelivery compares settings as they're stored, so a missing list and an empty one match.
func sameDelivery(a, b any) bool {
	ja, errA := json.Marshal(a)
	jb, errB := json.Marshal(b)
	return errA == nil && errB == nil && reflect.DeepEqual(ja, jb)
}

// savedDelivery is what an app's settings show: the ones last saved, deployed or not.
func savedDelivery(ctx context.Context, q *store.Queries, app store.App) (*render.Delivery, error) {
	live, err := liveDelivery(ctx, q, app.ID)
	if err != nil {
		return nil, err
	}
	spec, err := latestSpec(ctx, q, app.ID, app.LatestRevision)
	if err != nil {
		return nil, err
	}
	return overlay(live, spec.Delivery), nil
}

// overlay puts the parts a revision holds over the live ones.
func overlay(live, saved *render.Delivery) *render.Delivery {
	out := live.Clone()
	if saved == nil {
		return out
	}
	s := saved.Clone()
	if s.AutoDeploy != nil {
		out.AutoDeploy = s.AutoDeploy
	}
	if s.Repo != nil && out.Repo != nil {
		out.Repo = s.Repo
	}
	if s.BaseUpdates != nil {
		out.BaseUpdates = s.BaseUpdates
	}
	return out
}

// saveDelivery saves a change to an app's delivery settings; change edits what was last
// saved. It waits for a deploy, except on an app that never ran: that app is itself the
// pending change, and its first build needs the settings. If that build already ended without
// the app ever running, nothing builds with the new settings until someone deploys. Callers
// hold the app's lock.
func saveDelivery(ctx context.Context, q *store.Queries, app store.App, by uuid.UUID, ev *audit.Event, change func(*render.Delivery) error) error {
	live, err := liveDelivery(ctx, q, app.ID)
	if err != nil {
		return err
	}
	if app.DeployedRevision == nil {
		next := live.Clone()
		if err := change(next); err != nil {
			return err
		}
		released := false
		if next.Repo != nil && !sameDelivery(next.Repo, live.Repo) {
			if released, err = q.RepoAppReleased(ctx, app.ID); err != nil {
				return err
			}
		}
		if released {
			// That build goes live by itself, as someone agreed to: with the settings it had.
			if open, err := q.BuildOnItsWay(ctx, app.ID); err != nil {
				return err
			} else if open {
				return conflict("this app's first build is still on its way. Stop it or wait until it's done, then change how the app is built")
			}
		}
		if _, err := applyDelivery(ctx, q, app, next, &by); err != nil || !released {
			return err
		}
		return q.HoldRepoLink(ctx, app.ID)
	}
	spec, err := latestSpec(ctx, q, app.ID, app.LatestRevision)
	if err != nil {
		return err
	}
	before := overlay(live, spec.Delivery)
	next := before.Clone()
	if err := change(next); err != nil {
		return err
	}
	if sameDelivery(before, next) {
		note(ev, "unchanged", true)
		return nil // Saving the same settings again makes no revision and no pending change
	}
	// A revision from before these settings were part of one gets what applies now, so there
	// is something to compare with and to go back to.
	raw, err := json.Marshal(live)
	if err != nil {
		return err
	}
	for _, number := range []int32{*app.DeployedRevision, app.LatestRevision} {
		if err := q.FillRevisionDelivery(ctx, store.FillRevisionDeliveryParams{AppID: app.ID, Number: number, Delivery: raw}); err != nil {
			return err
		}
	}
	spec.Delivery = next
	if raw, err = json.Marshal(spec); err != nil {
		return err
	}
	note(ev, "revision", app.LatestRevision+1)
	return newRevision(ctx, q, app.ID, app.LatestRevision+1, raw, by)
}

// applyDelivery brings what the platform acts on in line with a revision's settings, and
// tells whether the app's code has to be built again for them. Parts the revision doesn't
// hold stay as they are.
func applyDelivery(ctx context.Context, q *store.Queries, app store.App, next *render.Delivery, by *uuid.UUID) (rebuild bool, err error) {
	appID := app.ID
	if next == nil {
		return false, nil
	}
	live, err := liveDelivery(ctx, q, appID)
	if err != nil {
		return false, err
	}
	if a := next.AutoDeploy; a != nil && live.AutoDeploy != nil && *a != *live.AutoDeploy {
		if a.Enabled {
			err = q.UpsertAutoDeploy(ctx, store.UpsertAutoDeployParams{AppID: appID, Policy: a.Policy, SemverLevel: a.SemverLevel,
				Prerelease: a.Prerelease, TagFilter: a.TagFilter, DeployNow: a.DeployNow, UpdatedBy: by})
		} else {
			err = q.DeleteAutoDeploy(ctx, appID)
		}
		if err != nil {
			return false, err
		}
	}
	if b := next.BaseUpdates; b != nil && *b != *live.BaseUpdates {
		if err := q.SetBaseUpdateMode(ctx, store.SetBaseUpdateModeParams{AppID: appID, Mode: b.Mode, UpdatedBy: by}); err != nil {
			return false, err
		}
		if err := q.SetAutomaticRebuild(ctx, store.SetAutomaticRebuildParams{AppID: appID, Rebuild: b.Rebuild, UpdatedBy: by}); err != nil {
			return false, err
		}
	}
	if r := next.Repo; r != nil && live.Repo != nil && !sameDelivery(r, live.Repo) {
		return applyRepo(ctx, q, app, live.Repo, r)
	}
	return false, nil
}

func applyRepo(ctx context.Context, q *store.Queries, app store.App, live, next *render.RepoBuild) (rebuild bool, err error) {
	appID := app.ID
	link, err := q.GetRepoLink(ctx, appID)
	if err != nil {
		return false, err
	}
	released, err := q.RepoAppReleased(ctx, appID)
	if err != nil {
		return false, err
	}
	// The poller builds the branch's latest commit once it no longer knows which it saw last.
	// An app that doesn't follow its branch runs the build it was given.
	again := next.Branch != live.Branch
	if app.DeployedRevision != nil {
		again = again || !next.RepoBuildOptions.Same(live.RepoBuildOptions)
	}
	rebuild = again && link.Follow && released
	how, opts := asLink(next.RepoBuildOptions)
	builder, static, script, output := how.columns()
	if err := q.UpdateRepoLink(ctx, store.UpdateRepoLinkParams{AppID: appID, Branch: next.Branch, DockerfilePath: next.Dockerfile,
		BuildContext: opts.Context, BuildTarget: opts.Target, BuildArgs: opts.argsJSON(),
		Builder: builder, StaticSite: static, StaticScript: script, StaticOutput: output, BuildAgain: again}); err != nil {
		return false, err
	}
	if next.WaitForCI == live.WaitForCI {
		return rebuild, nil
	}
	if err := q.SetWaitForCI(ctx, store.SetWaitForCIParams{AppID: appID, WaitForCi: next.WaitForCI}); err != nil || next.WaitForCI {
		return rebuild, err
	}
	_, err = q.ReleaseAppWaitingBuilds(ctx, appID) // The commit that waited builds now
	return rebuild, err
}

// moveTo makes a revision the deployed one, with the delivery settings it holds. It tells
// whether those need the app's code built again. Callers hold the app's lock.
func moveTo(ctx context.Context, q *store.Queries, app store.App, number int32, by *uuid.UUID) (rebuild bool, err error) {
	if err := q.SetDeployedRevision(ctx, store.SetDeployedRevisionParams{ID: app.ID, DeployedRevision: &number}); err != nil {
		return false, err
	}
	spec, err := latestSpec(ctx, q, app.ID, number)
	if err != nil {
		return false, err
	}
	return applyDelivery(ctx, q, app, spec.Delivery, by)
}

// followChangeWaits tells whether someone changed how an app follows new tags and hasn't
// deployed that yet. The old policy then has no say anymore, and the new one none yet.
func followChangeWaits(d store.AppAutoDeploy, saved *render.Delivery) bool {
	return saved != nil && saved.AutoDeploy != nil && *saved.AutoDeploy != *autoDeployOf(d)
}
