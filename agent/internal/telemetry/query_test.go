package telemetry

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	agentv1 "aduana/proto/agent/v1"
)

func storeSecret(address string) *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: Namespace, Name: SecretName}, Data: map[string][]byte{
		"address": []byte(address), "database": []byte("obs_dev"),
		"read-user": []byte("reader"), "read-password": []byte("r-secret"),
		"write-user": []byte("writer"), "write-password": []byte("w-secret"),
	}}
}

func TestRunsTheQueryWithTheReadLogin(t *testing.T) {
	var gotUser, gotKey, gotSQL, gotQuery string
	ch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUser, gotKey, gotQuery = r.Header.Get("X-ClickHouse-User"), r.Header.Get("X-ClickHouse-Key"), r.URL.RawQuery
		body, _ := io.ReadAll(r.Body)
		gotSQL = string(body)
		if strings.Contains(gotSQL, "nope") {
			http.Error(w, "Code: 60. DB::Exception: Unknown table", http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"data":[[1]]}`))
	}))
	defer ch.Close()
	cs := fake.NewSimpleClientset(storeSecret(ch.URL + "/"))
	ctx := context.Background()

	res := Run(ctx, cs, &agentv1.TelemetryQueryPayload{QueryId: "q1", Sql: "SELECT count() FROM otel_logs WHERE ServiceName = {app:String}", Params: map[string]string{"app": "a b&c"}})
	if !res.Ok || res.QueryId != "q1" || string(res.Body) != `{"data":[[1]]}` {
		t.Fatalf("result: %+v", res)
	}
	if gotUser != "reader" || gotKey != "r-secret" || !strings.Contains(gotSQL, "{app:String}") {
		t.Fatalf("sent as %s/%s: %s", gotUser, gotKey, gotSQL)
	}
	for _, want := range []string{"database=obs_dev", "default_format=JSONCompact", "param_app=a+b%26c"} {
		if !strings.Contains(gotQuery, want) {
			t.Errorf("URL lacks %s: %s", want, gotQuery)
		}
	}

	// ClickHouse's refusal comes back in words, without the password.
	res = Run(ctx, cs, &agentv1.TelemetryQueryPayload{QueryId: "q2", Sql: "SELECT * FROM nope"})
	if res.Ok || !strings.Contains(res.Error, "Unknown table") || strings.Contains(res.Error, "r-secret") {
		t.Fatalf("refusal: %+v", res)
	}

	// The write login checks the connection and nothing else.
	res = Run(ctx, cs, &agentv1.TelemetryQueryPayload{Sql: "SELECT 1", AsWriter: true})
	if !res.Ok || gotUser != "writer" || gotKey != "w-secret" {
		t.Fatalf("connection check as writer: %+v as %s", res, gotUser)
	}
	if res = Run(ctx, cs, &agentv1.TelemetryQueryPayload{Sql: "DROP TABLE otel_logs", AsWriter: true}); res.Ok {
		t.Fatal("the write login ran something other than the connection check")
	}
}

func TestSaysWhenTheClusterHasNoStoreOrCannotReachIt(t *testing.T) {
	ctx := context.Background()
	res := Run(ctx, fake.NewSimpleClientset(), &agentv1.TelemetryQueryPayload{Sql: "SELECT 1"})
	if res.Ok || !strings.Contains(res.Error, "isn't set up") {
		t.Fatalf("no secret: %+v", res)
	}
	res = Run(ctx, fake.NewSimpleClientset(storeSecret("http://127.0.0.1:1")), &agentv1.TelemetryQueryPayload{Sql: "SELECT 1"})
	if res.Ok || !strings.Contains(res.Error, "couldn't reach") || strings.Contains(res.Error, "r-secret") {
		t.Fatalf("unreachable: %+v", res)
	}
}
