package imagewatch

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"aduana/backend/internal/outbound"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"sync"
)

const listTimeout = 20 * time.Second

// Auth is how to sign in to a registry. The zero value is anonymous.
type Auth struct {
	Username string
	Password string
	Insecure bool // Plain HTTP or an untrusted certificate
}

// RegistryHost is the registry a repository lives on, such as ghcr.io or index.docker.io.
func RegistryHost(repo string) (string, error) {
	r, err := name.NewRepository(repo)
	if err != nil {
		return "", err
	}
	return r.RegistryStr(), nil
}

// ListTags lists every tag of a repository through the registry's API.
func ListTags(ctx context.Context, repo string, auth Auth) ([]string, error) {
	var opts []name.Option
	if auth.Insecure {
		opts = append(opts, name.Insecure)
	}
	r, err := name.NewRepository(repo, opts...)
	if err != nil {
		return nil, err
	}
	var a authn.Authenticator = authn.Anonymous
	if auth.Username != "" {
		a = authn.FromConfig(authn.AuthConfig{Username: auth.Username, Password: auth.Password})
	}
	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	return remote.List(r, remote.WithContext(ctx), remote.WithAuth(a), remote.WithTransport(measured()))
}

// CheckLogin signs in to a registry without naming a repository, which is enough to tell
// whether the registry accepts the credentials.
func CheckLogin(ctx context.Context, host string, auth Auth) error {
	var opts []name.Option
	if auth.Insecure {
		opts = append(opts, name.Insecure)
	}
	reg, err := name.NewRegistry(host, opts...)
	if err != nil {
		return err
	}
	var a authn.Authenticator = authn.Anonymous
	if auth.Username != "" {
		a = authn.FromConfig(authn.AuthConfig{Username: auth.Username, Password: auth.Password})
	}
	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	rt, err := transport.NewWithContext(ctx, reg, a, measured(), nil)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s://%s/v2/", reg.Scheme(), reg.RegistryStr()), nil)
	if err != nil {
		return err
	}
	res, err := (&http.Client{Transport: rt}).Do(req)
	if err != nil {
		return err
	}
	res.Body.Close()
	if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
		return fmt.Errorf("the registry rejected the credentials")
	}
	if res.StatusCode >= 300 {
		return fmt.Errorf("the registry answered %s", res.Status)
	}
	return nil
}

// Digest looks up the digest an image reference points at, as a pull would: for an image
// built for several platforms, the digest of its index.
func Digest(ctx context.Context, image string, auth Auth) (string, error) {
	var opts []name.Option
	if auth.Insecure {
		opts = append(opts, name.Insecure)
	}
	ref, err := name.ParseReference(image, opts...)
	if err != nil {
		return "", err
	}
	var a authn.Authenticator = authn.Anonymous
	if auth.Username != "" {
		a = authn.FromConfig(authn.AuthConfig{Username: auth.Username, Password: auth.Password})
	}
	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	desc, err := remote.Head(ref, remote.WithContext(ctx), remote.WithAuth(a), remote.WithTransport(measured()))
	if err != nil {
		return "", err
	}
	return desc.Digest.String(), nil
}

// Platforms is what an image reference points at, for every platform it exists for.
type Platforms struct {
	Digest string            // What a pull by tag resolves to: the index, or the image itself
	Images map[string]string // Architecture to image digest, for Linux; empty when Digest is one image
	Arch   string            // That one image's architecture
}

// LookupPlatforms reads an image's manifest, and lists the image of each platform.
func LookupPlatforms(ctx context.Context, image string, auth Auth) (Platforms, error) {
	ref, opts, cancel, err := remoteRef(ctx, image, auth)
	if err != nil {
		return Platforms{}, err
	}
	defer cancel()
	desc, err := remote.Get(ref, opts...)
	if err != nil {
		return Platforms{}, err
	}
	out := Platforms{Digest: desc.Digest.String(), Images: map[string]string{}}
	if !desc.MediaType.IsIndex() {
		img, err := desc.Image()
		if err != nil {
			return Platforms{}, err
		}
		config, err := img.ConfigFile()
		if err != nil {
			return Platforms{}, err
		}
		out.Arch = config.Architecture
		return out, nil
	}
	idx, err := desc.ImageIndex()
	if err != nil {
		return Platforms{}, err
	}
	m, err := idx.IndexManifest()
	if err != nil {
		return Platforms{}, err
	}
	for _, d := range m.Manifests {
		if d.Platform == nil || d.Platform.OS != "linux" || d.Platform.Architecture == "" {
			continue // Attestations name the platform "unknown"
		}
		if _, ok := out.Images[d.Platform.Architecture]; !ok {
			out.Images[d.Platform.Architecture] = d.Digest.String()
		}
	}
	if len(out.Images) == 0 {
		return Platforms{}, fmt.Errorf("%s has no Linux image", image)
	}
	return out, nil
}

