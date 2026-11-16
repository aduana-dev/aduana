package api

import (
	"context"
	"encoding/base32"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/authz"
	"aduana/backend/internal/secure"
	"aduana/backend/internal/store"
)

const (
	stageSetup = "setup"
	stageMFA   = "mfa"
	stageFull  = "full"

	maxFailures       = 5
	lockDuration      = 15 * time.Minute
	minPasswordLength = 12
	recoveryCodeCount = 10
	totpPeriod        = 30
)

// A real hash to compare against when the account is unknown, so that timing does
// not reveal whether an email exists.
var dummyHash, _ = secure.HashPassword("aduana-unknown-account")

var errBadCredentials = &apiError{http.StatusUnauthorized, "bad_credentials", "that email or password is wrong"}
var errBadCode = &apiError{http.StatusUnauthorized, "bad_code", "that code is wrong or was already used"}

func (s *Server) authConfig(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"oidcEnabled": s.oidc != nil, "oidcLabel": s.cfg.OIDC.Label, "devAdminLogin": s.devAdminEnabled(),
	})
}

func (s *Server) setSessionCookie(w http.ResponseWriter, token string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: token, Path: "/", Expires: expires,
		HttpOnly: true, Secure: s.cfg.SecureCookies(), SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: s.cfg.SecureCookies(), SameSite: http.SameSiteLaxMode,
	})
}

func newSession(ctx context.Context, q *store.Queries, u store.User, stage string) (string, time.Time, error) {
	token, err := secure.NewToken()
	if err != nil {
		return "", time.Time{}, err
	}
	ttl := partialSession
	if stage == stageFull {
		ttl = fullSession
	}
	expires := time.Now().Add(ttl)
	_, err = q.CreateSession(ctx, store.CreateSessionParams{
		UserID: u.ID, TokenHash: secure.HashToken(token), Stage: stage, ExpiresAt: expires,
	})
	return token, expires, err
}

// promote rotates the token as the session reaches full access.
func promote(ctx context.Context, q *store.Queries, sess *session) (string, time.Time, error) {
	token, err := secure.NewToken()
	if err != nil {
		return "", time.Time{}, err
	}
	expires := time.Now().Add(fullSession)
	err = q.UpgradeSession(ctx, store.UpgradeSessionParams{
		ID: sess.ID, TokenHash: secure.HashToken(token), Stage: stageFull, ExpiresAt: expires,
	})
	return token, expires, err
}

func nextStep(u store.User, stage string) string {
	switch {
	case stage == stageFull:
		return ""
	case stage == stageMFA:
		return "verify_mfa"
	case u.MustChangePassword:
		return "change_password"
	default:
		return "enroll_mfa"
	}
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	email := truncate(strings.TrimSpace(req.Email), 254)
	ctx := audit.WithActor(r.Context(), audit.Actor{Type: "anonymous", Label: email})
	ev := audit.Event{Action: "auth.login", TargetType: "user", TargetID: email, Changes: map[string]any{"method": "password"}}

	u, err := s.q.GetLocalUserByEmail(ctx, email)
	if errors.Is(err, pgx.ErrNoRows) {
		secure.CheckPassword(dummyHash, req.Password)
		ev.Outcome = audit.OutcomeFailed
		if err := s.audit.Record(ctx, ev); err != nil {
			s.internal(w, r, err)
			return
		}
		s.fail(w, r, errBadCredentials)
		return
	}
	if err != nil {
		s.internal(w, r, err)
		return
	}
	ev.TargetID = u.ID.String()
	ctx = audit.WithActor(ctx, actorFor(u))

	locked := u.LockedUntil != nil && u.LockedUntil.After(time.Now())
	if locked || u.DisabledAt != nil || !secure.CheckPassword(*u.PasswordHash, req.Password) {
		ev.Outcome = audit.OutcomeFailed
		err := s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
			return recordFailure(ctx, q, u, locked)
		})
		if err != nil {
			s.internal(w, r, err)
			return
		}
		s.fail(w, r, errBadCredentials)
		return
	}

	stage := stageMFA
	if u.MustChangePassword || u.TotpConfirmedAt == nil {
		stage = stageSetup
	}
	var token string
	var expires time.Time
	ev.Action = "auth.password_accepted" // Sign-in completes at MFA.
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		if err := q.RecordLogin(ctx, u.ID); err != nil {
			return err
		}
		var err error
		token, expires, err = newSession(ctx, q, u, stage)
		return err
	})
	if err != nil {
		s.internal(w, r, err)
		return
	}
	s.setSessionCookie(w, token, expires)
	writeJSON(w, http.StatusOK, map[string]string{"next": nextStep(u, stage)})
}

