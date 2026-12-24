package store

import (
	"context"
	"errors"
	"time"

	"github.com/lib/pq"
)

// DemoDevice and DemoCapture are rows of demo mode, with their times.
type DemoDevice struct {
	Name, Scope, Hint string
	Hash              []byte
	Created           time.Time
	LastUsed, Revoked *time.Time
}

type DemoCapture struct {
	Device                          string // a DemoDevice's name; "" = the web page
	Route, Text                     string
	At                              time.Time
	Task                            int64 // 0 = still waiting for Vikunja
	Extra                           []int64
	InboxError                      string
	Sort, Lane, Why, Model, SortErr string
}

// SeedDemo makes the demo person, an admin, with their devices and captures.
// It refuses a database that already has people in it, so demo mode can't
// touch a real one.
func (s *Store) SeedDemo(ctx context.Context, username, displayName, passwordHash string, ds []DemoDevice, cs []DemoCapture) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM users`).Scan(&n); err != nil {
		return 0, err
	}
	if n > 0 {
		return 0, errors.New("demo mode needs an empty database, and this one has people in it")
	}
	var user int64
	if err := tx.QueryRowContext(ctx, `INSERT INTO users (username, display_name, is_admin, password_hash)
		VALUES ($1, $2, true, $3) RETURNING id`, username, displayName, passwordHash).Scan(&user); err != nil {
		return 0, err
	}
	ids := map[string]int64{}
	for _, d := range ds {
		var id int64
		if err := tx.QueryRowContext(ctx, `INSERT INTO devices (user_id, name, scope, token_hash, token_hint, created_at, last_used_at, revoked_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING id`,
			user, d.Name, d.Scope, d.Hash, d.Hint, d.Created, d.LastUsed, d.Revoked).Scan(&id); err != nil {
			return 0, err
		}
		ids[d.Name] = id
	}
	for _, c := range cs {
		state := "in_inbox"
		if c.Task == 0 {
			state = "received"
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO captures (user_id, device_id, route, raw_text, state, vikunja_task_id, extra_task_ids,
			inbox_error, received_at, sort_state, sort_lane, sort_why, sort_model, sort_error)
			VALUES ($1, NULLIF($2::bigint, 0), $3, $4, $5, NULLIF($6::bigint, 0), $7, NULLIF($8, ''), $9,
			        NULLIF($10, ''), NULLIF($11, ''), NULLIF($12, ''), NULLIF($13, ''), NULLIF($14, ''))`,
			user, ids[c.Device], c.Route, c.Text, state, c.Task, pq.Array(append([]int64{}, c.Extra...)),
			c.InboxError, c.At, c.Sort, c.Lane, c.Why, c.Model, c.SortErr); err != nil {
			return 0, err
		}
	}
	return user, tx.Commit()
}
