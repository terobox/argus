package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/terobox/argus/server/storage"
)

// loginRateLimit is the login endpoint's throttle: per IP+username, this many
// attempts per loginRateWindow.
const (
	loginRateLimit    = 5
	loginRateWindow   = time.Minute
	maxLoginBodyBytes = 4 << 10 // 4 KiB — far more than a username+password needs
)

// Admin credential limits. bcrypt refuses inputs longer than 72 bytes, so check
// up front and return a clear error instead of a hashing failure.
const (
	maxUsernameLen   = 64
	minPasswordBytes = 8
	maxPasswordBytes = 72

	// minNewPasswordBytes is the minimum length when changing a password from the
	// dashboard. It is stricter than the first-run minimum: a password that is
	// being chosen deliberately, usually after a scare, should not be a weak one.
	minNewPasswordBytes = 12
)

func validateUsername(username string) error {
	username = strings.TrimSpace(username)
	if username == "" {
		return fmt.Errorf("username is required")
	}
	if len(username) > maxUsernameLen {
		return fmt.Errorf("username must be at most %d characters", maxUsernameLen)
	}
	return nil
}

func validatePassword(password string) error {
	if len(password) < minPasswordBytes {
		return fmt.Errorf("password must be at least %d characters", minPasswordBytes)
	}
	if len(password) > maxPasswordBytes {
		return fmt.Errorf("password must be at most %d bytes", maxPasswordBytes)
	}
	return nil
}

func validateNewPassword(password string) error {
	if len(password) < minNewPasswordBytes {
		return fmt.Errorf("new password must be at least %d characters", minNewPasswordBytes)
	}
	if len(password) > maxPasswordBytes {
		return fmt.Errorf("new password must be at most %d bytes", maxPasswordBytes)
	}
	return nil
}

// Auth bundles login/logout handling, session management, CSRF, and the
// middleware applied to protected routes.
type Auth struct {
	store     *storage.Store
	sessions  *SessionManager
	limiter   *RateLimiter
	logger    *slog.Logger
	secure    bool
	ttl       time.Duration
	dummyHash string

	// loginNotify, when set, is told about every successful sign-in.
	loginNotify func(LoginEvent)
}

// New returns an Auth bound to store. secure marks the session cookie Secure
// (use true only when serving over HTTPS). ttl is the session lifetime.
func New(store *storage.Store, logger *slog.Logger, secure bool, ttl time.Duration) *Auth {
	if ttl <= 0 {
		ttl = DefaultSessionTTL
	}
	// A dummy hash lets login compare against bcrypt even for unknown users, so
	// response timing does not reveal which usernames exist.
	dummyHash, _ := HashPassword("argus-dummy-password-for-timing")
	return &Auth{
		store:     store,
		sessions:  NewSessionManager(store, ttl, logger),
		limiter:   NewRateLimiter(loginRateLimit, loginRateWindow),
		logger:    logger,
		secure:    secure,
		ttl:       ttl,
		dummyHash: dummyHash,
	}
}

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// HandleLogin verifies credentials (rate-limited per IP+username) and issues a
// session cookie. The CSRF token is returned in the body for the client to send
// back via X-CSRF-Token on mutating requests.
func (a *Auth) HandleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		httpError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req loginRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxLoginBodyBytes)).Decode(&req); err != nil {
		httpError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	req.Username = strings.TrimSpace(req.Username)

	// The limiter keys on the TCP peer, not the forwarded client address: a
	// forwarding header is client-controlled and would let an attacker dodge
	// the limit by rotating it.
	key := peerIP(r) + "|" + req.Username
	if !a.limiter.Allow(key) {
		a.Record(r, AuditEvent{Actor: req.Username, Action: ActionLogin, Detail: "rate limited", Failed: true})
		httpError(w, http.StatusTooManyRequests, "too many attempts; try again later")
		return
	}

	admin, found, err := a.store.GetAdmin(r.Context(), req.Username)
	if err != nil {
		a.logger.Error("get admin", "err", err)
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}

	hash := a.dummyHash
	if found {
		hash = admin.PasswordHash
	}
	// Always run the comparison (against a dummy hash for unknown users) before
	// looking at `found`, so response timing does not reveal which users exist.
	passwordOK := CheckPassword(hash, req.Password)
	if !found || !passwordOK {
		detail := "invalid password"
		if !found {
			detail = "unknown user"
		}
		a.Record(r, AuditEvent{Actor: req.Username, Action: ActionLogin, Detail: detail, Failed: true})
		httpError(w, http.StatusUnauthorized, "invalid credentials")
		return
	}

	token, csrf, err := a.sessions.Create(r.Context(), admin.Username,
		ClientInfo{IP: ClientIP(r), UserAgent: r.UserAgent()})
	if err != nil {
		a.logger.Error("create session", "err", err)
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}

	// Record under the new session's id so the entry can be tied to the device
	// listed in the session panel.
	a.Record(r.WithContext(context.WithValue(r.Context(), ctxSessionID, SessionID(token))),
		AuditEvent{Actor: admin.Username, Action: ActionLogin})
	a.notifyLogin(r, ActionLogin, admin.Username, "")

	a.setSessionCookie(w, token, int(a.ttl.Seconds()))
	writeJSON(w, http.StatusOK, map[string]string{"csrf_token": csrf})
}

