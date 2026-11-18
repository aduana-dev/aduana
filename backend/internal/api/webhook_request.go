package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"
)

// What a webhook sends: its method, query parameters, headers and body. Params, header
// values and the body may hold placeholders such as {{app.name}}, filled in from the event
// when it's sent. Headers can be secret: their values are stored encrypted with the rest,
// sent with every call, and never shown again.

var webhookMethods = []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}

const (
	maxWebhookHeaders = 20
	maxWebhookParams  = 20
	maxHeaderValue    = 4096
	maxParamValue     = 2048
	maxBodyTemplate   = 16 << 10
)

type webhookHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	// Secret headers, such as Authorization or an API key, are never shown after saving.
	// Saving one with an empty value keeps the value it had.
	Secret bool `json:"secret"`
}

type webhookParam struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// webhookRequestConfig is how a webhook calls its URL.
type webhookRequestConfig struct {
	Method  string
	URL     string
	Params  []webhookParam
	Headers []webhookHeader
	Body    string
}

var (
	placeholderRE = regexp.MustCompile(`\{\{\s*([A-Za-z0-9_.]*)\s*\}\}`)
	headerNameRE  = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")
	// Headers the transport or the signature own.
	reservedHeaders = []string{"Host", "Content-Length", "Transfer-Encoding", "Connection", "Upgrade", "Te", "Trailer"}
)

// placeholders are what an event offers. Fields an event lacks, such as the commit of an
// image deploy, are empty.
var placeholders = []string{
	"payload", "event", "timestamp",
	"project", "project.id", "project.name", "project.slug",
	"environment", "environment.id", "environment.name",
	"app", "app.id", "app.name",
	"deploy", "deploy.id", "deploy.kind", "deploy.status", "deploy.revision", "deploy.image", "deploy.buildId",
	"deploy.commit", "deploy.commit.sha", "deploy.commit.message", "deploy.triggeredBy", "deploy.error",
	"deploy.startedAt", "deploy.finishedAt", "deploy.durationSeconds",
	"webhook", "webhook.id", "webhook.name",
}

func checkPlaceholders(field, s string) error {
	for _, m := range placeholderRE.FindAllStringSubmatch(s, -1) {
		if !slices.Contains(placeholders, m[1]) {
			return badRequest(fmt.Sprintf("%s uses {{%s}}, which isn't a placeholder webhooks know", field, m[1]))
		}
	}
	return nil
}

func validHeaderValue(v string) bool { return !strings.ContainsAny(v, "\r\n\x00") }

// validateRequestConfig checks how a webhook calls out. previous holds the headers saved
// before, whose secret values an empty value keeps.
func validateRequestConfig(c *webhookRequestConfig, previous []webhookHeader) error {
	c.Method = strings.ToUpper(strings.TrimSpace(c.Method))
	if c.Method == "" {
		c.Method = http.MethodPost
	}
	if !slices.Contains(webhookMethods, c.Method) {
		return badRequest("the method must be one of " + strings.Join(webhookMethods, ", "))
	}
	if len(c.Params) > maxWebhookParams {
		return badRequest(fmt.Sprintf("a webhook can have up to %d query parameters", maxWebhookParams))
	}
	params := []webhookParam{}
	for _, p := range c.Params {
		p.Name = strings.TrimSpace(p.Name)
		if p.Name == "" && p.Value == "" {
			continue
		}
		if p.Name == "" || len(p.Name) > 256 || len(p.Value) > maxParamValue {
			return badRequest("each query parameter needs a name, and values of up to 2048 characters")
		}
		if err := checkPlaceholders("query parameter "+p.Name, p.Value); err != nil {
			return err
		}
		params = append(params, p)
	}
	c.Params = params

	if len(c.Headers) > maxWebhookHeaders {
		return badRequest(fmt.Sprintf("a webhook can have up to %d headers", maxWebhookHeaders))
	}
	headers := []webhookHeader{}
	seen := map[string]bool{}
	for _, h := range c.Headers {
		h.Name = strings.TrimSpace(h.Name)
		if h.Name == "" && h.Value == "" {
			continue
		}
		canonical := http.CanonicalHeaderKey(h.Name)
		switch {
		case !headerNameRE.MatchString(h.Name):
			return badRequest(fmt.Sprintf("%q isn't a valid header name", h.Name))
		case slices.Contains(reservedHeaders, canonical) || strings.HasPrefix(canonical, "X-Aduana-"):
			return badRequest(fmt.Sprintf("the %s header is set by Aduana", canonical))
		case seen[canonical]:
			return badRequest(fmt.Sprintf("the %s header is listed twice", canonical))
		case len(h.Value) > maxHeaderValue || !validHeaderValue(h.Value):
			return badRequest(fmt.Sprintf("the %s header's value is too long or spans lines", canonical))
		}
		seen[canonical] = true
		if h.Secret && h.Value == "" {
			for _, p := range previous {
				if p.Secret && http.CanonicalHeaderKey(p.Name) == canonical {
					h.Value = p.Value
				}
			}
			if h.Value == "" {
				return badRequest(fmt.Sprintf("enter a value for the %s header", canonical))
			}
		}
		if err := checkPlaceholders("the "+canonical+" header", h.Value); err != nil {
			return err
		}
		headers = append(headers, h)
	}
	c.Headers = headers

	if len(c.Body) > maxBodyTemplate {
		return badRequest("the body can be up to 16 KB")
	}
	if strings.TrimSpace(c.Body) == "" {
		c.Body = ""
	}
	if c.Body != "" && c.Method == http.MethodGet {
		return badRequest("a GET request sends no body: use query parameters instead")
	}
	if err := checkPlaceholders("the body", c.Body); err != nil {
		return err
	}
	// Try it on a sample event, so a JSON body that wouldn't parse is caught now.
	sample, _ := json.Marshal(eventPayload{Event: eventPostDeploy, Project: webhookRef{ID: uuid.New(), Name: `Sample "project"`},
		Deploy: &deployPayload{ID: uuid.New(), Kind: kindDeploy, Status: runSucceeded, Error: "line one\nline \"two\""}})
	_, _, body, header, err := c.render(sample)
	if err != nil {
		return badRequest(err.Error())
	}
	if c.Body != "" && isJSON(header.Get("Content-Type")) && !json.Valid(body) {
		return badRequest("the body isn't valid JSON once filled in. Put string placeholders inside quotes, like \"{{app.name}}\"")
	}
	return nil
}

