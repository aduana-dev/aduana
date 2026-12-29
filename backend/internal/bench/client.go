package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

const sessionCookie = "aduana_session"

// requestTimeout is when a request counts as failed. The web app has no timeout of its own,
// but nobody waits longer than this for a page.
const requestTimeout = 10 * time.Second

// caller is one identity talking to the API: a session cookie or a bearer token, the CSRF
// token, and the address it claims to come from.
type caller struct {
	base    string // http://localhost:18080
	hc      *http.Client
	session string
	csrf    string
	bearer  string
	ip      string
}

type apiError struct {
	Status int
	Body   string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("status %d: %s", e.Status, truncate(e.Body, 200))
}

func (c *caller) request(ctx context.Context, method, path string, body any) (*http.Request, error) {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.session != "" {
		req.Header.Set("Cookie", sessionCookie+"="+c.session)
	}
	if c.csrf != "" && method != http.MethodGet {
		req.Header.Set("X-CSRF-Token", c.csrf)
	}
	if c.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearer)
	}
	if c.ip != "" {
		req.Header.Set("X-Forwarded-For", c.ip)
	}
	return req, nil
}

// do sends a request to /api/v1 and reads the whole answer. A status of 400 or more is an
// *apiError.
func (c *caller) do(ctx context.Context, method, path string, body, out any) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := c.request(ctx, method, "/api/v1"+path, body)
	if err != nil {
		return err
	}
	res, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	if res.StatusCode >= 400 {
		return &apiError{Status: res.StatusCode, Body: string(raw)}
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func statusOf(err error) int {
	var e *apiError
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// signIn reads the CSRF token, as the web app does after sign-in.
func (c *caller) signIn(ctx context.Context) error {
	var me struct {
		CSRFToken string `json:"csrfToken"`
	}
	if err := c.do(ctx, "GET", "/auth/me", nil, &me); err != nil {
		return err
	}
	if me.CSRFToken == "" {
		return errors.New("/auth/me returned no CSRF token")
	}
	c.csrf = me.CSRFToken
	return nil
}
