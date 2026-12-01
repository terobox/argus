package storage

import (
	"context"
	"fmt"
)

// AuditEntry is one row of the admin audit log. Action is a dotted verb such as
// "auth.login" or "monitor.create"; Target names the object acted on and Detail
// carries the human-readable specifics. OK is false for a rejected or failed
// attempt (for example a wrong password).
type AuditEntry struct {
	ID        int64
	TS        int64
	Actor     string
	Action    string
	Target    string
	Detail    string
	IP        string
	UserAgent string
	SessionID string
	OK        bool
}

// InsertAudit appends one entry and returns its id.
func (s *Store) InsertAudit(ctx context.Context, e AuditEntry) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO audit_log (ts, actor, action, target, detail, ip, user_agent, session_id, ok)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.TS, e.Actor, e.Action, e.Target, e.Detail, e.IP, e.UserAgent, e.SessionID, boolInt(e.OK))
	if err != nil {
		return 0, fmt.Errorf("insert audit: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("insert audit id: %w", err)
	}
	return id, nil
}

// ListAudit returns up to limit entries, newest first. When beforeID is > 0 only
// entries with a smaller id are returned, which is how the dashboard pages
// backwards without skipping or repeating rows as new ones arrive.
func (s *Store) ListAudit(ctx context.Context, beforeID int64, limit int) ([]AuditEntry, error) {
	if limit <= 0 {
		limit = 100
	}
	q := `SELECT id, ts, actor, action, target, detail, ip, user_agent, session_id, ok FROM audit_log`
	args := []any{}
	if beforeID > 0 {
		q += ` WHERE id < ?`
		args = append(args, beforeID)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list audit: %w", err)
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var (
			e  AuditEntry
			ok int
		)
		if err := rows.Scan(&e.ID, &e.TS, &e.Actor, &e.Action, &e.Target, &e.Detail, &e.IP, &e.UserAgent, &e.SessionID, &ok); err != nil {
			return nil, fmt.Errorf("list audit: %w", err)
		}
		e.OK = ok != 0
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list audit: %w", err)
	}
	return out, nil
}

// PruneAudit deletes entries older than cutoff (a unix timestamp) and then, if
// more than maxRows remain, the oldest surplus. The row cap bounds growth even
// when a client floods the log faster than the age limit would clear it. A
// maxRows <= 0 disables the cap.
func (s *Store) PruneAudit(ctx context.Context, cutoff int64, maxRows int) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM audit_log WHERE ts < ?`, cutoff); err != nil {
		return fmt.Errorf("prune audit by age: %w", err)
	}
	if maxRows > 0 {
		if _, err := s.db.ExecContext(ctx,
			`DELETE FROM audit_log WHERE id <= (SELECT id FROM audit_log ORDER BY id DESC LIMIT 1 OFFSET ?)`,
			maxRows); err != nil {
			return fmt.Errorf("prune audit by count: %w", err)
		}
	}
	return nil
}