// HandleLogout revokes the session (if any) and clears the cookie. It is
// intentionally not CSRF-gated: logging out is not a state change that benefits
// an attacker, and it must still clear the cookie when the session has expired.
func (a *Auth) HandleLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(CookieName); err == nil && cookie.Value != "" {
		// Resolve the user before revoking so the entry names who signed out.
		if username, _, ok := a.sessions.Validate(r.Context(), cookie.Value); ok {
			a.Record(r.WithContext(context.WithValue(r.Context(), ctxSessionID, SessionID(cookie.Value))),
				AuditEvent{Actor: username, Action: ActionLogout})
		}
		a.sessions.Revoke(r.Context(), cookie.Value)
	}
	a.setSessionCookie(w, "", -1)
	w.WriteHeader(http.StatusNoContent)
}

// HandleMe returns the authenticated username and the session's CSRF token. It
// must be wrapped by RequireAdmin, which places both values in the context. The
// client restores the token from here on a page reload, so it never loses the
// ability to make mutating requests without a fresh login.
func (a *Auth) HandleMe(w http.ResponseWriter, r *http.Request) {
	csrf, _ := r.Context().Value(ctxCSRF).(string)
	writeJSON(w, http.StatusOK, map[string]string{
		"username":   Admin(r.Context()),
		"csrf_token": csrf,
	})
}

// HandleSetupStatus reports whether the first-run setup is still available,
// i.e. whether the database has no admin yet. It is public because it must work
// before any account exists, and it deliberately reveals nothing else.
func (a *Auth) HandleSetupStatus(w http.ResponseWriter, r *http.Request) {
	n, err := a.store.CountAdmins(r.Context())
	if err != nil {
		a.logger.Error("count admins", "err", err)
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]bool{"setup_required": n == 0})
}

