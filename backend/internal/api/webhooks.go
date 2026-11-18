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
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/store"
)

// Project webhooks: outbound HTTP calls about a project's deploys. Deliveries are queued
// with the change that caused them and sent by RunWebhooks, signed with the webhook's
// secret and retried with backoff. They never hold a deploy up.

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

// webhookHTTP sends deliveries. It never follows redirects, and never dials link-local
// addresses, where clouds serve instance credentials.
var webhookHTTP = &http.Client{
	Timeout: webhookTimeout,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
	Transport: &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         (&net.Dialer{Timeout: 5 * time.Second, Control: refuseLinkLocal}).DialContext,
		TLSHandshakeTimeout: 5 * time.Second,
		MaxIdleConns:        20,
		IdleConnTimeout:     time.Minute,
	},
}

func refuseLinkLocal(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); ip != nil && linkLocal(ip) {
		return fmt.Errorf("webhooks can't call link-local address %s", host)
	}
	return nil
}

func linkLocal(ip net.IP) bool {
	return ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified()
}

func webhookAAD(id uuid.UUID) []byte { return aad("webhook-secret", id) }

// --- Configuration ---

type webhookRequest struct {
	Name           string      `json:"name"`
	URL            string      `json:"url"`
	Events         []string    `json:"events"`
	EnvironmentIDs []uuid.UUID `json:"environmentIds"` // Empty means every environment
	Enabled        *bool       `json:"enabled"`
	// How the URL is called. An empty method is POST; an empty body sends the event's JSON.
	Method  string          `json:"method"`
	Params  []webhookParam  `json:"params"`
	Headers []webhookHeader `json:"headers"`
	Body    string          `json:"body"`
}

type webhookView struct {
	ID             uuid.UUID       `json:"id"`
	Name           string          `json:"name"`
	URL            string          `json:"url"`
	Events         []string        `json:"events"`
	EnvironmentIDs []uuid.UUID     `json:"environmentIds"`
	Enabled        bool            `json:"enabled"`
	Method         string          `json:"method"`
	Params         []webhookParam  `json:"params"`
	Headers        []webhookHeader `json:"headers"` // Secret ones come without their value
	Body           string          `json:"body"`
	CreatedAt      time.Time       `json:"createdAt"`
	UpdatedAt      time.Time       `json:"updatedAt"`
	LastStatus     string          `json:"lastStatus"`
	// Secret is only ever sent when it's made: on create and on rotate.
	Secret string `json:"secret,omitempty"`
}

// validate checks a webhook's settings. previous are the headers saved before.
func (req *webhookRequest) validate(ctx context.Context, q *store.Queries, projectID uuid.UUID, previous []webhookHeader) error {
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > maxWebhookName {
		return badRequest(fmt.Sprintf("give the webhook a name of up to %d characters", maxWebhookName))
	}
	req.URL = strings.TrimSpace(req.URL)
	if err := validateWebhookURL(req.URL); err != nil {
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
	ids := []uuid.UUID{}
	for _, id := range req.EnvironmentIDs {
		if slices.Contains(ids, id) {
			continue
		}
		if _, err := q.GetEnvironment(ctx, store.GetEnvironmentParams{ID: id, ProjectID: projectID}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return badRequest("one of the environments isn't in this project")
			}
			return err
		}
		ids = append(ids, id)
	}
	req.EnvironmentIDs = ids
	if len(ids) == 0 {
		req.EnvironmentIDs = nil // Every environment, now and later
	}
	return nil
}

