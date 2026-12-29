package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/outbound"
	"aduana/backend/internal/store"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Environment webhooks: outbound HTTP calls about an environment's deploys, and its PR
// environments'. Deliveries are queued with the change that caused them and sent by
// RunWebhooks, signed with the webhook's secret and retried with backoff. They never hold
// a deploy up.

const (
	eventPreDeploy  = "pre_deploy"
	eventPostDeploy = "post_deploy"
	eventPing       = "ping"

	webhookTick    = 2 * time.Second
	webhookTimeout = 10 * time.Second
	webhookBatch   = 20
	maxURLLength   = 2048
	maxWebhookName = 64
)

var webhookEvents = []string{eventPreDeploy, eventPostDeploy}

// retryBackoff is how long a failed delivery waits before each next attempt. A delivery
// gives up after len(retryBackoff)+1 attempts, about an hour and three quarters.
var retryBackoff = []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute, 30 * time.Minute, time.Hour}

// webhookClient sends deliveries. It never follows redirects, and refuses to dial a
// blocked address, checked on the resolved IP at dial time so a host name that resolves
// to one, including through DNS rebinding, is refused too. allowInternal lets it reach
// loopback and private addresses; link-local addresses stay blocked regardless.
func webhookClient(allowInternal bool) *http.Client {
	return &http.Client{
		Timeout: webhookTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: outbound.Transport(&http.Transport{
			Proxy:               http.ProxyFromEnvironment,
			DialContext:         (&net.Dialer{Timeout: 5 * time.Second, Control: refuseBlocked(allowInternal)}).DialContext,
			TLSHandshakeTimeout: 5 * time.Second,
			MaxIdleConns:        20,
			IdleConnTimeout:     time.Minute,
		}, outbound.Webhook),
	}
}

func refuseBlocked(allowInternal bool) func(string, string, syscall.RawConn) error {
	return func(_, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		if ip := net.ParseIP(host); ip != nil && blockedIP(ip, allowInternal) {
			return fmt.Errorf("webhooks can't call internal address %s", host)
		}
		return nil
	}
}

// blockedIP reports whether a webhook must not reach ip. Link-local addresses, where clouds
// serve instance credentials, and the unspecified address are always blocked. The loopback
// and private ranges (RFC 1918, IPv6 unique-local) where the backend host and the cluster's
// services sit, and the carrier-grade NAT range, are blocked unless the install allows
// internal webhook targets.
func blockedIP(ip net.IP, allowInternal bool) bool {
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
		return true
	}
	return !allowInternal && (ip.IsLoopback() || ip.IsPrivate() || cgnat(ip))
}

// cgnat reports whether ip is in the carrier-grade NAT range 100.64.0.0/10 (RFC 6598),
// which net.IP.IsPrivate doesn't cover but Kubernetes networks sometimes use.
func cgnat(ip net.IP) bool {
	v4 := ip.To4()
	return v4 != nil && v4[0] == 100 && v4[1]&0xc0 == 64
}

// webhookAAD binds a webhook's sealed secret to its seal ID: its own ID, or for a copy
// made when webhooks became per-environment, its original's.
func webhookAAD(sealID uuid.UUID) []byte { return aad("webhook-secret", sealID) }

// --- Configuration ---

type webhookRequest struct {
	Name    string   `json:"name"`
	URL     string   `json:"url"`
	Events  []string `json:"events"`
	Enabled *bool    `json:"enabled"`
	// How the URL is called. An empty method is POST; an empty body sends the event's JSON.
	Method  string          `json:"method"`
	Params  []webhookParam  `json:"params"`
	Headers []webhookHeader `json:"headers"`
	Body    string          `json:"body"`
}

type webhookView struct {
	ID         uuid.UUID       `json:"id"`
	Name       string          `json:"name"`
	URL        string          `json:"url"`
	Events     []string        `json:"events"`
	Enabled    bool            `json:"enabled"`
	Method     string          `json:"method"`
	Params     []webhookParam  `json:"params"`
	Headers    []webhookHeader `json:"headers"` // Secret ones come without their value
	Body       string          `json:"body"`
	CreatedAt  time.Time       `json:"createdAt"`
	UpdatedAt  time.Time       `json:"updatedAt"`
	LastStatus string          `json:"lastStatus"`
	// Secret is only ever sent when it's made: on create and on rotate.
	Secret string `json:"secret,omitempty"`
}

