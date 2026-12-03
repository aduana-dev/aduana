package gitprovider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBitbucketListsAProjectsRepos(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rest/api/latest/projects/SHOP/repos" {
			w.WriteHeader(404)
			return
		}
		// Two pages, as Bitbucket pages them.
		if r.URL.Query().Get("start") == "0" {
			fmt.Fprint(w, `{"values":[{"slug":"web","name":"Web","public":false,"project":{"key":"SHOP"}}],"isLastPage":false,"nextPageStart":1}`)
			return
		}
		fmt.Fprint(w, `{"values":[{"slug":"docs","name":"Docs","public":true,"project":{"key":"SHOP"}}],"isLastPage":true}`)
	}))
	defer srv.Close()
	ctx := context.Background()
	p, _ := New("bitbucket_dc", srv.URL, Auth{Token: "t"}, false)
	repos, err := p.Repos(ctx, "SHOP")
	want := []RepoRef{{Path: "SHOP/web", Owner: "SHOP", Name: "Web", Private: true}, {Path: "SHOP/docs", Owner: "SHOP", Name: "Docs"}}
	if err != nil || fmt.Sprint(repos) != fmt.Sprint(want) {
		t.Fatalf("repos: %+v, %v", repos, err)
	}
	if _, err := p.Repos(ctx, ""); err == nil {
		t.Fatal("listed without a project")
	}
	anon, _ := New("bitbucket_dc", srv.URL, Auth{}, false)
	if _, err := anon.Repos(ctx, "SHOP"); !errors.Is(err, ErrNoToken) {
		t.Fatalf("anonymous: %v", err)
	}
}

func TestGitHubTokenListsItsUsersRepos(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user/repos" || r.Header.Get("Authorization") != "Bearer t" {
			w.WriteHeader(404)
			return
		}
		fmt.Fprint(w, `[{"full_name":"acme/web","name":"web","private":true,"default_branch":"main","owner":{"login":"acme"}},
			{"full_name":"ana/dots","name":"dots","default_branch":"main","owner":{"login":"ana"}}]`)
	}))
	defer srv.Close()
	p, _ := New("github", srv.URL, Auth{Token: "t"}, false)
	repos, err := p.Repos(context.Background(), "ACME")
	if err != nil || len(repos) != 1 || repos[0].Path != "acme/web" || !repos[0].Private || repos[0].DefaultBranch != "main" {
		t.Fatalf("repos: %+v, %v", repos, err)
	}
}
