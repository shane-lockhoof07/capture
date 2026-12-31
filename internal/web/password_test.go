package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// An unknown username must cost what a wrong password costs: the written-out
// dummy is a real hash with the parameters new passwords get.
func TestDummyHashHasTheCurrentParameters(t *testing.T) {
	ctx := context.Background()
	if ok, err := VerifyPassword(ctx, dummyHash, dummyPassword); !ok || err != nil {
		t.Fatal("not a hash of dummyPassword", err)
	}
	h, err := HashPassword(ctx, dummyPassword)
	if err != nil {
		t.Fatal(err)
	}
	params := func(h string) string { return h[:strings.LastIndex(h[:strings.LastIndex(h, "$")], "$")] }
	if params(h) != params(dummyHash) || len(h) != len(dummyHash) {
		t.Fatalf("the parameters changed: make dummyHash again\n%s\n%s", h, dummyHash)
	}
}

// Sign-ins at once take turns, so their memory doesn't add up.
func TestSignInsAtOnceTakeTurns(t *testing.T) {
	ctx := context.Background()
	h, err := HashPassword(ctx, "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	runtime.GC()
	var peak atomic.Uint64
	done := make(chan struct{})
	go func() {
		for {
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			peak.Store(max(peak.Load(), m.HeapInuse))
			select {
			case <-done:
				return
			case <-time.After(2 * time.Millisecond):
			}
		}
	}()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if ok, err := VerifyPassword(ctx, h, "correct horse battery"); !ok || err != nil {
				t.Error("right password refused", err)
			}
			if ok, err := VerifyPassword(ctx, h, "correct horse batterY"); ok || err != nil {
				t.Error("wrong password accepted", err)
			}
		})
	}
	wg.Wait()
	close(done)
	if mb := peak.Load() >> 20; mb > 200 {
		t.Fatalf("peak heap %d MiB", mb)
	}
}

func TestWaitingForATurnEnds(t *testing.T) {
	hashing <- struct{}{} // someone else's turn
	defer func(d time.Duration) { hashWait = d; <-hashing }(hashWait)
	hashWait = 10 * time.Millisecond
	if ok, err := VerifyPassword(context.Background(), dummyHash, "x"); ok || !errors.Is(err, ErrBusy) {
		t.Fatal("no end to the wait", ok, err)
	}
	hashWait = time.Hour
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := HashPassword(gone, "a long enough password"); !errors.Is(err, ErrBusy) {
		t.Fatal("kept waiting for someone who left", err)
	}
}

func TestABusySignInSaysTryAgain(t *testing.T) {
	r := setup(t)
	c := &client{r: r}
	login := url.Values{"username": {"alex"}, "password": {pw}}
	if w := c.do(t, "POST", "/login", login, ""); w.Code != http.StatusSeeOther {
		t.Fatalf("sign-in: %d", w.Code)
	}
	c.do(t, "GET", "/settings", nil, "")

	hashing <- struct{}{}
	defer func(d time.Duration) { hashWait = d; <-hashing }(hashWait)
	hashWait = 10 * time.Millisecond
	w := (&client{r: r}).do(t, "POST", "/login", login, "")
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" || !strings.Contains(w.Body.String(), "Try again") {
		t.Fatalf("sign-in while busy: %d %s", w.Code, w.Body)
	}
	w = c.do(t, "POST", "/settings/password", url.Values{"csrf": {c.csrf}, "current": {pw},
		"new": {"another long password"}, "again": {"another long password"}}, "")
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "Try again") || strings.Contains(w.Body.String(), "password is wrong") {
		t.Fatalf("password change while busy: %d %s", w.Code, w.Body)
	}
}

func BenchmarkVerifyPassword(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		VerifyPassword(context.Background(), dummyHash, "wrong")
	}
}
