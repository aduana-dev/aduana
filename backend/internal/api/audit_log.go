package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/store"
)

type auditRow struct {
	ID         uuid.UUID       `json:"id"`
	Seq        int64           `json:"seq"`
	OccurredAt time.Time       `json:"occurredAt"`
	ActorType  string          `json:"actorType"`
	ActorID    *uuid.UUID      `json:"actorId"`
	ActorLabel string          `json:"actorLabel"`
	Action     string          `json:"action"`
	TargetType string          `json:"targetType"`
	TargetID   string          `json:"targetId"`
	ProjectID  *uuid.UUID      `json:"projectId"`
	Outcome    string          `json:"outcome"`
	Changes    json.RawMessage `json:"changes"`
	RequestID  string          `json:"requestId"`
	IP         string          `json:"ip"`
	UserAgent  string          `json:"userAgent"`
}

// auditLimit is the most values one filter takes, so a request can't grow without bound.
const auditLimit = 100

// auditFilter reads a filter given as repeated parameters, as comma-separated values, or both.
func auditFilter(query url.Values, names ...string) ([]string, error) {
	out := []string{}
	for _, name := range names {
		for _, v := range query[name] {
			for part := range strings.SplitSeq(v, ",") {
				if part = strings.TrimSpace(part); part != "" {
					out = append(out, part)
				}
			}
		}
	}
	if len(out) > auditLimit {
		return nil, badRequest("too many values in one filter")
	}
	return out, nil
}

func auditUUIDs(values []string) ([]uuid.UUID, error) {
	out := make([]uuid.UUID, 0, len(values))
	for _, v := range values {
		id, err := uuid.Parse(v)
		if err != nil {
			return nil, badRequest("that filter is not a valid ID")
		}
		out = append(out, id)
	}
	return out, nil
}

// auditTime reads a date range bound: a full timestamp, or a day, which means its start in UTC.
func auditTime(v string) (*time.Time, error) {
	if v == "" {
		return nil, nil
	}
	for _, layout := range []string{time.RFC3339Nano, time.DateOnly} {
		if t, err := time.Parse(layout, v); err == nil {
			return &t, nil
		}
	}
	return nil, badRequest("that date is not valid")
}

// likeEscaper keeps an action prefix's own characters from acting as LIKE wildcards.
var likeEscaper = strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`)

// auditParams reads the list filters. An action matches itself and every action under
// it, so "app" and "app." both match "app.create" but not "apps.create". Who takes actor
// IDs, and "system" or "anonymous" for actors without one.
func auditParams(query url.Values) (store.ListAuditEventsParams, error) {
	var p store.ListAuditEventsParams
	actions, err := auditFilter(query, "action")
	if err != nil {
		return p, err
	}
	p.Actions, p.ActionPrefixes = []string{}, []string{}
	for _, a := range actions {
		if a = strings.TrimSuffix(a, "."); a != "" {
			p.Actions = append(p.Actions, a)
			p.ActionPrefixes = append(p.ActionPrefixes, likeEscaper.Replace(a)+".%")
		}
	}
	actors, err := auditFilter(query, "actor", "actorId")
	if err != nil {
		return p, err
	}
	var ids []string
	p.ActorTypes = []string{}
	for _, a := range actors {
		if a == "system" || a == "anonymous" {
			p.ActorTypes = append(p.ActorTypes, a)
		} else {
			ids = append(ids, a)
		}
	}
	projects, err1 := auditFilter(query, "project", "projectId")
	apps, err2 := auditFilter(query, "app")
	outcomes, err3 := auditFilter(query, "outcome")
	if err := errors.Join(err1, err2, err3); err != nil {
		return p, err
	}
	for _, o := range outcomes {
		if o != "success" && o != "denied" && o != "failed" {
			return p, badRequest("that outcome is not one of success, denied or failed")
		}
	}
	p.Outcomes = outcomes
	var err4, err5, err6, err7, err8 error
	p.ActorIds, err4 = auditUUIDs(ids)
	p.ProjectIds, err5 = auditUUIDs(projects)
	p.AppIds, err6 = auditUUIDs(apps)
	p.Since, err7 = auditTime(query.Get("from"))
	p.Until, err8 = auditTime(query.Get("to"))
	if err := errors.Join(err4, err5, err6, err7, err8); err != nil {
		return p, err
	}
	if p.Since != nil && p.Until != nil && !p.Until.After(*p.Since) {
		return p, badRequest("the end of the date range must come after its start")
	}
	return p, nil
}

func (s *Server) listAudit(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	params, err := auditParams(query)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	limit, err := strconv.Atoi(query.Get("limit"))
	if err != nil || limit < 1 || limit > 200 {
		limit = 50
	}
	params.PageSize = int32(limit)
	if v, err := strconv.ParseInt(query.Get("before"), 10, 64); err == nil {
		params.BeforeSeq = &v
	}
	rows, err := s.q.ListAuditEvents(r.Context(), params)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		s.internal(w, r, err)
		return
	}
	out := make([]auditRow, len(rows))
	for i, e := range rows {
		out[i] = auditRow{e.ID, e.Seq, e.OccurredAt, e.ActorType, e.ActorID, e.ActorLabel, e.Action, e.TargetType, e.TargetID,
			e.ProjectID, e.Outcome, e.Changes, e.RequestID, e.Ip, e.UserAgent}
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": out})
}

type auditActorOption struct {
	// ID is what the actor filter takes: an actor's ID, or "system" or "anonymous".
	ID    string `json:"id"`
	Type  string `json:"type"`
	Label string `json:"label"`
}

// auditFilters lists what the audit log can be filtered by: everyone and every action it
// holds, and the projects and apps that exist now.
func (s *Server) auditFilters(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	actors, err1 := s.q.AuditActors(ctx)
	actions, err2 := s.q.AuditActions(ctx)
	projects, err3 := s.q.AuditProjects(ctx)
	apps, err4 := s.q.AuditApps(ctx)
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		s.internal(w, r, err)
		return
	}
	who := make([]auditActorOption, 0, len(actors)+2)
	for _, a := range actors {
		who = append(who, auditActorOption{a.ActorID.String(), a.ActorType, a.ActorLabel})
	}
	slices.SortFunc(who, func(a, b auditActorOption) int {
		return strings.Compare(strings.ToLower(a.Label), strings.ToLower(b.Label))
	})
	who = append(who, auditActorOption{"system", "system", "aduana"}, auditActorOption{"anonymous", "anonymous", "Not signed in"})
	writeJSON(w, http.StatusOK, map[string]any{"actors": who, "actions": actions, "projects": projects, "apps": apps})
}

func (s *Server) auditIntegrity(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"integrity": s.jobs.Last()})
}