// recordFailure counts a failure and locks the account at the limit. Attempts during
// a lock do not extend it, so retrying can't keep the Admin locked out indefinitely.
func recordFailure(ctx context.Context, q *store.Queries, u store.User, alreadyLocked bool) error {
	if alreadyLocked {
		return nil
	}
	var until *time.Time
	if u.LockedUntil != nil {
		// The last lock has ended, so this failure starts a fresh count.
		return q.ResetFailedLogins(ctx, store.ResetFailedLoginsParams{ID: u.ID, FailedLogins: 1})
	}
	if u.FailedLogins+1 >= maxFailures {
		t := time.Now().Add(lockDuration)
		until = &t
	}
	return q.RecordFailedLogin(ctx, store.RecordFailedLoginParams{ID: u.ID, LockedUntil: until})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r.Context())
	ev := audit.Event{Action: "auth.logout", TargetType: "user", TargetID: sess.UserID.String()}
	err := s.audit.Mutate(r.Context(), ev, func(q *store.Queries, _ *audit.Event) error {
		return q.DeleteSession(r.Context(), sess.ID)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.clearSessionCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r.Context())
	access := authz.Access{Role: authz.Role(sess.User.Role), Permissions: []authz.Permission{}, Projects: []authz.ProjectAccess{},
		Teams: []uuid.UUID{}, Maintains: []uuid.UUID{}}
	if sess.Stage == stageFull {
		eff, err := authz.Load(r.Context(), s.q, sess.UserID)
		if err != nil {
			s.internal(w, r, err)
			return
		}
		access = eff.Access()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"user": map[string]any{
			"id": sess.User.ID, "email": sess.User.Email, "displayName": sess.User.DisplayName, "isLocal": sess.User.IsLocal,
		},
		"stage": sess.Stage, "next": nextStep(sess.User, sess.Stage),
		"csrfToken": s.keys.CSRFToken(sess.Token), "access": access,
	})
}

type passwordRequest struct {
	CurrentPassword string `json:"currentPassword"`
	NewPassword     string `json:"newPassword"`
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r.Context())
	var req passwordRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if !sess.User.IsLocal || sess.Stage != stageSetup || !sess.User.MustChangePassword {
		s.fail(w, r, conflict("your password can't be changed at this step"))
		return
	}
	if !secure.CheckPassword(*sess.User.PasswordHash, req.CurrentPassword) {
		s.fail(w, r, errBadCredentials)
		return
	}
	if len(req.NewPassword) < minPasswordLength {
		s.fail(w, r, badRequest("use at least 12 characters"))
		return
	}
	if req.NewPassword == req.CurrentPassword {
		s.fail(w, r, badRequest("choose a different password"))
		return
	}
	hash, err := secure.HashPassword(req.NewPassword)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	ev := audit.Event{Action: "auth.password_change", TargetType: "user", TargetID: sess.UserID.String()}
	err = s.audit.Mutate(r.Context(), ev, func(q *store.Queries, _ *audit.Event) error {
		return q.SetPassword(r.Context(), store.SetPasswordParams{ID: sess.UserID, PasswordHash: &hash})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"next": "enroll_mfa"})
}

func totpAAD(u store.User) []byte { return []byte("totp:" + u.ID.String()) }

func (s *Server) mfaEnroll(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r.Context())
	u := sess.User
	if !u.IsLocal || sess.Stage != stageSetup || u.MustChangePassword || u.TotpConfirmedAt != nil {
		s.fail(w, r, conflict("MFA can't be set up at this step"))
		return
	}
	key, err := totp.Generate(totp.GenerateOpts{Issuer: "aduana", AccountName: u.Email, Period: totpPeriod, Digits: otp.DigitsSix})
	if err != nil {
		s.internal(w, r, err)
		return
	}
	sealed, err := s.keys.Seal([]byte(key.Secret()), totpAAD(u))
	if err != nil {
		s.internal(w, r, err)
		return
	}
	ev := audit.Event{Action: "auth.mfa_enroll_start", TargetType: "user", TargetID: u.ID.String()}
	err = s.audit.Mutate(r.Context(), ev, func(q *store.Queries, _ *audit.Event) error {
		return q.SetTOTPSecret(r.Context(), store.SetTOTPSecretParams{ID: u.ID, TotpSecret: sealed})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"otpauthUrl": key.URL(), "secret": key.Secret()})
}

// matchTOTP returns the time step a code belongs to, allowing one step of clock skew.
func (s *Server) matchTOTP(u store.User, code string) (int64, bool) {
	if u.TotpSecret == nil {
		return 0, false
	}
	raw, err := s.keys.Open(u.TotpSecret, totpAAD(u))
	if err != nil {
		return 0, false
	}
	if _, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(string(raw)); err != nil {
		return 0, false
	}
	now := time.Now().Unix() / totpPeriod
	for step := now - 1; step <= now+1; step++ {
		want, err := totp.GenerateCodeCustom(string(raw), time.Unix(step*totpPeriod, 0), totp.ValidateOpts{
			Period: totpPeriod, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1,
		})
		if err == nil && want == strings.TrimSpace(code) {
			return step, true
		}
	}
	return 0, false
}

type codeRequest struct {
	Code string `json:"code"`
}

