package build

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"

	agentv1 "aduana/proto/agent/v1"
)

// envTimeout bounds reading an image's configuration, which is one small download.
const envTimeout = 20 * time.Second

// maxEnvNames bounds what one scan reports.
const maxEnvNames = 200

// addEnv adds to a scan that succeeded what its image's configuration sets. A registry the
// agent can't read leaves the result as it is: the names only pick an app's icon.
func addEnv(ctx context.Context, r *agentv1.ScanResult, image string, dockerConfig []byte, insecure bool) *agentv1.ScanResult {
	if r.Phase != "succeeded" || ctx.Err() != nil {
		return r
	}
	names, err := readEnvNames(ctx, image, dockerConfig, insecure)
	if err != nil {
		slog.InfoContext(ctx, "an image's configuration couldn't be read, so its scan says less about what it runs", "scan", r.ScanId, "reason", registryReason(err))
		return r
	}
	r.ImageEnvNames, r.ImageEnvRead = names, true
	return r
}

// readEnvNames is EnvNames, except in tests of what's around it, which have no registry.
var readEnvNames = EnvNames

// registryReason says why a registry call failed without the address it called, which
// names the image.
func registryReason(err error) string {
	var answered *transport.Error
	if errors.As(err, &answered) {
		if len(answered.Errors) > 0 {
			return fmt.Sprintf("%d %s", answered.StatusCode, answered.Errors[0].Code)
		}
		return fmt.Sprintf("status %d", answered.StatusCode)
	}
	var called *url.Error
	if errors.As(err, &called) {
		return called.Err.Error()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timed out"
	}
	return "the image's name or its configuration couldn't be read"
}

// EnvNames reads the names of the environment variables an image's configuration sets,
// sorted. It never returns their values: people put secrets in them.
//
// The names tell what an image runs when its packages don't. A .NET app published as a
// single file has no package the scanner can list, but its base image sets
// DOTNET_RUNNING_IN_CONTAINER.
//
// dockerConfig is the Docker config with the image's pull credentials, as the scan's Job
// gets it. insecure allows a registry that serves plain HTTP or a certificate nobody signed.
func EnvNames(ctx context.Context, image string, dockerConfig []byte, insecure bool) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, envTimeout)
	defer cancel()
	var nameOpts []name.Option
	opts := []remote.Option{remote.WithContext(ctx), remote.WithAuthFromKeychain(configKeychain(dockerConfig))}
	if insecure {
		nameOpts = append(nameOpts, name.Insecure)
		transport := remote.DefaultTransport.(*http.Transport).Clone()
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // The registry is marked as one to trust anyway.
		opts = append(opts, remote.WithTransport(transport))
	}
	ref, err := name.ParseReference(image, nameOpts...)
	if err != nil {
		return nil, err
	}
	desc, err := remote.Get(ref, opts...)
	if err != nil {
		return nil, err
	}
	var img v1.Image
	if desc.MediaType.IsIndex() {
		idx, err := desc.ImageIndex()
		if err != nil {
			return nil, err
		}
		if img, err = pickImage(idx); err != nil {
			return nil, err
		}
	} else if img, err = desc.Image(); err != nil {
		return nil, err
	}
	config, err := img.ConfigFile()
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	names := []string{}
	for _, e := range config.Config.Env {
		n, _, _ := strings.Cut(e, "=")
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		names = append(names, n)
	}
	sort.Strings(names)
	if len(names) > maxEnvNames {
		names = names[:maxEnvNames]
	}
	return names, nil
}

// pickImage takes one platform's image from a list: this machine's when it's there, else
// the first for Linux. Every platform of an image is built from the same base, so any of
// them tells what it runs.
func pickImage(idx v1.ImageIndex) (v1.Image, error) {
	manifest, err := idx.IndexManifest()
	if err != nil {
		return nil, err
	}
	var first *v1.Hash
	for i := range manifest.Manifests {
		m := &manifest.Manifests[i]
		if m.Platform == nil || m.Platform.OS != "linux" {
			continue // Attestations are listed too, as unknown/unknown.
		}
		if m.Platform.Architecture == runtime.GOARCH {
			return idx.Image(m.Digest)
		}
		if first == nil {
			first = &m.Digest
		}
	}
	if first == nil {
		return nil, errors.New("the image lists no platform for Linux")
	}
	return idx.Image(*first)
}

// configKeychain finds a registry's login in a Docker config. Its keys are registry hosts,
// with a path when the login is for one part of the registry, and for Docker Hub also
// the address Docker has always used.
type configKeychain []byte

func (k configKeychain) Resolve(target authn.Resource) (authn.Authenticator, error) {
	var config struct {
		Auths map[string]struct {
			Username string `json:"username"`
			Password string `json:"password"`
			Auth     string `json:"auth"`
		} `json:"auths"`
	}
	if len(k) == 0 || json.Unmarshal(k, &config) != nil {
		return authn.Anonymous, nil
	}
	registry := target.RegistryStr()
	hosts := map[string]bool{registry: true}
	if registry == name.DefaultRegistry {
		hosts["docker.io"], hosts["registry-1.docker.io"] = true, true
	}
	// The repository's own entry first, then its registry's: the longest key that fits.
	best, found := "", false
	for key := range config.Auths {
		address := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(key, "https://"), "http://"), "/")
		host, path, _ := strings.Cut(address, "/")
		if !hosts[host] {
			continue
		}
		if path != "" && path != "v1" && path != "v2" {
			repo := strings.TrimPrefix(target.String(), registry+"/")
			if repo != path && !strings.HasPrefix(repo, path+"/") {
				continue
			}
		}
		if !found || len(key) > len(best) {
			best, found = key, true
		}
	}
	if !found {
		return authn.Anonymous, nil
	}
	entry := config.Auths[best]
	if entry.Username == "" && entry.Password == "" && entry.Auth != "" {
		if raw, err := base64.StdEncoding.DecodeString(entry.Auth); err == nil {
			entry.Username, entry.Password, _ = strings.Cut(string(raw), ":")
		}
	}
	if entry.Username == "" && entry.Password == "" {
		return authn.Anonymous, nil
	}
	return authn.FromConfig(authn.AuthConfig{Username: entry.Username, Password: entry.Password}), nil
}
