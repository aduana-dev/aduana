package api

import "testing"

func TestLogoutEndsSession(t *testing.T) {
	e := newEnv(t)
	c, _ := e.signInAdmin()
	c.must(204, "POST", "/auth/logout", map[string]any{})
	if r := c.do("GET", "/auth/me", nil); r.Status != 401 {
		t.Fatalf("session survived logout: %d", r.Status)
	}
}

// Passwords and MFA are gone: sign-in is through the IdP only.
func TestNoLocalSignIn(t *testing.T) {
	e := newEnv(t)
	c := e.client()
	for _, path := range []string{"/auth/login", "/auth/dev-admin", "/auth/password", "/auth/mfa/verify"} {
		if r := c.do("POST", path, map[string]any{}); r.Status != 404 && r.Status != 405 {
			t.Fatalf("%s: %d", path, r.Status)
		}
	}
}
