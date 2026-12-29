package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/store"
)

// Deploy runs. A run is one deploy of one app, from the moment it starts until it settles,
// and is what project webhooks hear about: pre_deploy when a run starts, post_deploy when it
// ends. A repo app's build and the deploy of what it built are a single run. A run settles
// once its workload is healthy, not merely applied, or when it fails, times out, or a newer
// deploy of the same app replaces it.

const (
	runBuilding   = "building"
	runAwaiting   = "awaiting_approval"
	runDeploying  = "deploying"
	runSucceeded  = "succeeded"
	runFailed     = "failed"
	runTimedOut   = "timed_out"
	runSuperseded = "superseded"

	kindDeploy   = "deploy"
	kindRollback = "rollback"
	kindRestart  = "restart"
	kindStop     = "stop"
	kindStart    = "start"

	runTick = 5 * time.Second
	// settleAfter is how long a run may take, once the cluster applied it, before it times out.
	settleAfter = 20 * time.Minute
	// statusGrace is how long after applying a deploy a status from before then still counts.
	// A deploy that doesn't touch the workload, such as a route change, never makes the agent
	// report again.
	statusGrace = time.Minute
)

// runOpts says what kind of deploy a shipped revision is, and the build it came from.
type runOpts struct {
	kind    string
	buildID *uuid.UUID
	// alone starts a run of its own, even while another waits for approval.
	alone bool
}

// startRun opens a run and queues its pre_deploy. A deploying run replaces the one rolling
// out for the same app.
func startRun(ctx context.Context, q *store.Queries, p store.CreateRunParams) (store.DeployRun, error) {
	if p.Status == runDeploying {
		if err := supersedeDeploying(ctx, q, p.AppID); err != nil {
			return store.DeployRun{}, err
		}
	}
	run, err := q.CreateRun(ctx, p)
	if err != nil {
		return run, err
	}
	return run, enqueueRunEvent(ctx, q, run.ID, eventPreDeploy)
}

func supersedeDeploying(ctx context.Context, q *store.Queries, appID uuid.UUID) error {
	open, err := q.DeployingRun(ctx, appID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return finishRun(ctx, q, open.ID, runSuperseded, "A newer deploy of this app replaced it.")
}

// finishRun closes a run and queues its post_deploy. A run already closed stays as it was.
func finishRun(ctx context.Context, q *store.Queries, id uuid.UUID, status, message string) error {
	run, err := q.FinishRun(ctx, store.FinishRunParams{ID: id, Status: status, Error: truncate(message, 1000)})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if status == runSucceeded {
		if err := notifyAgent(ctx, q, agentEvent{Env: run.EnvironmentID}); err != nil { // Canvases show it went live
			return err
		}
	}
	return enqueueRunEvent(ctx, q, run.ID, eventPostDeploy)
}

// trackDeployment is called with every deployment that changes what an app runs. A build's
// deployment, or one an approval let through, continues the run that started it; anything
// else starts a run of its own.
func trackDeployment(ctx context.Context, q *store.Queries, dep store.Deployment, opts runOpts) error {
	if opts.kind == "" {
		opts.kind = kindDeploy
	}
	var continued *store.DeployRun
	if opts.buildID != nil {
		run, err := q.BuildRun(ctx, opts.buildID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil {
			continued = &run
		}
	}
	if continued == nil && !opts.alone {
		awaiting, err := q.AwaitingRuns(ctx, store.AwaitingRunsParams{AppID: dep.AppID})
		if err != nil {
			return err
		}
		if len(awaiting) > 0 {
			continued = &awaiting[0]
		}
	}
	if continued == nil {
		_, err := startRun(ctx, q, store.CreateRunParams{
			AppID: dep.AppID, Kind: opts.kind, Status: runDeploying, DeploymentID: &dep.ID, Revision: &dep.AppRevision, TriggeredBy: dep.TriggeredBy,
		})
		return err
	}
	if err := supersedeDeploying(ctx, q, dep.AppID); err != nil {
		return err
	}
	return q.AttachRunDeployment(ctx, store.AttachRunDeploymentParams{ID: continued.ID, DeploymentID: &dep.ID, Revision: &dep.AppRevision})
}

// awaitApproval marks a build's run as waiting for someone to approve its deploy. Only the
// newest one waits: an older request went stale with it. Base image updates (rebase) and the
// deploys of new code are asked for apart, so neither ends the other's wait.
func awaitApproval(ctx context.Context, q *store.Queries, appID, buildID uuid.UUID, rebase bool) error {
	awaiting, err := q.AwaitingRuns(ctx, store.AwaitingRunsParams{AppID: appID, Rebase: rebase})
	if err != nil {
		return err
	}
	for _, r := range awaiting {
		if err := finishRun(ctx, q, r.ID, runSuperseded, "A newer build replaced it."); err != nil {
			return err
		}
	}
	run, err := q.BuildingRun(ctx, &buildID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return q.SetRunStatus(ctx, store.SetRunStatusParams{ID: run.ID, Status: runAwaiting})
}

// --- The driver ---

// RunDeployRuns settles open runs until ctx ends.
func (s *Server) RunDeployRuns(ctx context.Context) {
	t := time.NewTicker(runTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.tick(ctx, "deploy_runs", s.settleRuns)
		}
	}
}

func (s *Server) settleRuns(ctx context.Context) {
	runs, err := s.q.OpenRuns(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "deploy runs: listing", "error", err)
		}
		return
	}
	for _, r := range runs {
		if err := s.settleRun(ctx, r.ID, time.Now()); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "deploy runs: settling", "run", r.ID, "error", err)
		}
	}
}

