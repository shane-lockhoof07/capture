package inbox

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"capture/internal/crypto"
	"capture/internal/store"
	"capture/internal/vikunja"
)

func TestTitle(t *testing.T) {
	cases := map[string]string{
		"buy milk":                 "Buy milk",
		"  call\n mom   tomorrow ": "Call mom tomorrow",
		"":                         "(empty capture)",
		"élan vital":               "Élan vital",
	}
	for in, want := range cases {
		if got := Title(in); got != want {
			t.Errorf("Title(%q) = %q, want %q", in, got, want)
		}
	}
	long := strings.Repeat("word ", 40)
	got := Title(long)
	if !strings.HasSuffix(got, "…") || len([]rune(got)) > 81 || strings.Contains(got, "wor…") {
		t.Errorf("long title %q", got)
	}
}

func TestDescriptionEscapes(t *testing.T) {
	at := time.Date(2026, 12, 8, 17, 42, 0, 0, time.UTC)
	d := Description("fix <script>alert(1)</script>\n\nsecond & last", "siri", at)
	if strings.Contains(d, "<script>") || !strings.Contains(d, "&lt;script&gt;") {
		t.Fatalf("not escaped: %s", d)
	}
	if strings.Count(d, "<p>") != 3 || !strings.Contains(d, "Captured via siri, Tue Dec 8, 5:42 PM") {
		t.Fatalf("description %s", d)
	}
}

func TestBackoff(t *testing.T) {
	want := map[int]time.Duration{0: 0, 1: time.Minute, 2: 2 * time.Minute, 3: 4 * time.Minute, 7: 60 * time.Minute, 30: 60 * time.Minute}
	for n, w := range want {
		if got := Backoff(n); got != w {
			t.Errorf("Backoff(%d) = %v, want %v", n, got, w)
		}
	}
}

// ---- delivery against a real Postgres and a fake Vikunja

type fakeVikunja struct {
	srv     *httptest.Server
	mu      sync.Mutex
	tasks   []map[string]any
	project []int64
	auth    []string
	fail    atomic.Bool
	delay   time.Duration
}

