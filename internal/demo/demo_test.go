package demo

import (
	"context"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"capture/internal/crypto"
	"capture/internal/inbox"
	"capture/internal/store"
	"capture/internal/vikunja"
	"capture/internal/web"
)

func TestDemo(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := store.ResetForTests(ctx, st); err != nil {
		t.Fatal(err)
	}
	keys, err := crypto.Parse("1:" + crypto.NewKey())
	if err != nil {
		t.Fatal(err)
	}
	if err := Seed(ctx, st, keys, "fast", "strong", time.Now()); err != nil {
		t.Fatal(err)
	}
	u, hash, err := st.PasswordHash(ctx, Username)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := web.VerifyPassword(ctx, hash, Password); err != nil || !ok {
		t.Fatalf("the published password doesn't work: %v %v", ok, err)
	}
	cs, err := st.RecentCaptures(ctx, u.ID, 40)
	if err != nil || len(cs) != 7 {
		t.Fatalf("%d captures, %v", len(cs), err)
	}

	// The one that waits can be delivered, to the stand-in.
	url, err := Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	d := &inbox.Deliverer{Store: st, Vikunja: vikunja.New(url), Keys: keys, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if cs[0].State != "received" {
		t.Fatalf("the newest capture is %q, want one that waits", cs[0].State)
	}
	if err := d.Deliver(ctx, cs[0].ID); err != nil {
		t.Fatal(err)
	}
	if c, err := st.CaptureStatusFor(ctx, u.ID, cs[0].ID); err != nil || c.VikunjaTaskID <= firstTask {
		t.Fatalf("task %d, %v", c.VikunjaTaskID, err)
	}

	// A database with anyone in it is left alone.
	if err := Seed(ctx, st, keys, "fast", "strong", time.Now()); err == nil {
		t.Fatal("seeded a database that has people in it")
	}
	if us, err := st.Users(ctx); err != nil || len(us) != 1 {
		t.Fatalf("%d people, %v", len(us), err)
	}
}
