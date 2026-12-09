package store

import (
	"context"
	"errors"
	"strings"
)

// ResetForTests empties every table. It refuses a database whose name
// doesn't contain "test" or "ci", so a mistyped TEST_DATABASE_URL can't wipe
// real data.
func ResetForTests(ctx context.Context, s *Store) error {
	var name string
	if err := s.db.QueryRowContext(ctx, `SELECT current_database()`).Scan(&name); err != nil {
		return err
	}
	if !strings.Contains(name, "test") && name != "ci" {
		return errors.New("refusing to reset database " + name + ": not a test database")
	}
	_, err := s.db.ExecContext(ctx, `TRUNCATE captures, devices, users RESTART IDENTITY CASCADE`)
	return err
}
