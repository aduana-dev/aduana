package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
	"aduana/backend/internal/telemetry"
	agentv1 "aduana/proto/agent/v1"
)

// A cluster's telemetry never passes through the backend. Its collectors write straight
// to a ClickHouse set per cluster, which the platform may have no network path to. To
// read it, the backend hands a signed query to the cluster's agent over the connection
// the agent already holds, and the agent runs it there.

const (
	// minTelemetryAgent is the first agent that runs telemetry queries. The telemetry pod
	// itself needs 0.13.0, but a cluster nobody can read isn't worth turning on.
	minTelemetryAgent = "0.14.0"
	peerQueryPath     = "/peer/v1/telemetry-query"
	// The agent gives ClickHouse 30 seconds; this allows for the trip there and back.
	telemetryQueryTimeout = 40 * time.Second
)

// errAgentOffline means the cluster's agent isn't connected to any replica, so nothing
// can be read from its store.
var errAgentOffline = errors.New("this cluster's agent isn't connected, so its telemetry can't be read right now")

// storeError is the cluster's own account of why a query failed: its ClickHouse refused
// it or couldn't be reached. It is shown to the person as it is.
type storeError struct{ message string }

func (e storeError) Error() string { return e.message }

type telemetryState struct {
	mu sync.Mutex
	// reads is the hour each person's reading of an environment was last audited.
	reads map[string]time.Time
}

func newTelemetryState() *telemetryState {
	return &telemetryState{reads: map[string]time.Time{}}
}

// storeSecrets are a cluster's two ClickHouse passwords, encrypted together.
type storeSecrets struct {
	Write string `json:"write"`
	Read  string `json:"read"`
}

func (s *Server) openStoreSecrets(c store.Cluster) (storeSecrets, error) {
	var out storeSecrets
	if len(c.TelemetrySecretsCipher) == 0 {
		return out, nil
	}
	raw, err := s.keys.DecryptSecret(c.TelemetrySecretsCipher, c.TelemetrySecretsDek, aad("telemetry-store", c.ID))
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(raw, &out)
}

// telemetrySealed is one entry of the Secret the cluster bundle carries, made when the
// bundle is sealed for the agent.
func (s *Server) telemetrySealed(c store.Cluster, name string) ([]byte, error) {
	st := render.ParseTelemetry(c.Telemetry).Store
	switch name {
	case render.TelemetryStoreAddress:
		return []byte(st.Address), nil
	case render.TelemetryStoreDatabase:
		return []byte(st.Database), nil
	case render.TelemetryStoreWriteUser:
		return []byte(st.WriteUser), nil
	case render.TelemetryStoreReadUser:
		return []byte(st.ReadUser), nil
	}
	secrets, err := s.openStoreSecrets(c)
	if err != nil {
		return nil, err
	}
	switch name {
	case render.TelemetryStoreWritePassword:
		return []byte(secrets.Write), nil
	case render.TelemetryStoreReadPassword:
		return []byte(secrets.Read), nil
	}
	return nil, fmt.Errorf("unknown telemetry store value %q", name)
}

// telemetryTarget is what a cluster's bundle needs to run the telemetry pod, or nil when
// the cluster isn't observed.
func (s *Server) telemetryTarget(c store.Cluster) *render.TelemetryTarget {
	settings := render.ParseTelemetry(c.Telemetry)
	// A cluster turned on before stores were set per cluster has none yet. Without one the
	// pod would have nowhere to write, so it waits until someone enters it.
	if !settings.Enabled || settings.Validate() != nil || len(c.TelemetrySecretsCipher) == 0 {
		return nil
	}
	return &render.TelemetryTarget{
		Settings: settings, OBIImage: s.cfg.Telemetry.OBIImage, CollectorImage: s.cfg.Telemetry.CollectorImage,
		SecretsVersion: fmt.Sprint(c.TelemetrySecretsVersion),
	}
}

type telemetryRequest struct {
	render.Telemetry
	// The passwords are write-only. Empty keeps the one already saved.
	WritePassword string `json:"writePassword"`
	ReadPassword  string `json:"readPassword"`
}

