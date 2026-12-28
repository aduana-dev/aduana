package gitprovider

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// GitHub answers 422, not 404, when asked for the commit of a branch that doesn't exist.
func TestGitHubMissingBranchIsNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"message":"No commit found for SHA: relase"}`))
	}))
	defer srv.Close()
	p, err := New("github", srv.URL, Auth{Token: "t"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.LatestCommit(context.Background(), "acme/web", "relase"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
}