// Labels are the labels in an image's configuration. An image built for several platforms
// answers with one of them.
func Labels(ctx context.Context, image string, auth Auth) (map[string]string, error) {
	ref, opts, cancel, err := remoteRef(ctx, image, auth)
	if err != nil {
		return nil, err
	}
	defer cancel()
	desc, err := remote.Get(ref, opts...)
	if err != nil {
		return nil, err
	}
	if desc.MediaType.IsIndex() {
		idx, err := desc.ImageIndex()
		if err != nil {
			return nil, err
		}
		m, err := idx.IndexManifest()
		if err != nil {
			return nil, err
		}
		if desc, err = remote.Get(ref, append(opts, remote.WithPlatform(pickPlatform(m.Manifests)))...); err != nil {
			return nil, err
		}
	}
	img, err := desc.Image()
	if err != nil {
		return nil, err
	}
	config, err := img.ConfigFile()
	if err != nil {
		return nil, err
	}
	return config.Config.Labels, nil
}

// remoteRef readies a request about one image. The caller runs cancel once it's done.
func remoteRef(ctx context.Context, image string, auth Auth) (name.Reference, []remote.Option, context.CancelFunc, error) {
	var opts []name.Option
	if auth.Insecure {
		opts = append(opts, name.Insecure)
	}
	ref, err := name.ParseReference(image, opts...)
	if err != nil {
		return nil, nil, nil, err
	}
	var a authn.Authenticator = authn.Anonymous
	if auth.Username != "" {
		a = authn.FromConfig(authn.AuthConfig{Username: auth.Username, Password: auth.Password})
	}
	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	return ref, []remote.Option{remote.WithContext(ctx), remote.WithAuth(a), remote.WithTransport(measured())}, cancel, nil
}

// Size is what an image weighs in its registry.
type Size struct {
	Bytes    int64 // Compressed: the config plus every layer, which is what a node downloads
	Layers   int
	Platform string // The platform measured, such as linux/amd64
}

// sizePlatform is the platform measured when an image is built for several.
var sizePlatform = v1.Platform{OS: "linux", Architecture: "amd64"}

// MeasureSize reads an image's manifest and adds up its config and layers. Nothing is
// downloaded. For an image built for several platforms it measures linux/amd64, or the
// first platform when there's no such build.
func MeasureSize(ctx context.Context, image string, auth Auth) (Size, error) {
	var opts []name.Option
	if auth.Insecure {
		opts = append(opts, name.Insecure)
	}
	ref, err := name.ParseReference(image, opts...)
	if err != nil {
		return Size{}, err
	}
	var a authn.Authenticator = authn.Anonymous
	if auth.Username != "" {
		a = authn.FromConfig(authn.AuthConfig{Username: auth.Username, Password: auth.Password})
	}
	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	ropts := []remote.Option{remote.WithContext(ctx), remote.WithAuth(a), remote.WithTransport(measured())}
	desc, err := remote.Get(ref, ropts...)
	if err != nil {
		return Size{}, err
	}
	platform := sizePlatform
	if desc.MediaType.IsIndex() {
		idx, err := desc.ImageIndex()
		if err != nil {
			return Size{}, err
		}
		im, err := idx.IndexManifest()
		if err != nil {
			return Size{}, err
		}
		platform = pickPlatform(im.Manifests)
	}
	img, err := remote.Image(ref, append(ropts, remote.WithPlatform(platform))...)
	if err != nil {
		return Size{}, err
	}
	m, err := img.Manifest()
	if err != nil {
		return Size{}, err
	}
	out := Size{Bytes: m.Config.Size, Layers: len(m.Layers), Platform: platform.OS + "/" + platform.Architecture}
	for _, l := range m.Layers {
		out.Bytes += l.Size
	}
	return out, nil
}

// pickPlatform prefers linux/amd64, then the first real platform; attestation manifests
// name the platform "unknown".
func pickPlatform(manifests []v1.Descriptor) v1.Platform {
	first := sizePlatform
	found := false
	for _, d := range manifests {
		if d.Platform == nil || d.Platform.OS == "unknown" || d.Platform.OS == "" {
			continue
		}
		if d.Platform.OS == sizePlatform.OS && d.Platform.Architecture == sizePlatform.Architecture {
			return sizePlatform
		}
		if !found {
			first, found = v1.Platform{OS: d.Platform.OS, Architecture: d.Platform.Architecture, Variant: d.Platform.Variant}, true
		}
	}
	return first
}

// measured is the transport every registry call goes through, so that the calls are
// timed and show up in traces. It is made on first use, once telemetry is set up.
var measured = sync.OnceValue(func() http.RoundTripper {
	return outbound.Transport(remote.DefaultTransport, outbound.Registry)
})
