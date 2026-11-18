package api

import (
	"context"
	"net/http"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/store"
)

// stopApp shuts an app down: every workload goes to zero instances, and the autoscaler is
// removed so nothing starts them again. Its settings stay as they are, so starting it again
// brings back what ran. Like a restart, it doesn't change configuration, so it doesn't wait
// for approval.
func (s *Server) stopApp(w http.ResponseWriter, r *http.Request) {
	ctx, ev, run, err := s.stopRequest(r, true)
	if err == nil {
		err = s.audit.Mutate(ctx, ev, run)
	}
	s.stopDone(w, r, err)
}

// startApp brings a shut down app back to its usual number of instances.
func (s *Server) startApp(w http.ResponseWriter, r *http.Request) {
	ctx, ev, run, err := s.stopRequest(r, false)
	if err == nil {
		err = s.audit.Mutate(ctx, ev, run)
	}
	s.stopDone(w, r, err)
}

func (s *Server) stopDone(w http.ResponseWriter, r *http.Request, err error) {
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, deployResult{Status: "deploying"})
}

// stopRequest prepares shutting an app down, or starting it again.
func (s *Server) stopRequest(r *http.Request, stop bool) (context.Context, audit.Event, func(*store.Queries, *audit.Event) error, error) {
	env, err := s.environmentFrom(r)
	if err != nil {
		return nil, audit.Event{}, nil, err
	}
	app, err := s.appFrom(r)
	if err != nil {
		return nil, audit.Event{}, nil, err
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	action, message := "app.start", "Start"
	if stop {
		action, message = "app.stop", "Shutdown"
	}
	ev := audit.Event{Action: action, TargetType: "app", TargetID: app.ID.String(), ProjectID: &env.ProjectID}
	return ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		locked, err := q.GetEnvironmentForUpdate(ctx, store.GetEnvironmentForUpdateParams{ID: env.ID, ProjectID: env.ProjectID})
		if err != nil {
			return err
		}
		current, err := q.GetAppForUpdate(ctx, store.GetAppForUpdateParams{ID: app.ID, EnvironmentID: env.ID})
		if err != nil {
			return err
		}
		if current.DeployedRevision == nil {
			return conflict(current.Name + " hasn't been deployed yet, so there's nothing running")
		}
		if (current.StoppedAt != nil) == stop {
			if stop {
				return conflict(current.Name + " is already shut down")
			}
			return conflict(current.Name + " is already running")
		}
		if err := q.SetAppStopped(ctx, store.SetAppStoppedParams{ID: app.ID, Stopped: stop}); err != nil {
			return err
		}
		ev.Changes = map[string]any{"app": current.Name, "revision": *current.DeployedRevision}
		project, err := q.GetProject(ctx, locked.ProjectID)
		if err != nil {
			return err
		}
		bundle, err := s.buildEnvironmentBundle(ctx, q, locked, project)
		if err != nil {
			return err
		}
		dep, err := q.CreateDeployment(ctx, store.CreateDeploymentParams{AppID: app.ID, AppRevision: *current.DeployedRevision,
			BundleID: bundle.ID, TriggeredBy: &by, Message: message})
		if err != nil {
			return err
		}
		kind := kindStart
		if stop {
			kind = kindStop
		}
		return trackDeployment(ctx, q, dep, runOpts{kind: kind})
	}, nil
}
