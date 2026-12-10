package store

import (
	"context"
	"database/sql"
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

// ExecForTests and QueryRowForTests reach the database directly, for tests
// that need to bend time or read a column the API doesn't expose.
func ExecForTests(ctx context.Context, s *Store, q string, args ...any) (sql.Result, error) {
	return s.db.ExecContext(ctx, q, args...)
}

func QueryRowForTests(ctx context.Context, s *Store, q string, args ...any) *sql.Row {
	return s.db.QueryRowContext(ctx, q, args...)
}
