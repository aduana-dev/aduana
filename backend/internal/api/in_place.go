package api

import (
	"context"
	"encoding/json"
	"errors"
	"maps"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	"aduana/backend/internal/store"
	agentv1 "aduana/proto/agent/v1"
)

// previousPayload is the bundle an Environment had before this deploy, or nil.
func previousPayload(ctx context.Context, q *store.Queries, env store.Environment) ([]byte, error) {
	raw, err := q.LatestBundlePayload(ctx, store.LatestBundlePayloadParams{ClusterID: env.ClusterID, Scope: env.ID.String()})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return raw, err
}

// podTemplates reads each of an app's workloads in a bundle: kind and name to its pod template.
func podTemplates(raw []byte, appID uuid.UUID) (map[string]string, error) {
	var payload agentv1.BundlePayload
	if err := proto.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, m := range payload.Manifests {
		var o struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name   string            `json:"name"`
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
			Spec struct {
				Template json.RawMessage `json:"template"`
			} `json:"spec"`
		}
		if err := json.Unmarshal(m, &o); err != nil {
			return nil, err
		}
		if (o.Kind != "Deployment" && o.Kind != "StatefulSet") || o.Metadata.Labels["aduana.io/app-id"] != appID.String() {
			continue
		}
		out[o.Kind+"/"+o.Metadata.Name] = string(o.Spec.Template)
	}
	return out, nil
}

// appliesInPlace tells whether going from one bundle to the next leaves every pod of an app
// as it was: the same workloads with the same pod templates. Such a deploy, like a route,
// network or config file content change, needs no rollout.
func appliesInPlace(prev, next []byte, appID uuid.UUID) bool {
	if prev == nil {
		return false
	}
	before, err := podTemplates(prev, appID)
	if err != nil || len(before) == 0 {
		return false
	}
	after, err := podTemplates(next, appID)
	if err != nil {
		return false
	}
	return maps.Equal(before, after)
}

// markInPlace records that a deployment doesn't touch its app's pods.
func markInPlace(ctx context.Context, q *store.Queries, dep store.Deployment, prev, next []byte) error {
	if !appliesInPlace(prev, next, dep.AppID) {
		return nil
	}
	return q.SetDeploymentInPlace(ctx, dep.ID)
}
