package imagewatch

import "testing"

func TestNormalizeAddress(t *testing.T) {
	good := map[string]string{
		"ghcr.io":                         "ghcr.io",
		"https://Nexus.corp:8443/team-a/": "nexus.corp:8443/team-a",
		"docker.io/acme":                  "index.docker.io/acme",
		"registry-1.docker.io":            "index.docker.io",
		"123456789012.dkr.ecr.eu-west-1.amazonaws.com": "123456789012.dkr.ecr.eu-west-1.amazonaws.com",
		"localhost:5000": "localhost:5000",
	}
	for in, want := range good {
		if got, err := NormalizeAddress(in); err != nil || got != want {
			t.Errorf("NormalizeAddress(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "nexus", "nexus.corp/Team A", "a b.com", "ghcr.io/x//y"} {
		if got, err := NormalizeAddress(in); err == nil {
			t.Errorf("NormalizeAddress(%q) = %q, want an error", in, got)
		}
	}
}

func TestMatching(t *testing.T) {
	canon := func(image string) string {
		c, err := CanonicalImage(image)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	if c := canon("nginx:1.25"); c != "index.docker.io/library/nginx" {
		t.Fatalf("canonical: %s", c)
	}
	if c := canon("nexus.corp:8443/team-a/api@sha256:" + "a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90"); c != "nexus.corp:8443/team-a/api" {
		t.Fatalf("canonical with digest: %s", c)
	}
	addresses := []string{"nexus.corp:8443", "nexus.corp:8443/team-a", "index.docker.io/acme"}
	cases := map[string]int{
		"nexus.corp:8443/team-a/api:1.0": 1,  // The narrower address wins
		"nexus.corp:8443/team-ab/api:1":  0,  // A shared prefix isn't a parent path
		"acme/web:2":                     2,  // Docker Hub, short form
		"docker.io/other/web:2":          -1, // Another Docker Hub namespace
		"ghcr.io/acme/web:1":             -1,
	}
	for image, want := range cases {
		if got := Best(addresses, canon(image)); got != want {
			t.Errorf("Best for %s = %d, want %d", image, got, want)
		}
	}
}
