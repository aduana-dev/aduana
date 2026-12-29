package api

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/logmask"
	"aduana/backend/internal/render"
	"aduana/backend/internal/secretstore"
	"aduana/backend/internal/secure"
	"aduana/backend/internal/store"
	"aduana/obs"
	agentv1 "aduana/proto/agent/v1"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

const (
	maxAgentMessage = 32 << 20
	helloTimeout    = 10 * time.Second
	pingInterval    = 20 * time.Second
)

type enrollRequest struct {
	Token        string `json:"token"`
	SigningKey   string `json:"signingKey"`
	SealingKey   string `json:"sealingKey"`
	AgentVersion string `json:"agentVersion"`
}

func agentActor(id uuid.UUID, name string) audit.Actor {
	return audit.Actor{Type: "agent", ID: &id, Label: "aduana-agent on " + name}
}

// enroll exchanges a single-use token for an identity. The token is spent here, and from
// then on the agent proves itself with the private key it never sends.
func (s *Server) enroll(w http.ResponseWriter, r *http.Request) {
	var req enrollRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	signing, err1 := base64.StdEncoding.DecodeString(req.SigningKey)
	sealing, err2 := base64.StdEncoding.DecodeString(req.SealingKey)
	if errors.Join(err1, err2) != nil || len(signing) != 32 || len(sealing) != 32 {
		s.fail(w, r, badRequest("the agent's keys are not valid"))
		return
	}
	ctx := audit.WithActor(r.Context(), audit.Actor{Type: "anonymous", Label: "agent enrollment"})
	var clusterID uuid.UUID
	ev := audit.Event{Action: "agent.enroll", TargetType: "cluster", TargetID: "unknown",
		Changes: map[string]any{"agentVersion": truncate(req.AgentVersion, 64)}}
	err := s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		id, err := q.ClaimEnrollmentToken(ctx, secure.HashToken(req.Token))
		if errors.Is(err, pgx.ErrNoRows) {
			return &apiError{http.StatusUnauthorized, "bad_token", "this token is invalid, expired, or already used"}
		}
		if err != nil {
			return err
		}
		clusterID, ev.TargetID = id, id.String()
		return q.SetAgentKeys(ctx, store.SetAgentKeysParams{ID: id, AgentSigningKey: signing, AgentSealingKey: sealing})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"clusterId":   clusterID.String(),
		"platformKey": base64.StdEncoding.EncodeToString(s.keys.PlatformPublicKey()),
	})
}

