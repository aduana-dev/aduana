package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"aduana/backend/internal/audit"
)

const (
	tailMaxLines = 500
	tailWait     = 3 * time.Second        // The longest a tail waits for lines
	tailQuiet    = 700 * time.Millisecond // Once lines flow, this long without one ends the tail
)

// appLogsTail reads an app's latest log lines from its cluster and returns them, instead of
// streaming like appLogs. The agent starts every stream with the recent lines of each
// instance, so a short read is enough. MCP tools use it; it needs app:observability.
func (s *Server) appLogsTail(w http.ResponseWriter, r *http.Request) {
	app, err := s.appFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	limit := 100
	if v := r.URL.Query().Get("lines"); v != "" {
		if limit, err = strconv.Atoi(v); err != nil || limit < 1 {
			s.fail(w, r, badRequest("lines must be a number from 1 to 500"))
			return
		}
	}
	limit = min(limit, tailMaxLines)
	ctx := r.Context()
	env, err := s.q.GetEnvironmentByID(ctx, app.EnvironmentID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	// Viewing logs is audited as in the app panel, but once an hour per person and app: a
	// client following a problem reads them often.
	key := "app.logs_view/" + sessionFrom(ctx).UserID.String() + "/" + app.ID.String()
	hour := time.Now().Truncate(time.Hour)
	s.tel.mu.Lock()
	seen := s.tel.reads[key].Equal(hour)
	s.tel.reads[key] = hour
	s.tel.mu.Unlock()
	if !seen {
		if err := s.audit.Record(ctx, audit.Event{Action: "app.logs_view", TargetType: "app", TargetID: app.ID.String(), ProjectID: &env.ProjectID}); err != nil {
			s.tel.mu.Lock()
			delete(s.tel.reads, key)
			s.tel.mu.Unlock()
			s.internal(w, r, err)
			return
		}
	}
	read, cancel := context.WithTimeout(ctx, tailWait)
	defer cancel()
	stream, err := s.watchLogs(read, env.ClusterID, app.ID)
	if errors.Is(err, errUnreachable) {
		writeError(w, http.StatusServiceUnavailable, "unreachable", errUnreachable.Error())
		return
	}
	if err != nil {
		s.internal(w, r, err)
		return
	}
	lines := []logLine{}
	quiet := time.NewTimer(tailWait)
	defer quiet.Stop()
collect:
	for {
		select {
		case <-read.Done():
			break collect
		case <-quiet.C:
			break collect
		case l, ok := <-stream:
			if !ok {
				break collect
			}
			lines = append(lines, l)
			quiet.Reset(tailQuiet)
		}
	}
	// The newest lines matter most: keep the end.
	if len(lines) > limit {
		lines = lines[len(lines)-limit:]
	}
	writeJSON(w, http.StatusOK, map[string]any{"lines": lines})
}
