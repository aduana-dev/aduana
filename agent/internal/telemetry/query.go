// Package telemetry runs the platform's queries against the ClickHouse this cluster writes
// its telemetry to. The platform may have no network path to that ClickHouse; the agent does.
package telemetry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	agentv1 "aduana/proto/agent/v1"
)

// Where the cluster bundle puts the store's address and logins.
const (
	Namespace  = "aduana-telemetry"
	SecretName = "aduana-telemetry-store"

	// MaxAnswer bounds one answer, which travels over the agent's single connection.
	MaxAnswer = 8 << 20
	timeout   = 30 * time.Second
)

// Client is how queries reach ClickHouse. The default trusts the system's certificates.
var Client = &http.Client{Timeout: timeout}

type store struct {
	address, database, user, password string
}

func load(ctx context.Context, cs kubernetes.Interface, asWriter bool) (store, error) {
	secret, err := cs.CoreV1().Secrets(Namespace).Get(ctx, SecretName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return store{}, errors.New("observability isn't set up on this cluster yet")
	}
	if err != nil {
		return store{}, fmt.Errorf("reading the store's settings: %w", err)
	}
	d := secret.Data
	s := store{address: string(d["address"]), database: string(d["database"]), user: string(d["read-user"]), password: string(d["read-password"])}
	if asWriter {
		s.user, s.password = string(d["write-user"]), string(d["write-password"])
	}
	if s.address == "" || s.database == "" || s.user == "" {
		return store{}, errors.New("the store's settings on this cluster are incomplete")
	}
	return s, nil
}

// Run executes one verified query and never fails: what went wrong is in the result.
func Run(ctx context.Context, cs kubernetes.Interface, p *agentv1.TelemetryQueryPayload) *agentv1.TelemetryResult {
	res := &agentv1.TelemetryResult{QueryId: p.QueryId}
	body, err := run(ctx, cs, p)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	res.Ok, res.Body = true, body
	return res
}

func run(ctx context.Context, cs kubernetes.Interface, p *agentv1.TelemetryQueryPayload) ([]byte, error) {
	// The collectors' login can create and insert, so it only ever runs the connection check.
	if p.AsWriter && strings.TrimSpace(p.Sql) != "SELECT 1" {
		return nil, errors.New("the write login only runs the connection check")
	}
	s, err := load(ctx, cs, p.AsWriter)
	if err != nil {
		return nil, err
	}
	params := url.Values{"database": {s.database}, "default_format": {"JSONCompact"}}
	for name, value := range p.Params {
		params.Set("param_"+name, value)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(s.address, "/")+"/?"+params.Encode(), strings.NewReader(p.Sql))
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-ClickHouse-User", s.user)
	req.Header.Set("X-ClickHouse-Key", s.password)
	resp, err := Client.Do(req)
	if err != nil {
		// The error names the address, which the operator needs, and never the password.
		return nil, fmt.Errorf("the cluster couldn't reach its ClickHouse: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxAnswer+1))
	if err != nil {
		return nil, fmt.Errorf("reading ClickHouse's answer: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(body))
		if len(msg) > 500 {
			msg = msg[:500]
		}
		return nil, fmt.Errorf("ClickHouse refused the query (%d): %s", resp.StatusCode, msg)
	}
	if len(body) > MaxAnswer {
		return nil, errors.New("the answer is too large; narrow the time range or the filters")
	}
	return body, nil
}