// validate checks a webhook's settings. previous are the headers saved before.
// allowInternal lets the URL name a loopback or private address.
func (req *webhookRequest) validate(previous []webhookHeader, allowInternal bool) error {
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > maxWebhookName {
		return badRequest(fmt.Sprintf("give the webhook a name of up to %d characters", maxWebhookName))
	}
	req.URL = strings.TrimSpace(req.URL)
	if err := validateWebhookURL(req.URL, allowInternal); err != nil {
		return err
	}
	cfg := webhookRequestConfig{Method: req.Method, URL: req.URL, Params: req.Params, Headers: req.Headers, Body: req.Body}
	if err := validateRequestConfig(&cfg, previous); err != nil {
		return err
	}
	req.Method, req.Params, req.Headers, req.Body = cfg.Method, cfg.Params, cfg.Headers, cfg.Body
	events := []string{}
	for _, e := range req.Events {
		if !slices.Contains(webhookEvents, e) {
			return badRequest(fmt.Sprintf("%q isn't an event webhooks can hear about", e))
		}
		if !slices.Contains(events, e) {
			events = append(events, e)
		}
	}
	if len(events) == 0 {
		return badRequest("choose at least one event")
	}
	req.Events = events
	return nil
}

func validateWebhookURL(raw string, allowInternal bool) error {
	if raw == "" || len(raw) > maxURLLength {
		return badRequest("enter the URL to call")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return badRequest("the URL must start with http:// or https:// and name a host")
	}
	if ip := net.ParseIP(u.Hostname()); ip != nil && blockedIP(ip, allowInternal) {
		return badRequest("webhooks can't call internal or private addresses")
	}
	return nil
}

func newWebhookSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "whsec_" + base64.RawURLEncoding.EncodeToString(b), nil
}

func webhookHeadersAAD(sealID uuid.UUID) []byte { return aad("webhook-headers", sealID) }

// sealHeaders encrypts a webhook's headers under its seal ID. None seal to nothing.
func (s *Server) sealHeaders(sealID uuid.UUID, hs []webhookHeader) ([]byte, []byte, error) {
	if len(hs) == 0 {
		return nil, nil, nil
	}
	raw, err := json.Marshal(hs)
	if err != nil {
		return nil, nil, err
	}
	return s.keys.EncryptSecret(raw, webhookHeadersAAD(sealID))
}

func (s *Server) openHeaders(sealID uuid.UUID, cipher, dek []byte) ([]webhookHeader, error) {
	hs := []webhookHeader{}
	if len(cipher) == 0 {
		return hs, nil
	}
	raw, err := s.keys.DecryptSecret(cipher, dek, webhookHeadersAAD(sealID))
	if err != nil {
		return nil, err
	}
	return hs, json.Unmarshal(raw, &hs)
}

func parseParams(raw []byte) []webhookParam {
	ps := []webhookParam{}
	_ = json.Unmarshal(raw, &ps)
	return ps
}

func (s *Server) viewWebhook(w store.ListWebhooksRow) (webhookView, error) {
	hs, err := s.openHeaders(w.SealID, w.HeadersCipher, w.HeadersDek)
	if err != nil {
		return webhookView{}, err
	}
	return webhookView{ID: w.ID, Name: w.Name, URL: w.Url, Events: w.Events, Enabled: w.Enabled,
		Method: w.Method, Params: parseParams(w.QueryParams), Headers: headerViews(hs), Body: w.BodyTemplate,
		CreatedAt: w.CreatedAt, UpdatedAt: w.UpdatedAt, LastStatus: w.LastStatus}, nil
}

