// Package secretstore keeps app secret values, either encrypted in Postgres or in Vault.
// The choice is made once at setup; nothing else in aduana knows which one is in use.
package secretstore

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"aduana/backend/internal/secure"
)

// Ref says where one version of a secret lives. Only one side is ever set.
type Ref struct {
	Ciphertext   []byte
	WrappedDEK   []byte
	KEKID        string
	VaultPath    *string
	VaultVersion *int32
}

type Store interface {
	Put(ctx context.Context, id uuid.UUID, version int32, value []byte) (Ref, error)
	Get(ctx context.Context, id uuid.UUID, version int32, ref Ref) ([]byte, error)
	Delete(ctx context.Context, id uuid.UUID) error
}

func aad(id uuid.UUID, version int32) []byte { return fmt.Appendf(nil, "secret:%s:%d", id, version) }

// Builtin is envelope encryption into Postgres.
type Builtin struct{ Keys *secure.Keys }

func (b Builtin) Put(_ context.Context, id uuid.UUID, version int32, value []byte) (Ref, error) {
	ciphertext, wrapped, err := b.Keys.EncryptSecret(value, aad(id, version))
	return Ref{Ciphertext: ciphertext, WrappedDEK: wrapped, KEKID: secure.KEKID}, err
}

func (b Builtin) Get(_ context.Context, id uuid.UUID, version int32, ref Ref) ([]byte, error) {
	return b.Keys.DecryptSecret(ref.Ciphertext, ref.WrappedDEK, aad(id, version))
}

func (Builtin) Delete(context.Context, uuid.UUID) error { return nil } // Rows go with the secret.

// VaultConfig selects how the backend signs in to Vault.
type VaultConfig struct {
	Addr     string
	Mount    string // KV v2 mount, such as secret
	Auth     string // kubernetes, approle, or token
	Role     string // Kubernetes auth role, or AppRole role ID
	SecretID string // AppRole secret ID
	Token    string // For auth=token, development only
	JWTPath  string
}

// Vault stores values in KV v2.
type Vault struct {
	cfg  VaultConfig
	http *http.Client

	mu    sync.Mutex
	token string
}

func NewVault(cfg VaultConfig) *Vault {
	if cfg.JWTPath == "" {
		cfg.JWTPath = "/var/run/secrets/kubernetes.io/serviceaccount/token"
	}
	cfg.Addr = strings.TrimRight(cfg.Addr, "/")
	return &Vault{cfg: cfg, http: &http.Client{Timeout: 10 * time.Second}}
}

func (v *Vault) login(ctx context.Context) (string, error) {
	var path string
	var body map[string]string
	switch v.cfg.Auth {
	case "token":
		return v.cfg.Token, nil
	case "approle":
		path, body = "/v1/auth/approle/login", map[string]string{"role_id": v.cfg.Role, "secret_id": v.cfg.SecretID}
	case "kubernetes":
		jwt, err := os.ReadFile(v.cfg.JWTPath)
		if err != nil {
			return "", err
		}
		path, body = "/v1/auth/kubernetes/login", map[string]string{"role": v.cfg.Role, "jwt": string(jwt)}
	default:
		return "", fmt.Errorf("unknown Vault auth method %q", v.cfg.Auth)
	}
	var out struct {
		Auth struct {
			ClientToken string `json:"client_token"`
		} `json:"auth"`
	}
	if status, err := v.call(ctx, http.MethodPost, path, "", body, &out); err != nil {
		return "", err
	} else if status != http.StatusOK {
		return "", fmt.Errorf("vault login returned status %d", status)
	}
	return out.Auth.ClientToken, nil
}

func (v *Vault) call(ctx context.Context, method, path, token string, in, out any) (int, error) {
	var body bytes.Buffer
	if in != nil {
		if err := json.NewEncoder(&body).Encode(in); err != nil {
			return 0, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, v.cfg.Addr+path, &body)
	if err != nil {
		return 0, err
	}
	if token != "" {
		req.Header.Set("X-Vault-Token", token)
	}
	res, err := v.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	if out != nil && res.StatusCode < 300 {
		if err := json.NewDecoder(res.Body).Decode(out); err != nil {
			return res.StatusCode, err
		}
	}
	return res.StatusCode, nil
}

// do signs in when needed, and once more if the token has expired.
func (v *Vault) do(ctx context.Context, method, path string, in, out any) (int, error) {
	for attempt := range 2 {
		v.mu.Lock()
		token := v.token
		v.mu.Unlock()
		if token == "" {
			var err error
			if token, err = v.login(ctx); err != nil {
				return 0, err
			}
			v.mu.Lock()
			v.token = token
			v.mu.Unlock()
		}
		status, err := v.call(ctx, method, path, token, in, out)
		if err != nil || status != http.StatusForbidden || attempt == 1 {
			return status, err
		}
		v.mu.Lock()
		v.token = ""
		v.mu.Unlock()
	}
	return 0, errors.New("unreachable")
}

func (v *Vault) path(id uuid.UUID) string { return "aduana/secrets/" + id.String() }

func (v *Vault) Put(ctx context.Context, id uuid.UUID, _ int32, value []byte) (Ref, error) {
	var out struct {
		Data struct {
			Version int32 `json:"version"`
		} `json:"data"`
	}
	in := map[string]any{"data": map[string]string{"value": base64.StdEncoding.EncodeToString(value)}}
	status, err := v.do(ctx, http.MethodPost, "/v1/"+v.cfg.Mount+"/data/"+v.path(id), in, &out)
	if err != nil {
		return Ref{}, err
	}
	if status >= 300 {
		return Ref{}, fmt.Errorf("vault write returned status %d", status)
	}
	path := v.path(id)
	return Ref{KEKID: "vault", VaultPath: &path, VaultVersion: &out.Data.Version}, nil
}

func (v *Vault) Get(ctx context.Context, _ uuid.UUID, _ int32, ref Ref) ([]byte, error) {
	if ref.VaultPath == nil || ref.VaultVersion == nil {
		return nil, errors.New("this secret isn't stored in Vault")
	}
	var out struct {
		Data struct {
			Data struct {
				Value string `json:"value"`
			} `json:"data"`
		} `json:"data"`
	}
	status, err := v.do(ctx, http.MethodGet, fmt.Sprintf("/v1/%s/data/%s?version=%d", v.cfg.Mount, *ref.VaultPath, *ref.VaultVersion), nil, &out)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("vault read returned status %d", status)
	}
	return base64.StdEncoding.DecodeString(out.Data.Data.Value)
}

func (v *Vault) Delete(ctx context.Context, id uuid.UUID) error {
	status, err := v.do(ctx, http.MethodDelete, "/v1/"+v.cfg.Mount+"/metadata/"+v.path(id), nil, nil)
	if err != nil {
		return err
	}
	if status >= 300 && status != http.StatusNotFound {
		return fmt.Errorf("vault delete returned status %d", status)
	}
	return nil
}