func isJSON(contentType string) bool { return strings.Contains(strings.ToLower(contentType), "json") }

// flatten lists every value of an event by its dotted path. Objects are there too, as JSON.
func flatten(prefix string, v any, out map[string]any) {
	if prefix != "" {
		out[prefix] = v
	}
	if m, ok := v.(map[string]any); ok {
		for k, child := range m {
			key := k
			if prefix != "" {
				key = prefix + "." + k
			}
			flatten(key, child, out)
		}
	}
}

// fill replaces placeholders in s with the event's values. In a JSON body, text is escaped
// to sit inside a JSON string, and objects are inserted as JSON.
func fill(s string, values map[string]any, jsonEscape bool) string {
	return placeholderRE.ReplaceAllStringFunc(s, func(m string) string {
		key := placeholderRE.FindStringSubmatch(m)[1]
		v, ok := values[key]
		if !ok || v == nil {
			return ""
		}
		switch t := v.(type) {
		case string:
			if jsonEscape {
				raw, _ := json.Marshal(t)
				return string(raw[1 : len(raw)-1])
			}
			return t
		default:
			raw, _ := json.Marshal(t)
			return string(raw)
		}
	})
}

// render builds the request for one event payload.
func (c webhookRequestConfig) render(payload []byte) (string, string, []byte, http.Header, error) {
	var event map[string]any
	d := json.NewDecoder(bytes.NewReader(payload))
	d.UseNumber()
	if err := d.Decode(&event); err != nil {
		return "", "", nil, nil, err
	}
	values := map[string]any{"payload": json.RawMessage(payload)}
	flatten("", event, values)

	header := http.Header{}
	for _, h := range c.Headers {
		v := fill(h.Value, values, false)
		if !validHeaderValue(v) {
			v = strings.NewReplacer("\r", " ", "\n", " ", "\x00", "").Replace(v)
		}
		header.Set(h.Name, v)
	}
	method := c.Method
	if method == "" {
		method = http.MethodPost
	}
	var body []byte
	if method != http.MethodGet {
		if header.Get("Content-Type") == "" {
			header.Set("Content-Type", "application/json")
		}
		if c.Body == "" {
			body = payload
		} else {
			body = []byte(fill(c.Body, values, isJSON(header.Get("Content-Type"))))
		}
	}
	u, err := url.Parse(c.URL)
	if err != nil {
		return "", "", nil, nil, fmt.Errorf("the URL isn't valid")
	}
	if len(c.Params) > 0 {
		q := u.Query()
		for _, p := range c.Params {
			q.Add(p.Name, fill(p.Value, values, false))
		}
		u.RawQuery = q.Encode()
	}
	return method, u.String(), body, header, nil
}

// headerViews shows headers with secret values left out.
func headerViews(hs []webhookHeader) []webhookHeader {
	out := make([]webhookHeader, 0, len(hs))
	for _, h := range hs {
		if h.Secret {
			h.Value = ""
		}
		out = append(out, h)
	}
	return out
}