func (s *Server) settleRun(ctx context.Context, id uuid.UUID, now time.Time) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		run, err := q.GetRunForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		status, message, err := runOutcome(ctx, q, run, now)
		if err != nil || status == "" {
			return err
		}
		return finishRun(ctx, q, run.ID, status, message)
	})
}

// runOutcome says how an open run ended, or "" while it goes on.
func runOutcome(ctx context.Context, q *store.Queries, run store.DeployRun, now time.Time) (string, string, error) {
	switch run.Status {
	case runBuilding:
		if run.BuildID == nil {
			return runFailed, "The build was removed.", nil
		}
		b, err := q.RunBuild(ctx, *run.BuildID)
		if errors.Is(err, pgx.ErrNoRows) {
			return runFailed, "The build was removed.", nil
		}
		if err != nil {
			return "", "", err
		}
		if b.Status == "failed" || b.Status == "skipped" {
			if b.Message == "" {
				b.Message = "The build failed."
			}
			return runFailed, b.Message, nil
		}
		return "", "", nil
	case runAwaiting:
		if run.BuildID != nil {
			if b, err := q.RunBuild(ctx, *run.BuildID); err == nil && b.Kind != "build" {
				pending, err := q.BuildHasPendingRequest(ctx, run.BuildID)
				if err != nil || pending {
					return "", "", err
				}
				return runFailed, "The update wasn't approved.", nil
			} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return "", "", err
			}
		}
		pending, err := q.AppHasPendingRequest(ctx, store.AppHasPendingRequestParams{EnvironmentID: run.EnvironmentID, AppID: &run.AppID})
		if err != nil || pending {
			return "", "", err
		}
		return runFailed, "The deploy wasn't approved.", nil
	case runDeploying:
		if run.DeploymentID == nil {
			return runFailed, "The deployment was removed.", nil
		}
		return deployOutcome(ctx, q, run, now)
	}
	return "", "", nil
}

func deployOutcome(ctx context.Context, q *store.Queries, run store.DeployRun, now time.Time) (string, string, error) {
	dep, err := q.RunDeployment(ctx, *run.DeploymentID)
	if errors.Is(err, pgx.ErrNoRows) {
		return runFailed, "The deployment was removed.", nil
	}
	if err != nil {
		return "", "", err
	}
	switch {
	case dep.Status == "failed":
		if dep.Error == "" {
			dep.Error = "The cluster couldn't apply the deploy."
		}
		return runFailed, dep.Error, nil
	case dep.Status != "applied" || dep.FinishedAt == nil:
		if now.Sub(run.StartedAt) > settleAfter {
			return runTimedOut, "The cluster didn't apply the deploy in time.", nil
		}
		return "", "", nil
	}
	applied := *dep.FinishedAt
	if dep.InPlace {
		return runSucceeded, "", nil // Nothing rolls out, so applying it is the whole deploy
	}
	r, exists, err := getRollout(ctx, q, run.AppID, false)
	if err != nil {
		return "", "", err
	}
	if exists && r.Phase != phaseLeaving && run.Revision != nil {
		rev := *run.Revision
		switch r.Phase {
		case phaseReady:
			if deref(r.OtherRevision) == rev {
				return runSucceeded, "", nil
			}
		case phaseFailed:
			if deref(r.OtherRevision) == rev {
				return runFailed, r.Message, nil
			}
		case phasePromoted, phaseIdle:
			if r.LiveRevision == rev {
				return runSucceeded, "", nil
			}
		}
	} else {
		st, err := q.GetWorkloadStatus(ctx, run.AppID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return "", "", err
		}
		if err == nil {
			own := statusFromRow(st)
			// A status counts once it was reported after the deploy applied, or when the
			// agent had nothing new to say for a while after.
			fresh := own.ObservedAt.After(applied) || now.Sub(applied) > statusGrace
			if fresh && settled(own, run.Kind == kindStop) {
				return runSucceeded, "", nil
			}
			if own.Phase == "degraded" && own.ObservedAt.After(applied) && now.Sub(applied) > failAfter {
				msg := plainStatus(own.Reason, own.Message)
				if msg == "" {
					msg = "The app stayed unhealthy after the deploy."
				}
				return runFailed, msg, nil
			}
		}
	}
	if now.Sub(applied) > settleAfter {
		return runTimedOut, "The app didn't become healthy in time.", nil
	}
	return "", "", nil
}