// agentConnect is the agent's one long-lived connection.
func (s *Server) agentConnect(w http.ResponseWriter, r *http.Request) {
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true}) // Agents aren't browsers; they authenticate by signature.
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ws.SetReadLimit(maxAgentMessage)

	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	defer cancel()
	// A shutdown of the server ends the connection too.
	// It gets the context as it is now: the variable is given the agent as its actor below.
	go func(ctx context.Context) {
		select {
		case <-s.done:
			cancel()
		case <-ctx.Done():
		}
	}(ctx)

	cluster, hello, err := s.agentHandshake(ctx, ws)
	if err != nil {
		slog.WarnContext(ctx, "agent: handshake rejected", "error", err)
		ctx := audit.WithActor(ctx, audit.Actor{Type: "anonymous", Label: "agent connection"})
		if recErr := s.audit.Deny(ctx, audit.Event{Action: "agent.connect", TargetType: "cluster", TargetID: "unknown",
			Changes: map[string]any{"reason": err.Error()}}); recErr != nil {
			slog.ErrorContext(ctx, "agent: audit failed", "error", recErr)
		}
		ws.Close(websocket.StatusPolicyViolation, "not authorized")
		return
	}
	ctx = audit.WithActor(ctx, agentActor(cluster.ID, cluster.Name))
	conn := &agentConn{ws: ws, cancel: cancel}
	connID := uuid.New()
	s.hub.register(cluster.ID, conn)
	defer s.hub.unregister(cluster.ID, conn)
	s.claimAgent(ctx, cluster.ID, connID)
	defer s.releaseAgent(ctx, cluster.ID, connID)

	capabilities := hello.GetCapabilities()
	ev := audit.Event{Action: "agent.connect", TargetType: "cluster", TargetID: cluster.ID.String(),
		Changes: map[string]any{"agentVersion": hello.AgentVersion, "kubernetesVersion": hello.KubernetesVersion}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		return q.RecordAgentHello(ctx, store.RecordAgentHelloParams{
			ID: cluster.ID, AgentVersion: truncate(hello.AgentVersion, 64), KubernetesVersion: truncate(hello.KubernetesVersion, 64),
			HasGatewayApi: capabilities.GetGatewayApi(), HasCertManager: capabilities.GetCertManager(),
		})
	})
	if err != nil {
		slog.ErrorContext(ctx, "agent: recording connection", "error", err)
		return
	}
	defer func() {
		ctx := context.WithoutCancel(ctx)
		if err := s.audit.Record(ctx, audit.Event{Action: "agent.disconnect", TargetType: "cluster", TargetID: cluster.ID.String()}); err != nil {
			slog.ErrorContext(ctx, "agent: recording disconnect", "error", err)
		}
	}()

	latest, err := s.q.LatestBundles(ctx, cluster.ID)
	if err != nil {
		slog.ErrorContext(ctx, "agent: loading bundles", "error", err)
		return
	}
	desired := make([]*agentv1.AppliedRevision, len(latest))
	for i, b := range latest {
		desired[i] = &agentv1.AppliedRevision{Scope: b.Scope, Revision: b.Revision}
	}
	if err := sendMessage(ctx, ws, &agentv1.ServerMessage{Message: &agentv1.ServerMessage_Welcome{Welcome: &agentv1.Welcome{Desired: desired}}}); err != nil {
		return
	}

	go s.agentKeepAlive(ctx, ws, cluster.ID, cancel)
	if agentAtLeast(hello.AgentVersion, minScanResumeAgent) {
		go s.resendScans(ctx, cluster.ID)
	}

	// Reading and working are apart. Log lines and telemetry answers go straight to
	// whoever waits for them. Everything that writes to the database goes to one worker,
	// in the order it arrived. A large status report can take seconds to store, and while
	// the loop below did that itself, the cluster's charts waited behind it and so did the
	// answer to the keep-alive, which ended the connection when it took over ten seconds.
	work := make(chan *agentv1.AgentMessage, agentBacklog)
	worked := make(chan struct{})
	go func() {
		defer close(worked)
		for msg := range work {
			if err := s.handleAgentMessage(ctx, ws, cluster, msg); err != nil {
				slog.ErrorContext(ctx, "agent: handling message", "cluster", cluster.ID, "error", err)
			}
		}
	}()
	// What the agent already sent is still stored when it disconnects, as it was when
	// each message was handled before the next was read.
	defer func() {
		close(work)
		<-worked
	}()
	for {
		_, raw, err := ws.Read(ctx)
		if err != nil {
			return
		}
		msg := &agentv1.AgentMessage{}
		if err := proto.Unmarshal(raw, msg); err != nil {
			slog.WarnContext(ctx, "agent: bad message", "cluster", cluster.ID, "error", err)
			return
		}
		s.own.agentMessages.Add(ctx, 1, metric.WithAttributes(attribute.String("aduana.agent.message", agentMessageKind(msg))))
		switch m := msg.Message.(type) {
		case *agentv1.AgentMessage_LogChunk:
			s.hub.deliverLogs(m.LogChunk)
		case *agentv1.AgentMessage_TelemetryResult:
			s.hub.deliverQuery(m.TelemetryResult)
		default:
			// A full backlog holds the reading up, as slow work always did.
			select {
			case work <- msg:
			case <-ctx.Done():
				return
			}
		}
	}
}

// agentBacklog is how many messages may wait for the worker. An agent sends a status
// report every two seconds at most, so this is minutes of falling behind.
const agentBacklog = 256

