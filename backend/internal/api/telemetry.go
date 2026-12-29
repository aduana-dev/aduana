package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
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
	"aduana/obs"
	agentv1 "aduana/proto/agent/v1"
	"go.opentelemetry.io/otel/attribute"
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

// storeSecrets are a cluster's two ClickHouse passwords and its destinations' header
// values, encrypted together.
type storeSecrets struct {
	Write string `json:"write"`
	Read  string `json:"read"`
	// Headers are destination ID → header name → value.
	Headers map[string]map[string]string `json:"headers,omitempty"`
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
	if id, header, ok := render.ParseDestinationSealedName(name); ok {
		value, found := secrets.Headers[id][header]
		if !found {
			return nil, fmt.Errorf("no value saved for header %q of telemetry destination %s", header, id)
		}
		return []byte(value), nil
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
	Destinations []telemetryDestinationRequest `json:"destinations"`
	// The passwords are write-only. Empty keeps the one already saved.
	WritePassword string `json:"writePassword"`
	ReadPassword  string `json:"readPassword"`
}

// telemetryDestinationRequest is a destination as the Clusters page sends it: with its headers'
// values, which are write-only. An empty value keeps the one already saved. A destination
// without an ID is new.
type telemetryDestinationRequest struct {
	render.TelemetryDestination
	Headers []headerRequest `json:"headers"`
}

type headerRequest struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

const maxDestinationHeaderValue = 4096

// newDestinationID names a destination for good: its header values are kept under it.
func newDestinationID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// destinationSettings turns the destinations sent into the ones stored, giving new ones
// an ID. It returns, per destination ID, the header values sent.
func destinationSettings(in []telemetryDestinationRequest) ([]render.TelemetryDestination, map[string][]headerRequest, error) {
	out := []render.TelemetryDestination{}
	values := map[string][]headerRequest{}
	for _, d := range in {
		dest := d.TelemetryDestination
		dest.Name = strings.TrimSpace(dest.Name)
		dest.Endpoint = strings.TrimRight(strings.TrimSpace(dest.Endpoint), "/")
		if dest.ID == "" {
			dest.ID = newDestinationID()
		}
		dest.Headers = []string{}
		for _, h := range d.Headers {
			h.Name = strings.TrimSpace(h.Name)
			if len(h.Value) > maxDestinationHeaderValue || strings.ContainsAny(h.Value, "\r\n") {
				return nil, nil, badRequest(fmt.Sprintf("the value of the header %s of %q must be one line of at most %d characters", h.Name, dest.Name, maxDestinationHeaderValue))
			}
			dest.Headers = append(dest.Headers, h.Name)
			values[dest.ID] = append(values[dest.ID], h)
		}
		if dest.Metrics != nil && dest.Metrics.Drop == nil {
			dest.Metrics.Drop = []string{}
		}
		out = append(out, dest)
	}
	return out, values, nil
}

// destinationHeaders works out the header values to keep: those sent, and the saved ones
// of headers sent without a value. Headers and destinations no longer listed are dropped.
func destinationHeaders(dests []render.TelemetryDestination, sent map[string][]headerRequest, saved map[string]map[string]string) (map[string]map[string]string, error) {
	out := map[string]map[string]string{}
	for _, d := range dests {
		for _, h := range sent[d.ID] {
			value := h.Value
			if value == "" {
				old, ok := saved[d.ID][h.Name]
				if !ok {
					return nil, badRequest(fmt.Sprintf("enter the value of the header %s of %q", h.Name, d.Name))
				}
				value = old
			}
			if out[d.ID] == nil {
				out[d.ID] = map[string]string{}
			}
			out[d.ID][h.Name] = value
		}
	}
	return out, nil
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
	dests, headerValues, err := destinationSettings(req.Destinations)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	req.Telemetry.Destinations = dests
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
		before := render.ParseTelemetry(c.Telemetry)
		known := map[string]bool{}
		for _, d := range before.Destinations {
			known[d.ID] = true
		}
		for _, d := range req.Destinations {
			if d.ID != "" && !known[d.ID] {
				return badRequest(fmt.Sprintf("the destination %q was removed meanwhile; reload the page", d.Name))
			}
		}
		secrets, err := s.openStoreSecrets(c)
		if err != nil {
			return err
		}
		headers, err := destinationHeaders(req.Telemetry.Destinations, headerValues, secrets.Headers)
		if err != nil {
			return err
		}
		headersChanged := !maps.EqualFunc(headers, secrets.Headers, maps.Equal)
		if headersChanged {
			secrets.Headers = headers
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
		ev.Changes = map[string]any{"cluster": c.Name, "before": before.Description(), "after": req.Description(), "passwordsChanged": changed, "headersChanged": headersChanged}
		if err := q.SetClusterTelemetry(ctx, store.SetClusterTelemetryParams{ID: id, Telemetry: raw}); err != nil {
			return err
		}
		c.Telemetry = raw
		if changed || headersChanged {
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

func (s *Server) queryLocal(ctx context.Context, cluster uuid.UUID, sql string, params map[string]string, asWriter bool) (_ []byte, err error) {
	// The query's text and values aren't recorded: they hold what people searched for.
	ctx, span := s.step(ctx, "agent telemetry query", attribute.String("aduana.cluster.id", cluster.String()))
	defer func() { finish(span, err) }()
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
		slog.WarnContext(ctx, "telemetry: forwarding failed", "cluster", cluster, "peer", owner, "error", err)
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
	// The caller proved it is a replica, so its trace is continued here.
	ctx, span := s.step(obs.Extract(r.Context(), r.Header.Get("traceparent")), "replica telemetry query")
	defer span.End()
	r = r.WithContext(ctx)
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
