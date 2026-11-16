package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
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

func optional(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

func optionalUUID(v string) (*uuid.UUID, error) {
	if v == "" {
		return nil, nil
	}
	id, err := uuid.Parse(v)
	if err != nil {
		return nil, badRequest("that filter is not a valid ID")
	}
	return &id, nil
}

func (s *Server) listAudit(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	actor, err1 := optionalUUID(query.Get("actorId"))
	project, err2 := optionalUUID(query.Get("projectId"))
	if err := errors.Join(err1, err2); err != nil {
		s.fail(w, r, badRequest("that filter is not a valid ID"))
		return
	}
	limit, err := strconv.Atoi(query.Get("limit"))
	if err != nil || limit < 1 || limit > 200 {
		limit = 50
	}
	var before *int64
	if v, err := strconv.ParseInt(query.Get("before"), 10, 64); err == nil {
		before = &v
	}
	rows, err := s.q.ListAuditEvents(r.Context(), store.ListAuditEventsParams{
		BeforeSeq: before, Action: optional(query.Get("action")), ActorID: actor, ProjectID: project,
		Outcome: optional(query.Get("outcome")), PageSize: int32(limit),
	})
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

func (s *Server) auditIntegrity(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"integrity": s.jobs.Last()})
}
