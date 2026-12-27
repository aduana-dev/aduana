package bundle

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"strings"
	"testing"

	"golang.org/x/crypto/nacl/box"
	"google.golang.org/protobuf/proto"

	agentv1 "aduana/proto/agent/v1"
)

type platform struct {
	key ed25519.PrivateKey
}

func setup(t *testing.T) (*platform, *Identity) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sealPub, sealPriv, err := box.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return &platform{priv}, &Identity{ClusterID: "c1", SealPublic: *sealPub, SealPrivate: *sealPriv, PlatformKey: pub}
}

func (p *platform) sign(t *testing.T, payload *agentv1.BundlePayload) *agentv1.Bundle {
	t.Helper()
	raw, err := proto.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return &agentv1.Bundle{Payload: raw, Signature: ed25519.Sign(p.key, append([]byte(bundleDomain), sum[:]...))}
}

func (p *platform) seal(t *testing.T, b *agentv1.Bundle, id *Identity, values map[string][]byte) {
	t.Helper()
	raw, err := proto.Marshal(&agentv1.SecretValues{Values: values})
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := box.SealAnonymous(nil, raw, &id.SealPublic, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b.Payload)
	msg := append(append([]byte(sealDomain), sum[:]...), sealed...)
	b.Secrets = &agentv1.SealedSecrets{Sealed: sealed, Signature: ed25519.Sign(p.key, msg)}
}

func payload() *agentv1.BundlePayload {
	return &agentv1.BundlePayload{Scope: "env", Revision: 5, ClusterId: "c1"}
}

func expect(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("want error containing %q, got %v", want, err)
	}
}

func TestValidBundle(t *testing.T) {
	p, id := setup(t)
	v, err := Verify(id, p.sign(t, payload()), "env", 5, 4)
	if err != nil {
		t.Fatal(err)
	}
	if v.Payload.Revision != 5 {
		t.Fatal("wrong payload")
	}
}

func TestForgedSignatureIsRefused(t *testing.T) {
	_, id := setup(t)
	attacker, _ := setup(t)
	_, err := Verify(id, attacker.sign(t, payload()), "env", 5, 4)
	expect(t, err, "signature")
}

func TestTamperedPayloadIsRefused(t *testing.T) {
	p, id := setup(t)
	b := p.sign(t, payload())
	b.Payload = append(b.Payload, 0)
	_, err := Verify(id, b, "env", 5, 4)
	expect(t, err, "signature")
}

func TestBundleForAnotherClusterIsRefused(t *testing.T) {
	p, id := setup(t)
	other := payload()
	other.ClusterId = "c2"
	_, err := Verify(id, p.sign(t, other), "env", 5, 4)
	expect(t, err, "another cluster")
}

func TestOldBundleCannotBeReplayed(t *testing.T) {
	p, id := setup(t)
	_, err := Verify(id, p.sign(t, payload()), "env", 5, 5)
	expect(t, err, "not newer")
}

func TestSwappedBundleIsRefused(t *testing.T) {
	p, id := setup(t)
	_, err := Verify(id, p.sign(t, payload()), "other-env", 5, 4)
	expect(t, err, "not the one requested")
}

func withRefs() *agentv1.BundlePayload {
	x := payload()
	x.SecretRefs = []*agentv1.SecretRef{{Namespace: "n", Name: "a", Entries: map[string]string{"K": "s:1"}}}
	return x
}

func TestSecretsOpenForTheRightBundle(t *testing.T) {
	p, id := setup(t)
	b := p.sign(t, withRefs())
	p.seal(t, b, id, map[string][]byte{"s:1": []byte("value")})
	v, err := Verify(id, b, "env", 5, 4)
	if err != nil {
		t.Fatal(err)
	}
	if string(v.Secrets["s:1"]) != "value" {
		t.Fatalf("got %q", v.Secrets["s:1"])
	}
}

func TestSecretsFromAnotherBundleAreRefused(t *testing.T) {
	p, id := setup(t)
	older := p.sign(t, withRefs())
	p.seal(t, older, id, map[string][]byte{"s:1": []byte("old")})

	newer := withRefs()
	newer.Revision = 6
	b := p.sign(t, newer)
	b.Secrets = older.Secrets
	_, err := Verify(id, b, "env", 6, 5)
	expect(t, err, "not signed for this bundle")
}

func TestSecretsSealedToAnotherAgentCannotBeOpened(t *testing.T) {
	p, id := setup(t)
	_, other := setup(t)
	b := p.sign(t, withRefs())
	p.seal(t, b, other, map[string][]byte{"s:1": []byte("value")})
	_, err := Verify(id, b, "env", 5, 4)
	expect(t, err, "could not be opened")
}

func TestMissingSecretsAreRefused(t *testing.T) {
	p, id := setup(t)
	_, err := Verify(id, p.sign(t, withRefs()), "env", 5, 4)
	expect(t, err, "carries none")
}