// settled tells whether every instance a workload wants is ready and up to date. A stopped
// app wants none.
func settled(st slotStatus, stopping bool) bool {
	if st.Phase != "healthy" || st.Ready < st.Desired {
		return false
	}
	if stopping != (st.Desired == 0) {
		return false
	}
	for _, i := range st.Instances {
		if i.Outdated {
			return false
		}
	}
	return true
}

// --- Payloads ---

type webhookRef struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
	Slug string    `json:"slug,omitempty"`
}

type commitPayload struct {
	SHA     string `json:"sha"`
	Message string `json:"message"`
}

type deployPayload struct {
	ID              uuid.UUID      `json:"id"`
	Kind            string         `json:"kind"`
	Status          string         `json:"status"`
	Revision        *int32         `json:"revision"`
	Image           string         `json:"image,omitempty"`
	BuildID         *uuid.UUID     `json:"buildId,omitempty"`
	Commit          *commitPayload `json:"commit,omitempty"`
	TriggeredBy     *string        `json:"triggeredBy"`
	Error           string         `json:"error,omitempty"`
	StartedAt       time.Time      `json:"startedAt"`
	FinishedAt      *time.Time     `json:"finishedAt"`
	DurationSeconds *float64       `json:"durationSeconds"`
}

type eventPayload struct {
	Event       string         `json:"event"`
	Timestamp   time.Time      `json:"timestamp"`
	Project     webhookRef     `json:"project"`
	Environment *webhookRef    `json:"environment,omitempty"`
	App         *webhookRef    `json:"app,omitempty"`
	Deploy      *deployPayload `json:"deploy,omitempty"`
	Webhook     *webhookRef    `json:"webhook,omitempty"`
}

func runPayload(event string, d store.RunDetailsRow, now time.Time) eventPayload {
	dp := &deployPayload{ID: d.ID, Kind: d.Kind, Status: d.Status, Revision: d.Revision, Image: d.Image, BuildID: d.BuildID,
		Error: d.Error, StartedAt: d.StartedAt, FinishedAt: d.FinishedAt}
	if d.CommitSha != "" {
		dp.Commit = &commitPayload{SHA: d.CommitSha, Message: d.CommitMessage}
	}
	if d.TriggeredByEmail != "" {
		dp.TriggeredBy = &d.TriggeredByEmail
	}
	if d.FinishedAt != nil {
		secs := d.FinishedAt.Sub(d.StartedAt).Seconds()
		dp.DurationSeconds = &secs
	}
	return eventPayload{
		Event: event, Timestamp: now.UTC(),
		Project:     webhookRef{ID: d.ProjectID, Name: d.ProjectName, Slug: d.ProjectSlug},
		Environment: &webhookRef{ID: d.EnvironmentID, Name: d.EnvironmentName},
		App:         &webhookRef{ID: d.AppID, Name: d.AppName},
		Deploy:      dp,
	}
}

// enqueueRunEvent queues event about a run for every webhook that wants it, in the caller's
// transaction.
func enqueueRunEvent(ctx context.Context, q *store.Queries, runID uuid.UUID, event string) error {
	d, err := q.RunDetails(ctx, runID)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(runPayload(event, d, time.Now()))
	if err != nil {
		return err
	}
	_, err = q.EnqueueDeliveries(ctx, store.EnqueueDeliveriesParams{
		RunID: &runID, Event: event, Payload: raw, EnvironmentID: d.EnvironmentID,
	})
	return err
}
