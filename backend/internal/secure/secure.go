// Package secure holds the small cryptographic building blocks used by the backend.
package secure

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"io"
)

// Keys derives purpose-specific keys from the master key.
type Keys struct {
	seal      cipher.AEAD
	csrf      []byte
	peer      []byte
	signing   ed25519.PrivateKey
}

func NewKeys(master []byte) (*Keys, error) {
	block, err := aes.NewCipher(derive(master, "seal"))
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Keys{seal: aead, csrf: derive(master, "csrf"), peer: derive(master, "peer"), signing: ed25519.NewKeyFromSeed(derive(master, "bundle-signing"))}, nil
}

func derive(master []byte, purpose string) []byte {
	m := hmac.New(sha256.New, master)
	m.Write([]byte("aduana/" + purpose))
	return m.Sum(nil)
}

// Seal encrypts plaintext with AES-256-GCM, binding it to aad.
func (k *Keys) Seal(plaintext, aad []byte) ([]byte, error) {
	nonce := make([]byte, k.seal.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	return k.seal.Seal(nonce, nonce, plaintext, aad), nil
}

func (k *Keys) Open(sealed, aad []byte) ([]byte, error) {
	n := k.seal.NonceSize()
	if len(sealed) < n {
		return nil, errors.New("sealed value too short")
	}
	return k.seal.Open(nil, sealed[:n], sealed[n:], aad)
}

// CSRFToken is bound to one session token, so it changes whenever the session rotates.
func (k *Keys) CSRFToken(sessionToken string) string {
	m := hmac.New(sha256.New, k.csrf)
	m.Write([]byte(sessionToken))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func (k *Keys) CheckCSRF(sessionToken, got string) bool {
	return subtle.ConstantTimeCompare([]byte(k.CSRFToken(sessionToken)), []byte(got)) == 1
}

// NewToken returns a URL-safe token with 256 bits of entropy.
func NewToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func HashToken(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}