// agentMessageKind names a message's type, for metrics and span names.
func agentMessageKind(msg *agentv1.AgentMessage) string {
	switch msg.Message.(type) {
	case *agentv1.AgentMessage_Hello:
		return "hello"
	case *agentv1.AgentMessage_FetchBundle:
		return "fetch_bundle"
	case *agentv1.AgentMessage_ApplyResult:
		return "apply_result"
	case *agentv1.AgentMessage_StatusUpdate:
		return "status_update"
	case *agentv1.AgentMessage_BuildUpdate:
		return "build_update"
	case *agentv1.AgentMessage_LogChunk:
		return "log_chunk"
	case *agentv1.AgentMessage_NetworkPolicies:
		return "network_policies"
	case *agentv1.AgentMessage_ScanResult:
		return "scan_result"
	case *agentv1.AgentMessage_ClusterUsage:
		return "cluster_usage"
	case *agentv1.AgentMessage_TelemetryResult:
		return "telemetry_result"
	case *agentv1.AgentMessage_GatewayStatus:
		return "gateway_status"
	case *agentv1.AgentMessage_TelemetryStatus:
		return "telemetry_status"
	}
	return "unknown"
}

// tracedAgentMessage says whether a message gets a span. The ones that do end a piece
// of work or ask for one: a bundle fetched, a deploy applied, a build or scan finished.
// Status reports, usage and a running build's log lines arrive every few seconds for
// as long as an agent is connected, so they are only counted.
func tracedAgentMessage(msg *agentv1.AgentMessage) bool {
	switch m := msg.Message.(type) {
	case *agentv1.AgentMessage_FetchBundle, *agentv1.AgentMessage_ApplyResult, *agentv1.AgentMessage_ScanResult:
		return true
	case *agentv1.AgentMessage_BuildUpdate:
		return m.BuildUpdate.Phase != "running"
	}
	return false
}

// handleAgentMessage does the work of one message that changes what the platform stores,
// or that asks for a bundle, and measures it.
func (s *Server) handleAgentMessage(ctx context.Context, ws *websocket.Conn, cluster store.Cluster, msg *agentv1.AgentMessage) error {
	kind := agentMessageKind(msg)
	started := time.Now()
	var err error
	if tracedAgentMessage(msg) {
		// The agent names the trace its work belonged to, which began with a request or a
		// worker here. An agent is a signed-in peer, so its word on that is taken.
		var span trace.Span
		ctx, span = s.work(obs.Extract(ctx, msg.Traceparent), "agent "+kind, attribute.String("aduana.cluster.id", cluster.ID.String()))
		err = s.storeAgentMessage(ctx, ws, cluster, msg)
		finish(span, err)
	} else {
		err = s.storeAgentMessage(ctx, ws, cluster, msg)
	}
	s.own.messageDuration.Record(ctx, time.Since(started).Seconds(), metric.WithAttributes(attribute.String("aduana.agent.message", kind)))
	return err
}

func (s *Server) storeAgentMessage(ctx context.Context, ws *websocket.Conn, cluster store.Cluster, msg *agentv1.AgentMessage) error {
	switch m := msg.Message.(type) {
	case *agentv1.AgentMessage_FetchBundle:
		return s.serveBundle(ctx, ws, cluster, m.FetchBundle)
	case *agentv1.AgentMessage_ApplyResult:
		return s.recordApplyResult(ctx, cluster, m.ApplyResult)
	case *agentv1.AgentMessage_StatusUpdate:
		return s.recordStatus(ctx, cluster, m.StatusUpdate)
	case *agentv1.AgentMessage_BuildUpdate:
		return s.recordBuildUpdate(ctx, cluster, m.BuildUpdate)
	case *agentv1.AgentMessage_NetworkPolicies:
		return s.recordNetworkPolicies(ctx, cluster, m.NetworkPolicies)
	case *agentv1.AgentMessage_ScanResult:
		return s.recordScanResult(ctx, cluster, m.ScanResult)
	case *agentv1.AgentMessage_ClusterUsage:
		return s.recordClusterUsage(ctx, cluster, m.ClusterUsage)
	case *agentv1.AgentMessage_GatewayStatus:
		return s.recordGatewayStatus(ctx, cluster, m.GatewayStatus)
	case *agentv1.AgentMessage_TelemetryStatus:
		return s.recordTelemetryStatus(ctx, cluster, m.TelemetryStatus)
	}
	return nil
}

