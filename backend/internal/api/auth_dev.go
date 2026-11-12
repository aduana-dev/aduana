package api

import (
	"net"
	"net/http"
	"time"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/store"
)

// devAdminEnabled re-checks the localhost guard at request time, so a config built
// without Load can't switch it on by accident.
func (s *Server) devAdminEnabled() bool {
	return s.cfg.DevAdminLogin && s.cfg.IsLocalDev() && s.cfg.AdminEmail != ""
}

// isLocalPeer accepts loopback and private addresses: under Docker the host's requests
// arrive from the bridge gateway, not 127.0.0.1.
func isLocalPeer(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate())
}

// devAdminLogin signs the local Admin straight into a full session, skipping password
// and MFA. Local development only: see config.DevAdminLogin.
func (s *Server) devAdminLogin(w http.ResponseWriter, r *http.Request) {
	// Uses the raw peer address, never proxy headers, so it can't be spoofed.
	if !s.devAdminEnabled() || !isLocalPeer(r) {
		http.NotFound(w, r)
		return
	}
	u, err := s.q.GetLocalUserByEmail(r.Context(), s.cfg.AdminEmail)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if u.DisabledAt != nil {
		s.fail(w, r, errBadCredentials)
		return
	}
	ctx := audit.WithActor(r.Context(), actorFor(u))
	ev := audit.Event{Action: "auth.login", TargetType: "user", TargetID: u.ID.String(), Changes: map[string]any{"method": "dev_admin"}}
	var token string
	var expires time.Time
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		if err := q.RecordLogin(ctx, u.ID); err != nil {
			return err
		}
		var err error
		token, expires, err = newSession(ctx, q, u, stageFull)
		return err
	})
	if err != nil {
		s.internal(w, r, err)
		return
	}
	s.setSessionCookie(w, token, expires)
	writeJSON(w, http.StatusOK, map[string]string{"next": ""})
}
