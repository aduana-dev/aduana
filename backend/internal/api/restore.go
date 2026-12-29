package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/store"
)

// A deleted app can be restored for this long. Its rows are kept as a snapshot; what ran
// in the cluster is removed at once, and comes back with the restore.
const deletedRetentionDays = 7

// appSnapshot is what SnapshotApp stores, as rows in to_jsonb form.
type appSnapshot struct {
	App            json.RawMessage `json:"app"`
	Revisions      json.RawMessage `json:"revisions"`
	Secrets        json.RawMessage `json:"secrets"`
	SecretVersions json.RawMessage `json:"secretVersions"`
	RepoLinks      json.RawMessage `json:"repoLinks"`
	Deployments    json.RawMessage `json:"deployments"`
	Rollouts       json.RawMessage `json:"rollouts"`
	AutoDeploy     json.RawMessage `json:"autoDeploy"`     // Missing from snapshots taken before auto-deploy
	SecurityGate   json.RawMessage `json:"securityGate"`   // Missing from snapshots taken before per-app gates
	FindingIgnores json.RawMessage `json:"findingIgnores"` // Missing from snapshots taken before ignores
	BaseUpdates    json.RawMessage `json:"baseUpdates"`    // Missing from snapshots taken before automatic updates
}

// snapshotApp keeps an app's rows before it is deleted, so the deletion can be undone.
func snapshotApp(ctx context.Context, q *store.Queries, app store.App, by uuid.UUID) error {
	raw, err := q.SnapshotApp(ctx, app.ID)
	if err != nil {
		return err
	}
	return q.SaveDeletedApp(ctx, store.SaveDeletedAppParams{AppID: app.ID, EnvironmentID: app.EnvironmentID, Name: app.Name, Snapshot: raw, DeletedBy: &by})
}

func (s *Server) listDeletedApps(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	rows, err := s.q.ListDeletedApps(r.Context(), store.ListDeletedAppsParams{EnvironmentID: env.ID, RetentionDays: deletedRetentionDays})
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"apps": rows, "retentionDays": deletedRetentionDays})
}

// restoreApp undoes a deletion: the app comes back with its settings, revisions, secrets,
// history and links, and what it ran is deployed again.
func (s *Server) restoreApp(w http.ResponseWriter, r *http.Request) {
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
	events, restored, restore := s.restoration(r.Context(), env, []uuid.UUID{id})
	if err := s.audit.MutateEach(r.Context(), events, restore); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, restored[0])
}

// restoreApps undoes the deletion of several apps at once, which apps that use each
// other's variables or secrets need: neither can come back alone.
func (s *Server) restoreApps(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ids, err := appIDs(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	events, restored, restore := s.restoration(r.Context(), env, ids)
	if err := s.audit.MutateEach(r.Context(), events, restore); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"apps": restored})
}

// restoration is the change that restores deleted apps and deploys what they ran. The
// apps it returns are filled in once the change has run.
func (s *Server) restoration(ctx context.Context, env store.Environment, ids []uuid.UUID) ([]audit.Event, []store.App, func(*store.Queries) error) {
	restored := make([]store.App, len(ids))
	events := make([]audit.Event, len(ids))
	for i, id := range ids {
		events[i] = audit.Event{Action: "app.restore", TargetType: "app", TargetID: id.String(), ProjectID: &env.ProjectID}
	}
	return events, restored, func(q *store.Queries) error {
		locked, err := q.GetEnvironmentForUpdate(ctx, store.GetEnvironmentForUpdateParams{ID: env.ID, ProjectID: env.ProjectID})
		if err != nil {
			return err
		}
		deployed := false
		for i, id := range ids {
			if restored[i], err = restoreRows(ctx, q, env, id, &events[i]); err != nil {
				return err
			}
			deployed = deployed || restored[i].DeployedRevision != nil
		}
		if !deployed {
			return nil
		}
		project, err := q.GetProject(ctx, env.ProjectID)
		if err != nil {
			return err
		}
		_, err = s.buildEnvironmentBundle(ctx, q, locked, project)
		return err
	}
}

