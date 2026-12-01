package api

import (
	"context"
	"net/http"
	"time"

	"github.com/terobox/argus/server/alert"
)

// testNotificationTimeout bounds a test delivery, including Discord's
// rate-limit retries, so the request cannot hang while an unreachable webhook
// is retried.
const testNotificationTimeout = 15 * time.Second

// handleTestNotification sends one message through the configured channels. It
// lets an operator confirm webhook settings immediately, rather than waiting
// for a node to go offline. The route is admin-only and CSRF-protected because
// it causes an outbound message.
func (s *Server) handleTestNotification(w http.ResponseWriter, r *http.Request) {
	if s.notifier == nil {
		httpError(w, http.StatusConflict,
			"no notification channel configured: set alert.webhook_url and/or alert.discord_webhook_url in the server config")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), testNotificationTimeout)
	defer cancel()

	err := s.notifier.Notify(ctx, "argus: test notification",
		"This is a test notification from argus. If you can read this, the configured notification channel works.",
		alert.PriorityNormal)
	if err != nil {
		s.logger.Warn("alert: test notification failed", "err", err)
		s.auditFailed(r, actionAlertTest, "", "delivery failed")
		httpError(w, http.StatusBadGateway, "test notification failed: "+err.Error())
		return
	}
	s.audit(r, actionAlertTest, "", "")
	writeJSON(w, http.StatusOK, map[string]bool{"sent": true})
}
