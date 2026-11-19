package imagewatch

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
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
	return remote.List(r, remote.WithContext(ctx), remote.WithAuth(a))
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
	rt, err := transport.NewWithContext(ctx, reg, a, remote.DefaultTransport, nil)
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
	desc, err := remote.Head(ref, remote.WithContext(ctx), remote.WithAuth(a))
	if err != nil {
		return "", err
	}
	return desc.Digest.String(), nil
}
