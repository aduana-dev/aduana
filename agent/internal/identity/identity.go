// Package identity enrolls the agent and keeps its keys and progress in the cluster.
package identity

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"golang.org/x/crypto/nacl/box"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"aduana/agent/internal/bundle"
)

const (
	namespace  = "aduana-system"
	secretName = "aduana-agent-identity"
	stateName  = "aduana-agent-state"
)

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Load returns the stored identity, enrolling first if there is none or if a new token
// was installed, which is how a cluster is re-enrolled.
func Load(ctx context.Context, cs kubernetes.Interface, platformURL, token, version string) (*bundle.Identity, error) {
	secrets := cs.CoreV1().Secrets(namespace)
	stored, err := secrets.Get(ctx, secretName, metav1.GetOptions{})
	if err == nil && string(stored.Data["tokenHash"]) == tokenHash(token) {
		return decode(stored.Data)
	}
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, err
	}
	// The token is single-use: once the platform accepts it, the identity must be stored
	// even if this pod is told to stop (it lost the leader lease, or is being replaced).
	// Otherwise the token is spent, nothing holds the keys, and every pod after this one
	// is refused with 401.
	ctx = context.WithoutCancel(ctx)
	id, data, err := enroll(ctx, platformURL, token, version)
	if err != nil {
		return nil, err
	}
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: namespace}, Data: data}
	if stored != nil && stored.Name != "" {
		// A different cluster ID means a different platform, whose revisions start over.
		if string(stored.Data["clusterId"]) != id.ClusterID {
			err := cs.CoreV1().ConfigMaps(namespace).Delete(ctx, stateName, metav1.DeleteOptions{})
			if err != nil && !apierrors.IsNotFound(err) {
				return nil, err
			}
		}
		s.ResourceVersion = stored.ResourceVersion
		_, err = secrets.Update(ctx, s, metav1.UpdateOptions{})
	} else {
		_, err = secrets.Create(ctx, s, metav1.CreateOptions{})
	}
	return id, err
}

func enroll(ctx context.Context, platformURL, token, version string) (*bundle.Identity, map[string][]byte, error) {
	if token == "" {
		return nil, nil, errors.New("no enrollment token is installed")
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	sealPub, sealPriv, err := box.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	b64 := base64.StdEncoding.EncodeToString
	body, err := json.Marshal(map[string]string{
		"token": token, "signingKey": b64(pub), "sealingKey": b64(sealPub[:]), "agentVersion": version,
	})
	if err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, platformURL+"/api/v1/agent/enroll", bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 30 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("enrollment refused with status %d; the token may be expired or used", res.StatusCode)
	}
	var out struct {
		ClusterID   string `json:"clusterId"`
		PlatformKey string `json:"platformKey"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return nil, nil, err
	}
	platform, err := base64.StdEncoding.DecodeString(out.PlatformKey)
	if err != nil {
		return nil, nil, err
	}
	data := map[string][]byte{
		"clusterId": []byte(out.ClusterID), "signing": priv, "sealPublic": sealPub[:], "sealPrivate": sealPriv[:],
		"platformKey": platform, "tokenHash": []byte(tokenHash(token)),
	}
	id, err := decode(data)
	return id, data, err
}

func decode(d map[string][]byte) (*bundle.Identity, error) {
	if len(d["signing"]) != ed25519.PrivateKeySize || len(d["sealPublic"]) != 32 ||
		len(d["sealPrivate"]) != 32 || len(d["platformKey"]) != ed25519.PublicKeySize {
		return nil, errors.New("stored identity is damaged; re-enroll this cluster")
	}
	id := &bundle.Identity{ClusterID: string(d["clusterId"]), Signing: d["signing"], PlatformKey: d["platformKey"]}
	copy(id.SealPublic[:], d["sealPublic"])
	copy(id.SealPrivate[:], d["sealPrivate"])
	return id, nil
}

// State remembers applied revisions, which is what stops an old bundle being replayed.
type State struct {
	cs      kubernetes.Interface
	mu      sync.Mutex
	applied map[string]int64
}

func LoadState(ctx context.Context, cs kubernetes.Interface) (*State, error) {
	s := &State{cs: cs, applied: map[string]int64{}}
	cm, err := cs.CoreV1().ConfigMaps(namespace).Get(ctx, stateName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	for scope, v := range cm.Data {
		// ConfigMap keys can't hold every character, but scopes are UUIDs and "cluster".
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			s.applied[scope] = n
		}
	}
	return s, nil
}

func (s *State) Applied(scope string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.applied[scope]
}

func (s *State) All() map[string]int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]int64, len(s.applied))
	for k, v := range s.applied {
		out[k] = v
	}
	return out
}

// Record saves a revision only after it applied in full, so a crash retries it.
func (s *State) Record(ctx context.Context, scope string, revision int64) error {
	s.mu.Lock()
	s.applied[scope] = revision
	data := make(map[string]string, len(s.applied))
	for k, v := range s.applied {
		data[k] = strconv.FormatInt(v, 10)
	}
	s.mu.Unlock()
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: stateName, Namespace: namespace}, Data: data}
	configMaps := s.cs.CoreV1().ConfigMaps(namespace)
	_, err := configMaps.Update(ctx, cm, metav1.UpdateOptions{})
	if apierrors.IsNotFound(err) {
		_, err = configMaps.Create(ctx, cm, metav1.CreateOptions{})
	}
	return err
}
