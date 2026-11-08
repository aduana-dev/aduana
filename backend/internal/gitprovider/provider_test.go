package gitprovider

import "testing"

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
