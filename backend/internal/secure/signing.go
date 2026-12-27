package secure

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"io"

	"golang.org/x/crypto/nacl/box"
)

// KEKID names the key that wraps data keys, so that keys can be rotated later.
const KEKID = "master-1"

const (
	bundleDomain = "aduana-bundle-v1"
	buildDomain  = "aduana-build-v1"
	scanDomain   = "aduana-scan-v1"
	rebaseDomain = "aduana-rebase-v1"
	queryDomain  = "aduana-query-v1"
	sealDomain   = "aduana-secrets-v1"
	helloDomain  = "aduana-agent-hello-v1"
)

// PlatformPublicKey is the key agents use to verify bundles.
func (k *Keys) PlatformPublicKey() ed25519.PublicKey {
	return k.signing.Public().(ed25519.PublicKey)
}

// SignBundle returns the digest of a serialized bundle and the platform's signature.
func (k *Keys) SignBundle(payload []byte) (digest, signature []byte) {
	sum := sha256.Sum256(payload)
	return sum[:], ed25519.Sign(k.signing, append([]byte(bundleDomain), sum[:]...))
}

// SignBuild authorizes one build, so that only the platform can make an agent run it.
func (k *Keys) SignBuild(payload []byte) (digest, signature []byte) {
	sum := sha256.Sum256(payload)
	return sum[:], ed25519.Sign(k.signing, append([]byte(buildDomain), sum[:]...))
}

// SignRebase authorizes one base image update, so that only the platform can make an agent
// change an app's image.
func (k *Keys) SignRebase(payload []byte) (digest, signature []byte) {
	sum := sha256.Sum256(payload)
	return sum[:], ed25519.Sign(k.signing, append([]byte(rebaseDomain), sum[:]...))
}

// SignScan authorizes one image scan, so that only the platform can make an agent pull an image.
func (k *Keys) SignScan(payload []byte) (digest, signature []byte) {
	sum := sha256.Sum256(payload)
	return sum[:], ed25519.Sign(k.signing, append([]byte(scanDomain), sum[:]...))
}

// SignQuery authorizes one telemetry query, so that only the platform can make an agent
// read its cluster's telemetry store.
func (k *Keys) SignQuery(payload []byte) []byte {
	sum := sha256.Sum256(payload)
	return ed25519.Sign(k.signing, append([]byte(queryDomain), sum[:]...))
}

// SealFor encrypts plaintext to an agent's public key and signs the result, tying it to
// one bundle so it can't be replayed alongside another.
func (k *Keys) SealFor(agentKey, digest, plaintext []byte) (sealed, signature []byte, err error) {
	if len(agentKey) != 32 {
		return nil, nil, errors.New("agent sealing key has the wrong length")
	}
	var pub [32]byte
	copy(pub[:], agentKey)
	sealed, err = box.SealAnonymous(nil, plaintext, &pub, rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	msg := append(append([]byte(sealDomain), digest...), sealed...)
	return sealed, ed25519.Sign(k.signing, msg), nil
}

// VerifyHello checks that an agent signed the challenge with its enrolled key.
func VerifyHello(agentKey, nonce []byte, clusterID string, signature []byte) bool {
	if len(agentKey) != ed25519.PublicKeySize {
		return false
	}
	msg := append(append([]byte(helloDomain), nonce...), clusterID...)
	return ed25519.Verify(agentKey, msg, signature)
}

// EncryptSecret applies envelope encryption: a fresh data key per version, wrapped by
// the master key. aad binds the ciphertext to its row.
func (k *Keys) EncryptSecret(value, aad []byte) (ciphertext, wrappedDEK []byte, err error) {
	dek := make([]byte, 32)
	if _, err := rand.Read(dek); err != nil {
		return nil, nil, err
	}
	gcm, err := newGCM(dek)
	if err != nil {
		return nil, nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, nil, err
	}
	wrapped, err := k.Seal(dek, aad)
	if err != nil {
		return nil, nil, err
	}
	return gcm.Seal(nonce, nonce, value, aad), wrapped, nil
}

func (k *Keys) DecryptSecret(ciphertext, wrappedDEK, aad []byte) ([]byte, error) {
	dek, err := k.Open(wrappedDEK, aad)
	if err != nil {
		return nil, err
	}
	gcm, err := newGCM(dek)
	if err != nil {
		return nil, err
	}
	n := gcm.NonceSize()
	if len(ciphertext) < n {
		return nil, errors.New("ciphertext too short")
	}
	return gcm.Open(nil, ciphertext[:n], ciphertext[n:], aad)
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
