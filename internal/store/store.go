// Package store is the service's Postgres: users, devices and captures.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"
)

var ErrNotFound = errors.New("not found")

type Store struct {
	db *sql.DB
	// Every request to the intake runs this one, so it is prepared: Postgres
	// plans it once per connection, and it takes one round trip, not two.
	// database/sql prepares it again on a new connection.
	deviceByHash *sql.Stmt
}

const maxConns = 8

// Open connects and applies any pending migrations.
func Open(ctx context.Context, url string) (*Store, error) {
	db, err := sql.Open("postgres", url)
	if err != nil {
		return nil, err
	}
	// A household's captures: a handful of connections is plenty.
	// All of them may stay open between requests: opening one costs Postgres
	// far more (a password check, a new process) than a query does. After a
	// busy moment the spare ones go.
	db.SetMaxOpenConns(maxConns)
	db.SetMaxIdleConns(maxConns)
	db.SetConnMaxIdleTime(2 * time.Minute)
	db.SetConnMaxLifetime(30 * time.Minute)
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := db.PingContext(pctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("connecting to the database: %w", err)
	}
	if err := Migrate(db); err != nil {
		db.Close()
		return nil, err
	}
	st := &Store{db: db}
	if st.deviceByHash, err = db.PrepareContext(ctx, `
		SELECT d.id, d.user_id, d.name, d.scope, d.token_hint, d.created_at
		FROM devices d JOIN users u ON u.id = d.user_id
		WHERE d.token_hash = $1 AND d.revoked_at IS NULL AND u.active`); err != nil {
		db.Close()
		return nil, fmt.Errorf("preparing the device lookup: %w", err)
	}
	return st, nil
}

func (s *Store) Close() error                   { return s.db.Close() }
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// ---- users

type User struct {
	ID             int64
	Username       string
	DisplayName    string
	IsAdmin        bool
	Active         bool
	TokenSealed    string // "" = no Vikunja token yet
	InboxProjectID int64  // 0 = the person's Vikunja default project
	NtfySealed     string // "" = no daily notification
	DigestSentOn   string // YYYY-MM-DD, "" = never
	DigestAt       string // HH:MM, "" = the service default
	HasPassword    bool   // may sign in to the web page
}

const userCols = `id, username, display_name, is_admin, active,
	COALESCE(vikunja_token_sealed, ''), COALESCE(inbox_project_id, 0),
	COALESCE(ntfy_topic_sealed, ''), COALESCE(to_char(digest_sent_on, 'YYYY-MM-DD'), ''),
	COALESCE(digest_at, ''), password_hash IS NOT NULL`

func scanUser(row interface{ Scan(...any) error }) (User, error) {
	var u User
	err := row.Scan(&u.ID, &u.Username, &u.DisplayName, &u.IsAdmin, &u.Active, &u.TokenSealed, &u.InboxProjectID, &u.NtfySealed, &u.DigestSentOn, &u.DigestAt, &u.HasPassword)
	if errors.Is(err, sql.ErrNoRows) {
		return u, ErrNotFound
	}
	return u, err
}

func (s *Store) CreateUser(ctx context.Context, username, displayName string, admin bool) (int64, error) {
	var id int64
	err := s.db.QueryRowContext(ctx,
		`INSERT INTO users (username, display_name, is_admin) VALUES ($1, $2, $3) RETURNING id`,
		username, displayName, admin).Scan(&id)
	return id, err
}

func (s *Store) UserByUsername(ctx context.Context, username string) (User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE username = $1`, username))
}

func (s *Store) UserByID(ctx context.Context, id int64) (User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE id = $1`, id))
}

func (s *Store) Users(ctx context.Context) ([]User, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+userCols+` FROM users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *Store) SetVikunjaToken(ctx context.Context, userID int64, sealed string) error {
	return s.exec1(ctx, `UPDATE users SET vikunja_token_sealed = $2 WHERE id = $1`, userID, sealed)
}

// SetInboxProject sets where raw captures land; 0 means the Vikunja default.
func (s *Store) SetInboxProject(ctx context.Context, userID, projectID int64) error {
	var v any
	if projectID > 0 {
		v = projectID
	}
	return s.exec1(ctx, `UPDATE users SET inbox_project_id = $2 WHERE id = $1`, userID, v)
}

// SetNtfyTopic saves the sealed ntfy topic; "" turns the notification off.
func (s *Store) SetNtfyTopic(ctx context.Context, userID int64, sealed string) error {
	return s.exec1(ctx, `UPDATE users SET ntfy_topic_sealed = NULLIF($2, '') WHERE id = $1`, userID, sealed)
}

// MarkDigestSent records the day's notification as sent.
func (s *Store) MarkDigestSent(ctx context.Context, userID int64, day string) error {
	return s.exec1(ctx, `UPDATE users SET digest_sent_on = $2::date WHERE id = $1`, userID, day)
}

// ---- devices

// Scopes a device token can have.
const (
	ScopeCapture = "capture" // may post captures
	ScopeWidget  = "widget"  // may read the agenda
)

type Device struct {
	ID         int64
	UserID     int64
	Name       string
	Scope      string
	Hint       string
	CreatedAt  time.Time
	LastUsedAt *time.Time
	RevokedAt  *time.Time
}

func (s *Store) CreateDevice(ctx context.Context, userID int64, name, scope string, hash []byte, hint string) (int64, error) {
	var id int64
	err := s.db.QueryRowContext(ctx,
		`INSERT INTO devices (user_id, name, scope, token_hash, token_hint) VALUES ($1, $2, $3, $4, $5) RETURNING id`,
		userID, name, scope, hash, hint).Scan(&id)
	return id, err
}

// DeviceByTokenHash finds a usable device: not revoked, its owner active.
func (s *Store) DeviceByTokenHash(ctx context.Context, hash []byte) (Device, error) {
	var d Device
	err := s.deviceByHash.QueryRowContext(ctx, hash).
		Scan(&d.ID, &d.UserID, &d.Name, &d.Scope, &d.Hint, &d.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return d, ErrNotFound
	}
	return d, err
}

func (s *Store) TouchDevice(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE devices SET last_used_at = now() WHERE id = $1`, id)
	return err
}

