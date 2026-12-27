// Package bundle verifies what the platform sends. A compromised platform or network
// path should not be able to make the agent do more than its rules allow.
package bundle

import (
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/nacl/box"
	"google.golang.org/protobuf/proto"

	agentv1 "aduana/proto/agent/v1"
)

const (
	bundleDomain = "aduana-bundle-v1"
	buildDomain  = "aduana-build-v1"
	scanDomain   = "aduana-scan-v1"
	rebaseDomain = "aduana-rebase-v1"
	queryDomain  = "aduana-query-v1"
	sealDomain   = "aduana-secrets-v1"
	helloDomain  = "aduana-agent-hello-v1"
)

// Identity is everything that makes this agent itself.
type Identity struct {
	ClusterID   string
	Signing     ed25519.PrivateKey
	SealPublic  [32]byte
	SealPrivate [32]byte
	PlatformKey ed25519.PublicKey
}

// SignHello answers the platform's challenge.
func (id *Identity) SignHello(nonce []byte) []byte {
	return ed25519.Sign(id.Signing, append(append([]byte(helloDomain), nonce...), id.ClusterID...))
}

// Verified is a bundle that passed every check.
type Verified struct {
	Payload *agentv1.BundlePayload
	Secrets map[string][]byte
}

// Verify checks a bundle's signature, that it was meant for this cluster, that it is the
// one requested, and that it is newer than what is applied. Then it opens the secrets.
func Verify(id *Identity, b *agentv1.Bundle, wantScope string, wantRevision, applied int64) (*Verified, error) {
	sum := sha256.Sum256(b.Payload)
	if !ed25519.Verify(id.PlatformKey, append([]byte(bundleDomain), sum[:]...), b.Signature) {
		return nil, errors.New("bundle signature did not verify")
	}
	payload := &agentv1.BundlePayload{}
	if err := proto.Unmarshal(b.Payload, payload); err != nil {
		return nil, fmt.Errorf("decoding bundle: %w", err)
	}
	if payload.ClusterId != id.ClusterID {
		return nil, errors.New("bundle is for another cluster")
	}
	if payload.Scope != wantScope || payload.Revision != wantRevision {
		return nil, errors.New("bundle is not the one requested")
	}
	if payload.Revision <= applied {
		return nil, fmt.Errorf("bundle revision %d is not newer than applied revision %d", payload.Revision, applied)
	}
	v := &Verified{Payload: payload, Secrets: map[string][]byte{}}
	if len(payload.SecretRefs) == 0 {
		return v, nil
	}
	if b.Secrets == nil {
		return nil, errors.New("bundle references secrets but carries none")
	}
	msg := append(append([]byte(sealDomain), sum[:]...), b.Secrets.Sealed...)
	if !ed25519.Verify(id.PlatformKey, msg, b.Secrets.Signature) {
		return nil, errors.New("sealed secrets are not signed for this bundle")
	}
	raw, ok := box.OpenAnonymous(nil, b.Secrets.Sealed, &id.SealPublic, &id.SealPrivate)
	if !ok {
		return nil, errors.New("sealed secrets could not be opened")
	}
	values := &agentv1.SecretValues{}
	if err := proto.Unmarshal(raw, values); err != nil {
		return nil, fmt.Errorf("decoding secrets: %w", err)
	}
	v.Secrets = values.Values
	return v, nil
}

// VerifyBuild checks that the platform signed a build for this cluster, then opens its
// credentials. Nothing unsigned ever reaches a Job.
func VerifyBuild(id *Identity, b *agentv1.StartBuild) (*agentv1.BuildPayload, map[string][]byte, error) {
	sum := sha256.Sum256(b.Payload)
	if !ed25519.Verify(id.PlatformKey, append([]byte(buildDomain), sum[:]...), b.Signature) {
		return nil, nil, errors.New("build signature did not verify")
	}
	p := &agentv1.BuildPayload{}
	if err := proto.Unmarshal(b.Payload, p); err != nil {
		return nil, nil, err
	}
	if p.ClusterId != id.ClusterID {
		return nil, nil, errors.New("build is for another cluster")
	}
	if b.Secrets == nil {
		return nil, nil, errors.New("build carries no credentials")
	}
	msg := append(append([]byte(sealDomain), sum[:]...), b.Secrets.Sealed...)
	if !ed25519.Verify(id.PlatformKey, msg, b.Secrets.Signature) {
		return nil, nil, errors.New("build credentials are not signed for this build")
	}
	raw, ok := box.OpenAnonymous(nil, b.Secrets.Sealed, &id.SealPublic, &id.SealPrivate)
	if !ok {
		return nil, nil, errors.New("build credentials could not be opened")
	}
	values := &agentv1.SecretValues{}
	if err := proto.Unmarshal(raw, values); err != nil {
		return nil, nil, err
	}
	return p, values.Values, nil
}

