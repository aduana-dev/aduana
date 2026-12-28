package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/authz"
	"aduana/backend/internal/store"
)

// activityItem is one change in a project, as its Activity panel shows it. It is drawn
// from the audit log but leaves out what only auditors may see, such as addresses and
// full change payloads, which can hold variable values.
type activityItem struct {
	ID              uuid.UUID      `json:"id"`
	Seq             int64          `json:"seq"`
	OccurredAt      time.Time      `json:"occurredAt"`
	Actor           string         `json:"actor"`
	ActorType       string         `json:"actorType"`
	Action          string         `json:"action"`
	TargetType      string         `json:"targetType"`
	TargetID        string         `json:"targetId"`
	TargetName      string         `json:"targetName"`
	EnvironmentID   *uuid.UUID     `json:"environmentId"`
	EnvironmentName string         `json:"environmentName"`
	Failed          bool           `json:"failed"`
	Details         map[string]any `json:"details"`
	// Via names the MCP client, such as Claude Code, the person acted through; empty for
	// the web app.
	Via string `json:"via,omitempty"`
}

// activityDetails are the change fields safe to show anyone who can read the project.
var activityDetails = []string{"apps", "app", "name", "toRevision", "host", "summary", "commit", "secret", "revision", "abortedRevision", "stopped", "step", "pullRequest", "kind", "to", "outcome"}

// activityRow is an audit event as the activity queries select it.
type activityRow struct {
	ID         uuid.UUID
	Seq        int64
	OccurredAt time.Time
	ActorType  string
	ActorLabel string
	Action     string
	TargetType string
	TargetID   string
	Outcome    string
	Changes    []byte
	UserAgent  string
}

// mcpClientOf reads the client from a record made through an MCP connection, whose user
// agent dispatch sets to "mcp/<client> grant=<id> …".
func mcpClientOf(userAgent string) string {
	rest, ok := strings.CutPrefix(userAgent, "mcp/")
	if !ok {
		return ""
	}
	client, _, _ := strings.Cut(rest, " grant=")
	return client
}

// activityName is what an activity target is called now, keyed by its ID.
type activityName struct {
	ID              string
	Name            string
	EnvironmentName string
	EnvironmentID   uuid.UUID
}

// newActivityItem turns an audit event into an activity item, naming its target from
// names, or from the event itself when the target is gone.
func newActivityItem(e activityRow, names map[string]activityName) activityItem {
	item := activityItem{
		ID: e.ID, Seq: e.Seq, OccurredAt: e.OccurredAt, Actor: e.ActorLabel, ActorType: e.ActorType,
		Action: e.Action, TargetType: e.TargetType, TargetID: e.TargetID, Failed: e.Outcome == "failed",
		Details: map[string]any{}, Via: mcpClientOf(e.UserAgent),
	}
	var changes map[string]any
	_ = json.Unmarshal(e.Changes, &changes)
	for _, k := range activityDetails {
		if v, ok := changes[k]; ok && v != nil {
			item.Details[k] = v
		}
	}
	if n, ok := names[e.TargetID]; ok {
		item.TargetName = n.Name
		envID := n.EnvironmentID
		item.EnvironmentID, item.EnvironmentName = &envID, n.EnvironmentName
	} else if name, ok := changes["app"].(string); ok {
		item.TargetName = name // Deleted since
	} else if name, ok := changes["name"].(string); ok {
		item.TargetName = name
	} else if _, err := uuid.Parse(e.TargetID); err != nil {
		item.TargetName = e.TargetID // Some actions name their target rather than give its ID
	}
	return item
}

