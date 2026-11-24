package api

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"time"

	"github.com/google/uuid"

	"aduana/backend/internal/store"
	agentv1 "aduana/proto/agent/v1"
)

// recordVolumeUsage keeps the history behind a volume's usage chart. Only changes are
// written; the chart holds each value until the next.
func (s *Server) recordVolumeUsage(ctx context.Context, clusterID, appID uuid.UUID, in []*agentv1.VolumeUsage) error {
	type sample struct {
		Instance      string `json:"instance"`
		UsedBytes     int64  `json:"used_bytes"`
		CapacityBytes int64  `json:"capacity_bytes"`
	}
	samples := make([]sample, 0, len(in))
	for _, v := range volumesFrom(in) {
		samples = append(samples, sample{v.Instance, v.UsedBytes, v.CapacityBytes})
	}
	raw, err := json.Marshal(samples)
	if err != nil {
		return err
	}
	return s.q.RecordVolumeUsage(ctx, store.RecordVolumeUsageParams{Volumes: raw, AppID: appID, ClusterID: clusterID})
}

// usageRanges are the windows the chart offers.
var usageRanges = map[string]time.Duration{"1h": time.Hour, "3h": 3 * time.Hour, "24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour}

type usagePoint struct {
	At        time.Time `json:"at"`
	UsedBytes int64     `json:"usedBytes"`
}

type usageSeries struct {
	Instance      string       `json:"instance"`
	CapacityBytes int64        `json:"capacityBytes"`
	Points        []usagePoint `json:"points"`
}

// maxPoints caps each series, so a week of samples stays light to draw.
const maxPoints = 240

// volumeUsage is how full each instance's volume was over a window. Each series starts
// with the value in force when the window opened, so a disk that never changed still has
// a line.
func (s *Server) volumeUsage(w http.ResponseWriter, r *http.Request) {
	app, err := s.appFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	window, ok := usageRanges[r.URL.Query().Get("range")]
	if !ok {
		window = usageRanges["3h"]
	}
	now := time.Now()
	since := now.Add(-window)
	rows, err := s.q.VolumeUsageSince(r.Context(), store.VolumeUsageSinceParams{AppID: app.ID, Since: since})
	if err != nil {
		s.internal(w, r, err)
		return
	}
	bucket := window / maxPoints
	byInstance := map[string]*usageSeries{}
	for _, row := range rows {
		sr := byInstance[row.Instance]
		if sr == nil {
			sr = &usageSeries{Instance: row.Instance, Points: []usagePoint{}}
			byInstance[row.Instance] = sr
		}
		at := row.At
		if at.Before(since) {
			at = since
		}
		at = at.Truncate(bucket)
		sr.CapacityBytes = row.CapacityBytes
		// One point per bucket: the fullest, so a spike isn't hidden.
		if n := len(sr.Points); n > 0 && sr.Points[n-1].At.Equal(at) {
			sr.Points[n-1].UsedBytes = max(sr.Points[n-1].UsedBytes, row.UsedBytes)
			continue
		}
		sr.Points = append(sr.Points, usagePoint{At: at, UsedBytes: row.UsedBytes})
	}
	out := make([]usageSeries, 0, len(byInstance))
	for _, sr := range byInstance {
		out = append(out, *sr)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Instance < out[j].Instance })
	writeJSON(w, http.StatusOK, map[string]any{"since": since, "until": now, "series": out})
}
