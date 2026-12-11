package store

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	s, err := Open(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := ResetForTests(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestMigrateIsRepeatable(t *testing.T) {
	s := testStore(t)
	if err := Migrate(s.db); err != nil {
		t.Fatal(err)
	}
}

func TestDevices(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	uid, _ := s.CreateUser(ctx, "alex", "Alex", true)
	if _, err := s.CreateDevice(ctx, uid, "iphone", "capture", []byte("h1"), "abcd"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateDevice(ctx, uid, "iphone", "capture", []byte("h2"), "efgh"); err == nil {
		t.Fatal("a person's device names are unique")
	}
	d, err := s.DeviceByTokenHash(ctx, []byte("h1"))
	if err != nil || d.UserID != uid || d.Name != "iphone" {
		t.Fatalf("%+v %v", d, err)
	}
	if err := s.RevokeDevice(ctx, uid, "iphone"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeviceByTokenHash(ctx, []byte("h1")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked device still works: %v", err)
	}
	if err := s.RevokeDevice(ctx, uid, "iphone"); !errors.Is(err, ErrNotFound) {
		t.Fatal("revoking twice should say not found")
	}
}

func TestInactiveUserDevicesStop(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	uid, _ := s.CreateUser(ctx, "gone", "", false)
	s.CreateDevice(ctx, uid, "phone", "capture", []byte("h"), "zzzz")
	s.db.Exec(`UPDATE users SET active = false WHERE id = $1`, uid)
	if _, err := s.DeviceByTokenHash(ctx, []byte("h")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("inactive user's device works: %v", err)
	}
}

func TestClaimIsExclusive(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	uid, _ := s.CreateUser(ctx, "alex", "", true)
	id, _ := s.InsertCapture(ctx, uid, nil, "siri", "x")
	if _, err := s.ClaimForInbox(ctx, id, time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimForInbox(ctx, id, time.Minute); !errors.Is(err, ErrNotFound) {
		t.Fatal("a held capture was claimed twice")
	}
	if w, _ := s.WaitingForInbox(ctx, time.Now().Add(time.Hour), 10); len(w) != 0 {
		t.Fatal("a held capture is listed as waiting")
	}
	s.ReleaseInbox(ctx, id, "boom")
	if w, _ := s.WaitingForInbox(ctx, time.Now().Add(time.Hour), 10); len(w) != 1 || w[0].Attempts != 1 {
		t.Fatalf("released capture: %+v", w)
	}
	c, err := s.ClaimForInbox(ctx, id, time.Minute)
	if err != nil || c.Attempts != 2 {
		t.Fatalf("%+v %v", c, err)
	}
	s.MarkInboxed(ctx, id, 42)
	if _, err := s.ClaimForInbox(ctx, id, time.Minute); !errors.Is(err, ErrNotFound) {
		t.Fatal("a delivered capture was claimed")
	}
}

func TestExpiredClaimCanBeRetaken(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	uid, _ := s.CreateUser(ctx, "alex", "", true)
	id, _ := s.InsertCapture(ctx, uid, nil, "siri", "x")
	s.ClaimForInbox(ctx, id, time.Minute)
	s.db.Exec(`UPDATE captures SET claimed_until = now() - interval '1 second' WHERE id = $1`, id)
	if _, err := s.ClaimForInbox(ctx, id, time.Minute); err != nil {
		t.Fatalf("an expired claim blocks: %v", err)
	}
}

func TestInboxProjectDefault(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	uid, _ := s.CreateUser(ctx, "alex", "", true)
	s.SetInboxProject(ctx, uid, 12)
	u, _ := s.UserByID(ctx, uid)
	if u.InboxProjectID != 12 {
		t.Fatal(u.InboxProjectID)
	}
	s.SetInboxProject(ctx, uid, 0)
	u, _ = s.UserByID(ctx, uid)
	if u.InboxProjectID != 0 {
		t.Fatal("0 should clear the inbox project")
	}
}
