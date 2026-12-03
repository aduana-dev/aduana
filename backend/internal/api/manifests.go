package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	agentv1 "aduana/proto/agent/v1"
)

type manifestsView struct {
	// Revision and DeployedAt describe the deploy the objects come from; both are empty
	// when the app was never deployed.
	Revision   *int32           `json:"revision"`
	DeployedAt *time.Time       `json:"deployedAt"`
	Objects    []map[string]any `json:"objects"`
}

// appManifests returns the Kubernetes objects aduana sent the cluster for an app in its
// latest deploy. Secrets appear as references to sealed values, never their values.
func (s *Server) appManifests(w http.ResponseWriter, r *http.Request) {
	app, err := s.appFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := manifestsView{Objects: []map[string]any{}}
	row, err := s.q.LatestAppBundle(r.Context(), app.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSON(w, http.StatusOK, out)
		return
	}
	if err != nil {
		s.internal(w, r, err)
		return
	}
	var payload agentv1.BundlePayload
	if err := proto.Unmarshal(row.Payload, &payload); err != nil {
		s.internal(w, r, err)
		return
	}
	out.Revision, out.DeployedAt = &row.AppRevision, &row.CreatedAt
	for _, raw := range payload.Manifests {
		var o struct {
			Metadata struct {
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
		}
		if json.Unmarshal(raw, &o) != nil || o.Metadata.Labels["aduana.io/app"] != app.Name {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			s.internal(w, r, err)
			return
		}
		out.Objects = append(out.Objects, obj)
	}
	writeJSON(w, http.StatusOK, out)
}
