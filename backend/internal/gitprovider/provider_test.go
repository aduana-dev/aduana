package gitprovider

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestRepoFromURL(t *testing.T) {
	for _, c := range []struct{ kind, base, in, want string }{
		{"bitbucket_dc", "https://bb.example.com", "https://bb.example.com/scm/SHOP/web.git", "SHOP/web"},
		{"bitbucket_dc", "https://bb.example.com", "https://user@bb.example.com/scm/shop/web.git", "shop/web"},
		{"bitbucket_dc", "https://bb.example.com", "ssh://git@bb.example.com:7999/shop/web.git", "shop/web"},
		{"bitbucket_dc", "https://bb.example.com", "https://bb.example.com/projects/SHOP/repos/web/browse", "SHOP/web"},
		{"bitbucket_dc", "https://bb.example.com/bitbucket", "https://bb.example.com/bitbucket/scm/SHOP/web.git", "SHOP/web"},
		{"github", "https://api.github.com", "https://github.com/acme/web.git", "acme/web"},
		{"github", "https://api.github.com", "git@github.com:acme/web.git", "acme/web"},
	} {
		got, err := RepoFromURL(c.kind, c.base, c.in)
		if err != nil || got != c.want {
			t.Errorf("%s: got %q, %v", c.in, got, err)
		}
	}
	for _, bad := range []string{"https://evil.example.com/scm/SHOP/web.git", "SHOP/web", "https://bb.example.com/", "https://bb.example.com/scm/a/b/c.git"} {
		if got, err := RepoFromURL("bitbucket_dc", "https://bb.example.com", bad); err == nil {
			t.Errorf("%s accepted as %q", bad, got)
		}
	}
}

// A connection without a token reads anonymously: no Authorization header, a check that
// works without one, and no writes.
func TestAnonymousProvider(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("%s sent an Authorization header", r.URL.Path)
		}
		paths = append(paths, r.Method+" "+r.URL.Path)
		_, _ = w.Write([]byte(`{"default_branch":"main","clone_url":"https://github.com/acme/web.git"}`))
	}))
	defer srv.Close()
	p, err := New("github", srv.URL, Auth{}, false)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := p.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if info, err := p.Repo(ctx, "acme/web"); err != nil || info.DefaultBranch != "main" {
		t.Fatalf("repo: %+v, %v", info, err)
	}
	if _, err := p.Owners(ctx); !errors.Is(err, ErrNoToken) {
		t.Fatalf("owners: %v", err)
	}
	if _, _, err := p.UpsertPRComment(ctx, "acme/web", 1, "", 0, "hi"); !errors.Is(err, ErrNoToken) {
		t.Fatalf("comment: %v", err)
	}
	want := []string{"GET /rate_limit", "GET /repos/acme/web"}
	if !slices.Equal(paths, want) {
		t.Fatalf("calls: %v, want %v", paths, want)
	}

	bb, _ := New("bitbucket_dc", srv.URL, Auth{}, false)
	paths = nil
	if _, err := bb.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(paths, []string{"GET /rest/api/latest/application-properties"}) {
		t.Fatalf("bitbucket check calls: %v", paths)
	}
}
