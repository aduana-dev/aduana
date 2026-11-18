package api

import (
	"net/http"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/store"
)

// restartApp replaces the running pods of an app's live revision, like kubectl rollout
// restart. Its configuration doesn't change, so it doesn't wait for approval.
func (s *Server) restartApp(w http.ResponseWriter, r *http.Request) {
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
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	ev := audit.Event{Action: "app.restart", TargetType: "app", TargetID: app.ID.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		locked, err := q.GetEnvironmentForUpdate(ctx, store.GetEnvironmentForUpdateParams{ID: env.ID, ProjectID: env.ProjectID})
		if err != nil {
			return err
		}
		current, err := q.GetAppForUpdate(ctx, store.GetAppForUpdateParams{ID: app.ID, EnvironmentID: env.ID})
		if err != nil {
			return err
		}
		if current.DeployedRevision == nil {
			return conflict(current.Name + " hasn't been deployed yet, so there's nothing to restart")
		}
		at, err := q.MarkAppRestarted(ctx, app.ID)
		if err != nil {
			return err
		}
		ev.Changes = map[string]any{"app": current.Name, "revision": *current.DeployedRevision, "restartedAt": at}
		project, err := q.GetProject(ctx, locked.ProjectID)
		if err != nil {
			return err
		}
		bundle, err := s.buildEnvironmentBundle(ctx, q, locked, project)
		if err != nil {
			return err
		}
		dep, err := q.CreateDeployment(ctx, store.CreateDeploymentParams{AppID: app.ID, AppRevision: *current.DeployedRevision,
			BundleID: bundle.ID, TriggeredBy: &by, Message: "Restart"})
		if err != nil {
			return err
		}
		return trackDeployment(ctx, q, dep, runOpts{kind: kindRestart})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, deployResult{Status: "deploying"})
}