func newFakeVikunja(t *testing.T) *fakeVikunja {
	f := &fakeVikunja{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/projects", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tk_good" {
			w.WriteHeader(401)
			return
		}
		io.WriteString(w, `[{"id":3,"title":"Inbox","is_archived":true},{"id":4,"title":"Garden"},{"id":5,"title":" inbox "}]`)
	})
	mux.HandleFunc("PUT /api/v1/projects/{id}/tasks", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(f.delay)
		if f.fail.Load() {
			w.WriteHeader(500)
			return
		}
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.tasks = append(f.tasks, body)
		var pid int64
		json.Unmarshal([]byte(r.PathValue("id")), &pid)
		f.project = append(f.project, pid)
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		n := len(f.tasks)
		f.mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"id": 100 + n, "title": body["title"], "project_id": pid})
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func testStore(t *testing.T) *store.Store {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	s, err := store.Open(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := store.ResetForTests(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	return s
}

func setup(t *testing.T) (*Deliverer, *fakeVikunja, int64) {
	t.Helper()
	s := testStore(t)
	fv := newFakeVikunja(t)
	keys, _ := crypto.Parse("1:" + crypto.NewKey())
	ctx := context.Background()
	uid, err := s.CreateUser(ctx, "alex", "", true)
	if err != nil {
		t.Fatal(err)
	}
	sealed, _ := keys.Seal(TokenContext(uid), "tk_good")
	if err := s.SetVikunjaToken(ctx, uid, sealed); err != nil {
		t.Fatal(err)
	}
	d := &Deliverer{Store: s, Vikunja: vikunja.New(fv.srv.URL), Keys: keys,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Loc: time.UTC}
	return d, fv, uid
}

func TestFindInbox(t *testing.T) {
	ps := []vikunja.Project{{ID: 1, Title: "Work"}, {ID: 2, Title: "Inbox"}}
	if FindInbox(ps) != 2 || FindInbox(ps[:1]) != 0 {
		t.Fatal("single inbox")
	}
	if FindInbox(append(ps, vikunja.Project{ID: 3, Title: "INBOX"})) != 0 {
		t.Fatal("two inboxes must be ambiguous")
	}
}

func TestDeliverFindsInboxProject(t *testing.T) {
	d, fv, uid := setup(t)
	ctx := context.Background()
	id, _ := d.Store.InsertCapture(ctx, uid, nil, "siri", "remind me to call the dentist")
	if err := d.Deliver(ctx, id); err != nil {
		t.Fatal(err)
	}
	c, _ := d.Store.CaptureByID(ctx, id)
	if c.State != "in_inbox" || c.VikunjaTaskID == nil || *c.VikunjaTaskID != 101 {
		t.Fatalf("capture %+v", c)
	}
	if fv.project[0] != 5 || fv.auth[0] != "Bearer tk_good" || fv.tasks[0]["title"] != "Remind me to call the dentist" {
		t.Fatalf("vikunja got project %v auth %v task %v", fv.project, fv.auth, fv.tasks)
	}
	if u, _ := d.Store.UserByID(ctx, uid); u.InboxProjectID != 5 {
		t.Fatalf("inbox project not remembered: %d", u.InboxProjectID)
	}
	// Delivering again is a no-op, not a second task.
	if err := d.Deliver(ctx, id); err != nil || len(fv.tasks) != 1 {
		t.Fatalf("redeliver: %v, %d tasks", err, len(fv.tasks))
	}
}

func TestDeliverToChosenInbox(t *testing.T) {
	d, fv, uid := setup(t)
	ctx := context.Background()
	if err := d.Store.SetInboxProject(ctx, uid, 9); err != nil {
		t.Fatal(err)
	}
	id, _ := d.Store.InsertCapture(ctx, uid, nil, "api", "x")
	if err := d.Deliver(ctx, id); err != nil || fv.project[0] != 9 {
		t.Fatalf("%v %v", err, fv.project)
	}
}

func TestFailureIsReleasedAndRetried(t *testing.T) {
	d, fv, uid := setup(t)
	ctx := context.Background()
	fv.fail.Store(true)
	id, _ := d.Store.InsertCapture(ctx, uid, nil, "siri", "water the plants")
	if err := d.Deliver(ctx, id); err == nil {
		t.Fatal("expected an error")
	}
	c, _ := d.Store.CaptureByID(ctx, id)
	if c.State != "received" || c.Attempts != 1 {
		t.Fatalf("capture %+v", c)
	}
	// The retry loop waits out the back-off (1 min after 1 attempt) ...
	fv.fail.Store(false)
	d.retryOnce(ctx)
	if len(fv.tasks) != 0 {
		t.Fatal("retried inside the back-off")
	}
	// ... and delivers once it has passed.
	if _, err := testDB(t).Exec(`UPDATE captures SET received_at = now() - interval '5 minutes' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	d.retryOnce(ctx)
	c, _ = d.Store.CaptureByID(ctx, id)
	if c.State != "in_inbox" || len(fv.tasks) != 1 {
		t.Fatalf("after retry: %+v, %d tasks", c, len(fv.tasks))
	}
}

func TestConcurrentDeliverCreatesOneTask(t *testing.T) {
	d, fv, uid := setup(t)
	ctx := context.Background()
	fv.delay = 100 * time.Millisecond
	id, _ := d.Store.InsertCapture(ctx, uid, nil, "siri", "one task only")
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); d.Deliver(ctx, id) }()
	}
	wg.Wait()
	if len(fv.tasks) != 1 {
		t.Fatalf("%d tasks created", len(fv.tasks))
	}
}

func TestNoTokenAndBadToken(t *testing.T) {
	d, _, _ := setup(t)
	ctx := context.Background()
	uid2, _ := d.Store.CreateUser(ctx, "kid", "", false)
	id, _ := d.Store.InsertCapture(ctx, uid2, nil, "api", "x")
	if err := d.Deliver(ctx, id); !errors.Is(err, ErrNoToken) {
		t.Fatalf("no token: %v", err)
	}
	sealed, _ := d.Keys.Seal(TokenContext(uid2), "tk_wrong")
	d.Store.SetVikunjaToken(ctx, uid2, sealed)
	d.Store.ReleaseInbox(ctx, id, "")
	if err := d.Deliver(ctx, id); !errors.Is(err, vikunja.ErrUnauthorized) {
		t.Fatalf("bad token: %v", err)
	}
}

func TestSealedTokenIsBoundToItsUser(t *testing.T) {
	d, _, uid := setup(t)
	ctx := context.Background()
	u, _ := d.Store.UserByID(ctx, uid)
	uid2, _ := d.Store.CreateUser(ctx, "other", "", false)
	// Copy alex's sealed token onto another user's row: it must not open.
	d.Store.SetVikunjaToken(ctx, uid2, u.TokenSealed)
	id, _ := d.Store.InsertCapture(ctx, uid2, nil, "api", "x")
	if err := d.Deliver(ctx, id); !errors.Is(err, crypto.ErrBadCipher) {
		t.Fatalf("got %v", err)
	}
}