func (s *Server) listActivity(w http.ResponseWriter, r *http.Request) {
	projectID, err := projectIDFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	limit, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || limit < 1 || limit > 100 {
		limit = 50
	}
	var before *int64
	if v, err := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64); err == nil {
		before = &v
	}
	rows, err := s.q.ListProjectActivity(ctx, store.ListProjectActivityParams{ProjectID: &projectID, BeforeSeq: before, PageSize: int32(limit)})
	if err != nil {
		s.internal(w, r, err)
		return
	}
	names, err := s.q.ProjectActivityNames(ctx, projectID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	byID := make(map[string]activityName, len(names))
	for _, n := range names {
		byID[n.ID] = activityName(n)
	}

	out := make([]activityItem, 0, len(rows))
	for _, e := range rows {
		out = append(out, newActivityItem(activityRow(e), byID))
	}
	var next *int64
	if len(rows) == limit {
		next = &rows[len(rows)-1].Seq
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": out, "next": next})
}

// activityApp is what one app changed in an activity event.
type activityApp struct {
	AppID string       `json:"appId"`
	Name  string       `json:"name"`
	New   bool         `json:"new"` // Its first revision, so everything is new
	Items []changeItem `json:"items"`
}

// revisionOf is the app revision an event made, or 0 when it made none.
func revisionOf(action string, changes map[string]any) int32 {
	if action == "app.create" {
		return 1
	}
	for _, k := range []string{"revision", "newRevision"} {
		if v, ok := changes[k].(float64); ok {
			return int32(v)
		}
	}
	return 0
}

// revisionDiff is what an app changed going from one revision to another. Revision 0 is
// the empty app before its first revision.
func revisionDiff(r *http.Request, q *store.Queries, appID uuid.UUID, from, to int32) ([]changeItem, error) {
	ctx := r.Context()
	before := revisionState{secrets: map[string]revisionSecret{}}
	if from > 0 {
		var err error
		if before, err = loadRevision(ctx, q, appID, from); err != nil {
			return nil, err
		}
	}
	after, err := loadRevision(ctx, q, appID, to)
	if err != nil {
		return nil, err
	}
	return diffRevisions(before, after), nil
}

// eventEnvironment finds the environment an activity event's change detail belongs to, so
// the caller can check the viewer may read that environment. gated is false for events
// whose target is neither an app nor an environment: their detail isn't environment-scoped.
// A target that names an app or environment the project no longer holds yields errNotFound,
// so an unresolvable target fails closed rather than skipping the check.
func (s *Server) eventEnvironment(ctx context.Context, projectID uuid.UUID, targetType, targetID string) (string, bool, error) {
	if targetType != "app" && targetType != "environment" {
		return "", false, nil
	}
	id, err := uuid.Parse(targetID)
	if err != nil {
		return "", false, nil // A named target, not an ID: nothing environment-scoped to gate.
	}
	name, err := s.q.ActivityEventEnvironment(ctx, store.ActivityEventEnvironmentParams{ProjectID: projectID, TargetID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", true, errNotFound
	}
	if err != nil {
		return "", true, err
	}
	return name, true, nil
}

// activityChanges shows what an activity event changed: an app's settings and variables
// between the revisions it made, or each app a deploy shipped. since, when set, is the
// oldest of a run of edits shown as one row, so the whole run is compared at once.
func (s *Server) activityChanges(w http.ResponseWriter, r *http.Request) {
	projectID, err := projectIDFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	load := func(raw string) (store.GetProjectActivityEventRow, map[string]any, error) {
		id, err := uuid.Parse(raw)
		if err != nil {
			return store.GetProjectActivityEventRow{}, nil, errNotFound
		}
		e, err := s.q.GetProjectActivityEvent(ctx, store.GetProjectActivityEventParams{ID: id, ProjectID: &projectID})
		if errors.Is(err, pgx.ErrNoRows) {
			return e, nil, errNotFound
		}
		var changes map[string]any
		_ = json.Unmarshal(e.Changes, &changes)
		return e, changes, err
	}
	ev, changes, err := load(r.PathValue("eventID"))
	if err != nil {
		s.fail(w, r, err)
		return
	}

	// The change detail is environment-scoped, but this route has no environment in its
	// path, so the guard only confirmed AppRead somewhere in the project. Re-check it for
	// the environment the event belongs to, so someone limited to one environment can't
	// read another's app settings and variable values.
	if env, gated, err := s.eventEnvironment(ctx, projectID, ev.TargetType, ev.TargetID); err != nil {
		s.fail(w, r, err)
		return
	} else if gated {
		eff, err := s.effective(r)
		if err != nil {
			s.internal(w, r, err)
			return
		}
		if !eff.CanIn(authz.AppRead, projectID, env) {
			s.fail(w, r, errNotFound)
			return
		}
	}

	apps := []activityApp{}
	if to := revisionOf(ev.Action, changes); to > 0 && ev.TargetType == "app" {
		appID, err := uuid.Parse(ev.TargetID)
		if err != nil {
			s.fail(w, r, errNotFound)
			return
		}
		from := to - 1
		if raw := r.URL.Query().Get("since"); raw != "" {
			first, firstChanges, err := load(raw)
			if err != nil {
				s.fail(w, r, err)
				return
			}
			if first.TargetID != ev.TargetID || first.Seq > ev.Seq {
				s.fail(w, r, badRequest("those activities aren't a run of changes to one app"))
				return
			}
			if rev := revisionOf(first.Action, firstChanges); rev > 0 && rev <= to {
				from = rev - 1
			}
		}
		items, err := revisionDiff(r, s.q, appID, from, to)
		if errors.Is(err, pgx.ErrNoRows) {
			items = nil // The app was deleted since, and its revisions with it
		} else if err != nil {
			s.internal(w, r, err)
			return
		}
		if items != nil {
			name, _ := changes["name"].(string)
			if names, err := s.q.ProjectActivityNames(ctx, projectID); err == nil {
				for _, n := range names {
					if n.ID == ev.TargetID {
						name = n.Name
					}
				}
			}
			apps = append(apps, activityApp{AppID: appID.String(), Name: name, New: from == 0, Items: items})
		}
	} else if bundle, ok := changes["bundleRevision"].(float64); ok && ev.TargetType == "environment" {
		envID, err := uuid.Parse(ev.TargetID)
		if err != nil {
			s.fail(w, r, errNotFound)
			return
		}
		shipped, err := s.q.DeploymentsForBundle(ctx, store.DeploymentsForBundleParams{EnvironmentID: envID, Revision: int64(bundle)})
		if err != nil {
			s.internal(w, r, err)
			return
		}
		for _, d := range shipped {
			items, err := revisionDiff(r, s.q, d.AppID, d.PreviousRevision, d.AppRevision)
			if err != nil {
				s.internal(w, r, err)
				return
			}
			apps = append(apps, activityApp{AppID: d.AppID.String(), Name: d.Name, New: d.PreviousRevision == 0, Items: items})
		}
	}
	// Settings an app revision recorded are in its diff already.
	var skip []string
	if len(apps) > 0 {
		skip = []string{"settings", "apps", "app", "name", "revision", "newRevision", "deleted"}
	}
	resp := map[string]any{"apps": apps, "fields": activityFields(changes, skip...)}
	if ev.Outcome == "failed" {
		if msg, ok := changes["error"].(string); ok {
			resp["error"] = msg
		}
	}
	writeJSON(w, http.StatusOK, resp)
}