func (s *Store) Devices(ctx context.Context, userID int64) ([]Device, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, user_id, name, scope, token_hint, created_at, last_used_at, revoked_at
		FROM devices WHERE user_id = $1 ORDER BY id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Device
	for rows.Next() {
		var d Device
		if err := rows.Scan(&d.ID, &d.UserID, &d.Name, &d.Scope, &d.Hint, &d.CreatedAt, &d.LastUsedAt, &d.RevokedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) RevokeDevice(ctx context.Context, userID int64, name string) error {
	return s.exec1(ctx,
		`UPDATE devices SET revoked_at = now() WHERE user_id = $1 AND name = $2 AND revoked_at IS NULL`,
		userID, name)
}

// ---- captures

type Capture struct {
	ID            int64
	UserID        int64
	DeviceID      *int64
	Route         string
	RawText       string
	State         string
	VikunjaTaskID *int64
	Attempts      int
	ReceivedAt    time.Time
}

// InsertCapture stores a capture and records the use of the device it came
// from (nil: none). One statement, because the phone waits for it and every
// commit waits for the disk.
func (s *Store) InsertCapture(ctx context.Context, userID int64, deviceID *int64, route, text string) (int64, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `
		WITH used AS (UPDATE devices SET last_used_at = now() WHERE id = $2)
		INSERT INTO captures (user_id, device_id, route, raw_text) VALUES ($1, $2, $3, $4) RETURNING id`,
		userID, deviceID, route, text).Scan(&id)
	return id, err
}

// ClaimForInbox takes a capture that isn't in Vikunja yet for `hold`, so one
// deliverer at a time works on it. ErrNotFound: delivered, or someone else
// holds it.
func (s *Store) ClaimForInbox(ctx context.Context, id int64, hold time.Duration) (Capture, error) {
	var c Capture
	err := s.db.QueryRowContext(ctx, `
		UPDATE captures
		SET claimed_until = now() + make_interval(secs => $2), inbox_attempts = inbox_attempts + 1
		WHERE id = $1 AND state = 'received' AND (claimed_until IS NULL OR claimed_until < now())
		RETURNING id, user_id, device_id, route, raw_text, state, vikunja_task_id, inbox_attempts, received_at`,
		id, hold.Seconds()).
		Scan(&c.ID, &c.UserID, &c.DeviceID, &c.Route, &c.RawText, &c.State, &c.VikunjaTaskID, &c.Attempts, &c.ReceivedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

func (s *Store) MarkInboxed(ctx context.Context, id, taskID int64) error {
	return s.exec1(ctx, `
		UPDATE captures
		SET state = 'in_inbox', vikunja_task_id = $2, inboxed_at = now(), last_write_at = now(),
		    claimed_until = NULL, inbox_error = NULL
		WHERE id = $1`, id, taskID)
}

// ReleaseInbox records a failed delivery and frees the claim so the retry
// loop can try again (after its back-off).
func (s *Store) ReleaseInbox(ctx context.Context, id int64, msg string) error {
	if len(msg) > 500 {
		msg = msg[:500]
	}
	return s.exec1(ctx, `UPDATE captures SET claimed_until = NULL, inbox_error = $2 WHERE id = $1`, id, msg)
}

// WaitingForInbox lists captures not yet in Vikunja that arrived before
// `before` (so a capture the request handler is still delivering is left to it).
func (s *Store) WaitingForInbox(ctx context.Context, before time.Time, limit int) ([]Capture, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, inbox_attempts, received_at FROM captures
		WHERE state = 'received' AND received_at < $1
		  AND (claimed_until IS NULL OR claimed_until < now())
		ORDER BY received_at LIMIT $2`, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Capture
	for rows.Next() {
		var c Capture
		if err := rows.Scan(&c.ID, &c.Attempts, &c.ReceivedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) CaptureByID(ctx context.Context, id int64) (Capture, error) {
	var c Capture
	err := s.db.QueryRowContext(ctx, `
		SELECT id, user_id, device_id, route, raw_text, state, vikunja_task_id, inbox_attempts, received_at
		FROM captures WHERE id = $1`, id).
		Scan(&c.ID, &c.UserID, &c.DeviceID, &c.Route, &c.RawText, &c.State, &c.VikunjaTaskID, &c.Attempts, &c.ReceivedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

// ---- the model pass

// Sorting is a capture waiting for, or being worked on by, the model pass.
type Sorting struct {
	Capture
	Lane        string
	Why         string
	RequestID   int64 // 0: no model-hub request out
	SortAttempt int
	LastWriteAt time.Time
	ExtraTasks  []int64
}

// QueueSort marks an Inboxed capture for the model pass.
func (s *Store) QueueSort(ctx context.Context, id int64, lane, why string) error {
	return s.exec1(ctx, `
		UPDATE captures SET sort_state = 'pending', sort_lane = $2, sort_why = NULLIF($3, ''),
		       sort_request_id = NULL, sort_attempts = 0, sort_error = NULL, sort_next_at = NULL
		WHERE id = $1 AND state = 'in_inbox'`, id, lane, why)
}

// PendingSorts lists captures waiting for the model pass whose back-off is
// over, oldest first.
func (s *Store) PendingSorts(ctx context.Context, limit int) ([]Sorting, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, user_id, route, raw_text, vikunja_task_id, received_at,
		       sort_lane, COALESCE(sort_why, ''), COALESCE(sort_request_id, 0), sort_attempts,
		       COALESCE(last_write_at, received_at), extra_task_ids
		FROM captures
		WHERE sort_state = 'pending' AND (sort_next_at IS NULL OR sort_next_at <= now())
		ORDER BY received_at LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Sorting
	for rows.Next() {
		var c Sorting
		var extra pq.Int64Array
		if err := rows.Scan(&c.ID, &c.UserID, &c.Route, &c.RawText, &c.VikunjaTaskID, &c.ReceivedAt,
			&c.Lane, &c.Why, &c.RequestID, &c.SortAttempt, &c.LastWriteAt, &extra); err != nil {
			return nil, err
		}
		c.ExtraTasks = extra
		out = append(out, c)
	}
	return out, rows.Err()
}

// SortWaiting counts captures waiting for a model, and when the oldest arrived.
func (s *Store) SortWaiting(ctx context.Context) (int, *time.Time, error) {
	var n int
	var oldest *time.Time
	err := s.db.QueryRowContext(ctx,
		`SELECT count(*), min(received_at) FROM captures WHERE sort_state = 'pending'`).Scan(&n, &oldest)
	return n, oldest, err
}

// SetSortRequest records the model-hub request that is out for a capture.
func (s *Store) SetSortRequest(ctx context.Context, id, requestID int64) error {
	var v any
	if requestID > 0 {
		v = requestID
	}
	return s.exec1(ctx, `UPDATE captures SET sort_request_id = $2 WHERE id = $1`, id, v)
}

// SortRetry records a failed try; after `max` tries the capture is given up.
func (s *Store) SortRetry(ctx context.Context, id int64, msg string, wait time.Duration, max int) (gaveUp bool, err error) {
	if len(msg) > 500 {
		msg = msg[:500]
	}
	err = s.db.QueryRowContext(ctx, `
		UPDATE captures
		SET sort_attempts = sort_attempts + 1, sort_error = $2, sort_request_id = NULL,
		    sort_next_at = now() + make_interval(secs => $3),
		    sort_state = CASE WHEN sort_attempts + 1 >= $4 THEN 'failed' ELSE sort_state END
		WHERE id = $1 RETURNING sort_state = 'failed'`, id, msg, wait.Seconds(), max).Scan(&gaveUp)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNotFound
	}
	return gaveUp, err
}

// AddExtraTask records a task made for one part of a split capture, as soon
// as it exists, so a crash half way doesn't make it twice.
func (s *Store) AddExtraTask(ctx context.Context, id, taskID int64) error {
	return s.exec1(ctx, `UPDATE captures SET extra_task_ids = array_append(extra_task_ids, $2), last_write_at = now() WHERE id = $1`, id, taskID)
}

// TouchWrite records that this service just changed the capture's task(s).
func (s *Store) TouchWrite(ctx context.Context, id int64) error {
	return s.exec1(ctx, `UPDATE captures SET last_write_at = now() WHERE id = $1`, id)
}

// FinishSort records the outcome: state fast, strong or skipped. It doesn't
// touch last_write_at: a pass that only commented (or agreed) wrote nothing,
// and a person's edit must still count as theirs on a later pass.
func (s *Store) FinishSort(ctx context.Context, id int64, state, model string) error {
	return s.exec1(ctx, `
		UPDATE captures SET sort_state = $2, sort_model = NULLIF($3, ''), sort_request_id = NULL,
		       sort_error = NULL, sort_next_at = NULL, sorted_at = now()
		WHERE id = $1`, id, state, model)
}

// exec1 runs a statement that must change exactly one row.
func (s *Store) exec1(ctx context.Context, q string, args ...any) error {
	res, err := s.db.ExecContext(ctx, q, args...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrNotFound
	}
	return nil
}