// setClusterTelemetry turns a cluster's observability on or off, and sets where it stores
// what it observes and each signal's sampling. The cluster's bundle is re-issued, so the
// change needs no kubectl.
func (s *Server) setClusterTelemetry(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "clusterID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req telemetryRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	req.Store.Address = strings.TrimRight(strings.TrimSpace(req.Store.Address), "/")
	req.Store.LegacyRetentionDays = 0
	if req.Logs.Exclude == nil {
		req.Logs.Exclude = []string{}
	}
	if err := req.Validate(); err != nil {
		s.fail(w, r, badRequest(err.Error()))
		return
	}
	if len(req.WritePassword) > 512 || len(req.ReadPassword) > 512 {
		s.fail(w, r, badRequest("a password may be at most 512 characters"))
		return
	}
	raw, err := json.Marshal(req.Telemetry)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "cluster.telemetry.update", TargetType: "cluster", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		c, err := q.GetClusterForUpdate(ctx, id)
		if err != nil {
			return err
		}
		if req.Enabled && !agentAtLeast(c.AgentVersion, minTelemetryAgent) {
			return conflict("update this cluster's agent to " + minTelemetryAgent + " or later first, and apply its install file again")
		}
		secrets, err := s.openStoreSecrets(c)
		if err != nil {
			return err
		}
		changed := false
		if req.WritePassword != "" && req.WritePassword != secrets.Write {
			secrets.Write, changed = req.WritePassword, true
		}
		if req.ReadPassword != "" && req.ReadPassword != secrets.Read {
			secrets.Read, changed = req.ReadPassword, true
		}
		if req.Enabled && (secrets.Write == "" || secrets.Read == "") {
			return badRequest("enter the passwords of the write and read logins")
		}
		// Passwords are never written to the audit log, only that they changed.
		ev.Changes = map[string]any{"cluster": c.Name, "before": render.ParseTelemetry(c.Telemetry).Description(), "after": req.Description(), "passwordsChanged": changed}
		if err := q.SetClusterTelemetry(ctx, store.SetClusterTelemetryParams{ID: id, Telemetry: raw}); err != nil {
			return err
		}
		c.Telemetry = raw
		if changed {
			plain, err := json.Marshal(secrets)
			if err != nil {
				return err
			}
			cipher, dek, err := s.keys.EncryptSecret(plain, aad("telemetry-store", c.ID))
			if err != nil {
				return err
			}
			if err := q.SetClusterTelemetrySecrets(ctx, store.SetClusterTelemetrySecretsParams{ID: id, TelemetrySecretsCipher: cipher, TelemetrySecretsDek: dek}); err != nil {
				return err
			}
			c.TelemetrySecretsCipher, c.TelemetrySecretsDek = cipher, dek
			c.TelemetrySecretsVersion++
		}
		return s.buildClusterBundle(ctx, q, c)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type loginCheck struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// testClusterTelemetry asks the cluster's agent to connect to its ClickHouse with each
// login, and says when data last arrived. It tests what the cluster holds, so settings
// saved a moment ago may take a few seconds to get there.
func (s *Server) testClusterTelemetry(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "clusterID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	c, err := s.q.GetCluster(ctx, id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.audit.Record(ctx, audit.Event{Action: "cluster.telemetry.test", TargetType: "cluster", TargetID: id.String(), Changes: map[string]any{"cluster": c.Name}}); err != nil {
		s.internal(w, r, err)
		return
	}
	check := func(asWriter bool) loginCheck {
		_, err := s.queryCluster(ctx, c, "SELECT 1", nil, asWriter)
		if err != nil {
			return loginCheck{Error: err.Error()}
		}
		return loginCheck{OK: true}
	}
	out := map[string]any{"read": check(false), "write": check(true), "lastDataAt": nil}
	if latest, err := telemetry.Latest(ctx, s.clusterRunner(c)); err == nil && !latest.IsZero() {
		out["lastDataAt"] = latest
	}
	writeJSON(w, http.StatusOK, out)
}

// clusterRunner runs queries in a cluster's telemetry database, through its agent. A
// table the collectors haven't made yet reads as empty: a cluster turned on a minute ago
// has no data, which isn't an error.
func (s *Server) clusterRunner(c store.Cluster) telemetry.Runner {
	return func(ctx context.Context, sql string, params map[string]string) ([]byte, error) {
		raw, err := s.queryCluster(ctx, c, sql, params, false)
		var se storeError
		if errors.As(err, &se) && (strings.Contains(se.message, "UNKNOWN_TABLE") || strings.Contains(se.message, "Code: 60.")) {
			return []byte(`{"data":[]}`), nil
		}
		return raw, err
	}
}

