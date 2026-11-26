package imagewatch

import (
	"errors"
	"regexp"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
)

// dockerHub is how Docker Hub's host is written in canonical image names.
const dockerHub = "index.docker.io"

var (
	addressHost = regexp.MustCompile(`^[a-z0-9.-]+(:[0-9]+)?$`)
	addressPath = regexp.MustCompile(`^[a-z0-9._-]+(/[a-z0-9._-]+)*$`)
)

// NormalizeAddress turns what someone typed for a registry source, such as
// "https://Nexus.corp:8443/team-a/" or "docker.io/acme", into the form images are matched
// against: lowercase host and optional path, with Docker Hub always as index.docker.io.
func NormalizeAddress(address string) (string, error) {
	a := strings.ToLower(strings.TrimSpace(address))
	a = strings.TrimPrefix(strings.TrimPrefix(a, "https://"), "http://")
	a = strings.Trim(a, "/")
	host, path, _ := strings.Cut(a, "/")
	if !addressHost.MatchString(host) || !strings.ContainsAny(host, ".:") && host != "localhost" {
		return "", errors.New("enter the registry's host, such as ghcr.io or nexus.example.com:8443, optionally followed by a path")
	}
	if path != "" && !addressPath.MatchString(path) {
		return "", errors.New("the path after the host can only have lowercase letters, digits, dots, dashes, underscores and slashes")
	}
	switch host {
	case "docker.io", "registry-1.docker.io", "registry.hub.docker.com":
		host = dockerHub
	}
	if path == "" {
		return host, nil
	}
	return host + "/" + path, nil
}

// CanonicalImage is an image's full repository name, such as index.docker.io/library/nginx
// for "nginx:1.25", without its tag or digest.
func CanonicalImage(image string) (string, error) {
	ref, err := name.ParseReference(image)
	if err != nil {
		return "", err
	}
	repo := ref.Context()
	return strings.ToLower(repo.RegistryStr()) + "/" + repo.RepositoryStr(), nil
}

// Covers says whether a normalized address applies to a canonical image name. An address
// covers its own path and everything under it, never a sibling that shares a prefix.
func Covers(address, canonical string) bool {
	return canonical == address || strings.HasPrefix(canonical, address+"/")
}

// Best picks the address that covers an image most narrowly, or -1 when none does.
func Best(addresses []string, canonical string) int {
	best := -1
	for i, a := range addresses {
		if Covers(a, canonical) && (best < 0 || len(a) > len(addresses[best])) {
			best = i
		}
	}
	return best
}

// AddressHost is the registry host of a normalized address.
func AddressHost(address string) string {
	host, _, _ := strings.Cut(address, "/")
	return host
}

// DockerConfigKeys are the keys a pull secret lists for an address. The kubelet matches
// images against them by host and path prefix; Docker Hub also goes by its legacy key.
func DockerConfigKeys(address string) []string {
	host, path, _ := strings.Cut(address, "/")
	if host != dockerHub {
		return []string{address}
	}
	if path == "" {
		return []string{"https://index.docker.io/v1/", "docker.io", dockerHub}
	}
	return []string{"docker.io/" + path, dockerHub + "/" + path}
}

// DisplayHost is a registry host as people write it: Docker Hub is docker.io.
func DisplayHost(host string) string {
	if host == dockerHub {
		return "docker.io"
	}
	return host
}

// Parts are the pieces of an image reference as someone typed it.
type Parts struct {
	Host       string // Registry host, as DisplayHost writes it
	Repository string // Without the host, such as library/nginx
	Tag        string // "latest" when the image names neither a tag nor a digest
	Digest     string // sha256:… when the image is pinned
}

// Split reads an image reference into its parts.
func Split(image string) (Parts, error) {
	base, digest, _ := strings.Cut(strings.TrimSpace(image), "@")
	t, err := name.NewTag(base)
	if err != nil {
		return Parts{}, err
	}
	p := Parts{Host: DisplayHost(strings.ToLower(t.RegistryStr())), Repository: t.RepositoryStr(), Tag: t.TagStr(), Digest: digest}
	if digest != "" && strings.LastIndex(base, ":") <= strings.LastIndex(base, "/") {
		p.Tag = "" // Pinned without a tag
	}
	return p, nil
}
