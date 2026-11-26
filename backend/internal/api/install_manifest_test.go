package api

import (
	"encoding/base64"
	"strings"
	"testing"

	"aduana/backend/internal/config"
)

func TestInstallManifestPullSecret(t *testing.T) {
	cfg := config.Config{AgentImage: "ghcr.io/acme/aduana-agent:1.0.0", AgentURL: "https://aduana.example.com", AgentVersion: "1.0.0"}

	plain, err := (&Server{cfg: cfg}).installManifest("tok")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plain, "imagePullSecrets") || strings.Contains(plain, "aduana-agent-pull") {
		t.Fatal("manifest without ADUANA_AGENT_PULL_SECRET references a pull secret")
	}

	cfg.AgentPullSecret = `{"auths":{"ghcr.io":{"auth":"eDp5"}}}`
	m, err := (&Server{cfg: cfg}).installManifest("")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m, "imagePullSecrets:\n        - name: aduana-agent-pull") {
		t.Fatal("agent pod doesn't use the pull secret")
	}
	want := base64.StdEncoding.EncodeToString([]byte(cfg.AgentPullSecret))
	if !strings.Contains(m, ".dockerconfigjson: "+want) {
		t.Fatal("pull secret data missing")
	}
}