func (s *Server) mfaConfirm(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r.Context())
	u := sess.User
	var req codeRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if !u.IsLocal || sess.Stage != stageSetup || u.MustChangePassword || u.TotpConfirmedAt != nil {
		s.fail(w, r, conflict("MFA can't be confirmed at this step"))
		return
	}
	step, ok := s.matchTOTP(u, req.Code)
	if !ok {
		s.fail(w, r, errBadCode)
		return
	}
	codes := make([]string, recoveryCodeCount)
	for i := range codes {
		c, err := secure.NewRecoveryCode()
		if err != nil {
			s.internal(w, r, err)
			return
		}
		codes[i] = c
	}
	var token string
	var expires time.Time
	ev := audit.Event{Action: "auth.mfa_enrolled", TargetType: "user", TargetID: u.ID.String()}
	err := s.audit.Mutate(r.Context(), ev, func(q *store.Queries, _ *audit.Event) error {
		if err := q.ConfirmTOTP(r.Context(), store.ConfirmTOTPParams{ID: u.ID, TotpLastStep: step}); err != nil {
			return err
		}
		if err := q.DeleteRecoveryCodes(r.Context(), u.ID); err != nil {
			return err
		}
		for _, c := range codes {
			if err := q.CreateRecoveryCode(r.Context(), store.CreateRecoveryCodeParams{UserID: u.ID, CodeHash: secure.HashRecoveryCode(c)}); err != nil {
				return err
			}
		}
		var err error
		token, expires, err = promote(r.Context(), q, sess)
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.setSessionCookie(w, token, expires)
	writeJSON(w, http.StatusOK, map[string]any{"recoveryCodes": codes})
}

type verifyRequest struct {
	Code         string `json:"code"`
	RecoveryCode string `json:"recoveryCode"`
}

func (s *Server) mfaVerify(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r.Context())
	u := sess.User
	var req verifyRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if sess.Stage != stageMFA {
		s.fail(w, r, conflict("no code is needed at this step"))
		return
	}
	locked := u.LockedUntil != nil && u.LockedUntil.After(time.Now())
	method := "totp"
	if req.RecoveryCode != "" {
		method = "recovery_code"
	}
	ev := audit.Event{Action: "auth.login", TargetType: "user", TargetID: u.ID.String(), Changes: map[string]any{"method": method}}
	var token string
	var expires time.Time
	accepted := false
	err := s.audit.Mutate(r.Context(), ev, func(q *store.Queries, ev *audit.Event) error {
		ok := false
		var err error
		if !locked {
			ok, err = s.checkSecondFactor(r.Context(), q, u, req)
			if err != nil {
				return err
			}
		}
		if !ok {
			ev.Outcome = audit.OutcomeFailed
			return recordFailure(r.Context(), q, u, locked)
		}
		if err := q.RecordLogin(r.Context(), u.ID); err != nil {
			return err
		}
		accepted = true
		token, expires, err = promote(r.Context(), q, sess)
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !accepted {
		s.fail(w, r, errBadCode)
		return
	}
	s.setSessionCookie(w, token, expires)
	writeJSON(w, http.StatusOK, map[string]string{"next": ""})
}

func (s *Server) checkSecondFactor(ctx context.Context, q *store.Queries, u store.User, req verifyRequest) (bool, error) {
	if req.RecoveryCode != "" {
		n, err := q.UseRecoveryCode(ctx, store.UseRecoveryCodeParams{UserID: u.ID, CodeHash: secure.HashRecoveryCode(req.RecoveryCode)})
		return n == 1, err
	}
	step, ok := s.matchTOTP(u, req.Code)
	if !ok {
		return false, nil
	}
	// Each code works once: the step must move forward.
	n, err := q.AdvanceTOTPStep(ctx, store.AdvanceTOTPStepParams{ID: u.ID, TotpLastStep: step})
	return n == 1, err
}

// Bootstrap creates the one local admin on first start. It does nothing afterwards.
func (s *Server) Bootstrap(ctx context.Context) error {
	n, err := s.q.CountLocalUsers(ctx)
	if err != nil || n > 0 {
		return err
	}
	if s.cfg.AdminEmail == "" || s.cfg.AdminPassword == "" {
		return errors.New("ADUANA_ADMIN_EMAIL and ADUANA_ADMIN_PASSWORD are required on first start")
	}
	hash, err := secure.HashPassword(s.cfg.AdminPassword)
	if err != nil {
		return err
	}
	ctx = audit.WithActor(ctx, audit.System)
	ev := audit.Event{Action: "user.bootstrap", TargetType: "user", TargetID: s.cfg.AdminEmail}
	return s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		u, err := q.CreateLocalUser(ctx, store.CreateLocalUserParams{Email: s.cfg.AdminEmail, DisplayName: "Admin", PasswordHash: &hash})
		if err != nil {
			return err
		}
		ev.TargetID = u.ID.String()
		return q.SetUserRole(ctx, store.SetUserRoleParams{ID: u.ID, Role: string(authz.RoleAdmin), RoleSource: "manual"})
	})
}

// CleanSessions removes expired sessions until ctx ends.
func (s *Server) CleanSessions(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := s.q.DeleteExpiredSessions(ctx); err != nil && ctx.Err() == nil {
				slog.Error("cleaning sessions", "error", err)
			}
		}
	}
}
