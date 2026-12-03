package gitprovider

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestSummarize(t *testing.T) {
	ok, wait, bad := Check{State: CheckSuccess}, Check{State: CheckPending}, Check{State: CheckFailure}
	for _, c := range []struct {
		checks []Check
		want   CIState
	}{
		{nil, CINone},
		{[]Check{ok}, CISuccess},
		{[]Check{ok, ok}, CISuccess},
		{[]Check{ok, wait}, CIPending},
		{[]Check{wait, bad}, CIFailure},
		{[]Check{bad, ok}, CIFailure},
		{[]Check{{State: "odd"}}, CIPending},
	} {
		if got := Summarize(c.checks); got != c.want {
			t.Errorf("%v: got %s, want %s", c.checks, got, c.want)
		}
	}
}

func serve(t *testing.T, routes map[string]string) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(401)
			return
		}
		body, ok := routes[r.URL.RequestURI()]
		if !ok {
			t.Logf("unexpected request %s", r.URL.RequestURI())
			w.WriteHeader(404)
			return
		}
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestBitbucketCommitChecks(t *testing.T) {
	// Shapes follow RestBuildStatus in the Bitbucket Data Center 9.4 OpenAPI file.
	base := serve(t, map[string]string{
		"/rest/build-status/latest/commits/abc?limit=100&orderBy=NEWEST": `{"isLastPage":true,"values":[
			{"key":"unit","name":"Unit tests","state":"SUCCESSFUL","url":"https://ci/1"},
			{"key":"lint","state":"INPROGRESS","url":"https://ci/2"},
			{"key":"unit","name":"Unit tests","state":"FAILED","url":"https://ci/0"},
			{"key":"e2e","name":"E2E","state":"CANCELLED","url":"https://ci/3"},
			{"key":"x","name":"X","state":"UNKNOWN","url":""}]}`,
	})
	p, _ := New("bitbucket_dc", base, Auth{Token: "tok"}, false)
	got, err := p.CommitChecks(context.Background(), "SHOP/web", "abc")
	if err != nil {
		t.Fatal(err)
	}
	want := []Check{
		{"Unit tests", CheckSuccess, "https://ci/1"}, // The newest status per key wins
		{"lint", CheckPending, "https://ci/2"},
		{"E2E", CheckFailure, "https://ci/3"},
		{"X", CheckPending, ""},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestGitHubCommitChecks(t *testing.T) {
	base := serve(t, map[string]string{
		"/repos/acme/web/commits/abc/status?per_page=100": `{"state":"pending","total_count":2,"statuses":[
			{"context":"ci/jenkins","state":"success","target_url":"https://j/1"},
			{"context":"ci/other","state":"error","target_url":""}]}`,
		"/repos/acme/web/commits/abc/check-runs?per_page=100&filter=latest": `{"total_count":4,"check_runs":[
			{"name":"build","status":"completed","conclusion":"success","html_url":"https://gh/1"},
			{"name":"docs","status":"completed","conclusion":"skipped","html_url":"https://gh/2"},
			{"name":"test","status":"in_progress","conclusion":null,"html_url":"https://gh/3"},
			{"name":"lint","status":"completed","conclusion":"timed_out","html_url":"https://gh/4"}]}`,
		"/repos/acme/web/commits/none/status?per_page=100":                   `{"state":"pending","total_count":0,"statuses":[]}`,
		"/repos/acme/web/commits/none/check-runs?per_page=100&filter=latest": `{"total_count":0,"check_runs":[]}`,
	})
	p, _ := New("github", base, Auth{Token: "tok"}, false)
	got, err := p.CommitChecks(context.Background(), "acme/web", "abc")
	if err != nil {
		t.Fatal(err)
	}
	want := []Check{
		{"ci/jenkins", CheckSuccess, "https://j/1"},
		{"ci/other", CheckFailure, ""},
		{"build", CheckSuccess, "https://gh/1"},
		{"docs", CheckSuccess, "https://gh/2"},
		{"test", CheckPending, "https://gh/3"},
		{"lint", CheckFailure, "https://gh/4"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
	// No statuses and no check runs is nothing reported, not pending.
	none, err := p.CommitChecks(context.Background(), "acme/web", "none")
	if err != nil || Summarize(none) != CINone {
		t.Fatalf("got %+v, %v", none, err)
	}
}