// restoreRows puts a deleted app's rows back. The caller deploys it.
func restoreRows(ctx context.Context, q *store.Queries, env store.Environment, id uuid.UUID, ev *audit.Event) (store.App, error) {
	var none store.App
	raw, err := q.TakeDeletedApp(ctx, store.TakeDeletedAppParams{AppID: id, EnvironmentID: env.ID, RetentionDays: deletedRetentionDays})
	if errors.Is(err, pgx.ErrNoRows) {
		return none, conflict(fmt.Sprintf("this app can't be restored anymore. Deleted apps are kept for %d days", deletedRetentionDays))
	}
	if err != nil {
		return none, err
	}
	var snap appSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return none, err
	}
	var row struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(snap.App, &row); err != nil {
		return none, err
	}
	ev.Changes = map[string]any{"app": row.Name, "name": row.Name}
	if apps, err := q.EnvironmentApps(ctx, env.ID); err != nil {
		return none, err
	} else {
		for _, a := range apps {
			if a.Name == row.Name {
				return none, conflict(fmt.Sprintf("another app is called %s now. Rename or delete it to restore this one", row.Name))
			}
		}
	}
	if err := q.RestoreAppRow(ctx, snap.App); err != nil {
		return none, err
	}
	for _, step := range []struct {
		rows json.RawMessage
		put  func(context.Context, []byte) error
	}{
		{snap.Revisions, q.RestoreRevisions},
		{snap.Secrets, q.RestoreSecrets},
		{snap.SecretVersions, q.RestoreSecretVersions},
		{snap.RepoLinks, q.RestoreRepoLinks},
		{snap.Deployments, q.RestoreDeployments},
		{snap.Rollouts, q.RestoreRollouts},
		{orEmpty(snap.AutoDeploy), q.RestoreAutoDeploy},
		{orEmpty(snap.SecurityGate), q.RestoreSecurityGate},
		{orEmpty(snap.FindingIgnores), q.RestoreFindingIgnores},
		{orEmpty(snap.BaseUpdates), q.RestoreBaseUpdates},
	} {
		if err := step.put(ctx, step.rows); err != nil {
			return none, err
		}
	}
	restored, err := q.GetApp(ctx, store.GetAppParams{ID: id, EnvironmentID: env.ID})
	if err != nil {
		return none, err
	}
	// Another app may have taken one of its routes meanwhile.
	for _, n := range []*int32{&restored.LatestRevision, restored.DeployedRevision} {
		if n == nil {
			continue
		}
		spec, err := latestSpec(ctx, q, id, *n)
		if err != nil {
			return none, err
		}
		if err := checkRouteCollisions(ctx, q, env.ClusterID, id, spec.ClaimedRoutes()); err != nil {
			return none, err
		}
	}
	// Its endpoints come back as new ones: under a domain that needs approval, they
	// wait for it again.
	by := sessionFrom(ctx).UserID
	if err := reconcileApp(ctx, q, id, &by); err != nil {
		return none, err
	}
	return restored, nil
}

// PurgeDeletedApps removes deleted apps past their retention, and their secret values
// from the secret store, every hour.
func (s *Server) PurgeDeletedApps(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		s.tick(ctx, "purge", func(ctx context.Context) {
			s.purgeDeletedApps(ctx)
			if err := s.q.PruneVolumeUsage(ctx); err != nil && ctx.Err() == nil {
				slog.ErrorContext(ctx, "volume usage: pruning", "error", err)
			}
		})
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *Server) purgeDeletedApps(ctx context.Context) {
	rows, err := s.q.ExpiredDeletedApps(ctx, deletedRetentionDays)
	if err != nil {
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "deleted apps: listing expired", "error", err)
		}
		return
	}
	purged := map[uuid.UUID][]string{}
	for _, row := range rows {
		var snap appSnapshot
		var secrets []struct {
			ID uuid.UUID `json:"id"`
		}
		if err := json.Unmarshal(row.Snapshot, &snap); err == nil {
			_ = json.Unmarshal(snap.Secrets, &secrets)
		}
		for _, sec := range secrets {
			if err := s.secrets.Delete(ctx, sec.ID); err != nil {
				slog.ErrorContext(ctx, "deleted apps: removing a secret from the store", "secret", sec.ID, "error", err)
			}
		}
		if err := s.q.PurgeDeletedApp(ctx, row.AppID); err != nil {
			slog.ErrorContext(ctx, "deleted apps: purging", "app", row.AppID, "error", err)
			continue
		}
		purged[row.EnvironmentID] = append(purged[row.EnvironmentID], row.AppID.String())
	}
	// The environment's next bundle no longer keeps the purged apps' volumes, so the agent
	// deletes their claims.
	for envID, apps := range purged {
		if err := s.releaseVolumes(ctx, envID, apps); err != nil {
			slog.ErrorContext(ctx, "deleted apps: releasing volumes", "environment", envID, "error", err)
		}
	}
}

// releaseVolumes re-issues an environment's bundle after apps in it were purged.
func (s *Server) releaseVolumes(ctx context.Context, envID uuid.UUID, apps []string) error {
	env, err := s.q.GetEnvironmentByID(ctx, envID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // The environment went with them
	}
	if err != nil {
		return err
	}
	ev := audit.Event{Action: "environment.volumes_release", TargetType: "environment", TargetID: envID.String(), ProjectID: &env.ProjectID,
		Changes: map[string]any{"apps": apps}}
	return s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		locked, err := q.GetEnvironmentForUpdate(ctx, store.GetEnvironmentForUpdateParams{ID: env.ID, ProjectID: env.ProjectID})
		if err != nil {
			return err
		}
		project, err := q.GetProject(ctx, locked.ProjectID)
		if err != nil {
			return err
		}
		_, err = s.buildEnvironmentBundle(ctx, q, locked, project)
		return err
	})
}

// orEmpty stands in an empty list for rows a snapshot doesn't have.
func orEmpty(rows json.RawMessage) json.RawMessage {
	if len(rows) == 0 {
		return json.RawMessage("[]")
	}
	return rows
}
