package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/gitprovider"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

// Deploy steps. The Deploys tab shows each deploy as the steps it goes through, from the
// commit's CI to the webhooks told it settled, with what happened in each: the build's
// log, the scan's findings, who approved it, what each webhook answered, how every
// instance is doing. Nothing here is recorded for the purpose: each step is read from
// where its own feature keeps it, so deploys from before this view show what's known.

const (
	stepDone    = "done"
	stepRunning = "running"
	stepFailed  = "failed"
	stepWarning = "warning" // Happened, but not cleanly; the deploy goes on regardless
	stepWaiting = "waiting" // Hasn't started yet
	stepSkipped = "skipped" // Won't happen

	// stepLogLimit is how much of a build's log a step carries: its end, where failures are.
	stepLogLimit = 256 << 10
	// stepFindings is how many findings the scan step names.
	stepFindings = 8
)

type stepLine struct {
	At    *time.Time `json:"at,omitempty"`
	Level string     `json:"level"` // info, success, warn, error
	Text  string     `json:"text"`
	URL   string     `json:"url,omitempty"`
}

type deployStep struct {
	Key        string     `json:"key"`
	Label      string     `json:"label"`
	State      string     `json:"state"`
	Summary    string     `json:"summary,omitempty"`
	StartedAt  *time.Time `json:"startedAt,omitempty"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
	Lines      []stepLine `json:"lines"`
	// Log is raw output, such as a build's, shown as is.
	Log string `json:"log,omitempty"`
}

func (st *deployStep) line(at *time.Time, level, format string, args ...any) {
	text := format
	if len(args) > 0 {
		text = fmt.Sprintf(format, args...)
	}
	st.Lines = append(st.Lines, stepLine{At: at, Level: level, Text: text})
}

// stepsInput is what one deploy is known by: its run, its deployment, its build. Any may
// be missing: a deploy from before runs has only a deployment, a build waiting for CI has
// only itself.
type stepsInput struct {
	app   store.App
	env   store.Environment
	run   *store.DeployRun
	dep   *store.GetAppDeploymentRow
	build *store.Build
}

type stepsView struct {
	// Status is the run's, or what the deployment or build says without one: building,
	// awaiting_approval, deploying, succeeded, failed, timed_out or superseded.
	Status string       `json:"status"`
	Open   bool         `json:"open"` // Still going: worth asking again soon
	Steps  []deployStep `json:"steps"`
}

func (s *Server) deploySteps(w http.ResponseWriter, r *http.Request) {
	app, err := s.appFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	in := stepsInput{app: app, env: env}
	parse := func(name string) (uuid.UUID, bool, error) {
		raw := r.URL.Query().Get(name)
		if raw == "" {
			return uuid.Nil, false, nil
		}
		id, err := uuid.Parse(raw)
		if err != nil {
			return uuid.Nil, false, badRequest("invalid " + name + " id")
		}
		return id, true, nil
	}
	notFound := func(err error) error {
		if errors.Is(err, pgx.ErrNoRows) {
			return &apiError{http.StatusNotFound, "not_found", "that deploy doesn't exist"}
		}
		return err
	}
	err = func() error {
		if id, ok, err := parse("deployment"); err != nil {
			return err
		} else if ok {
			dep, err := s.q.GetAppDeployment(ctx, store.GetAppDeploymentParams{ID: id, AppID: app.ID})
			if err != nil {
				return notFound(err)
			}
			in.dep = &dep
			run, err := s.q.RunOfDeployment(ctx, store.RunOfDeploymentParams{AppID: app.ID, DeploymentID: &id})
			if err == nil {
				in.run = &run
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		if id, ok, err := parse("run"); err != nil {
			return err
		} else if ok && in.run == nil {
			run, err := s.q.GetAppRun(ctx, store.GetAppRunParams{ID: id, AppID: app.ID})
			if err != nil {
				return notFound(err)
			}
			in.run = &run
			if run.DeploymentID != nil {
				dep, err := s.q.GetAppDeployment(ctx, store.GetAppDeploymentParams{ID: *run.DeploymentID, AppID: app.ID})
				if err == nil {
					in.dep = &dep
				} else if !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
			}
		}
		buildID, ok, err := parse("build")
		if err != nil {
			return err
		}
		if in.run != nil && in.run.BuildID != nil {
			buildID, ok = *in.run.BuildID, true
		}
		if ok {
			b, err := s.q.GetAppBuild(ctx, store.GetAppBuildParams{ID: buildID, AppID: app.ID})
			if err == nil {
				in.build = &b
			} else if in.run == nil && in.dep == nil {
				return notFound(err)
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		if in.run == nil && in.dep == nil && in.build == nil {
			return badRequest("say which deploy: deployment, run or build")
		}
		return nil
	}()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	view, err := s.buildSteps(ctx, s.q, in, time.Now())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// buildSteps lays out a deploy's steps in the order they happen.
func (s *Server) buildSteps(ctx context.Context, q *store.Queries, in stepsInput, now time.Time) (stepsView, error) {
	view := stepsView{Status: deployStatus(in), Steps: []deployStep{}}
	view.Open = view.Status == runBuilding || view.Status == runAwaiting || view.Status == runDeploying
	// ended is set once the deploy stopped short; steps it never reached are skipped.
	ended := view.Status == runFailed || view.Status == runTimedOut || view.Status == runSuperseded
	notReached := func(st deployStep) deployStep {
		if ended {
			st.State, st.Summary = stepSkipped, "Not reached"
		}
		return st
	}
	add := func(st *deployStep) {
		if st != nil {
			if st.Lines == nil {
				st.Lines = []stepLine{}
			}
			view.Steps = append(view.Steps, *st)
		}
	}

	var deliveries []store.RunDeliveriesRow
	if in.run != nil {
		var err error
		if deliveries, err = q.RunDeliveries(ctx, &in.run.ID); err != nil {
			return view, err
		}
	}

	approval, err := s.approvalStep(ctx, q, in, ended)
	if err != nil {
		return view, err
	}
	// An approval asked for before the run started, as an image deploy's is, comes first.
	approvalFirst := approval != nil && (in.run == nil || (approval.StartedAt != nil && approval.StartedAt.Before(in.run.StartedAt)))
	if approvalFirst {
		add(approval)
	}
	add(webhookStep(eventPreDeploy, "Pre-deploy webhooks", deliveries, in.run, view.Open, now))

	if in.build != nil {
		add(ciStep(*in.build))
		b := *in.build
		b.Log = s.maskLog(ctx, b.Log) // Logs stored before a rule existed
		add(buildStep(b, ended))
	}
	scan, err := s.scanStep(ctx, q, in, ended, notReached)
	if err != nil {
		return view, err
	}
	add(scan)
	gate, err := s.gateStep(ctx, q, in, notReached)
	if err != nil {
		return view, err
	}
	add(gate)
	if !approvalFirst {
		add(approval)
	}

	deploy := deployStep{Key: "deploy", Label: deployLabel(in), State: stepWaiting, Summary: "Not started"}
	if in.dep != nil {
		deploy = s.applyStep(ctx, q, in)
	} else {
		deploy = notReached(deploy)
	}
	add(&deploy)

	health, err := s.healthStep(ctx, q, in, notReached)
	if err != nil {
		return view, err
	}
	add(health)
	if in.dep != nil && (in.run == nil || in.run.Kind == kindDeploy || in.run.Kind == kindRollback) {
		net, err := networkStep(ctx, q, in, deploy.State)
		if err != nil {
			return view, err
		}
		add(net)
	}
	add(webhookStep(eventPostDeploy, "Post-deploy webhooks", deliveries, in.run, view.Open, now))
	return view, nil
}

func deployStatus(in stepsInput) string {
	switch {
	case in.run != nil:
		return in.run.Status
	case in.dep != nil:
		switch in.dep.Status {
		case "pending":
			return runDeploying
		case "failed":
			return runFailed
		}
		return runSucceeded
	case in.build != nil:
		switch in.build.Status {
		case "failed", "skipped":
			return runFailed
		}
		return runBuilding
	}
	return ""
}

func deployLabel(in stepsInput) string {
	if in.run != nil {
		switch in.run.Kind {
		case kindRestart:
			return "Restart"
		case kindStop:
			return "Stop"
		case kindStart:
			return "Start"
		case kindRollback:
			return "Roll back"
		}
	}
	return "Deploy"
}

// --- Webhooks ---

// webhookStep is what the project's webhooks were told about one event of the run. They
// never hold a deploy up, so a failed delivery is a warning, not a failed deploy.
func webhookStep(event, label string, all []store.RunDeliveriesRow, run *store.DeployRun, open bool, now time.Time) *deployStep {
	var rows []store.RunDeliveriesRow
	for _, d := range all {
		if d.Event == event {
			rows = append(rows, d)
		}
	}
	st := &deployStep{Key: event, Label: label}
	if len(rows) == 0 {
		// post_deploy goes out once the run settles. Say so when webhooks heard it start.
		if event == eventPostDeploy && open && run != nil && len(all) > 0 {
			st.State, st.Summary = stepWaiting, "Sent once the deploy settles"
			return st
		}
		return nil
	}
	var delivered, failed, pending int
	st.StartedAt = &rows[0].CreatedAt
	for _, d := range rows {
		code := ""
		if d.ResponseCode != nil {
			code = fmt.Sprintf(" · HTTP %d", *d.ResponseCode)
		}
		attempts := fmt.Sprintf("%d %s", d.Attempts, plural(int(d.Attempts), "attempt", "attempts"))
		switch d.Status {
		case "delivered":
			delivered++
			st.line(d.DeliveredAt, "success", "%s: delivered%s · %s", d.WebhookName, code, attempts)
			if st.FinishedAt == nil || (d.DeliveredAt != nil && d.DeliveredAt.After(*st.FinishedAt)) {
				st.FinishedAt = d.DeliveredAt
			}
		case "failed":
			failed++
			st.line(&d.NextAttemptAt, "error", "%s: gave up after %s%s: %s", d.WebhookName, attempts, code, orDefault(d.LastError, "no answer"))
		default:
			pending++
			if d.Attempts == 0 || d.LastError == "" {
				st.line(&d.CreatedAt, "info", "%s: queued", d.WebhookName)
			} else {
				next := "soon"
				if d.NextAttemptAt.After(now) {
					next = "in " + d.NextAttemptAt.Sub(now).Round(time.Second).String()
				}
				st.line(&d.NextAttemptAt, "warn", "%s: attempt %d failed%s: %s. Trying again %s.", d.WebhookName, d.Attempts, code, d.LastError, next)
			}
		}
	}
	n := len(rows)
	switch {
	case pending > 0:
		st.State = stepRunning
		st.Summary = fmt.Sprintf("Sending to %d %s", pending, plural(pending, "webhook", "webhooks"))
		st.FinishedAt = nil
	case failed > 0:
		st.State = stepWarning
		st.Summary = fmt.Sprintf("%d of %d failed", failed, n)
	default:
		st.State = stepDone
		st.Summary = fmt.Sprintf("%d %s notified", delivered, plural(delivered, "webhook", "webhooks"))
	}
	return st
}

// --- CI and build ---

func ciStep(b store.Build) *deployStep {
	var checks []gitprovider.Check
	if len(b.CiChecks) > 0 {
		_ = json.Unmarshal(b.CiChecks, &checks)
	}
	ciSkip := (b.Status == "skipped" && strings.Contains(strings.ToLower(b.Message), "ci")) ||
		(b.Status == "failed" && b.Message == stoppedWaitingForCI)
	if b.Status != "waiting" && len(checks) == 0 && !ciSkip {
		return nil // The app doesn't wait for CI
	}
	st := &deployStep{Key: "ci", Label: "Wait for CI", StartedAt: &b.CreatedAt, FinishedAt: b.CiCheckedAt}
	var failed, pending int
	for _, c := range checks {
		level := map[string]string{"success": "success", "failure": "error"}[c.State]
		if level == "" {
			level = "info"
			pending++
		}
		if c.State == "failure" {
			failed++
		}
		line := stepLine{Level: level, Text: fmt.Sprintf("%s: %s", c.Name, c.State)}
		if strings.HasPrefix(c.URL, "https://") || strings.HasPrefix(c.URL, "http://") {
			line.URL = c.URL
		}
		st.Lines = append(st.Lines, line)
	}
	switch {
	case b.Status == "waiting":
		st.State, st.FinishedAt = stepRunning, nil
		if len(checks) == 0 {
			st.Summary = "Waiting for the commit's checks to report"
		} else {
			st.Summary = fmt.Sprintf("%d of %d checks still running", pending, len(checks))
		}
	case ciSkip:
		st.State, st.Summary = stepFailed, b.Message
	default:
		st.State = stepDone
		st.Summary = fmt.Sprintf("%d %s passed", len(checks), plural(len(checks), "check", "checks"))
		if failed > 0 {
			st.Summary = "Built without waiting for CI"
		}
	}
	return st
}

func buildStep(b store.Build, ended bool) *deployStep {
	sha := b.CommitSha[:min(12, len(b.CommitSha))]
	st := &deployStep{Key: "build", Label: "Build", StartedAt: b.DispatchedAt, FinishedAt: b.FinishedAt, Log: tail(b.Log, stepLogLimit)}
	doing, done, failed := "Building", "Built "+sha, "The build failed"
	if b.Kind == buildKindRebase {
		st.Label = "Update base image"
		doing, done, failed = "Updating", "Updated", "The base image couldn't be updated"
	}
	if b.Kind == buildKindRebuild {
		st.Label, done = "Rebuild", "Rebuilt "+sha
		st.line(&b.CreatedAt, "info", "Building the same commit again to fix vulnerabilities in the app's language runtime")
	}
	if subject := commitSubject(b.CommitMessage); subject != "" {
		st.line(&b.CreatedAt, "info", "Commit %s: %s", sha, subject)
	} else {
		st.line(&b.CreatedAt, "info", "Commit %s", sha)
	}
	switch b.Status {
	case "waiting", "queued":
		st.State, st.Summary = stepWaiting, "Queued"
		if ended {
			st.State, st.Summary = stepSkipped, "Not reached"
		}
	case "dispatched":
		st.State, st.Summary = stepRunning, "Starting on the cluster"
	case "running":
		st.State, st.Summary = stepRunning, doing
	case "succeeded":
		st.State, st.Summary = stepDone, done
		if b.DispatchedAt != nil && b.FinishedAt != nil {
			st.Summary += " in " + b.FinishedAt.Sub(*b.DispatchedAt).Round(time.Second).String()
		}
		if b.ImageDigest != "" {
			st.line(b.FinishedAt, "success", "Image %s", shortDigest(b.ImageDigest))
		}
	case "failed":
		if b.Message == stoppedWaitingForCI {
			st.State, st.Summary = stepSkipped, "Not reached"
			break
		}
		st.State, st.Summary = stepFailed, orDefault(b.Message, failed)
		st.line(b.FinishedAt, "error", "%s", orDefault(b.Message, failed+"."))
	case "skipped":
		st.State, st.Summary = stepSkipped, orDefault(b.Message, "Skipped")
	}
	return st
}

// rebaseID is the ID of a base image update or a rebuild, and nil for any other build.
func rebaseID(b *store.Build) *uuid.UUID {
	if b == nil || !patchesRunning(*b) {
		return nil
	}
	return &b.ID
}

// tail is the end of s, at most n bytes, starting on a whole line.
func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[len(s)-n:]
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	return "… earlier output cut …\n" + s
}

// commitSubject is a commit message's first line.
func commitSubject(message string) string {
	first, _, _ := strings.Cut(message, "\n")
	return strings.TrimSpace(first)
}

// --- Security ---

// deployDigest is the image digest a deploy runs, once it's known.
func (s *Server) deployDigest(ctx context.Context, q *store.Queries, in stepsInput) (string, error) {
	if in.build != nil && in.build.ImageDigest != "" {
		return in.build.ImageDigest, nil
	}
	if in.dep == nil {
		return "", nil
	}
	image := in.dep.ResolvedImage
	if image == "" {
		spec, err := revisionSpec(ctx, q, in.app.ID, in.dep.AppRevision)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return "", err
		}
		image = spec.Image
	}
	if _, digest, ok := pinnedImage(image); ok {
		return digest, nil
	}
	return "", nil
}

func (s *Server) scanStep(ctx context.Context, q *store.Queries, in stepsInput, ended bool, notReached func(deployStep) deployStep) (*deployStep, error) {
	if !s.cfg.Scan.Enabled || (in.run != nil && in.run.Kind != kindDeploy && in.run.Kind != kindRollback) {
		return nil, nil
	}
	st := &deployStep{Key: "scan", Label: "Security scan"}
	digest, err := s.deployDigest(ctx, q, in)
	if err != nil {
		return nil, err
	}
	if digest == "" {
		if in.dep != nil {
			return nil, nil // An image run by tag the agent hasn't pinned: nothing to say
		}
		st.State, st.Summary = stepWaiting, "Scanned once the image is ready"
		r := notReached(*st)
		return &r, nil
	}
	sc, err := q.ImageScanCounts(ctx, digest)
	if errors.Is(err, pgx.ErrNoRows) {
		live := in.run != nil && in.run.FinishedAt == nil || in.dep != nil && in.app.DeployedRevision != nil && *in.app.DeployedRevision == in.dep.AppRevision
		if live && !ended {
			st.State, st.Summary = stepWaiting, "Waiting to be scanned"
		} else {
			st.State, st.Summary = stepSkipped, "This image wasn't scanned"
		}
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	st.StartedAt, st.FinishedAt = &sc.CreatedAt, sc.FinishedAt
	st.line(&sc.CreatedAt, "info", "Image %s", shortDigest(digest))
	switch sc.Status {
	case "queued", "scanning":
		st.State, st.Summary = stepRunning, "Listing the image's packages"
		return st, nil
	case "pending", "matching":
		st.State, st.Summary = stepRunning, "Checking packages against the vulnerability database"
		return st, nil
	case "failed":
		st.State, st.Summary = stepFailed, orDefault(sc.Message, "The scan failed")
		st.line(sc.FinishedAt, "error", "%s", orDefault(sc.Message, "The scan failed."))
		return st, nil
	}
	st.State = stepDone
	var parts []string
	for _, c := range []struct {
		n    int64
		name string
	}{{sc.Critical, "critical"}, {sc.High, "high"}, {sc.Medium, "medium"}, {sc.Low, "low"}} {
		if c.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", c.n, c.name))
		}
	}
	if sc.Secrets > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", sc.Secrets, plural(int(sc.Secrets), "secret", "secrets")))
	}
	if len(parts) == 0 {
		st.Summary = "No vulnerabilities found"
		st.line(sc.FinishedAt, "success", "No open vulnerabilities or secrets.")
	} else {
		st.Summary = strings.Join(parts, " · ")
		if sc.Critical > 0 || sc.Secrets > 0 {
			st.State = stepWarning
		}
		if sc.Fixable > 0 {
			st.line(sc.FinishedAt, "info", "%d %s a fix available.", sc.Fixable, plural(int(sc.Fixable), "vulnerability has", "vulnerabilities have"))
		}
		findings, err := q.SubjectFindings(ctx, store.SubjectFindingsParams{Subject: digest, AppID: in.app.ID})
		if err != nil {
			return nil, err
		}
		for i, f := range findings {
			if i == stepFindings {
				st.line(nil, "info", "%d more on the Vulnerabilities tab.", len(findings)-stepFindings)
				break
			}
			level := "warn"
			if f.Severity == "critical" || f.Kind == "secret" {
				level = "error"
			}
			ignored := ""
			if f.IgnoreExpiresAt != nil {
				level, ignored = "info", fmt.Sprintf(" (ignored until %s)", f.IgnoreExpiresAt.UTC().Format("Jan 2"))
			}
			if f.Kind == "secret" {
				st.line(nil, level, "Secret: %s in %s%s", f.Title, orDefault(f.Location, f.Package), ignored)
				continue
			}
			text := fmt.Sprintf("%s %s in %s %s", strings.ToUpper(f.Severity), f.RuleID, f.Package, f.Installed)
			if f.Fixed != "" {
				text += " (fixed in " + f.Fixed + ")"
			}
			text += ignored
			st.Lines = append(st.Lines, stepLine{Level: level, Text: text, URL: safeURL(f.Url)})
		}
	}
	if secrets, err := q.GetSecretScan(ctx, digest); err == nil && !secrets.Scanned {
		st.line(&secrets.ScannedAt, "warn", "The search for secrets couldn't run: %s", secrets.Message)
	} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	return st, nil
}

func safeURL(u string) string {
	if strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://") {
		return u
	}
	return ""
}

// gateStep says what the environment's security gate did with the deploy: a build's
// deploy is held until its scan is checked; any other deploy is checked as it's asked for.
func (s *Server) gateStep(ctx context.Context, q *store.Queries, in stepsInput, notReached func(deployStep) deployStep) (*deployStep, error) {
	st := &deployStep{Key: "gate", Label: "Security gate"}
	if in.run != nil && in.run.Kind == kindRollback {
		st.State, st.Summary = stepSkipped, "Rollbacks aren't checked"
		return st, nil
	}
	if in.run != nil && in.run.Kind != kindDeploy {
		return nil, nil
	}
	if in.build != nil {
		g, err := q.GetBuildGate(ctx, in.build.ID)
		if err == nil {
			st.StartedAt = &g.UpdatedAt
			switch g.Status {
			case "waiting":
				st.State, st.Summary = stepRunning, "Held until the image's scan is checked"
				st.line(&g.UpdatedAt, "info", "The deploy goes out by itself once the scan passes. It gives up after %s.", gateHoldLimit)
				return st, nil
			case "blocked":
				st.State, st.Summary = stepFailed, "Blocked"
				st.line(&g.UpdatedAt, "error", "%s", g.Message)
				return st, nil
			case "dropped":
				st.State, st.Summary = stepSkipped, orDefault(g.Message, "A newer build replaced it")
				return st, nil
			}
			st.State, st.Summary = stepDone, "Passed"
			if g.Message != "" {
				st.line(&g.UpdatedAt, "warn", "%s", g.Message)
				return st, nil
			}
			st.line(&g.UpdatedAt, "success", "No findings the app's gate blocks.")
			return st, nil
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
	}
	if in.dep != nil {
		switch in.dep.Gate {
		case deployGatePassed:
			st.State, st.Summary = stepDone, "Passed"
			st.line(&in.dep.CreatedAt, "success", "The new image has no findings the app's gate blocks.")
		case deployGateUnchanged:
			st.State, st.Summary = stepDone, "Image unchanged"
			st.line(&in.dep.CreatedAt, "info", "The image was already running, so there was nothing new to check.")
		case deployGateOff:
			if !s.cfg.Scan.Enabled {
				return nil, nil // Scanning is off on the platform: there's no gate to speak of
			}
			st.State, st.Summary = stepSkipped, "Off for this app"
		default:
			return nil, nil // Not recorded: a deploy from before the gate was kept
		}
		return st, nil
	}
	// Not decided yet. Say what's coming when the app has a gate.
	g, err := s.activeGate(ctx, q, in.app.ID)
	if err != nil {
		return nil, err
	}
	if !g.on() {
		return nil, nil
	}
	st.State, st.Summary = stepWaiting, "Checked once the image is scanned"
	r := notReached(*st)
	return &r, nil
}

// --- Approval ---

func (s *Server) approvalStep(ctx context.Context, q *store.Queries, in stepsInput, ended bool) (*deployStep, error) {
	st := &deployStep{Key: "approval", Label: "Approval"}
	var req *store.RunApprovalRow
	if in.dep != nil {
		row, err := q.DeploymentApproval(ctx, store.DeploymentApprovalParams{EnvironmentID: in.env.ID, AppID: &in.app.ID, DeployedAt: &in.dep.CreatedAt})
		if err == nil {
			r := store.RunApprovalRow(row)
			req = &r
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
	} else if in.run != nil {
		row, err := q.RunApproval(ctx, store.RunApprovalParams{EnvironmentID: in.env.ID, AppID: &in.app.ID, Since: in.run.StartedAt, RebaseID: rebaseID(in.build)})
		if err == nil {
			req = &row
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
	}
	if req == nil {
		// A build's deploy in an environment that needs approval will ask for it.
		if in.dep == nil && in.build != nil && in.env.RequireApproval && in.app.DeployedRevision != nil && (!patchesRunning(*in.build) || needsUpdateApproval(in.env, in.build.Kind)) {
			st.State, st.Summary = stepWaiting, "Asked for once the build is ready"
			if ended {
				st.State, st.Summary = stepSkipped, "Not reached"
			}
			return st, nil
		}
		return nil, nil
	}
	st.StartedAt, st.FinishedAt = &req.CreatedAt, req.DecidedAt
	st.line(&req.CreatedAt, "info", "%s, requested by %s", req.Summary, orDefault(req.RequestedByEmail, "the platform"))
	by := orDefault(req.DecidedByEmail, "someone")
	switch req.Status {
	case "pending":
		st.State, st.Summary = stepRunning, "Waiting for approval"
		if in.run == nil || in.run.Status != runAwaiting {
			st.State = stepWaiting
		}
	case "approved":
		st.State, st.Summary = stepDone, "Approved by "+by
		st.line(req.DecidedAt, "success", "Approved by %s", by)
	case "rejected":
		st.State, st.Summary = stepFailed, "Rejected by "+by
		st.line(req.DecidedAt, "error", "Rejected by %s", by)
	case "stale":
		st.State, st.Summary = stepFailed, "The request went stale"
		st.line(req.DecidedAt, "error", "The app changed after it was asked for, so %s couldn't approve it.", by)
	}
	return st, nil
}

// --- Deploy, health and network ---

func (s *Server) applyStep(ctx context.Context, q *store.Queries, in stepsInput) deployStep {
	d := in.dep
	st := deployStep{Key: "deploy", Label: deployLabel(in), StartedAt: &d.CreatedAt, FinishedAt: d.FinishedAt}
	where := "the cluster"
	if c, err := q.GetCluster(ctx, in.env.ClusterID); err == nil {
		where = c.Name
	}
	st.line(&d.CreatedAt, "info", "Revision %d sent to %s", d.AppRevision, where)
	switch d.Status {
	case "pending":
		st.State, st.Summary = stepRunning, "Waiting for the cluster to apply it"
	case "failed":
		st.State, st.Summary = stepFailed, "The cluster couldn't apply it"
		for _, l := range strings.Split(orDefault(d.Error, "The cluster couldn't apply the deploy."), "\n") {
			if l = strings.TrimSpace(l); l != "" {
				st.line(d.FinishedAt, "error", "%s", l)
			}
		}
	default:
		st.State, st.Summary = stepDone, fmt.Sprintf("Revision %d applied", d.AppRevision)
		if d.FinishedAt != nil {
			st.Summary += " in " + d.FinishedAt.Sub(d.CreatedAt).Round(time.Second).String()
		}
		st.line(d.FinishedAt, "success", "Applied by %s", where)
	}
	return st
}

// liveStatus is the status of the workload running a revision, when it's the one the
// cluster last reported.
func liveStatus(ctx context.Context, q *store.Queries, app store.App, revision int32) (*slotStatus, error) {
	r, exists, err := getRollout(ctx, q, app.ID, false)
	if err != nil {
		return nil, err
	}
	if exists && r.OtherRevision != nil && *r.OtherRevision == revision {
		return otherStatus(r), nil
	}
	row, err := q.GetWorkloadStatus(ctx, app.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	st := statusFromRow(row)
	deployed := app.DeployedRevision != nil && *app.DeployedRevision == revision
	if st.Revision == revision || (st.Revision == 0 && deployed) {
		return &st, nil
	}
	return nil, nil
}

func (s *Server) healthStep(ctx context.Context, q *store.Queries, in stepsInput, notReached func(deployStep) deployStep) (*deployStep, error) {
	label := "Instances healthy"
	if in.run != nil && in.run.Kind == kindStop {
		label = "Instances stopped"
	}
	st := &deployStep{Key: "health", Label: label, State: stepWaiting, Summary: "Not started"}
	if in.dep == nil || in.dep.Status != "applied" {
		if in.dep != nil && in.dep.Status == "failed" {
			st.State, st.Summary = stepSkipped, "Not reached"
			return st, nil
		}
		r := notReached(*st)
		return &r, nil
	}
	st.StartedAt = in.dep.FinishedAt
	open := in.run != nil && in.run.FinishedAt == nil
	current := in.app.DeployedRevision != nil && *in.app.DeployedRevision == in.dep.AppRevision
	// The live instances belong to this deploy while it rolls out, or while it's what runs.
	if open || (current && in.run != nil && in.run.Status == runSucceeded) || (current && in.run == nil) {
		live, err := liveStatus(ctx, q, in.app, in.dep.AppRevision)
		if err != nil {
			return nil, err
		}
		if live != nil {
			st.Summary = fmt.Sprintf("%d/%d ready", live.Ready, live.Desired)
			if msg := plainStatus(live.Reason, live.Message); msg != "" {
				st.line(&live.ObservedAt, "error", "%s", msg)
			}
			names := make([]instanceRecord, len(live.Instances))
			copy(names, live.Instances)
			sort.Slice(names, func(i, j int) bool { return names[i].Name < names[j].Name })
			for _, i := range names {
				level := map[string]string{"ready": "success", "failed": "error"}[i.State]
				if level == "" {
					level = "info"
				}
				text := i.Name + ": " + i.State
				if i.Outdated {
					text += " (previous revision)"
				}
				if i.Restarts > 0 {
					text += fmt.Sprintf(" · %d %s", i.Restarts, plural(int(i.Restarts), "restart", "restarts"))
				}
				if msg := orDefault(plainStatus(i.Reason, i.Message), i.Message); msg != "" {
					text += " · " + msg
				}
				st.Lines = append(st.Lines, stepLine{Level: level, Text: text})
			}
			if open {
				st.State = stepRunning
				if live.Phase == "degraded" {
					st.State = stepFailed
					st.Summary += " · not healthy yet"
				}
			}
		} else if open {
			st.State, st.Summary = stepRunning, "Waiting for the cluster to report"
		}
	}
	switch {
	case in.run == nil:
		// A deploy from before runs, or a default egress update: only what runs now is known.
		if st.Summary == "Not started" {
			st.State, st.Summary = stepSkipped, "Not tracked for this deploy"
		} else {
			st.State = stepDone
		}
	case in.run.Status == runSucceeded:
		st.State, st.FinishedAt = stepDone, in.run.FinishedAt
		if !current || st.Summary == "Not started" {
			st.Summary = "Healthy"
			if in.run.Kind == kindStop {
				st.Summary = "Stopped"
			}
		}
		if in.run.FinishedAt != nil && in.dep.FinishedAt != nil {
			st.line(in.run.FinishedAt, "success", "Settled %s after it was applied", in.run.FinishedAt.Sub(*in.dep.FinishedAt).Round(time.Second))
		}
	case in.run.Status == runFailed || in.run.Status == runTimedOut:
		st.State, st.FinishedAt = stepFailed, in.run.FinishedAt
		st.Summary = orDefault(in.run.Error, "Didn't become healthy")
		st.line(in.run.FinishedAt, "error", "%s", st.Summary)
	case in.run.Status == runSuperseded:
		st.State, st.FinishedAt = stepSkipped, in.run.FinishedAt
		st.Summary = "Replaced before it settled"
		st.line(in.run.FinishedAt, "info", "%s", orDefault(in.run.Error, "A newer deploy replaced it."))
	}
	return st, nil
}

func networkStep(ctx context.Context, q *store.Queries, in stepsInput, deployState string) (*deployStep, error) {
	spec, err := revisionSpec(ctx, q, in.app.ID, in.dep.AppRevision)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	st := &deployStep{Key: "network", Label: "Network"}
	switch {
	case spec.Port == 0:
		st.State, st.Summary = stepSkipped, "Networking off"
		return st, nil
	case len(spec.Routes) == 0:
		st.State, st.Summary = stepSkipped, "No external endpoints"
		st.line(nil, "info", "Reachable only from apps in this environment, on port %d.", spec.Port)
		return st, nil
	}
	st.Summary = fmt.Sprintf("%d %s", len(spec.Routes), plural(len(spec.Routes), "route", "routes"))
	for _, r := range spec.Routes {
		st.Lines = append(st.Lines, stepLine{Level: "info", Text: routeText(r), URL: "https://" + routeText(r)})
	}
	switch deployState {
	case stepDone:
		st.State = stepDone
	case stepFailed, stepSkipped:
		st.State, st.Summary = stepSkipped, "Not reached"
	default:
		st.State = stepWaiting
	}
	return st, nil
}

func routeText(r render.Route) string {
	if r.Path == "" || r.Path == "/" {
		return r.Host
	}
	return r.Host + r.Path
}
