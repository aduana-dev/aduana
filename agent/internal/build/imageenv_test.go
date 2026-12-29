package build

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	agentv1 "aduana/proto/agent/v1"
)

// The tests of builds and scans have no registry, and must not look for one.
func TestMain(m *testing.M) {
	readEnvNames = func(context.Context, string, []byte, bool) ([]string, error) {
		return nil, errors.New("no registry in tests")
	}
	os.Exit(m.Run())
}

// imageWithEnv is a small image whose configuration sets these variables.
func imageWithEnv(t *testing.T, env ...string) v1.Image {
	t.Helper()
	img, err := random.Image(64, 1)
	if err != nil {
		t.Fatal(err)
	}
	config, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	config.Config.Env = env
	if img, err = mutate.ConfigFile(img, config); err != nil {
		t.Fatal(err)
	}
	return img
}

// testRegistry is a registry on this machine and its address. With a login, it refuses
// everyone else.
func testRegistry(t *testing.T, user, password string) string {
	t.Helper()
	handler := registry.New()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user != "" {
			if u, p, ok := r.BasicAuth(); !ok || u != user || p != password {
				w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

// A .NET app published as a single file has no package a scanner can list. What its base
// image sets is all that says what it is, and the values are nobody's business.
func TestEnvNamesAreReadWithoutTheirValues(t *testing.T) {
	host := testRegistry(t, "", "")
	ref, err := name.ParseReference(host + "/shop/cart:1")
	if err != nil {
		t.Fatal(err)
	}
	img := imageWithEnv(t, "PATH=/usr/bin", "DOTNET_RUNNING_IN_CONTAINER=true", "API_KEY=hunter2", "ASPNETCORE_HTTP_PORTS=7070", "API_KEY=again")
	if err := remote.Write(ref, img); err != nil {
		t.Fatal(err)
	}
	digest, err := img.Digest()
	if err != nil {
		t.Fatal(err)
	}
	names, err := EnvNames(context.Background(), host+"/shop/cart@"+digest.String(), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"API_KEY", "ASPNETCORE_HTTP_PORTS", "DOTNET_RUNNING_IN_CONTAINER", "PATH"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("names %v, want %v", names, want)
	}
	if strings.Contains(strings.Join(names, " "), "hunter2") {
		t.Fatal("a value was read")
	}
}

// An image published for several platforms is read through any of them, and the entries
// that aren't images, such as attestations, are passed over.
func TestEnvNamesOfAnImageForSeveralPlatforms(t *testing.T) {
	host := testRegistry(t, "", "")
	ref, err := name.ParseReference(host + "/shop/web:1")
	if err != nil {
		t.Fatal(err)
	}
	idx := mutate.AppendManifests(empty.Index,
		mutate.IndexAddendum{Add: imageWithEnv(t, "ATTESTATION=1"), Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "unknown", Architecture: "unknown"}}},
		mutate.IndexAddendum{Add: imageWithEnv(t, "NODE_VERSION=24"), Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "s390x"}}})
	if err := remote.WriteIndex(ref, idx); err != nil {
		t.Fatal(err)
	}
	names, err := EnvNames(context.Background(), ref.String(), nil, false)
	if err != nil || !reflect.DeepEqual(names, []string{"NODE_VERSION"}) {
		t.Fatalf("names %v, %v", names, err)
	}
}

// A private image is read with the pull credentials its scan got, which are listed by
// registry or by one part of it.
func TestEnvNamesOfAPrivateImage(t *testing.T) {
	host := testRegistry(t, "robot", "s3cret")
	ref, err := name.ParseReference(host + "/acme/api:1")
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(ref, imageWithEnv(t, "JAVA_HOME=/opt/java"), remote.WithAuth(&authnBasic{"robot", "s3cret"})); err != nil {
		t.Fatal(err)
	}
	if _, err := EnvNames(context.Background(), ref.String(), []byte(`{"auths":{}}`), false); err == nil {
		t.Fatal("read without credentials")
	}
	for _, config := range []string{
		`{"auths":{"` + host + `":{"username":"robot","password":"s3cret"}}}`,
		`{"auths":{"` + host + `/acme":{"auth":"cm9ib3Q6czNjcmV0"}}}`, // robot:s3cret
		`{"auths":{"` + host + `":{"username":"other","password":"wrong"},"` + host + `/acme":{"username":"robot","password":"s3cret"}}}`,
	} {
		names, err := EnvNames(context.Background(), ref.String(), []byte(config), false)
		if err != nil || !reflect.DeepEqual(names, []string{"JAVA_HOME"}) {
			t.Fatalf("with %s: names %v, %v", config, names, err)
		}
	}
	// Another part of the registry's login isn't this image's.
	if _, err := EnvNames(context.Background(), ref.String(), []byte(`{"auths":{"`+host+`/other":{"username":"robot","password":"s3cret"}}}`), false); err == nil {
		t.Fatal("read with another repository's credentials")
	}
}

// A scan's result carries the names, and says so. One that failed, or whose registry
// didn't answer, is reported as it was.
func TestAScanSaysWhatItsImageSets(t *testing.T) {
	was := readEnvNames
	t.Cleanup(func() { readEnvNames = was })
	asked := ""
	readEnvNames = func(_ context.Context, image string, config []byte, insecure bool) ([]string, error) {
		asked = image + " " + string(config)
		return []string{"DOTNET_RUNNING_IN_CONTAINER"}, nil
	}
	r := addEnv(context.Background(), &agentv1.ScanResult{ScanId: "x", Phase: "succeeded"}, "reg/a@sha256:b", []byte("creds"), false)
	if !r.ImageEnvRead || !reflect.DeepEqual(r.ImageEnvNames, []string{"DOTNET_RUNNING_IN_CONTAINER"}) || asked != "reg/a@sha256:b creds" {
		t.Fatalf("result %+v, asked %q", r, asked)
	}
	asked = ""
	if r := addEnv(context.Background(), &agentv1.ScanResult{Phase: "failed"}, "reg/a@sha256:b", nil, false); r.ImageEnvRead || asked != "" {
		t.Fatalf("a failed scan read its image: %+v", r)
	}
	readEnvNames = func(context.Context, string, []byte, bool) ([]string, error) { return nil, errors.New("registry down") }
	if r := addEnv(context.Background(), &agentv1.ScanResult{Phase: "succeeded"}, "reg/a@sha256:b", nil, false); r.Phase != "succeeded" || r.ImageEnvRead {
		t.Fatalf("an unreadable image changed its scan's result: %+v", r)
	}
}

// What the log says about a registry that failed never names the image.
func TestARegistrysFailureIsLoggedWithoutTheImage(t *testing.T) {
	host := testRegistry(t, "robot", "s3cret")
	_, err := EnvNames(context.Background(), host+"/secret-project/api:1", nil, false)
	if err == nil {
		t.Fatal("read without credentials")
	}
	if reason := registryReason(err); strings.Contains(reason, "secret-project") || reason == "" {
		t.Fatalf("reason %q", reason)
	}
}

type authnBasic struct{ user, password string }

func (a *authnBasic) Authorization() (*authn.AuthConfig, error) {
	return &authn.AuthConfig{Username: a.user, Password: a.password}, nil
}
