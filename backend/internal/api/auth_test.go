package api

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestFirstRunSetupAndAudit(t *testing.T) {
	e := newEnv(t)
	c := e.client()

	if r := c.do("POST", "/auth/login", loginRequest{adminEmail, "wrong"}); r.Status != 401 {
		t.Fatalf("wrong password: %d", r.Status)
	}
	c.must(200, "POST", "/auth/login", loginRequest{adminEmail, adminPassword})
	c.refresh()

	// A session mid-setup reaches nothing else.
	if r := c.do("GET", "/projects", nil); r.Code() != "setup_required" {
		t.Fatalf("setup session reached projects: %d %s", r.Status, r.Body)
	}
	// MFA can't be skipped ahead of the password change.
	if r := c.do("POST", "/auth/mfa/enroll", map[string]any{}); r.Status != 409 {
		t.Fatalf("enroll before password change: %d", r.Status)
	}
	if r := c.do("POST", "/auth/password", passwordRequest{adminPassword, "short"}); r.Status != 400 {
		t.Fatalf("short password: %d", r.Status)
	}
	c.must(200, "POST", "/auth/password", passwordRequest{adminPassword, newPassword})
	if r := c.do("GET", "/projects", nil); r.Code() != "setup_required" {
		t.Fatalf("session without MFA reached projects: %d", r.Status)
	}
	var enroll struct{ Secret string }
	c.must(200, "POST", "/auth/mfa/enroll", map[string]any{}).json(t, &enroll)
	if r := c.do("POST", "/auth/mfa/confirm", codeRequest{"000000"}); r.Status != 401 {
		t.Fatalf("bad confirm code: %d", r.Status)
	}
	var done struct{ RecoveryCodes []string }
	c.must(200, "POST", "/auth/mfa/confirm", codeRequest{code(t, enroll.Secret, time.Now())}).json(t, &done)
	if len(done.RecoveryCodes) != recoveryCodeCount {
		t.Fatalf("got %d recovery codes", len(done.RecoveryCodes))
	}

	// The token rotated, so the old CSRF token no longer works.
	if r := c.do("POST", "/projects", nameRequest{"Payments"}); r.Code() != "csrf" {
		t.Fatalf("stale CSRF accepted: %d %s", r.Status, r.Body)
	}
	c.refresh()
	c.must(201, "POST", "/projects", nameRequest{"Payments"})

	events := c.audit("")
	for _, want := range []struct{ action, outcome string }{
		{"user.bootstrap", "success"}, {"auth.login", "failed"}, {"auth.password_accepted", "success"},
		{"auth.password_change", "success"}, {"auth.mfa_enrolled", "success"}, {"project.create", "success"},
	} {
		if !hasEvent(events, want.action, want.outcome) {
			t.Errorf("missing audit event %s/%s", want.action, want.outcome)
		}
	}
	for _, ev := range events {
		if containsAny(string(ev.Changes), adminPassword, newPassword, enroll.Secret) {
			t.Errorf("audit event %s leaks a secret: %s", ev.Action, ev.Changes)
		}
	}
}

func TestSecondSignInNeedsMFAAndCodesWorkOnce(t *testing.T) {
	e := newEnv(t)
	admin, recovery := e.signInAdmin()

	c := e.client()
	c.must(200, "POST", "/auth/login", loginRequest{adminEmail, newPassword})
	c.refresh()
	if r := c.do("GET", "/projects", nil); r.Code() != "setup_required" {
		t.Fatalf("password alone reached projects: %d", r.Status)
	}
	// The code used to confirm enrollment was consumed, so replaying it fails.
	if r := c.do("POST", "/auth/mfa/verify", verifyRequest{Code: code(t, e.totpSeed, time.Now())}); r.Status != 401 {
		t.Fatalf("replayed TOTP accepted: %d", r.Status)
	}
	c.must(200, "POST", "/auth/mfa/verify", verifyRequest{RecoveryCode: strings.ToLower(recovery[0])})
	c.refresh()
	c.must(200, "GET", "/projects", nil)

	again := e.client()
	again.must(200, "POST", "/auth/login", loginRequest{adminEmail, newPassword})
	again.refresh()
	if r := again.do("POST", "/auth/mfa/verify", verifyRequest{RecoveryCode: recovery[0]}); r.Status != 401 {
		t.Fatalf("recovery code worked twice: %d", r.Status)
	}
	// A later time step is a fresh code.
	again.must(200, "POST", "/auth/mfa/verify", verifyRequest{Code: code(t, e.totpSeed, time.Now().Add(totpPeriod*time.Second))})

	if !hasEvent(admin.audit(""), "auth.login", "failed") {
		t.Error("failed MFA was not audited")
	}
}

func TestLockoutAfterRepeatedFailures(t *testing.T) {
	e := newEnv(t)
	e.signInAdmin()
	c := e.client()
	for range maxFailures {
		c.do("POST", "/auth/login", loginRequest{adminEmail, "wrong"})
	}
	if r := c.do("POST", "/auth/login", loginRequest{adminEmail, newPassword}); r.Status != 401 {
		t.Fatalf("locked account signed in: %d", r.Status)
	}
	// Retrying during the lock must not extend it.
	var before, after time.Time
	q := "SELECT locked_until FROM users WHERE is_local"
	if err := e.app.QueryRow(context.Background(), q).Scan(&before); err != nil {
		t.Fatal(err)
	}
	c.do("POST", "/auth/login", loginRequest{adminEmail, "wrong"})
	if err := e.app.QueryRow(context.Background(), q).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if !after.Equal(before) {
		t.Fatal("lock was extended by a retry")
	}
}

func TestLogoutEndsSession(t *testing.T) {
	e := newEnv(t)
	c, _ := e.signInAdmin()
	c.must(204, "POST", "/auth/logout", map[string]any{})
	if r := c.do("GET", "/auth/me", nil); r.Status != 401 {
		t.Fatalf("session survived logout: %d", r.Status)
	}
}

func TestPasswordResponsesDoNotRevealAccounts(t *testing.T) {
	e := newEnv(t)
	c := e.client()
	a := c.do("POST", "/auth/login", loginRequest{"nobody@test.local", "wrong"})
	b := c.do("POST", "/auth/login", loginRequest{adminEmail, "wrong"})
	if a.Status != b.Status || string(a.Body) != string(b.Body) {
		t.Fatalf("responses differ: %s vs %s", a.Body, b.Body)
	}
}
