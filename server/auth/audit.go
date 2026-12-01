package auth

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/terobox/argus/server/storage"
)

// Field limits for audit rows. Everything recorded here is either client
// controlled (User-Agent, a mistyped username) or free text, so it is capped to
// keep one request from bloating the table.
const (
	maxIPLen        = 64
	maxActorLen     = 64
	maxActionLen    = 64
	maxTargetLen    = 256
	maxDetailLen    = 512
	maxUserAgentLen = 256

	// auditWriteTimeout bounds the insert. The write runs on a context detached
	// from the request so a client that hangs up mid-request does not drop its
	// own audit record.
	auditWriteTimeout = 5 * time.Second
)

// Audit actions recorded by the auth package itself; the API package defines
// the rest next to the handlers that emit them.
const (
	ActionLogin  = "auth.login"
	ActionLogout = "auth.logout"
	ActionSetup  = "auth.setup"

	// ActionPasswordChange is recorded when an admin changes their password from
	// the dashboard.
	ActionPasswordChange = "auth.password_change"
)

// AuditEvent is one admin action to record. Actor defaults to the
// authenticated admin on the request; set it explicitly for events that happen
// before authentication, such as a login attempt for a given username.
type AuditEvent struct {
	Actor  string
	Action string
	Target string
	Detail string
	// Failed marks a rejected or unsuccessful attempt (for example a wrong
	// password). The zero value records a success.
	Failed bool
}

// Record appends an audit entry for r. It never fails the request: an audit
// write error is logged and swallowed, because refusing an admin action just
// because the log is unwritable would turn a logging problem into an outage.
func (a *Auth) Record(r *http.Request, ev AuditEvent) {
	if ev.Actor == "" {
		ev.Actor = Admin(r.Context())
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), auditWriteTimeout)
	defer cancel()
	_, err := a.store.InsertAudit(ctx, storage.AuditEntry{
		TS:        time.Now().Unix(),
		Actor:     truncate(ev.Actor, maxActorLen),
		Action:    truncate(ev.Action, maxActionLen),
		Target:    truncate(ev.Target, maxTargetLen),
		Detail:    truncate(ev.Detail, maxDetailLen),
		IP:        truncate(ClientIP(r), maxIPLen),
		UserAgent: truncate(r.UserAgent(), maxUserAgentLen),
		SessionID: CurrentSessionID(r.Context()),
		OK:        !ev.Failed,
	})
	if err != nil {
		a.logger.Error("audit: write failed", "action", ev.Action, "err", err)
	}
}

// LoginEvent describes a successful sign-in, handed to the login notifier.
type LoginEvent struct {
	// Action is ActionLogin, ActionSetup or ActionPasswordChange.
	Action string
	// Detail is extra context for the message, e.g. how many sessions a password
	// change signed out.
	Detail    string
	Username  string
	IP        string
	UserAgent string
	At        time.Time
}

// SetLoginNotifier registers fn to be called after every successful sign-in. It
// is invoked on its own goroutine so a slow or unreachable notification channel
// can never delay or fail the login. Passing nil disables notifications.
func (a *Auth) SetLoginNotifier(fn func(LoginEvent)) {
	a.loginNotify = fn
}

func (a *Auth) notifyLogin(r *http.Request, action, username, detail string) {
	fn := a.loginNotify
	if fn == nil {
		return
	}
	ev := LoginEvent{
		Action:    action,
		Detail:    detail,
		Username:  username,
		IP:        ClientIP(r),
		UserAgent: r.UserAgent(),
		At:        time.Now(),
	}
	go fn(ev)
}

// NewLoginNotifier returns a login notifier that formats a LoginEvent into a
// short message and delivers it with send. Delivery errors are logged, never
// returned: there is nothing useful the login path could do with one.
func NewLoginNotifier(send func(ctx context.Context, title, message string) error, logger *slog.Logger) func(LoginEvent) {
	return func(ev LoginEvent) {
		title, msg := FormatLoginNotice(ev)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := send(ctx, title, msg); err != nil {
			logger.Warn("auth: login notification failed", "user", ev.Username, "err", err)
		}
	}
}

// FormatLoginNotice renders the notification for ev. The wording ends with what
// to do if the sign-in was not the operator's, since that is the only reason to
// read it.
func FormatLoginNotice(ev LoginEvent) (title, message string) {
	dev := DescribeUA(ev.UserAgent)
	ip := ev.IP
	if ip == "" {
		ip = "unknown"
	}
	verb := "signed in"
	hint := "Not you? Change the admin password and revoke other sessions in the Audit page."
	switch ev.Action {
	case ActionSetup:
		verb = "completed first-run setup"
		title = fmt.Sprintf("argus: first-run setup completed by %s", ev.Username)
	case ActionPasswordChange:
		verb = "changed the admin password"
		title = fmt.Sprintf("argus: %s changed the admin password", ev.Username)
		hint = "Not you? Someone has control of an admin session. Revoke sessions in the Audit page, then reset the password on the server (docs/audit.md)."
	default:
		title = fmt.Sprintf("argus: %s signed in", ev.Username)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s.\n", ev.Username, verb)
	if ev.Detail != "" {
		fmt.Fprintf(&b, "%s\n", ev.Detail)
	}
	b.WriteString("\n")
	fmt.Fprintf(&b, "Device: %s\n", dev.Label)
	fmt.Fprintf(&b, "IP: %s\n", ip)
	fmt.Fprintf(&b, "Time: %s\n", ev.At.UTC().Format("2006-01-02 15:04:05 UTC"))
	if ev.UserAgent != "" {
		fmt.Fprintf(&b, "User-Agent: %s\n", truncate(ev.UserAgent, 160))
	}
	b.WriteString("\n" + hint)
	return title, b.String()
}

// ClientIP returns the originating address of r for logging. When the TCP peer
// is a local or private address (the reverse proxy in front of argus-server) it
// trusts the forwarding headers the proxy sets: CF-Connecting-IP when the site
// sits behind Cloudflare, otherwise X-Real-IP. From any other peer the headers
// are attacker controlled and ignored.
//
// The result is only as trustworthy as the deployment: if the origin port is
// reachable without going through the proxy, a client can still forge these
// headers. It is used for the audit trail and notifications, never for access
// control or rate limiting (see peerIP).
func ClientIP(r *http.Request) string {
	peer := peerIP(r)
	if ip := net.ParseIP(peer); ip != nil && (ip.IsLoopback() || ip.IsPrivate()) {
		for _, h := range []string{"CF-Connecting-IP", "X-Real-IP"} {
			if p := net.ParseIP(strings.TrimSpace(r.Header.Get(h))); p != nil {
				return p.String()
			}
		}
	}
	return peer
}

// peerIP returns the address of the direct TCP peer. It is the key for rate
// limiting because, unlike a header, it cannot be forged by the client.
func peerIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// truncate shortens s to at most max bytes without splitting a UTF-8 sequence.
func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	s = s[:max]
	// Drop a rune the cut split in half so the stored text stays valid UTF-8.
	for len(s) > 0 {
		if r, size := utf8.DecodeLastRuneInString(s); r == utf8.RuneError && size <= 1 {
			s = s[:len(s)-1]
			continue
		}
		break
	}
	return s
}