// queryCluster runs one query against a cluster's ClickHouse, from whichever replica
// holds its agent.
func (s *Server) queryCluster(ctx context.Context, c store.Cluster, sql string, params map[string]string, asWriter bool) ([]byte, error) {
	if !agentAtLeast(c.AgentVersion, minTelemetryAgent) {
		return nil, storeError{"this cluster's agent is older than " + minTelemetryAgent + " and can't read its telemetry; update the agent"}
	}
	ctx, cancel := context.WithTimeout(ctx, telemetryQueryTimeout)
	defer cancel()
	if s.hub.holds(c.ID) {
		return s.queryLocal(ctx, c.ID, sql, params, asWriter)
	}
	if s.cfg.PeerURL == "" {
		return nil, errAgentOffline
	}
	return s.queryPeer(ctx, c.ID, sql, params, asWriter)
}

func (s *Server) queryLocal(ctx context.Context, cluster uuid.UUID, sql string, params map[string]string, asWriter bool) ([]byte, error) {
	id := uuid.NewString()
	payload, err := proto.Marshal(&agentv1.TelemetryQueryPayload{
		QueryId: id, ClusterId: cluster.String(), Sql: sql, Params: params, IssuedAt: time.Now().Unix(), AsWriter: asWriter,
	})
	if err != nil {
		return nil, err
	}
	answer, done := s.hub.openQuery(id)
	defer done()
	msg := &agentv1.ServerMessage{Message: &agentv1.ServerMessage_TelemetryQuery{TelemetryQuery: &agentv1.TelemetryQuery{Payload: payload, Signature: s.keys.SignQuery(payload)}}}
	if err := s.hub.send(ctx, cluster, msg); err != nil {
		return nil, errAgentOffline
	}
	select {
	case res := <-answer:
		if !res.Ok {
			return nil, storeError{truncate(res.Error, 1000)}
		}
		return res.Body, nil
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, storeError{"the cluster didn't answer in time"}
		}
		return nil, ctx.Err()
	case <-s.done:
		return nil, errAgentOffline
	}
}

type peerQuery struct {
	Cluster  uuid.UUID         `json:"cluster"`
	SQL      string            `json:"sql"`
	Params   map[string]string `json:"params"`
	AsWriter bool              `json:"asWriter"`
}

// peerBodySum ties a peer token to the query it authorizes.
func peerBodySum(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func (s *Server) queryPeer(ctx context.Context, cluster uuid.UUID, sql string, params map[string]string, asWriter bool) ([]byte, error) {
	owner, err := s.q.GetAgentOwner(ctx, cluster)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errAgentOffline
	}
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(peerQuery{Cluster: cluster, SQL: sql, Params: params, AsWriter: asWriter})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, owner+peerQueryPath, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set(peerHeader, s.keys.PeerToken(peerRequest(http.MethodPost, peerQueryPath, peerBodySum(body)), time.Now()))
	resp, err := peerClient.Do(req)
	if err != nil {
		slog.Warn("telemetry: forwarding failed", "cluster", cluster, "peer", owner, "error", err)
		return nil, errAgentOffline
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxAgentMessage))
	if err != nil {
		return nil, errAgentOffline
	}
	switch resp.StatusCode {
	case http.StatusOK:
		return answer, nil
	case http.StatusBadGateway: // The cluster's own refusal, passed on as it is.
		return nil, storeError{truncate(string(answer), 1000)}
	default:
		return nil, errAgentOffline
	}
}

// peerTelemetryQuery runs a query for another replica, on an agent connected here. Like
// peerLogs it never forwards again.
func (s *Server) peerTelemetryQuery(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if !s.keys.CheckPeerToken(r.Header.Get(peerHeader), peerRequest(r.Method, r.URL.Path, peerBodySum(body)), time.Now()) {
		http.Error(w, "not authorized", http.StatusUnauthorized)
		return
	}
	var q peerQuery
	if json.Unmarshal(body, &q) != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if !s.hub.holds(q.Cluster) {
		http.Error(w, "agent is not connected here", http.StatusNotFound)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), telemetryQueryTimeout)
	defer cancel()
	answer, err := s.queryLocal(ctx, q.Cluster, q.SQL, q.Params, q.AsWriter)
	var se storeError
	switch {
	case errors.As(err, &se):
		http.Error(w, se.message, http.StatusBadGateway)
	case err != nil:
		http.Error(w, err.Error(), http.StatusNotFound)
	default:
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(answer)
	}
}
