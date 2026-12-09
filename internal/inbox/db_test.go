package inbox

import (
	"database/sql"
	"os"
	"testing"
)

// testDB is a raw connection for tests that need to bend time (received_at).
func testDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("postgres", os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}