func (s *Server) listWebhooks(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	rows, err := s.q.ListWebhooks(r.Context(), env.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := make([]webhookView, 0, len(rows))
	for _, row := range rows {
		v, err := s.viewWebhook(row)
		if err != nil {
			s.internal(w, r, err)
			return
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"webhooks": out})
}

func (s *Server) createWebhook(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req webhookRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	id := uuid.New()
	secret, err := newWebhookSecret()
	if err != nil {
		s.internal(w, r, err)
		return
	}
	cipher, dek, err := s.keys.EncryptSecret([]byte(secret), webhookAAD(id))
	if err != nil {
		s.internal(w, r, err)
		return
	}
	var view webhookView
	ev := audit.Event{Action: "webhook.create", TargetType: "webhook", TargetID: id.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		if err := req.validate(nil, s.cfg.AllowInternalWebhooks); err != nil {
			return err
		}
		enabled := req.Enabled == nil || *req.Enabled
		hCipher, hDek, err := s.sealHeaders(id, req.Headers)
		if err != nil {
			return err
		}
		params, err := json.Marshal(req.Params)
		if err != nil {
			return err
		}
		if err := q.CreateWebhook(ctx, store.CreateWebhookParams{
			ID: id, ProjectID: env.ProjectID, EnvironmentID: env.ID, Name: req.Name, Url: req.URL, SecretCipher: cipher, SecretDek: dek,
			Method: req.Method, QueryParams: params, BodyTemplate: req.Body, HeadersCipher: hCipher, HeadersDek: hDek,
			Events: req.Events, Enabled: enabled, CreatedBy: &by,
		}); err != nil {
			return err
		}
		ev.Changes = webhookChanges(env, req, enabled)
		view, err = s.webhookView(ctx, q, env.ID, id)
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	view.Secret = secret
	writeJSON(w, http.StatusCreated, view)
}

func webhookChanges(env store.Environment, req webhookRequest, enabled bool) map[string]any {
	// Header and parameter values can be credentials: only their names are recorded.
	headers := []map[string]any{}
	for _, h := range req.Headers {
		headers = append(headers, map[string]any{"name": h.Name, "secret": h.Secret})
	}
	params := []string{}
	for _, p := range req.Params {
		params = append(params, p.Name)
	}
	return map[string]any{"name": req.Name, "url": redactURL(req.URL), "events": req.Events, "environmentId": env.ID, "environment": env.Name, "enabled": enabled,
		"method": req.Method, "params": params, "headers": headers, "customBody": req.Body != ""}
}

// redactURL keeps credentials and query strings, which often hold tokens, out of the audit log.
func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	u.User = nil
	if u.RawQuery != "" {
		u.RawQuery = "…"
	}
	return u.String()
}

func (s *Server) webhookView(ctx context.Context, q *store.Queries, envID, id uuid.UUID) (webhookView, error) {
	rows, err := q.ListWebhooks(ctx, envID)
	if err != nil {
		return webhookView{}, err
	}
	for _, row := range rows {
		if row.ID == id {
			return s.viewWebhook(row)
		}
	}
	return webhookView{}, errNotFound
}

func (s *Server) updateWebhook(w http.ResponseWriter, r *http.Request) {
	env, id, err := s.webhookIDs(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req webhookRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	var view webhookView
	ev := audit.Event{Action: "webhook.update", TargetType: "webhook", TargetID: id.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		current, err := q.GetWebhook(ctx, store.GetWebhookParams{ID: id, EnvironmentID: env.ID})
		if err != nil {
			return err
		}
		previous, err := s.openHeaders(current.SealID, current.HeadersCipher, current.HeadersDek)
		if err != nil {
			return err
		}
		if err := req.validate(previous, s.cfg.AllowInternalWebhooks); err != nil {
			return err
		}
		enabled := current.Enabled
		if req.Enabled != nil {
			enabled = *req.Enabled
		}
		hCipher, hDek, err := s.sealHeaders(current.SealID, req.Headers)
		if err != nil {
			return err
		}
		params, err := json.Marshal(req.Params)
		if err != nil {
			return err
		}
		if _, err := q.UpdateWebhook(ctx, store.UpdateWebhookParams{
			ID: id, EnvironmentID: env.ID, Name: req.Name, Url: req.URL, Events: req.Events, Enabled: enabled,
			Method: req.Method, QueryParams: params, BodyTemplate: req.Body, HeadersCipher: hCipher, HeadersDek: hDek,
		}); err != nil {
			return err
		}
		ev.Changes = webhookChanges(env, req, enabled)
		view, err = s.webhookView(ctx, q, env.ID, id)
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) deleteWebhook(w http.ResponseWriter, r *http.Request) {
	env, id, err := s.webhookIDs(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "webhook.delete", TargetType: "webhook", TargetID: id.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		current, err := q.GetWebhook(ctx, store.GetWebhookParams{ID: id, EnvironmentID: env.ID})
		if err != nil {
			return err
		}
		ev.Changes = map[string]any{"name": current.Name, "environment": env.Name}
		_, err = q.DeleteWebhook(ctx, store.DeleteWebhookParams{ID: id, EnvironmentID: env.ID})
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) rotateWebhookSecret(w http.ResponseWriter, r *http.Request) {
	env, id, err := s.webhookIDs(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	secret, err := newWebhookSecret()
	if err != nil {
		s.internal(w, r, err)
		return
	}
	var view webhookView
	ev := audit.Event{Action: "webhook.rotate_secret", TargetType: "webhook", TargetID: id.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		current, err := q.GetWebhook(ctx, store.GetWebhookParams{ID: id, EnvironmentID: env.ID})
		if err != nil {
			return err
		}
		cipher, dek, err := s.keys.EncryptSecret([]byte(secret), webhookAAD(current.SealID))
		if err != nil {
			return err
		}
		n, err := q.SetWebhookSecret(ctx, store.SetWebhookSecretParams{ID: id, EnvironmentID: env.ID, SecretCipher: cipher, SecretDek: dek})
		if err != nil {
			return err
		}
		if n == 0 {
			return errNotFound
		}
		view, err = s.webhookView(ctx, q, env.ID, id)
		ev.Changes = map[string]any{"name": view.Name}
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	view.Secret = secret
	writeJSON(w, http.StatusOK, view)
}

// testWebhook queues a ping, so people can check their endpoint and its signature check.
func (s *Server) testWebhook(w http.ResponseWriter, r *http.Request) {
	env, id, err := s.webhookIDs(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	var delivery uuid.UUID
	ev := audit.Event{Action: "webhook.test", TargetType: "webhook", TargetID: id.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		hook, err := q.GetWebhook(ctx, store.GetWebhookParams{ID: id, EnvironmentID: env.ID})
		if err != nil {
			return err
		}
		project, err := q.GetProject(ctx, env.ProjectID)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(eventPayload{Event: eventPing, Timestamp: time.Now().UTC(),
			Project: webhookRef{ID: project.ID, Name: project.Name, Slug: project.Slug}, Webhook: &webhookRef{ID: hook.ID, Name: hook.Name}})
		if err != nil {
			return err
		}
		delivery, err = q.EnqueueDelivery(ctx, store.EnqueueDeliveryParams{WebhookID: id, Event: eventPing, Payload: raw})
		ev.Changes = map[string]any{"name": hook.Name, "delivery": delivery}
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"deliveryId": delivery})
}

type deliveryView struct {
	ID            uuid.UUID       `json:"id"`
	RunID         *uuid.UUID      `json:"runId"`
	Event         string          `json:"event"`
	Payload       json.RawMessage `json:"payload"`
	Status        string          `json:"status"`
	Attempts      int32           `json:"attempts"`
	ResponseCode  *int32          `json:"responseCode"`
	LastError     string          `json:"lastError"`
	CreatedAt     time.Time       `json:"createdAt"`
	DeliveredAt   *time.Time      `json:"deliveredAt"`
	NextAttemptAt *time.Time      `json:"nextAttemptAt"`
}

func (s *Server) listDeliveries(w http.ResponseWriter, r *http.Request) {
	env, id, err := s.webhookIDs(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	if _, err := s.q.GetWebhook(ctx, store.GetWebhookParams{ID: id, EnvironmentID: env.ID}); err != nil {
		s.fail(w, r, err)
		return
	}
	rows, err := s.q.ListDeliveries(ctx, id)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := make([]deliveryView, 0, len(rows))
	for _, d := range rows {
		v := deliveryView{ID: d.ID, RunID: d.RunID, Event: d.Event, Payload: d.Payload, Status: d.Status, Attempts: d.Attempts,
			ResponseCode: d.ResponseCode, LastError: d.LastError, CreatedAt: d.CreatedAt, DeliveredAt: d.DeliveredAt}
		if d.Status == "pending" {
			next := d.NextAttemptAt
			v.NextAttemptAt = &next
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"deliveries": out})
}

// redeliverWebhook sends a past delivery again, as a new delivery with the same payload.
func (s *Server) redeliverWebhook(w http.ResponseWriter, r *http.Request) {
	env, id, err := s.webhookIDs(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	deliveryID, err := pathUUID(r, "deliveryID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	var delivery uuid.UUID
	ev := audit.Event{Action: "webhook.redeliver", TargetType: "webhook", TargetID: id.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		if _, err := q.GetWebhook(ctx, store.GetWebhookParams{ID: id, EnvironmentID: env.ID}); err != nil {
			return err
		}
		old, err := q.GetDelivery(ctx, store.GetDeliveryParams{ID: deliveryID, WebhookID: id})
		if err != nil {
			return err
		}
		if old.Status == "pending" {
			return conflict("this delivery is still being sent")
		}
		delivery, err = q.EnqueueDelivery(ctx, store.EnqueueDeliveryParams{WebhookID: id, RunID: old.RunID, Event: old.Event, Payload: old.Payload})
		ev.Changes = map[string]any{"from": deliveryID, "delivery": delivery, "event": old.Event}
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"deliveryId": delivery})
}

// webhookIDs reads the environment and the webhook a route names.
func (s *Server) webhookIDs(r *http.Request) (store.Environment, uuid.UUID, error) {
	env, err := s.environmentFrom(r)
	if err != nil {
		return store.Environment{}, uuid.Nil, err
	}
	id, err := pathUUID(r, "webhookID")
	return env, id, err
}

// --- Delivery ---

// RunWebhooks sends due deliveries until ctx ends.
func (s *Server) RunWebhooks(ctx context.Context) {
	t := time.NewTicker(webhookTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.tick(ctx, "webhooks", s.deliverWebhooks)
		}
	}
}

// deliverWebhooks sends what's due. Sending a run's pre_deploy can make its post_deploy
// due, so it goes round again while there's more to send.
func (s *Server) deliverWebhooks(ctx context.Context) {
	for range 5 {
		due, err := s.q.ClaimDueDeliveries(ctx, webhookBatch)
		if err != nil {
			if ctx.Err() == nil {
				slog.ErrorContext(ctx, "webhooks: claiming", "error", err)
			}
			return
		}
		if len(due) == 0 {
			return
		}
		var wg sync.WaitGroup
		for _, d := range due {
			wg.Go(func() {
				if err := s.deliver(ctx, d); err != nil && ctx.Err() == nil {
					slog.ErrorContext(ctx, "webhooks: recording delivery", "delivery", d.ID, "error", err)
				}
			})
		}
		wg.Wait()
	}
}

// signWebhook is what X-Aduana-Signature carries: an HMAC-SHA256 of the timestamp, a dot,
// and the body, keyed with the webhook's secret.
func signWebhook(secret []byte, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(timestamp + "."))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) deliver(ctx context.Context, d store.ClaimDueDeliveriesRow) error {
	// The URL isn't recorded anywhere: a webhook's address can be a secret by itself.
	ctx, span := s.work(ctx, "webhook deliver", attribute.String("aduana.webhook.delivery.id", d.ID.String()))
	code, sendErr := s.send(ctx, d)
	finish(span, sendErr)
	if ctx.Err() != nil {
		return nil // The lease runs out and the delivery is tried again.
	}
	outcome := "delivered"
	if sendErr != nil {
		outcome = "failed"
	}
	s.own.webhooks.Add(ctx, 1, metric.WithAttributes(attribute.String("aduana.outcome", outcome)))
	params := store.FinishDeliveryParams{ID: d.ID, Status: "delivered", NextAttemptAt: time.Now()}
	if code != 0 {
		params.ResponseCode = &code
	}
	if sendErr != nil {
		params.LastError = truncate(sendErr.Error(), 500)
		if int(d.Attempts) > len(retryBackoff) {
			params.Status = "failed"
		} else {
			params.Status = "pending"
			params.NextAttemptAt = time.Now().Add(retryBackoff[d.Attempts-1])
		}
	}
	return s.q.FinishDelivery(context.WithoutCancel(ctx), params)
}

func (s *Server) send(ctx context.Context, d store.ClaimDueDeliveriesRow) (int32, error) {
	secret, err := s.keys.DecryptSecret(d.SecretCipher, d.SecretDek, webhookAAD(d.SealID))
	if err != nil {
		return 0, errors.New("the webhook's secret couldn't be read")
	}
	headers, err := s.openHeaders(d.SealID, d.HeadersCipher, d.HeadersDek)
	if err != nil {
		return 0, errors.New("the webhook's headers couldn't be read")
	}
	cfg := webhookRequestConfig{Method: d.Method, URL: d.Url, Params: parseParams(d.QueryParams), Headers: headers, Body: d.BodyTemplate}
	method, target, body, header, err := cfg.render(d.Payload)
	if err != nil {
		return 0, err
	}
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return 0, err
	}
	req.Header = header
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", "Aduana-Webhooks/1")
	}
	req.Header.Set("X-Aduana-Event", d.Event)
	req.Header.Set("X-Aduana-Delivery", d.ID.String())
	req.Header.Set("X-Aduana-Timestamp", ts)
	req.Header.Set("X-Aduana-Signature", signWebhook(secret, ts, body))
	res, err := s.webhookHTTP.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // The URL may hold a token; the error needn't repeat it.
		}
		return 0, err
	}
	defer res.Body.Close()
	code := int32(res.StatusCode)
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return code, fmt.Errorf("the endpoint answered %s", res.Status)
	}
	return code, nil
}
