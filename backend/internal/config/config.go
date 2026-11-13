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
	DatabaseURL          string // aduana_app: serves requests
	MigrateDatabaseURL   string // aduana_owner: migrations and partition upkeep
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
	// DevAdminLogin lets the local Admin sign in with one click, skipping password and
	// MFA. Load refuses it unless the platform is served over plain HTTP on localhost.
	DevAdminLogin bool
}

// IsLocalDev is true only when the platform is served over plain HTTP on a loopback host.
func (c Config) IsLocalDev() bool {
	u, err := url.Parse(c.PublicURL)
	if err != nil || u.Scheme != "http" {
		return false
	}
	switch u.Hostname() {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}

// SecureCookies is true unless the platform is served over plain HTTP in development.
func (c Config) SecureCookies() bool { return strings.HasPrefix(c.PublicURL, "https://") }

func Load() (Config, error) {
	c := Config{
		HTTPAddr:           env("ADUANA_HTTP_ADDR", ":8080"),
		DatabaseURL:        os.Getenv("ADUANA_DATABASE_URL"),
		MigrateDatabaseURL: os.Getenv("ADUANA_MIGRATE_DATABASE_URL"),
		PublicURL:          strings.TrimRight(os.Getenv("ADUANA_PUBLIC_URL"), "/"),
		AgentURL:           strings.TrimRight(os.Getenv("ADUANA_AGENT_URL"), "/"),
		AgentImage:         env("ADUANA_AGENT_IMAGE", "aduana-agent:dev"),
		AgentVersion:       env("ADUANA_AGENT_VERSION", "0.3.1"),
		SecretStore:        env("ADUANA_SECRET_STORE", "builtin"),
		Vault: Vault{
			Addr: os.Getenv("ADUANA_VAULT_ADDR"), Mount: env("ADUANA_VAULT_MOUNT", "secret"), Auth: env("ADUANA_VAULT_AUTH", "kubernetes"),
			Role: os.Getenv("ADUANA_VAULT_ROLE"), SecretID: os.Getenv("ADUANA_VAULT_SECRET_ID"), Token: os.Getenv("ADUANA_VAULT_TOKEN"),
		},
		AdminEmail:    os.Getenv("ADUANA_ADMIN_EMAIL"),
		AdminPassword: os.Getenv("ADUANA_ADMIN_PASSWORD"),
		OIDC: OIDC{
			Issuer:       os.Getenv("ADUANA_OIDC_ISSUER"),
			ClientID:     os.Getenv("ADUANA_OIDC_CLIENT_ID"),
			ClientSecret: os.Getenv("ADUANA_OIDC_CLIENT_SECRET"),
			GroupsClaim:  env("ADUANA_OIDC_GROUPS_CLAIM", "groups"),
			Label:        env("ADUANA_OIDC_LABEL", "Single sign-on"),
		},
		TrustProxyHeaders: os.Getenv("ADUANA_TRUST_PROXY_HEADERS") == "true",
		DevAdminLogin:     os.Getenv("ADUANA_DEV_ADMIN_LOGIN") == "true",
	}
	if c.AgentURL == "" {
		c.AgentURL = c.PublicURL
	}
	var errs []error
	if c.DatabaseURL == "" {
		errs = append(errs, errors.New("ADUANA_DATABASE_URL is required"))
	}
	if c.MigrateDatabaseURL == "" {
		errs = append(errs, errors.New("ADUANA_MIGRATE_DATABASE_URL is required"))
	}
	if u, err := url.Parse(c.PublicURL); err != nil || u.Scheme == "" || u.Host == "" {
		errs = append(errs, errors.New("ADUANA_PUBLIC_URL must be an absolute URL"))
	}
	key, err := base64.StdEncoding.DecodeString(os.Getenv("ADUANA_MASTER_KEY"))
	if err != nil || len(key) != 32 {
		errs = append(errs, errors.New("ADUANA_MASTER_KEY must be 32 bytes, base64-encoded"))
	}
	c.MasterKey = key
	if c.OIDC.Enabled() && c.OIDC.ClientID == "" {
		errs = append(errs, errors.New("ADUANA_OIDC_CLIENT_ID is required when ADUANA_OIDC_ISSUER is set"))
	}
	if c.DevAdminLogin && !c.IsLocalDev() {
		errs = append(errs, errors.New("ADUANA_DEV_ADMIN_LOGIN is only allowed when ADUANA_PUBLIC_URL is http://localhost"))
	}
	if c.DevAdminLogin && c.AdminEmail == "" {
		errs = append(errs, errors.New("ADUANA_DEV_ADMIN_LOGIN needs ADUANA_ADMIN_EMAIL"))
	}
	if c.SecretStore != "builtin" && c.SecretStore != "vault" {
		errs = append(errs, errors.New("ADUANA_SECRET_STORE must be builtin or vault"))
	}
	if c.SecretStore == "vault" && c.Vault.Addr == "" {
		errs = append(errs, errors.New("ADUANA_VAULT_ADDR is required when the secret store is vault"))
	}
	months, err := strconv.Atoi(env("ADUANA_AUDIT_RETENTION_MONTHS", "12"))
	if err != nil || months < 1 {
		errs = append(errs, fmt.Errorf("ADUANA_AUDIT_RETENTION_MONTHS must be a positive number"))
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