func validateWebhookURL(raw string) error {
	if raw == "" || len(raw) > maxURLLength {
		return badRequest("enter the URL to call")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return badRequest("the URL must start with http:// or https:// and name a host")
	}
	if ip := net.ParseIP(u.Hostname()); ip != nil && linkLocal(ip) {
		return badRequest("webhooks can't call link-local addresses")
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

func webhookHeadersAAD(id uuid.UUID) []byte { return aad("webhook-headers", id) }

// sealHeaders encrypts a webhook's headers. None seal to nothing.
func (s *Server) sealHeaders(id uuid.UUID, hs []webhookHeader) ([]byte, []byte, error) {
	if len(hs) == 0 {
		return nil, nil, nil
	}
	raw, err := json.Marshal(hs)
	if err != nil {
		return nil, nil, err
	}
	return s.keys.EncryptSecret(raw, webhookHeadersAAD(id))
}

func (s *Server) openHeaders(id uuid.UUID, cipher, dek []byte) ([]webhookHeader, error) {
	hs := []webhookHeader{}
	if len(cipher) == 0 {
		return hs, nil
	}
	raw, err := s.keys.DecryptSecret(cipher, dek, webhookHeadersAAD(id))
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
	ids := w.EnvironmentIds
	if ids == nil {
		ids = []uuid.UUID{}
	}
	hs, err := s.openHeaders(w.ID, w.HeadersCipher, w.HeadersDek)
	if err != nil {
		return webhookView{}, err
	}
	return webhookView{ID: w.ID, Name: w.Name, URL: w.Url, Events: w.Events, EnvironmentIDs: ids, Enabled: w.Enabled,
		Method: w.Method, Params: parseParams(w.QueryParams), Headers: headerViews(hs), Body: w.BodyTemplate,
		CreatedAt: w.CreatedAt, UpdatedAt: w.UpdatedAt, LastStatus: w.LastStatus}, nil
}

func (s *Server) listWebhooks(w http.ResponseWriter, r *http.Request) {
	projectID, err := projectIDFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	rows, err := s.q.ListWebhooks(r.Context(), projectID)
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
	projectID, err := projectIDFrom(r)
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
	ev := audit.Event{Action: "webhook.create", TargetType: "webhook", TargetID: id.String(), ProjectID: &projectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		if err := req.validate(ctx, q, projectID, nil); err != nil {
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
			ID: id, ProjectID: projectID, Name: req.Name, Url: req.URL, SecretCipher: cipher, SecretDek: dek,
			Method: req.Method, QueryParams: params, BodyTemplate: req.Body, HeadersCipher: hCipher, HeadersDek: hDek,
			Events: req.Events, EnvironmentIds: req.EnvironmentIDs, Enabled: enabled, CreatedBy: &by,
		}); err != nil {
			return err
		}
		ev.Changes = webhookChanges(req, enabled)
		view, err = s.webhookView(ctx, q, projectID, id)
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	view.Secret = secret
	writeJSON(w, http.StatusCreated, view)
}

func webhookChanges(req webhookRequest, enabled bool) map[string]any {
	envs := req.EnvironmentIDs
	if envs == nil {
		envs = []uuid.UUID{}
	}
	// Header and parameter values can be credentials: only their names are recorded.
	headers := []map[string]any{}
	for _, h := range req.Headers {
		headers = append(headers, map[string]any{"name": h.Name, "secret": h.Secret})
	}
	params := []string{}
	for _, p := range req.Params {
		params = append(params, p.Name)
	}
	return map[string]any{"name": req.Name, "url": redactURL(req.URL), "events": req.Events, "environmentIds": envs, "enabled": enabled,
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

func (s *Server) webhookView(ctx context.Context, q *store.Queries, projectID, id uuid.UUID) (webhookView, error) {
	rows, err := q.ListWebhooks(ctx, projectID)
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
	projectID, id, err := webhookIDs(r)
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
	ev := audit.Event{Action: "webhook.update", TargetType: "webhook", TargetID: id.String(), ProjectID: &projectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		current, err := q.GetWebhook(ctx, store.GetWebhookParams{ID: id, ProjectID: projectID})
		if err != nil {
			return err
		}
		previous, err := s.openHeaders(id, current.HeadersCipher, current.HeadersDek)
		if err != nil {
			return err
		}
		if err := req.validate(ctx, q, projectID, previous); err != nil {
			return err
		}
		enabled := current.Enabled
		if req.Enabled != nil {
			enabled = *req.Enabled
		}
		hCipher, hDek, err := s.sealHeaders(id, req.Headers)
		if err != nil {
			return err
		}
		params, err := json.Marshal(req.Params)
		if err != nil {
			return err
		}
		if _, err := q.UpdateWebhook(ctx, store.UpdateWebhookParams{
			ID: id, ProjectID: projectID, Name: req.Name, Url: req.URL, Events: req.Events, EnvironmentIds: req.EnvironmentIDs, Enabled: enabled,
			Method: req.Method, QueryParams: params, BodyTemplate: req.Body, HeadersCipher: hCipher, HeadersDek: hDek,
		}); err != nil {
			return err
		}
		ev.Changes = webhookChanges(req, enabled)
		view, err = s.webhookView(ctx, q, projectID, id)
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) deleteWebhook(w http.ResponseWriter, r *http.Request) {
	projectID, id, err := webhookIDs(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "webhook.delete", TargetType: "webhook", TargetID: id.String(), ProjectID: &projectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		current, err := q.GetWebhook(ctx, store.GetWebhookParams{ID: id, ProjectID: projectID})
		if err != nil {
			return err
		}
		ev.Changes = map[string]any{"name": current.Name}
		_, err = q.DeleteWebhook(ctx, store.DeleteWebhookParams{ID: id, ProjectID: projectID})
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) rotateWebhookSecret(w http.ResponseWriter, r *http.Request) {
	projectID, id, err := webhookIDs(r)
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
	cipher, dek, err := s.keys.EncryptSecret([]byte(secret), webhookAAD(id))
	if err != nil {
		s.internal(w, r, err)
		return
	}
	var view webhookView
	ev := audit.Event{Action: "webhook.rotate_secret", TargetType: "webhook", TargetID: id.String(), ProjectID: &projectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		n, err := q.SetWebhookSecret(ctx, store.SetWebhookSecretParams{ID: id, ProjectID: projectID, SecretCipher: cipher, SecretDek: dek})
		if err != nil {
			return err
		}
		if n == 0 {
			return errNotFound
		}
		view, err = s.webhookView(ctx, q, projectID, id)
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
	projectID, id, err := webhookIDs(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	var delivery uuid.UUID
	ev := audit.Event{Action: "webhook.test", TargetType: "webhook", TargetID: id.String(), ProjectID: &projectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		hook, err := q.GetWebhook(ctx, store.GetWebhookParams{ID: id, ProjectID: projectID})
		if err != nil {
			return err
		}
		project, err := q.GetProject(ctx, projectID)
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
	projectID, id, err := webhookIDs(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	if _, err := s.q.GetWebhook(ctx, store.GetWebhookParams{ID: id, ProjectID: projectID}); err != nil {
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
	projectID, id, err := webhookIDs(r)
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
	ev := audit.Event{Action: "webhook.redeliver", TargetType: "webhook", TargetID: id.String(), ProjectID: &projectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		if _, err := q.GetWebhook(ctx, store.GetWebhookParams{ID: id, ProjectID: projectID}); err != nil {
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

func webhookIDs(r *http.Request) (uuid.UUID, uuid.UUID, error) {
	projectID, err := projectIDFrom(r)
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	id, err := pathUUID(r, "webhookID")
	return projectID, id, err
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
			s.deliverWebhooks(ctx)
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
				slog.Error("webhooks: claiming", "error", err)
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
					slog.Error("webhooks: recording delivery", "delivery", d.ID, "error", err)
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
	code, sendErr := s.send(ctx, d)
	if ctx.Err() != nil {
		return nil // The lease runs out and the delivery is tried again.
	}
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
	secret, err := s.keys.DecryptSecret(d.SecretCipher, d.SecretDek, webhookAAD(d.WebhookID))
	if err != nil {
		return 0, errors.New("the webhook's secret couldn't be read")
	}
	headers, err := s.openHeaders(d.WebhookID, d.HeadersCipher, d.HeadersDek)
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
	res, err := webhookHTTP.Do(req)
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
