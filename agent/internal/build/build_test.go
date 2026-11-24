package build

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	agentv1 "aduana/proto/agent/v1"
)

func cloneEnv(p *agentv1.BuildPayload) map[string]string {
	out := map[string]string{}
	for _, e := range job("b", p, false).Spec.Template.Spec.InitContainers[0].Env {
		out[e.Name] = e.Value
	}
	return out
}

func TestCloneSettingsFollowTheConnection(t *testing.T) {
	strict := cloneEnv(&agentv1.BuildPayload{GitAuth: "bearer"})
	if strict["SKIP_TLS_VERIFY"] != "false" || strict["GIT_AUTH"] != "bearer" {
		t.Fatalf("strict: %v", strict)
	}
	if cloneEnv(&agentv1.BuildPayload{SkipTlsVerify: true})["SKIP_TLS_VERIFY"] != "true" {
		t.Fatal("skip not applied")
	}
	for k, v := range strict {
		if strings.Contains(v, "token") && k != "GIT_AUTH" {
			t.Fatalf("token in the Job spec: %s=%s", k, v)
		}
	}
}

// Runs the real script with a stub git that records its arguments.
func runClone(t *testing.T, env map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	creds := filepath.Join(dir, "creds")
	if err := os.MkdirAll(creds, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(creds, "git_token"), []byte("s3cret"), 0o600); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "calls")
	stub := filepath.Join(dir, "git")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nprintf '%s|' \"$@\" >> "+log+"\necho >> "+log+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	script := strings.NewReplacer("/creds/", creds+"/", "/workspace", filepath.Join(dir, "ws")).Replace(cloneScript)
	if err := os.MkdirAll(filepath.Join(dir, "ws"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", script)
	cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "HOME=" + dir, "CLONE_URL=https://bb/scm/a/b.git", "BRANCH=main", "COMMIT=abc", "GIT_USERNAME=x-token-auth"}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	raw, _ := os.ReadFile(log)
	return string(raw)
}

func TestBitbucketClonesWithAnAuthorizationHeader(t *testing.T) {
	calls := runClone(t, map[string]string{"GIT_AUTH": "bearer", "SKIP_TLS_VERIFY": "false"})
	if !strings.Contains(calls, "-c|http.extraHeader=Authorization: Bearer s3cret|clone|") {
		t.Fatalf("calls: %s", calls)
	}
	if strings.Contains(calls, "sslVerify") {
		t.Fatal("certificate checks were turned off without being asked")
	}
	if !strings.Contains(calls, "--branch|main|https://bb/scm/a/b.git|") || !strings.Contains(calls, "checkout|-q|abc|") {
		t.Fatalf("calls: %s", calls)
	}
}

func TestSkipTLSAddsSSLVerifyFalse(t *testing.T) {
	calls := runClone(t, map[string]string{"GIT_AUTH": "bearer", "SKIP_TLS_VERIFY": "true"})
	if !strings.Contains(calls, "-c|http.sslVerify=false|clone|") {
		t.Fatalf("calls: %s", calls)
	}
}