// VerifyRebase checks that the platform signed a base image update for this cluster, then
// opens its credentials. Both images it starts from must be pinned by digest, so what the
// platform decided on is what ends up in the app.
func VerifyRebase(id *Identity, b *agentv1.StartRebase) (*agentv1.RebasePayload, map[string][]byte, error) {
	sum := sha256.Sum256(b.Payload)
	if !ed25519.Verify(id.PlatformKey, append([]byte(rebaseDomain), sum[:]...), b.Signature) {
		return nil, nil, errors.New("rebase signature did not verify")
	}
	p := &agentv1.RebasePayload{}
	if err := proto.Unmarshal(b.Payload, p); err != nil {
		return nil, nil, err
	}
	if p.ClusterId != id.ClusterID {
		return nil, nil, errors.New("rebase is for another cluster")
	}
	if !strings.Contains(p.FromImage, "@sha256:") || !strings.Contains(p.BaseImage, "@sha256:") {
		return nil, nil, errors.New("rebase images aren't pinned by digest")
	}
	if b.Secrets == nil {
		return nil, nil, errors.New("rebase carries no credentials")
	}
	msg := append(append([]byte(sealDomain), sum[:]...), b.Secrets.Sealed...)
	if !ed25519.Verify(id.PlatformKey, msg, b.Secrets.Signature) {
		return nil, nil, errors.New("rebase credentials are not signed for this rebase")
	}
	raw, ok := box.OpenAnonymous(nil, b.Secrets.Sealed, &id.SealPublic, &id.SealPrivate)
	if !ok {
		return nil, nil, errors.New("rebase credentials could not be opened")
	}
	values := &agentv1.SecretValues{}
	if err := proto.Unmarshal(raw, values); err != nil {
		return nil, nil, err
	}
	return p, values.Values, nil
}

// VerifyScan checks that a scan was signed by the platform for this cluster, and opens the
// registry credentials sealed to it.
func VerifyScan(id *Identity, b *agentv1.StartScan) (*agentv1.ScanPayload, map[string][]byte, error) {
	sum := sha256.Sum256(b.Payload)
	if !ed25519.Verify(id.PlatformKey, append([]byte(scanDomain), sum[:]...), b.Signature) {
		return nil, nil, errors.New("scan signature did not verify")
	}
	p := &agentv1.ScanPayload{}
	if err := proto.Unmarshal(b.Payload, p); err != nil {
		return nil, nil, err
	}
	if p.ClusterId != id.ClusterID {
		return nil, nil, errors.New("scan is for another cluster")
	}
	if !strings.Contains(p.Image, "@sha256:") {
		return nil, nil, errors.New("scan image isn't pinned by digest")
	}
	if b.Secrets == nil {
		return nil, nil, errors.New("scan carries no credentials")
	}
	msg := append(append([]byte(sealDomain), sum[:]...), b.Secrets.Sealed...)
	if !ed25519.Verify(id.PlatformKey, msg, b.Secrets.Signature) {
		return nil, nil, errors.New("scan credentials are not signed for this scan")
	}
	raw, ok := box.OpenAnonymous(nil, b.Secrets.Sealed, &id.SealPublic, &id.SealPrivate)
	if !ok {
		return nil, nil, errors.New("scan credentials could not be opened")
	}
	values := &agentv1.SecretValues{}
	if err := proto.Unmarshal(raw, values); err != nil {
		return nil, nil, err
	}
	return p, values.Values, nil
}

// queryMaxAge is how old a telemetry query may be, so a recorded one can't be replayed later.
const queryMaxAge = 2 * time.Minute

// VerifyQuery checks that a telemetry query was signed by the platform for this cluster,
// just now.
func VerifyQuery(id *Identity, q *agentv1.TelemetryQuery, now time.Time) (*agentv1.TelemetryQueryPayload, error) {
	sum := sha256.Sum256(q.Payload)
	if !ed25519.Verify(id.PlatformKey, append([]byte(queryDomain), sum[:]...), q.Signature) {
		return nil, errors.New("query signature did not verify")
	}
	p := &agentv1.TelemetryQueryPayload{}
	if err := proto.Unmarshal(q.Payload, p); err != nil {
		return nil, err
	}
	if p.ClusterId != id.ClusterID {
		return nil, errors.New("query is for another cluster")
	}
	if age := now.Sub(time.Unix(p.IssuedAt, 0)); age > queryMaxAge || age < -queryMaxAge {
		return nil, errors.New("query is too old")
	}
	return p, nil
}