func signedBuild(t *testing.T, p *platform, id *Identity, cluster string) *agentv1.StartBuild {
	t.Helper()
	raw, _ := proto.Marshal(&agentv1.BuildPayload{BuildId: "b", ClusterId: cluster})
	sum := sha256.Sum256(raw)
	vals, _ := proto.Marshal(&agentv1.SecretValues{Values: map[string][]byte{"git_token": []byte("t")}})
	sealed, err := box.SealAnonymous(nil, vals, &id.SealPublic, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return &agentv1.StartBuild{
		Payload: raw, Signature: ed25519.Sign(p.key, append([]byte(buildDomain), sum[:]...)),
		Secrets: &agentv1.SealedSecrets{Sealed: sealed, Signature: ed25519.Sign(p.key, append(append([]byte(sealDomain), sum[:]...), sealed...))},
	}
}

func TestBuildsMustBeSignedForThisCluster(t *testing.T) {
	p, id := setup(t)
	if _, v, err := VerifyBuild(id, signedBuild(t, p, id, "c1")); err != nil || string(v["git_token"]) != "t" {
		t.Fatalf("valid build: %v", err)
	}
	attacker, _ := setup(t)
	_, _, err := VerifyBuild(id, signedBuild(t, attacker, id, "c1"))
	expect(t, err, "signature")
	_, _, err = VerifyBuild(id, signedBuild(t, p, id, "c2"))
	expect(t, err, "another cluster")
}

func TestABundleSignatureCannotAuthorizeABuild(t *testing.T) {
	p, id := setup(t)
	b := signedBuild(t, p, id, "c1")
	sum := sha256.Sum256(b.Payload)
	b.Signature = ed25519.Sign(p.key, append([]byte(bundleDomain), sum[:]...))
	_, _, err := VerifyBuild(id, b)
	expect(t, err, "signature")
}

func signedScan(t *testing.T, p *platform, id *Identity, cluster, image string, domain string) *agentv1.StartScan {
	t.Helper()
	raw, _ := proto.Marshal(&agentv1.ScanPayload{ScanId: "s", ClusterId: cluster, Image: image})
	sum := sha256.Sum256(raw)
	vals, _ := proto.Marshal(&agentv1.SecretValues{Values: map[string][]byte{"registry_config": []byte(`{"auths":{}}`)}})
	sealed, err := box.SealAnonymous(nil, vals, &id.SealPublic, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return &agentv1.StartScan{
		Payload: raw, Signature: ed25519.Sign(p.key, append([]byte(domain), sum[:]...)),
		Secrets: &agentv1.SealedSecrets{Sealed: sealed, Signature: ed25519.Sign(p.key, append(append([]byte(sealDomain), sum[:]...), sealed...))},
	}
}

func TestScansMustBeSignedForThisCluster(t *testing.T) {
	p, id := setup(t)
	pinned := "nginx@sha256:" + strings.Repeat("a", 64)
	if sp, v, err := VerifyScan(id, signedScan(t, p, id, "c1", pinned, scanDomain)); err != nil || sp.Image != pinned || string(v["registry_config"]) == "" {
		t.Fatalf("valid scan: %v", err)
	}
	attacker, _ := setup(t)
	_, _, err := VerifyScan(id, signedScan(t, attacker, id, "c1", pinned, scanDomain))
	expect(t, err, "signature")
	_, _, err = VerifyScan(id, signedScan(t, p, id, "c2", pinned, scanDomain))
	expect(t, err, "another cluster")
	// A build's signature can't start a scan, and a scan must name a digest.
	_, _, err = VerifyScan(id, signedScan(t, p, id, "c1", pinned, buildDomain))
	expect(t, err, "signature")
	_, _, err = VerifyScan(id, signedScan(t, p, id, "c1", "nginx:latest", scanDomain))
	expect(t, err, "digest")
}

// A rebase changes the image an app runs, so only the platform may ask for one, for this
// cluster, and with both images pinned. A signed build can't pass for one.
func TestRebasesMustBeSignedPinnedAndForThisCluster(t *testing.T) {
	p, id := setup(t)
	good := &agentv1.RebasePayload{BuildId: "b1", ClusterId: "c1", FromImage: "reg/a@sha256:aa", BaseImage: "run@sha256:bb"}
	message := func(payload *agentv1.RebasePayload, domain string) *agentv1.StartRebase {
		raw, err := proto.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		b := &agentv1.Bundle{Payload: raw}
		p.seal(t, b, id, map[string][]byte{"registry_config": []byte("login")})
		sum := sha256.Sum256(raw)
		return &agentv1.StartRebase{Payload: raw, Signature: ed25519.Sign(p.key, append([]byte(domain), sum[:]...)), Secrets: b.Secrets}
	}
	got, secrets, err := VerifyRebase(id, message(good, rebaseDomain))
	if err != nil || got.FromImage != good.FromImage || string(secrets["registry_config"]) != "login" {
		t.Fatalf("a good rebase: %v, %v", got, err)
	}
	for name, c := range map[string]struct {
		payload *agentv1.RebasePayload
		domain  string
	}{
		"signed as a build":   {good, buildDomain},
		"another cluster":     {&agentv1.RebasePayload{ClusterId: "c2", FromImage: good.FromImage, BaseImage: good.BaseImage}, rebaseDomain},
		"an image by tag":     {&agentv1.RebasePayload{ClusterId: "c1", FromImage: "reg/a:v1", BaseImage: good.BaseImage}, rebaseDomain},
		"a base image by tag": {&agentv1.RebasePayload{ClusterId: "c1", FromImage: good.FromImage, BaseImage: "run:latest"}, rebaseDomain},
	} {
		if _, _, err := VerifyRebase(id, message(c.payload, c.domain)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	tampered := message(good, rebaseDomain)
	tampered.Secrets.Signature = make([]byte, ed25519.SignatureSize)
	if _, _, err := VerifyRebase(id, tampered); err == nil {
		t.Error("credentials nobody signed were accepted")
	}
}
