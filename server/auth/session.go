package auth

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/terobox/argus/server/storage"
)

// DefaultSessionTTL is how long a login session remains valid when the config
// does not override it.
const DefaultSessionTTL = 7 * 24 * time.Hour

// SessionManager creates, validates, and revokes login sessions. Sessions are
// persisted to the database (so they survive a restart) but validated against an
// in-memory cache first, so the steady-state request path never touches the
// database. A cache miss (e.g. after a restart) falls back to the database and
// repopulates the cache.
type SessionManager struct {
	store  *storage.Store
	ttl    time.Duration
	logger *slog.Logger

	mu    sync.Mutex
	cache map[string]cachedSession
}

type cachedSession struct {
	username  string
	csrf      string
	expiresAt int64
}

// NewSessionManager returns a SessionManager with ttl (defaulted if <= 0).
func NewSessionManager(store *storage.Store, ttl time.Duration, logger *slog.Logger) *SessionManager {
	if ttl <= 0 {
		ttl = DefaultSessionTTL
	}
	return &SessionManager{
		store:  store,
		ttl:    ttl,
		logger: logger,
		cache:  make(map[string]cachedSession),
	}
}

// ClientInfo describes the client a session was created from. It is recorded
// for the active-session list and never used to authorize anything.
type ClientInfo struct {
	IP        string
	UserAgent string
}

// sessionIDLen is how many hex characters of the token digest form a session's
// public id. Sixty-four bits is ample to tell a handful of sessions apart, and
// the id alone cannot be used as a cookie: the cookie is the preimage.
const sessionIDLen = 16

// SessionID returns the short public identifier of the session for cookie
// token. It is what the audit log and the session list use to refer to a
// session without exposing the token or its full digest.
func SessionID(token string) string {
	return shortSessionID(storage.HashToken(token))
}

func shortSessionID(hash string) string {
	if len(hash) > sessionIDLen {
		return hash[:sessionIDLen]
	}
	return hash
}

// Create persists a new session for username and returns the plaintext cookie
// token and the CSRF token. Only the SHA-256 digest of the cookie token is
// stored. client is recorded alongside it so the session can be identified later.
func (m *SessionManager) Create(ctx context.Context, username string, client ClientInfo) (token, csrf string, err error) {
	token, err = RandomToken(32)
	if err != nil {
		return "", "", err
	}
	csrf, err = RandomToken(32)
	if err != nil {
		return "", "", err
	}
	now := time.Now()
	sess := storage.Session{
		TokenHash: storage.HashToken(token),
		Username:  username,
		CSRF:      csrf,
		CreatedAt: now.Unix(),
		ExpiresAt: now.Add(m.ttl).Unix(),
		IP:        truncate(client.IP, maxIPLen),
		UserAgent: truncate(client.UserAgent, maxUserAgentLen),
	}
	if err := m.store.InsertSession(ctx, sess); err != nil {
		return "", "", err
	}
	m.mu.Lock()
	m.cache[sess.TokenHash] = cachedSession{username: username, csrf: csrf, expiresAt: sess.ExpiresAt}
	m.mu.Unlock()
	return token, csrf, nil
}

// Validate returns the session's username and CSRF token if token is valid and
// unexpired. It consults the cache first and falls back to the database on a
// miss (e.g. after a restart), repopulating the cache on a hit.
func (m *SessionManager) Validate(ctx context.Context, token string) (username, csrf string, ok bool) {
	hash := storage.HashToken(token)
	now := time.Now().Unix()

	m.mu.Lock()
	if c, found := m.cache[hash]; found {
		if c.expiresAt > now {
			m.mu.Unlock()
			return c.username, c.csrf, true
		}
		delete(m.cache, hash)
	}
	m.mu.Unlock()

	sess, found, err := m.store.GetSession(ctx, hash)
	if err != nil {
		m.logger.Error("get session", "err", err)
		return "", "", false
	}
	if !found || sess.ExpiresAt <= now {
		if found {
			_ = m.store.DeleteSession(ctx, hash)
		}
		return "", "", false
	}
	m.mu.Lock()
	m.cache[hash] = cachedSession{username: sess.Username, csrf: sess.CSRF, expiresAt: sess.ExpiresAt}
	m.mu.Unlock()
	return sess.Username, sess.CSRF, true
}

// Revoke deletes a session immediately (logout or revocation).
func (m *SessionManager) Revoke(ctx context.Context, token string) {
	hash := storage.HashToken(token)
	m.mu.Lock()
	delete(m.cache, hash)
	m.mu.Unlock()
	if err := m.store.DeleteSession(ctx, hash); err != nil {
		m.logger.Warn("delete session", "err", err)
	}
}

// Sweep removes expired sessions from the cache and database.
func (m *SessionManager) Sweep(ctx context.Context) {
	now := time.Now().Unix()
	m.mu.Lock()
	for h, c := range m.cache {
		if c.expiresAt <= now {
			delete(m.cache, h)
		}
	}
	m.mu.Unlock()
	if _, err := m.store.DeleteExpiredSessions(ctx, now); err != nil {
		m.logger.Warn("sweep sessions", "err", err)
	}
}

// SessionInfo is a live session as shown in the dashboard. ID is the short
// public identifier (see SessionID); the cookie token and CSRF token are never
// exposed.
type SessionInfo struct {
	ID        string
	Username  string
	IP        string
	UserAgent string
	CreatedAt int64
	ExpiresAt int64
}

// List returns the unexpired sessions, newest first. The database is the source
// of truth: every session is persisted on creation, the cache only mirrors it.
func (m *SessionManager) List(ctx context.Context) ([]SessionInfo, error) {
	rows, err := m.store.ListSessions(ctx, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	out := make([]SessionInfo, 0, len(rows))
	for _, r := range rows {
		out = append(out, SessionInfo{
			ID:        shortSessionID(r.TokenHash),
			Username:  r.Username,
			IP:        r.IP,
			UserAgent: r.UserAgent,
			CreatedAt: r.CreatedAt,
			ExpiresAt: r.ExpiresAt,
		})
	}
	return out, nil
}

// RevokeID revokes the session with the given public id, reporting whether one
// was found. Both the cache and the database are cleared, so the session stops
// working on the very next request.
func (m *SessionManager) RevokeID(ctx context.Context, id string) (bool, error) {
	if len(id) != sessionIDLen {
		return false, nil
	}
	rows, err := m.store.ListSessions(ctx, time.Now().Unix())
	if err != nil {
		return false, err
	}
	for _, r := range rows {
		if shortSessionID(r.TokenHash) == id {
			return true, m.revokeHash(ctx, r.TokenHash)
		}
	}
	return false, nil
}

// RevokeOthers revokes every session except the one with the public id keepID
// and returns how many were revoked. It is the "sign out everywhere else"
// action: after a suspected credential leak the operator keeps their own
// session and drops all the rest.
func (m *SessionManager) RevokeOthers(ctx context.Context, keepID string) (int, error) {
	rows, err := m.store.ListSessions(ctx, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range rows {
		if shortSessionID(r.TokenHash) == keepID {
			continue
		}
		if err := m.revokeHash(ctx, r.TokenHash); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

func (m *SessionManager) revokeHash(ctx context.Context, hash string) error {
	m.mu.Lock()
	delete(m.cache, hash)
	m.mu.Unlock()
	return m.store.DeleteSession(ctx, hash)
}
