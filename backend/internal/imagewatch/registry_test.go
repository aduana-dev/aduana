package imagewatch

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

func pushed(t *testing.T) (host string, single, amd, arm v1.Image) {
	t.Helper()
	srv := httptest.NewServer(registry.New())
	t.Cleanup(srv.Close)
	host = strings.TrimPrefix(srv.URL, "http://")
	image := func(arch string) v1.Image {
		img, err := mutate.ConfigFile(empty.Image, &v1.ConfigFile{OS: "linux", Architecture: arch, Config: v1.Config{Labels: map[string]string{"arch": arch}}})
		if err != nil {
			t.Fatal(err)
		}
		return img
	}
	amd, arm = image("amd64"), image("arm64")
	single = arm
	ref := func(s string) name.Reference {
		r, err := name.ParseReference(host+"/"+s, name.Insecure)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if err := remote.Write(ref("run:one"), single); err != nil {
		t.Fatal(err)
	}
	unknown := image("unknown")
	idx := mutate.AppendManifests(empty.Index,
		mutate.IndexAddendum{Add: arm, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "arm64"}}},
		mutate.IndexAddendum{Add: amd, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}}},
		mutate.IndexAddendum{Add: unknown, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "unknown", Architecture: "unknown"}}})
	if err := remote.WriteIndex(ref("run:many"), idx); err != nil {
		t.Fatal(err)
	}
	return host, single, amd, arm
}

func digest(t *testing.T, img v1.Image) string {
	t.Helper()
	d, err := img.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return d.String()
}

func TestLookupPlatforms(t *testing.T) {
	host, single, amd, arm := pushed(t)
	auth := Auth{Insecure: true}
	many, err := LookupPlatforms(context.Background(), host+"/run:many", auth)
	if err != nil {
		t.Fatal(err)
	}
	if pull, err := Digest(context.Background(), host+"/run:many", auth); err != nil || many.Digest != pull {
		t.Errorf("index digest %s, a pull gets %s (%v)", many.Digest, pull, err)
	}
	if len(many.Images) != 2 || many.Images["amd64"] != digest(t, amd) || many.Images["arm64"] != digest(t, arm) || many.Arch != "" {
		t.Errorf("platforms: %+v", many)
	}
	one, err := LookupPlatforms(context.Background(), host+"/run:one", auth)
	if err != nil || one.Digest != digest(t, single) || one.Arch != "arm64" || len(one.Images) != 0 {
		t.Errorf("a single image: %+v, %v", one, err)
	}
}

func TestLabels(t *testing.T) {
	host, _, _, _ := pushed(t)
	for image, want := range map[string]string{"run:one": "arm64", "run:many": "amd64"} {
		if got, err := Labels(context.Background(), host+"/"+image, Auth{Insecure: true}); err != nil || got["arch"] != want {
			t.Errorf("%s: %v, %v", image, got, err)
		}
	}
}
