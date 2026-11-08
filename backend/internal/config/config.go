// Package config reads backend settings from the environment.
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
)

type OIDC struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	GroupsClaim  string
	Label        string
}

func (o OIDC) Enabled() bool { return o.Issuer != "" }

// Vault is used when the secret store is vault.
type Vault struct {
	Addr, Mount, Auth, Role, SecretID, Token string
}

type Config struct {
	HTTPAddr             string
	DatabaseURL          string // ek8s_app: serves requests
	MigrateDatabaseURL   string // ek8s_owner: migrations and partition upkeep
	MasterKey            []byte
	PublicURL            string
	AgentURL             string // Where agents dial; defaults to PublicURL
	AgentImage           string
	AgentVersion         string // What agents should be running
	SecretStore          string // builtin or vault
	Vault                Vault
	AdminEmail           string
	AdminPassword        string
	OIDC                 OIDC
	TrustProxyHeaders    bool
	AuditRetentionMonths int
}

// SecureCookies is true unless the platform is served over plain HTTP in development.
func (c Config) SecureCookies() bool { return strings.HasPrefix(c.PublicURL, "https://") }

func Load() (Config, error) {
	c := Config{
		HTTPAddr:           env("EK8S_HTTP_ADDR", ":8080"),
		DatabaseURL:        os.Getenv("EK8S_DATABASE_URL"),
		MigrateDatabaseURL: os.Getenv("EK8S_MIGRATE_DATABASE_URL"),
		PublicURL:          strings.TrimRight(os.Getenv("EK8S_PUBLIC_URL"), "/"),
		AgentURL:           strings.TrimRight(os.Getenv("EK8S_AGENT_URL"), "/"),
		AgentImage:         env("EK8S_AGENT_IMAGE", "ek8s-agent:dev"),
		AgentVersion:       env("EK8S_AGENT_VERSION", "0.2.3"),
		SecretStore:        env("EK8S_SECRET_STORE", "builtin"),
		Vault: Vault{
			Addr: os.Getenv("EK8S_VAULT_ADDR"), Mount: env("EK8S_VAULT_MOUNT", "secret"), Auth: env("EK8S_VAULT_AUTH", "kubernetes"),
			Role: os.Getenv("EK8S_VAULT_ROLE"), SecretID: os.Getenv("EK8S_VAULT_SECRET_ID"), Token: os.Getenv("EK8S_VAULT_TOKEN"),
		},
		AdminEmail:    os.Getenv("EK8S_ADMIN_EMAIL"),
		AdminPassword: os.Getenv("EK8S_ADMIN_PASSWORD"),
		OIDC: OIDC{
			Issuer:       os.Getenv("EK8S_OIDC_ISSUER"),
			ClientID:     os.Getenv("EK8S_OIDC_CLIENT_ID"),
			ClientSecret: os.Getenv("EK8S_OIDC_CLIENT_SECRET"),
			GroupsClaim:  env("EK8S_OIDC_GROUPS_CLAIM", "groups"),
			Label:        env("EK8S_OIDC_LABEL", "Single sign-on"),
		},
		TrustProxyHeaders: os.Getenv("EK8S_TRUST_PROXY_HEADERS") == "true",
	}
	if c.AgentURL == "" {
		c.AgentURL = c.PublicURL
	}
	var errs []error
	if c.DatabaseURL == "" {
		errs = append(errs, errors.New("EK8S_DATABASE_URL is required"))
	}
	if c.MigrateDatabaseURL == "" {
		errs = append(errs, errors.New("EK8S_MIGRATE_DATABASE_URL is required"))
	}
	if u, err := url.Parse(c.PublicURL); err != nil || u.Scheme == "" || u.Host == "" {
		errs = append(errs, errors.New("EK8S_PUBLIC_URL must be an absolute URL"))
	}
	key, err := base64.StdEncoding.DecodeString(os.Getenv("EK8S_MASTER_KEY"))
	if err != nil || len(key) != 32 {
		errs = append(errs, errors.New("EK8S_MASTER_KEY must be 32 bytes, base64-encoded"))
	}
	c.MasterKey = key
	if c.OIDC.Enabled() && c.OIDC.ClientID == "" {
		errs = append(errs, errors.New("EK8S_OIDC_CLIENT_ID is required when EK8S_OIDC_ISSUER is set"))
	}
	if c.SecretStore != "builtin" && c.SecretStore != "vault" {
		errs = append(errs, errors.New("EK8S_SECRET_STORE must be builtin or vault"))
	}
	if c.SecretStore == "vault" && c.Vault.Addr == "" {
		errs = append(errs, errors.New("EK8S_VAULT_ADDR is required when the secret store is vault"))
	}
	months, err := strconv.Atoi(env("EK8S_AUDIT_RETENTION_MONTHS", "12"))
	if err != nil || months < 1 {
		errs = append(errs, fmt.Errorf("EK8S_AUDIT_RETENTION_MONTHS must be a positive number"))
	}
	c.AuditRetentionMonths = months
	return c, errors.Join(errs...)
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
