package api

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/google/uuid"
	"go.yaml.in/yaml/v3"

	"aduana/backend/internal/config"
)

func TestInstallManifestPullSecret(t *testing.T) {
	cfg := config.Config{AgentImage: "ghcr.io/acme/aduana-agent:1.0.0", AgentURL: "https://aduana.example.com", AgentVersion: "1.0.0"}

	plain, err := (&Server{cfg: cfg}).installManifest("tok", uuid.Nil, "dev")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plain, "imagePullSecrets") || strings.Contains(plain, "aduana-agent-pull") {
		t.Fatal("manifest without ADUANA_AGENT_PULL_SECRET references a pull secret")
	}

	cfg.AgentPullSecret = `{"auths":{"ghcr.io":{"auth":"eDp5"}}}`
	m, err := (&Server{cfg: cfg}).installManifest("", uuid.Nil, "dev")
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

// Agents push their own telemetry only when the platform names where, and each says
// which cluster it is, since all of them report to the same place.
func TestInstallManifestTellsAgentsWhereToPush(t *testing.T) {
	cfg := config.Config{AgentImage: "ghcr.io/acme/aduana-agent:1.0.0", AgentURL: "https://aduana.example.com", AgentVersion: "1.0.0"}
	cluster := uuid.MustParse("6f1c2a54-1111-4222-8333-444455556666")

	plain, err := (&Server{cfg: cfg}).installManifest("", cluster, "EU west, prod = 1")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plain, "OTEL_") || strings.Contains(plain, "aduana-agent-otlp") {
		t.Fatal("a manifest without an endpoint sets up telemetry")
	}

	cfg.AgentOTLP = config.AgentOTLP{Endpoint: "https://otel.example.com:4318", Protocol: "http/protobuf"}
	m, err := (&Server{cfg: cfg}).installManifest("", cluster, "EU west, prod = 1")
	if err != nil {
		t.Fatal(err)
	}
	env := agentEnv(t, m)
	if env["OTEL_EXPORTER_OTLP_ENDPOINT"] != "https://otel.example.com:4318" || env["OTEL_EXPORTER_OTLP_PROTOCOL"] != "http/protobuf" ||
		env["OTEL_RESOURCE_ATTRIBUTES"] != "aduana.cluster.id="+cluster.String()+",k8s.cluster.name=EU%20west%2C%20prod%20=%201" {
		t.Errorf("agent environment: %v", env)
	}
	if _, set := env["OTEL_EXPORTER_OTLP_HEADERS"]; set || strings.Contains(m, "aduana-agent-otlp") {
		t.Error("headers are set up without any")
	}

	// Headers usually hold a token, so they travel as a Secret, like the pull secret.
	cfg.AgentOTLP.Headers = `Authorization=Bearer "quoted" token,X-Scope=aduana`
	m, err = (&Server{cfg: cfg}).installManifest("", cluster, "EU west, prod = 1")
	if err != nil {
		t.Fatal(err)
	}
	if got := agentEnv(t, m)["OTEL_EXPORTER_OTLP_HEADERS"]; got != "secret:aduana-agent-otlp/headers" {
		t.Errorf("headers reach the agent as %q", got)
	}
	var found bool
	for _, doc := range strings.Split(m, "\n---\n") {
		var obj struct {
			Kind       string
			Metadata   struct{ Name, Namespace string }
			StringData map[string]string `yaml:"stringData"`
		}
		if err := yaml.Unmarshal([]byte(doc), &obj); err != nil {
			t.Fatalf("the manifest isn't valid YAML: %v", err)
		}
		if obj.Kind == "Secret" && obj.Metadata.Name == "aduana-agent-otlp" {
			found = obj.Metadata.Namespace == "aduana-system" && obj.StringData["headers"] == cfg.AgentOTLP.Headers
		}
	}
	if !found {
		t.Error("the headers Secret is missing or doesn't hold the headers as given")
	}
}

// agentEnv reads the agent container's environment from a manifest. A value that comes
// from a Secret reads as secret:<name>/<key>.
func agentEnv(t *testing.T, manifest string) map[string]string {
	t.Helper()
	for _, doc := range strings.Split(manifest, "\n---\n") {
		var d struct {
			Kind string
			Spec struct {
				Template struct {
					Spec struct {
						Containers []struct {
							Env []struct {
								Name      string
								Value     string
								ValueFrom struct {
									SecretKeyRef struct{ Name, Key string } `yaml:"secretKeyRef"`
								} `yaml:"valueFrom"`
							}
						}
					}
				}
			}
		}
		if err := yaml.Unmarshal([]byte(doc), &d); err != nil {
			t.Fatalf("the manifest isn't valid YAML: %v", err)
		}
		if d.Kind != "Deployment" {
			continue
		}
		out := map[string]string{}
		for _, e := range d.Spec.Template.Spec.Containers[0].Env {
			out[e.Name] = e.Value
			if ref := e.ValueFrom.SecretKeyRef; ref.Name != "" {
				out[e.Name] = "secret:" + ref.Name + "/" + ref.Key
			}
		}
		return out
	}
	t.Fatal("no Deployment in the manifest")
	return nil
}