func (s *Server) agentHandshake(ctx context.Context, ws *websocket.Conn) (store.Cluster, *agentv1.Hello, error) {
	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		return store.Cluster{}, nil, err
	}
	if err := sendMessage(ctx, ws, &agentv1.ServerMessage{Message: &agentv1.ServerMessage_Challenge{Challenge: &agentv1.Challenge{Nonce: nonce}}}); err != nil {
		return store.Cluster{}, nil, err
	}
	readCtx, cancel := context.WithTimeout(ctx, helloTimeout)
	defer cancel()
	_, raw, err := ws.Read(readCtx)
	if err != nil {
		return store.Cluster{}, nil, err
	}
	var msg agentv1.AgentMessage
	if err := proto.Unmarshal(raw, &msg); err != nil {
		return store.Cluster{}, nil, err
	}
	hello := msg.GetHello()
	if hello == nil {
		return store.Cluster{}, nil, errors.New("expected hello")
	}
	id, err := uuid.Parse(hello.ClusterId)
	if err != nil {
		return store.Cluster{}, nil, errors.New("bad cluster id")
	}
	cluster, err := s.q.GetCluster(ctx, id)
	if err != nil {
		return store.Cluster{}, nil, fmt.Errorf("unknown cluster: %w", err)
	}
	if !secure.VerifyHello(cluster.AgentSigningKey, nonce, hello.ClusterId, hello.Signature) {
		return store.Cluster{}, nil, errors.New("signature did not verify")
	}
	return cluster, hello, nil
}

func (s *Server) agentKeepAlive(ctx context.Context, ws *websocket.Conn, id uuid.UUID, cancel context.CancelFunc) {
	t := time.NewTicker(pingInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			pingCtx, stop := context.WithTimeout(ctx, 10*time.Second)
			err := ws.Ping(pingCtx)
			stop()
			if err != nil {
				cancel()
				return
			}
			if err := s.q.TouchCluster(ctx, id); err != nil && ctx.Err() == nil {
				slog.WarnContext(ctx, "agent: touching cluster", "error", err)
			}
		}
	}
}

func (s *Server) serveBundle(ctx context.Context, ws *websocket.Conn, cluster store.Cluster, req *agentv1.FetchBundle) error {
	failed := func(reason string) error {
		return sendMessage(ctx, ws, &agentv1.ServerMessage{Message: &agentv1.ServerMessage_FetchFailed{
			FetchFailed: &agentv1.FetchFailed{Scope: req.Scope, Revision: req.Revision, Reason: reason},
		}})
	}
	b, err := s.q.GetBundle(ctx, store.GetBundleParams{ClusterID: cluster.ID, Scope: req.Scope, Revision: req.Revision})
	if errors.Is(err, pgx.ErrNoRows) {
		return failed("no such bundle")
	}
	if err != nil {
		return err
	}
	var payload agentv1.BundlePayload
	if err := proto.Unmarshal(b.Payload, &payload); err != nil {
		return err
	}
	bundle := &agentv1.Bundle{Payload: b.Payload, Signature: b.Signature}
	if len(payload.SecretRefs) > 0 {
		sealed, err := s.sealSecrets(ctx, cluster, b.Digest, &payload)
		if err != nil {
			slog.ErrorContext(ctx, "agent: sealing secrets", "cluster", cluster.ID, "error", err)
			return failed("secrets could not be prepared")
		}
		bundle.Secrets = sealed
	}
	return sendMessage(ctx, ws, &agentv1.ServerMessage{Message: &agentv1.ServerMessage_Bundle{Bundle: bundle}})
}

