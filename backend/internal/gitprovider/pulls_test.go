package gitprovider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGitHubOpenPullRequests(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/web/pulls" || r.URL.Query().Get("base") != "main" || r.URL.Query().Get("state") != "open" {
			w.WriteHeader(404)
			return
		}
		if r.URL.Query().Get("page") != "1" {
			fmt.Fprint(w, `[]`)
			return
		}
		fmt.Fprint(w, `[
		  {"number":1,"title":"Ready","html_url":"https://github.com/acme/web/pull/1","draft":false,"user":{"login":"ana","type":"User"},"head":{"ref":"feature","sha":"aaa","repo":{"full_name":"acme/web"}}},
		  {"number":2,"title":"Draft","html_url":"u","draft":true,"user":{"login":"ana","type":"User"},"head":{"ref":"wip","sha":"bbb","repo":{"full_name":"acme/web"}}},
		  {"number":3,"title":"Bump","html_url":"u","draft":false,"user":{"login":"dependabot[bot]","type":"Bot"},"head":{"ref":"deps","sha":"ccc","repo":{"full_name":"acme/web"}}},
		  {"number":4,"title":"Fork","html_url":"u","draft":false,"user":{"login":"eve","type":"User"},"head":{"ref":"main","sha":"ddd","repo":{"full_name":"eve/web"}}},
		  {"number":5,"title":"Gone fork","html_url":"u","draft":false,"user":{"login":"eve","type":"User"},"head":{"ref":"x","sha":"eee","repo":null}}
		]`)
	}))
	defer srv.Close()
	p, _ := New("github", srv.URL, Auth{Token: "t"}, false)
	prs, err := p.OpenPullRequests(context.Background(), "acme/web", "main")
	if err != nil {
		t.Fatal(err)
	}
	if len(prs) != 5 {
		t.Fatalf("got %d", len(prs))
	}
	want := []PullRequest{
		{Number: 1, Title: "Ready", URL: "https://github.com/acme/web/pull/1", Author: "ana", HeadBranch: "feature", HeadSHA: "aaa"},
		{Number: 2, Title: "Draft", URL: "u", Author: "ana", Draft: true, HeadBranch: "wip", HeadSHA: "bbb"},
		{Number: 3, Title: "Bump", URL: "u", Author: "dependabot[bot]", AuthorIsBot: true, HeadBranch: "deps", HeadSHA: "ccc"},
		{Number: 4, Title: "Fork", URL: "u", Author: "eve", FromFork: true, HeadBranch: "main", HeadSHA: "ddd"},
		{Number: 5, Title: "Gone fork", URL: "u", Author: "eve", FromFork: true, HeadBranch: "x", HeadSHA: "eee"},
	}
	for i := range want {
		if prs[i] != want[i] {
			t.Errorf("%d: got %+v, want %+v", i, prs[i], want[i])
		}
	}
}

