package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A session's use is written down at most every seenEvery, and often enough
// that a session in use never counts as idle.
func TestSessionUseIsRecordedNowAndThen(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	uid, err := s.CreateUser(ctx, "alex", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetPassword(ctx, uid, "hash"); err != nil {
		t.Fatal(err)
	}
	hash := []byte("session")
	if err := s.CreateSession(ctx, hash, uid, "csrf", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	const idle = time.Hour
	// use looks the session up and returns how old its recorded use is after that.
	use := func(age time.Duration) time.Duration {
		t.Helper()
		if _, err := s.db.Exec(`UPDATE sessions SET seen_at = now() - make_interval(secs => $1)`, age.Seconds()); err != nil {
			t.Fatal(err)
		}
		se, u, err := s.SessionByHash(ctx, hash, idle)
		if err != nil || se.CSRF != "csrf" || u.ID != uid || !u.HasPassword {
			t.Fatalf("%+v %+v %v", se, u, err)
		}
		var secs float64
		if err := s.db.QueryRow(`SELECT EXTRACT(epoch FROM now() - seen_at) FROM sessions`).Scan(&secs); err != nil {
			t.Fatal(err)
		}
		return time.Duration(secs * float64(time.Second))
	}
	if got := use(seenEvery - time.Minute); got < seenEvery-time.Minute {
		t.Errorf("a recent use was written again (%v)", got)
	}
	if got := use(seenEvery + time.Minute); got > time.Minute {
		t.Errorf("an older use wasn't written (%v)", got)
	}
	if got := use(idle - time.Minute); got > time.Minute {
		t.Errorf("a session about to go idle wasn't renewed (%v)", got)
	}
	if _, err := s.db.Exec(`UPDATE sessions SET seen_at = now() - interval '61 minutes'`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SessionByHash(ctx, hash, idle); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an idle session was accepted: %v", err)
	}
}

func BenchmarkSessionByHash(b *testing.B) {
	ctx := context.Background()
	s := testStore(b)
	uid, _ := s.CreateUser(ctx, "alex", "", false)
	_ = s.SetPassword(ctx, uid, "hash")
	hash := []byte("session")
	if err := s.CreateSession(ctx, hash, uid, "csrf", time.Now().Add(time.Hour)); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := s.SessionByHash(ctx, hash, time.Hour); err != nil {
			b.Fatal(err)
		}
	}
}