// sealSecrets decrypts the exact versions a bundle references and seals them to this
// agent. They exist in plaintext only in this function's memory.
func (s *Server) sealSecrets(ctx context.Context, cluster store.Cluster, digest []byte, payload *agentv1.BundlePayload) (*agentv1.SealedSecrets, error) {
	values := &agentv1.SecretValues{Values: map[string][]byte{}}
	for _, ref := range payload.SecretRefs {
		for _, key := range ref.Entries {
			if idText, ok := strings.CutPrefix(key, registrySourcePrefix); ok {
				id, err := uuid.Parse(idText)
				if err != nil {
					return nil, fmt.Errorf("bad registry source reference %q", key)
				}
				config, found, err := s.sourceDockerConfig(ctx, id)
				if err != nil {
					return nil, err
				}
				if found { // Deleted since this bundle was rendered; a newer bundle drops it.
					values.Values[key] = config
				}
				continue
			}
			if name, ok := strings.CutPrefix(key, render.TelemetryKeyPrefix); ok {
				// Read now: the connection's copy of the cluster predates any settings change.
				fresh, err := s.q.GetCluster(ctx, cluster.ID)
				if err != nil {
					return nil, err
				}
				value, err := s.telemetrySealed(fresh, name)
				if err != nil {
					return nil, err
				}
				values.Values[key] = value
				continue
			}
			if strings.HasPrefix(key, "registry:") {
				reg, err := s.q.GetRegistry(ctx, cluster.ID)
				if err != nil {
					return nil, err
				}
				config, err := s.registryConfig(ctx, reg)
				if err != nil {
					return nil, err
				}
				values.Values[key] = config
				continue
			}
			idText, versionText, ok := strings.Cut(key, ":")
			id, err := uuid.Parse(idText)
			version, verr := strconv.Atoi(versionText)
			if !ok || err != nil || verr != nil {
				return nil, fmt.Errorf("bad secret reference %q", key)
			}
			row, err := s.q.GetSecretVersion(ctx, store.GetSecretVersionParams{SecretID: id, Version: int32(version)})
			if errors.Is(err, pgx.ErrNoRows) {
				continue // Deleted since this bundle was rendered; a newer bundle will drop it.
			}
			if err != nil {
				return nil, err
			}
			v, err := s.secrets.Get(ctx, id, row.Version, secretstore.Ref{
				Ciphertext: row.Ciphertext, WrappedDEK: row.WrappedDek, KEKID: row.KekID,
			})
			if err != nil {
				return nil, err
			}
			values.Values[key] = v
		}
	}
	raw, err := proto.Marshal(values)
	if err != nil {
		return nil, err
	}
	sealed, sig, err := s.keys.SealFor(cluster.AgentSealingKey, digest, raw)
	if err != nil {
		return nil, err
	}
	return &agentv1.SealedSecrets{Sealed: sealed, Signature: sig}, nil
}