// HandleSetup creates the first admin and signs it in, so the setup wizard can
// drop the operator straight into the dashboard. It is a no-op returning 409
// once any admin exists: CreateInitialAdmin decides that atomically, which also
// makes two concurrent first-setup requests safe.
func (a *Auth) HandleSetup(w http.ResponseWriter, r *http.Request) {
	if !a.limiter.Allow("setup|" + peerIP(r)) {
		httpError(w, http.StatusTooManyRequests, "too many attempts; try again later")
		return
	}

	n, err := a.store.CountAdmins(r.Context())
	if err != nil {
		a.logger.Error("count admins", "err", err)
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if n > 0 {
		httpError(w, http.StatusConflict, "setup already completed")
		return
	}

	var req loginRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxLoginBodyBytes)).Decode(&req); err != nil {
		httpError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	if err := validateUsername(req.Username); err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validatePassword(req.Password); err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}

	hash, err := HashPassword(req.Password)
	if err != nil {
		a.logger.Error("hash setup password", "err", err)
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	created, err := a.store.CreateInitialAdmin(r.Context(), storage.Admin{
		Username:     req.Username,
		PasswordHash: hash,
		CreatedAt:    time.Now().Unix(),
	})
	if err != nil {
		a.logger.Error("create initial admin", "err", err)
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if !created {
		httpError(w, http.StatusConflict, "setup already completed")
		return
	}

	token, csrf, err := a.sessions.Create(r.Context(), req.Username,
		ClientInfo{IP: ClientIP(r), UserAgent: r.UserAgent()})
	if err != nil {
		// The admin now exists, so the client can simply fall back to login.
		a.logger.Error("create setup session", "err", err)
		a.Record(r, AuditEvent{Actor: req.Username, Action: ActionSetup, Detail: "created first admin"})
		a.notifyLogin(r, ActionSetup, req.Username, "")
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	a.Record(r.WithContext(context.WithValue(r.Context(), ctxSessionID, SessionID(token))),
		AuditEvent{Actor: req.Username, Action: ActionSetup, Detail: "created first admin"})
	a.notifyLogin(r, ActionSetup, req.Username, "")
	a.setSessionCookie(w, token, int(a.ttl.Seconds()))
	writeJSON(w, http.StatusOK, map[string]string{
		"username":   req.Username,
		"csrf_token": csrf,
	})
}

type changePasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

// HandleChangePassword changes the signed-in admin's password. It must be
// wrapped by RequireAdmin and RequireCSRF.
//
// The current password is required even though the caller already has a session:
// a stolen session cookie alone must not be enough to take the account over for
// good. Attempts are rate limited for the same reason, since the endpoint is
// otherwise an oracle for the current password. On success every other session
// is signed out — the usual reason to change a password is that someone else may
// have had access — and the change is audited and announced on the notification
// channels.
func (a *Auth) HandleChangePassword(w http.ResponseWriter, r *http.Request) {
	username := Admin(r.Context())
	if !a.limiter.Allow("password|" + peerIP(r) + "|" + username) {
		a.Record(r, AuditEvent{Action: ActionPasswordChange, Detail: "rate limited", Failed: true})
		httpError(w, http.StatusTooManyRequests, "too many attempts; try again later")
		return
	}

	var req changePasswordRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxLoginBodyBytes)).Decode(&req); err != nil {
		httpError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	admin, found, err := a.store.GetAdmin(r.Context(), username)
	if err != nil {
		a.logger.Error("get admin", "err", err)
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	hash := a.dummyHash
	if found {
		hash = admin.PasswordHash
	}
	currentOK := CheckPassword(hash, req.CurrentPassword)
	if !found || !currentOK {
		a.Record(r, AuditEvent{Action: ActionPasswordChange, Detail: "wrong current password", Failed: true})
		// 400 rather than 401/403: the web client treats those as "signed out" or
		// "stale CSRF token" and would retry, burning the rate limit.
		httpError(w, http.StatusBadRequest, "current password is incorrect")
		return
	}
	if err := validateNewPassword(req.NewPassword); err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.NewPassword == req.CurrentPassword {
		httpError(w, http.StatusBadRequest, "new password must be different from the current one")
		return
	}
	if strings.EqualFold(req.NewPassword, username) {
		httpError(w, http.StatusBadRequest, "new password must not be the username")
		return
	}

	newHash, err := HashPassword(req.NewPassword)
	if err != nil {
		a.logger.Error("hash new password", "err", err)
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	updated, err := a.store.UpdateAdminPassword(r.Context(), username, newHash)
	if err != nil {
		a.logger.Error("update admin password", "err", err)
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if !updated {
		httpError(w, http.StatusNotFound, "admin not found")
		return
	}

	revoked, err := a.sessions.RevokeOthers(r.Context(), CurrentSessionID(r.Context()))
	if err != nil {
		// The password is already changed; failing to drop the other sessions is
		// worth a loud log line but must not report the change as failed.
		a.logger.Error("password changed but revoking other sessions failed", "user", username, "err", err)
	}
	detail := fmt.Sprintf("%d other session(s) signed out", revoked)
	a.Record(r, AuditEvent{Action: ActionPasswordChange, Detail: detail})
	// The audit page keeps the English detail; the notification body is Chinese.
	a.notifyLogin(r, ActionPasswordChange, username, fmt.Sprintf("已吊销 %d 个其他会话", revoked))
	writeJSON(w, http.StatusOK, map[string]int{"revoked_sessions": revoked})
}

// Sweep removes expired sessions and stale rate-limit keys. Call periodically.
func (a *Auth) Sweep(ctx context.Context) {
	a.sessions.Sweep(ctx)
	a.limiter.Sweep()
}

func (a *Auth) setSessionCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   a.secure,
		SameSite: http.SameSiteLaxMode,
	})
}

// Bootstrap creates the initial admin if none exists, using the given password.
// It is a no-op when password is empty (no admin is configured) or an admin
// already exists (so a restart never silently resets the password). It reports
// whether an admin was created. This is the headless alternative to the web
// setup wizard, driven by ARGUS_ADMIN_USERNAME/ARGUS_ADMIN_PASSWORD.
func Bootstrap(ctx context.Context, store *storage.Store, username, password string) (bool, error) {
	username = strings.TrimSpace(username)
	if username == "" || password == "" {
		return false, nil
	}
	if err := validateUsername(username); err != nil {
		return false, fmt.Errorf("bootstrap admin: %w", err)
	}
	if err := validatePassword(password); err != nil {
		return false, fmt.Errorf("bootstrap admin: %w", err)
	}
	// Skip the expensive hash when an admin already exists; CreateInitialAdmin
	// below is still the atomic authority on "first admin".
	n, err := store.CountAdmins(ctx)
	if err != nil {
		return false, err
	}
	if n > 0 {
		return false, nil
	}
	hash, err := HashPassword(password)
	if err != nil {
		return false, err
	}
	return store.CreateInitialAdmin(ctx, storage.Admin{
		Username:     username,
		PasswordHash: hash,
		CreatedAt:    time.Now().Unix(),
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func httpError(w http.ResponseWriter, code int, msg string) {
	http.Error(w, msg, code)
}

// ListSessions returns the unexpired sessions for the admin session panel.
func (a *Auth) ListSessions(ctx context.Context) ([]SessionInfo, error) {
	return a.sessions.List(ctx)
}

// RevokeSessionID revokes the session with the given public id.
func (a *Auth) RevokeSessionID(ctx context.Context, id string) (bool, error) {
	return a.sessions.RevokeID(ctx, id)
}

// RevokeOtherSessions revokes every session except keepID (the caller's own).
func (a *Auth) RevokeOtherSessions(ctx context.Context, keepID string) (int, error) {
	return a.sessions.RevokeOthers(ctx, keepID)
}
