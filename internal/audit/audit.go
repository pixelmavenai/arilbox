// Package audit records security-relevant actions in the audit_log table
// (SPEC §12): logins, logouts, failed logins and every mutating API call.
package audit

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/pixelmavenai/arilbox/internal/db"
)

// Entry is one audit record. Never put secrets in any field.
type Entry struct {
	Time      time.Time
	Username  string // "" when not logged in
	Token     string // name of the API token used; "" for a browser session
	Action    string // e.g. "auth.login", "container.create"
	Target    string // e.g. a container name
	Remote    string // client IP
	RequestID string
	Status    int // HTTP status of the response
}

// Log writes audit entries.
type Log struct {
	db  *sql.DB
	now func() time.Time
}

// New returns a Log on conn. now may be nil.
func New(conn *sql.DB, now func() time.Time) *Log {
	if now == nil {
		now = time.Now
	}
	return &Log{db: conn, now: now}
}

// Record stores e; a zero Time means now.
func (l *Log) Record(ctx context.Context, e Entry) error {
	if e.Time.IsZero() {
		e.Time = l.now()
	}
	if _, err := l.db.ExecContext(ctx, `
		INSERT INTO audit_log (time, username, token, action, target, remote, request_id, status)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		db.FormatTime(e.Time), e.Username, e.Token, e.Action, e.Target, e.Remote, e.RequestID, e.Status); err != nil {
		return fmt.Errorf("record audit entry %s: %w", e.Action, err)
	}
	return nil
}

// Recent returns the newest entries, newest first (for tests and a later
// audit view).
func (l *Log) Recent(ctx context.Context, limit int) ([]Entry, error) {
	rows, err := l.db.QueryContext(ctx, `
		SELECT time, username, token, action, target, remote, request_id, status
		FROM audit_log ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("list audit entries: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Entry
	for rows.Next() {
		var e Entry
		var t string
		if err := rows.Scan(&t, &e.Username, &e.Token, &e.Action, &e.Target, &e.Remote, &e.RequestID, &e.Status); err != nil {
			return nil, fmt.Errorf("scan audit entry: %w", err)
		}
		if e.Time, err = db.ParseTime(t); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
