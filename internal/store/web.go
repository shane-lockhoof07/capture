package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/lib/pq"
)

// ---- passwords and sessions (the web page)

// SetPassword saves a password hash ("" removes it) and signs the person out
// everywhere.
func (s *Store) SetPassword(ctx context.Context, userID int64, hash string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE users SET password_hash = NULLIF($2, '') WHERE id = $1`, userID, hash)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = $1`, userID); err != nil {
		return err
	}
	return tx.Commit()
}

// PasswordHash returns an active person's password hash ("" if none).
func (s *Store) PasswordHash(ctx context.Context, username string) (User, string, error) {
	var hash sql.NullString
	row := s.db.QueryRowContext(ctx, `SELECT `+userCols+`, password_hash FROM users WHERE username = $1 AND active`, username)
	var u User
	err := row.Scan(&u.ID, &u.Username, &u.DisplayName, &u.IsAdmin, &u.Active, &u.TokenSealed, &u.InboxProjectID,
		&u.NtfySealed, &u.DigestSentOn, &u.DigestAt, &u.HasPassword, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		return u, "", ErrNotFound
	}
	return u, hash.String, err
}

type Session struct {
	UserID    int64
	CSRF      string
	ExpiresAt time.Time
}

// CreateSession stores a new session (and clears out expired ones).
func (s *Store) CreateSession(ctx context.Context, hash []byte, userID int64, csrf string, expires time.Time) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at < now()`); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO sessions (token_hash, user_id, csrf, expires_at) VALUES ($1, $2, $3, $4)`,
		hash, userID, csrf, expires)
	return err
}

// seenEvery is how often a session's use is written down. A write waits for
// the disk, which is most of the time a page takes, and `idle` is days.
const seenEvery = 5 * time.Minute

// SessionByHash finds a live session: not expired, used within `idle`, its
// owner active and still with a password. It records the use, to within
// seenEvery.
func (s *Store) SessionByHash(ctx context.Context, hash []byte, idle time.Duration) (Session, User, error) {
	var se Session
	var u User
	var stale bool
	row := s.db.QueryRowContext(ctx, `
		SELECT se.user_id, se.csrf, se.expires_at, se.seen_at < now() - make_interval(secs => $3),
		  u.id, u.username, u.display_name, u.is_admin, u.active,
		  COALESCE(u.vikunja_token_sealed, ''), COALESCE(u.inbox_project_id, 0),
		  COALESCE(u.ntfy_topic_sealed, ''), COALESCE(to_char(u.digest_sent_on, 'YYYY-MM-DD'), ''),
		  COALESCE(u.digest_at, ''), true
		FROM sessions se JOIN users u ON u.id = se.user_id
		WHERE se.token_hash = $1
		  AND se.expires_at > now() AND se.seen_at > now() - make_interval(secs => $2)
		  AND u.active AND u.password_hash IS NOT NULL`, hash, idle.Seconds(), seenEvery.Seconds())
	err := row.Scan(&se.UserID, &se.CSRF, &se.ExpiresAt, &stale,
		&u.ID, &u.Username, &u.DisplayName, &u.IsAdmin, &u.Active, &u.TokenSealed, &u.InboxProjectID,
		&u.NtfySealed, &u.DigestSentOn, &u.DigestAt, &u.HasPassword)
	if errors.Is(err, sql.ErrNoRows) {
		return se, u, ErrNotFound
	}
	if err == nil && stale {
		_, err = s.db.ExecContext(ctx, `UPDATE sessions SET seen_at = now() WHERE token_hash = $1`, hash)
	}
	return se, u, err
}

func (s *Store) DeleteSession(ctx context.Context, hash []byte) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = $1`, hash)
	return err
}

// SetDigestAt sets the person's time for the daily notification, "HH:MM";
// "" means the service default.
func (s *Store) SetDigestAt(ctx context.Context, userID int64, hm string) error {
	return s.exec1(ctx, `UPDATE users SET digest_at = NULLIF($2, '') WHERE id = $1`, userID, hm)
}

// RevokeDeviceByID revokes one of the person's devices.
func (s *Store) RevokeDeviceByID(ctx context.Context, userID, id int64) error {
	return s.exec1(ctx,
		`UPDATE devices SET revoked_at = now() WHERE user_id = $1 AND id = $2 AND revoked_at IS NULL`, userID, id)
}

// ---- status of captures

// CaptureStatus is a capture as the status page shows it.
type CaptureStatus struct {
	ID            int64
	Route         string
	Device        string // "" for the web page or a removed device
	RawText       string
	State         string // received | in_inbox
	InboxError    string
	VikunjaTaskID int64
	ExtraTasks    []int64
	ReceivedAt    time.Time
	SortState     string // "" (no model pass) | pending | fast | strong | failed | skipped
	SortLane      string
	SortWhy       string
	SortModel     string
	SortError     string
	SortAttempts  int
	SortNextAt    *time.Time
	SortedAt      *time.Time
	Waiting       bool // a model-hub request is out
}

const statusCols = `c.id, c.route, COALESCE(d.name, ''), c.raw_text, c.state, COALESCE(c.inbox_error, ''),
	COALESCE(c.vikunja_task_id, 0), c.extra_task_ids, c.received_at,
	COALESCE(c.sort_state, ''), COALESCE(c.sort_lane, ''), COALESCE(c.sort_why, ''), COALESCE(c.sort_model, ''),
	COALESCE(c.sort_error, ''), c.sort_attempts, c.sort_next_at, c.sorted_at, c.sort_request_id IS NOT NULL`

func scanStatus(row interface{ Scan(...any) error }) (CaptureStatus, error) {
	var c CaptureStatus
	var extra pq.Int64Array
	err := row.Scan(&c.ID, &c.Route, &c.Device, &c.RawText, &c.State, &c.InboxError, &c.VikunjaTaskID, &extra,
		&c.ReceivedAt, &c.SortState, &c.SortLane, &c.SortWhy, &c.SortModel, &c.SortError, &c.SortAttempts,
		&c.SortNextAt, &c.SortedAt, &c.Waiting)
	c.ExtraTasks = extra
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

// RecentCaptures lists the person's latest captures, newest first.
func (s *Store) RecentCaptures(ctx context.Context, userID int64, limit int) ([]CaptureStatus, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+statusCols+`
		FROM captures c LEFT JOIN devices d ON d.id = c.device_id
		WHERE c.user_id = $1 ORDER BY c.received_at DESC, c.id DESC LIMIT $2`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CaptureStatus
	for rows.Next() {
		c, err := scanStatus(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// CaptureStatusFor returns one of the person's captures (ErrNotFound if it
// isn't theirs).
func (s *Store) CaptureStatusFor(ctx context.Context, userID, id int64) (CaptureStatus, error) {
	return scanStatus(s.db.QueryRowContext(ctx, `SELECT `+statusCols+`
		FROM captures c LEFT JOIN devices d ON d.id = c.device_id
		WHERE c.user_id = $1 AND c.id = $2`, userID, id))
}

// SetAdmin: admins can update capture from the settings page.
func (s *Store) SetAdmin(ctx context.Context, username string, on bool) error {
	return s.exec1(ctx, `UPDATE users SET is_admin = $2 WHERE username = $1`, username, on)
}