func TestBitbucketOpenPullRequestsPages(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/rest/api/latest/projects/SHOP/repos/web/pull-requests" || q.Get("at") != "refs/heads/main" || q.Get("state") != "OPEN" || q.Get("direction") != "INCOMING" {
			w.WriteHeader(404)
			return
		}
		pr := func(id int, user, kind, project string, draft bool) string {
			return fmt.Sprintf(`{"id":%d,"title":"PR %d","draft":%t,"author":{"user":{"name":%q,"slug":%q,"type":%q}},
			  "fromRef":{"displayId":"b%d","latestCommit":"c%d","repository":{"slug":"web","project":{"key":%q}}},
			  "links":{"self":[{"href":"https://bb/pr/%d"}]}}`, id, id, draft, user, user, kind, id, id, project, id)
		}
		if q.Get("start") == "0" {
			fmt.Fprintf(w, `{"values":[%s,%s],"isLastPage":false,"nextPageStart":2}`, pr(7, "ana", "NORMAL", "shop", false), pr(8, "renovate", "SERVICE", "SHOP", false))
			return
		}
		fmt.Fprintf(w, `{"values":[%s,%s],"isLastPage":true}`, pr(9, "eve", "NORMAL", "~EVE", false), pr(10, "ana", "NORMAL", "SHOP", true))
	}))
	defer srv.Close()
	p, _ := New("bitbucket_dc", srv.URL, Auth{Token: "t"}, false)
	prs, err := p.OpenPullRequests(context.Background(), "SHOP/web", "main")
	if err != nil {
		t.Fatal(err)
	}
	if len(prs) != 4 {
		t.Fatalf("got %+v", prs)
	}
	if prs[0].FromFork || prs[0].AuthorIsBot || prs[0].HeadBranch != "b7" || prs[0].HeadSHA != "c7" || prs[0].URL != "https://bb/pr/7" {
		t.Errorf("same-repo PR: %+v", prs[0])
	}
	if !prs[1].AuthorIsBot {
		t.Errorf("service user: %+v", prs[1])
	}
	if !prs[2].FromFork {
		t.Errorf("personal fork: %+v", prs[2])
	}
	if !prs[3].Draft {
		t.Errorf("draft: %+v", prs[3])
	}
}

func TestPRCommentsAreEditedInPlace(t *testing.T) {
	var log []string
	bb := map[string]int{} // Comment ID to version
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		log = append(log, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == "POST" && r.URL.Path == "/repos/acme/web/issues/4/comments":
			fmt.Fprint(w, `{"id":99}`)
		case r.Method == "PATCH" && r.URL.Path == "/repos/acme/web/issues/comments/99":
			fmt.Fprint(w, `{"id":99}`)
		case r.Method == "PATCH":
			w.WriteHeader(404)
		case r.Method == "POST" && r.URL.Path == "/rest/api/latest/projects/SHOP/repos/web/pull-requests/4/comments":
			bb["5"] = 0
			fmt.Fprint(w, `{"id":5,"version":0}`)
		case r.Method == "PUT" && strings.HasSuffix(r.URL.Path, "/comments/5"):
			if int(body["version"].(float64)) != bb["5"] {
				w.WriteHeader(409)
				return
			}
			bb["5"]++
			fmt.Fprintf(w, `{"id":5,"version":%d}`, bb["5"])
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/comments/5"):
			fmt.Fprintf(w, `{"id":5,"version":%d}`, bb["5"])
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	ctx := context.Background()

	gh, _ := New("github", srv.URL, Auth{Token: "t"}, false)
	id, _, err := gh.UpsertPRComment(ctx, "acme/web", 4, "", 0, "one")
	if err != nil || id != "99" {
		t.Fatalf("create: %q %v", id, err)
	}
	if id, _, err = gh.UpsertPRComment(ctx, "acme/web", 4, "99", 0, "two"); err != nil || id != "99" {
		t.Fatalf("edit: %q %v", id, err)
	}
	if id, _, err = gh.UpsertPRComment(ctx, "acme/web", 4, "12", 0, "three"); err != nil || id != "99" {
		t.Fatalf("a deleted comment is added again: %q %v", id, err)
	}

	b, _ := New("bitbucket_dc", srv.URL, Auth{Token: "t"}, false)
	id, v, err := b.UpsertPRComment(ctx, "SHOP/web", 4, "", 0, "one")
	if err != nil || id != "5" || v != 0 {
		t.Fatalf("create: %q %d %v", id, v, err)
	}
	if id, v, err = b.UpsertPRComment(ctx, "SHOP/web", 4, id, v, "two"); err != nil || v != 1 {
		t.Fatalf("edit: %q %d %v", id, v, err)
	}
	bb["5"] = 7 // Someone edited it meanwhile
	if id, v, err = b.UpsertPRComment(ctx, "SHOP/web", 4, id, v, "three"); err != nil || id != "5" || v != 8 {
		t.Fatalf("edit after someone else: %q %d %v", id, v, err)
	}
}