func (s *Server) recordApplyResult(ctx context.Context, cluster store.Cluster, res *agentv1.ApplyResult) error {
	problems := make([]string, 0, len(res.Errors))
	for _, e := range res.Errors {
		problems = append(problems, fmt.Sprintf("%s %s: %s", e.Kind, e.Name, truncate(e.Message, 500)))
	}
	message := truncate(strings.Join(problems, "; "), 4000)
	action, status := "deployment.applied", "applied"
	if !res.Ok {
		action, status = "deployment.failed", "failed"
	}
	ev := audit.Event{Action: action, TargetType: "bundle", TargetID: fmt.Sprintf("%s@%d", res.Scope, res.Revision)}
	return s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		if _, err := q.FinishBundle(ctx, store.FinishBundleParams{
			ClusterID: cluster.ID, Scope: res.Scope, Revision: res.Revision, Ok: res.Ok, ApplyError: &message,
		}); err != nil {
			return err
		}
		finished, err := q.FinishDeployments(ctx, store.FinishDeploymentsParams{
			Status: status, Error: message, ClusterID: cluster.ID, Scope: res.Scope, Revision: res.Revision,
		})
		if err != nil {
			return err
		}
		triggeredBy := make([]*uuid.UUID, 0, len(finished))
		for _, d := range finished {
			triggeredBy = append(triggeredBy, d.TriggeredBy)
		}
		// A cluster change always traces back to the user who started it.
		ev.Changes = map[string]any{"triggeredBy": triggeredBy, "errors": problems, "resolvedImages": res.ResolvedImages}
		if envID, err := uuid.Parse(res.Scope); err == nil {
			if err := notifyAgent(ctx, q, agentEvent{Env: envID}); err != nil {
				return err
			}
			for image, resolved := range res.ResolvedImages {
				if !strings.Contains(resolved, "@sha256:") {
					continue
				}
				if err := q.PinResolvedImage(ctx, store.PinResolvedImageParams{Resolved: &resolved, EnvironmentID: envID, Image: image}); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// maxInstances caps what one report stores, since the agent's input isn't trusted.
const maxInstances = 200

// instancesFrom keeps what the agent reported about each pod, bounded in size.
func instancesFrom(in []*agentv1.Instance) []instanceRecord {
	out := make([]instanceRecord, 0, min(len(in), maxInstances))
	for _, i := range in[:min(len(in), maxInstances)] {
		out = append(out, instanceRecord{Name: truncate(i.Name, 253), State: truncate(i.State, 16), Outdated: i.Outdated,
			Restarts: i.Restarts, Reason: truncate(i.Reason, 128), Message: truncate(i.Message, 500)})
	}
	return out
}

// volumeRecord is one claim as stored in workload_status.volumes.
type volumeRecord struct {
	Instance      string `json:"instance"`
	Claim         string `json:"claim"`
	UsedBytes     int64  `json:"usedBytes"`
	CapacityBytes int64  `json:"capacityBytes"`
}

func volumesFrom(in []*agentv1.VolumeUsage) []volumeRecord {
	out := make([]volumeRecord, 0, min(len(in), maxInstances))
	for _, v := range in[:min(len(in), maxInstances)] {
		out = append(out, volumeRecord{Instance: truncate(v.Instance, 253), Claim: truncate(v.Claim, 253),
			UsedBytes: max(v.UsedBytes, 0), CapacityBytes: max(v.CapacityBytes, 0)})
	}
	return out
}

func (s *Server) recordStatus(ctx context.Context, cluster store.Cluster, update *agentv1.StatusUpdate) error {
	changed := map[uuid.UUID]bool{}
	for _, wl := range update.Workloads {
		id, err := uuid.Parse(wl.AppId)
		if err != nil {
			continue
		}
		// The query only matches apps on this agent's own cluster, so one cluster can't
		// report status for another's apps.
		instances, err := json.Marshal(instancesFrom(wl.Instances))
		if err != nil {
			return err
		}
		volumes, err := json.Marshal(volumesFrom(wl.Volumes))
		if err != nil {
			return err
		}
		// A blue/green app reports each slot; only the one that serves is the app's status.
		own, otherChanged, err := s.recordSlotStatus(ctx, cluster, id, wl, instances)
		if err != nil {
			return err
		}
		if otherChanged {
			env, err := s.q.EnvironmentOfApp(ctx, id)
			if err != nil {
				return err
			}
			changed[env] = true
		}
		if !own {
			continue
		}
		stateChanged, err := s.q.UpsertWorkloadStatus(ctx, store.UpsertWorkloadStatusParams{
			AppID: id, ClusterID: cluster.ID, Desired: wl.Desired, Ready: wl.Ready, Updated: wl.Updated, Restarts: wl.Restarts,
			Phase: truncate(wl.Phase, 32), Reason: truncate(wl.Reason, 128), Message: truncate(wl.Message, 1000),
			CpuMillicores: wl.CpuMillicores, MemoryBytes: wl.MemoryBytes,
			CpuRequestMillicores: wl.CpuRequestMillicores, MemoryLimitBytes: wl.MemoryLimitBytes,
			Instances: instances, Volumes: volumes, Revision: wl.Revision,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			stateChanged, err = false, nil // Not this cluster's app
		}
		if err != nil {
			return err
		}
		if len(wl.Volumes) > 0 {
			if err := s.recordVolumeUsage(ctx, cluster.ID, id, wl.Volumes); err != nil {
				return err
			}
		}
		// Canvases are only told when the app's state changed. A usage reading alone would
		// make every canvas on the cluster read its apps again every few seconds, all at
		// once; they pick usage up on their own timer instead.
		if stateChanged {
			env, err := s.q.EnvironmentOfApp(ctx, id)
			if err != nil {
				return err
			}
			changed[env] = true
		}
	}
	for env := range changed {
		if err := notifyAgent(ctx, s.q, agentEvent{Env: env}); err != nil {
			return err
		}
	}
	return s.q.TouchCluster(ctx, cluster.ID)
}

// buildClusterBundle renders the shared Gateway and the telemetry pod, after a domain or
// an observability change.
func (s *Server) buildClusterBundle(ctx context.Context, q *store.Queries, c store.Cluster) error {
	revision, err := q.NextBundleRevision(ctx, store.NextBundleRevisionParams{ClusterID: c.ID, Scope: render.ClusterScope})
	if err != nil {
		return err
	}
	payload, err := s.clusterBundle(ctx, q, c, revision)
	if err != nil {
		return err
	}
	_, err = s.storeBundle(ctx, q, c.ID, payload)
	return err
}

// clusterBundle renders a cluster's bundle as this version of aduana would.
func (s *Server) clusterBundle(ctx context.Context, q *store.Queries, c store.Cluster, revision int64) (*agentv1.BundlePayload, error) {
	rows, err := q.ListClusterDomains(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	domains := make([]string, len(rows))
	for i, d := range rows {
		domains[i] = d.Domain
	}
	target := s.telemetryTarget(c)
	if target != nil && target.Settings.Logs.On {
		rules, err := logMaskRules(ctx, q)
		if err != nil {
			return nil, err
		}
		target.LogMasking = logmask.OTTL(rules)
	}
	return render.ClusterBundle(c.ID.String(), c.GatewayClass, c.ClusterIssuer, domains, target, revision)
}

// RefreshClusterBundles sends a cluster a new cluster bundle when this version of aduana
// renders it differently from the last one the cluster got, such as a changed telemetry
// pod after an upgrade. Without it, a cluster would keep the old one until someone
// changed its domains or observability settings.
func (s *Server) RefreshClusterBundles(ctx context.Context) {
	ctx = audit.WithActor(ctx, audit.System)
	clusters, err := s.q.ListClusters(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "cluster bundles: listing clusters", "error", err)
		return
	}
	for _, c := range clusters {
		raw, err := s.q.LatestBundlePayload(ctx, store.LatestBundlePayloadParams{ClusterID: c.ID, Scope: render.ClusterScope})
		if errors.Is(err, pgx.ErrNoRows) {
			continue // Never had one: the next domain or observability change makes it.
		}
		last := &agentv1.BundlePayload{}
		if err == nil {
			err = proto.Unmarshal(raw, last)
		}
		var now *agentv1.BundlePayload
		if err == nil {
			now, err = s.clusterBundle(ctx, s.q, c, last.Revision)
		}
		if err != nil {
			slog.ErrorContext(ctx, "cluster bundles: checking a cluster's bundle", "cluster", c.ID, "error", err)
			continue
		}
		if proto.Equal(last, now) {
			continue
		}
		ev := audit.Event{Action: "cluster.bundle_refresh", TargetType: "cluster", TargetID: c.ID.String(),
			Changes: map[string]any{"reason": "aduana renders the cluster's shared resources differently since an upgrade", "fromRevision": last.Revision}}
		if err := s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
			return s.buildClusterBundle(ctx, q, c)
		}); err != nil {
			slog.ErrorContext(ctx, "cluster bundles: refreshing a cluster's bundle", "cluster", c.ID, "error", err)
			continue
		}
		slog.InfoContext(ctx, "cluster bundles: refreshed after an upgrade", "cluster", c.ID, "name", c.Name, "from_revision", last.Revision)
	}
}

func (s *Server) storeBundle(ctx context.Context, q *store.Queries, clusterID uuid.UUID, payload *agentv1.BundlePayload) (store.Bundle, error) {
	raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(payload)
	if err != nil {
		return store.Bundle{}, err
	}
	digest, sig := s.keys.SignBundle(raw)
	b, err := q.CreateBundle(ctx, store.CreateBundleParams{
		ClusterID: clusterID, Scope: payload.Scope, Revision: payload.Revision, Digest: digest, Payload: raw, Signature: sig,
	})
	if err != nil {
		return b, err
	}
	if env, err := uuid.Parse(payload.Scope); err == nil {
		if err := notifyAgent(ctx, q, agentEvent{Env: env}); err != nil {
			return b, err
		}
	}
	return b, notifyAgent(ctx, q, agentEvent{Cluster: clusterID, Scope: payload.Scope, Revision: payload.Revision})
}
