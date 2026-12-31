// Package demo is capture with made-up data (CAPTURE_DEMO=true): one person
// with a few devices and captures, and a stand-in for Vikunja in memory.
// Nothing leaves the machine: no Vikunja, no model, no notifications.
package demo

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"capture/internal/crypto"
	"capture/internal/inbox"
	"capture/internal/intake"
	"capture/internal/store"
	"capture/internal/vikunja"
	"capture/internal/web"
)

// The sign-in, shown on the sign-in page.
const (
	Username = "demo"
	Password = "demo-password"
)

// firstTask is above every task id in the made-up captures.
const firstTask = 200

// Start serves the stand-in for Vikunja on this machine only, until ctx ends.
func Start(ctx context.Context) (url string, err error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	srv := &http.Server{Handler: &fakeVikunja{next: firstTask}, ReadHeaderTimeout: 5 * time.Second}
	go srv.Serve(l)
	go func() { <-ctx.Done(); srv.Close() }()
	return "http://" + l.Addr().String(), nil
}

// fakeVikunja takes new tasks and has nothing due. That is all the page needs.
type fakeVikunja struct {
	mu   sync.Mutex
	next int64
}

func (v *fakeVikunja) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reply := func(x any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(x)
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects":
		reply([]vikunja.Project{{ID: 1, Title: "Inbox"}, {ID: 2, Title: "Home"}, {ID: 3, Title: "Health"}})
	case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/tasks"):
		var t vikunja.Task
		if err := json.NewDecoder(r.Body).Decode(&t); err != nil {
			http.Error(w, "unreadable", http.StatusBadRequest)
			return
		}
		v.mu.Lock()
		v.next++
		t.ID, t.ProjectID, t.Updated = v.next, 1, time.Now()
		v.mu.Unlock()
		reply(t)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/tasks":
		reply([]vikunja.Task{})
	default:
		http.NotFound(w, r)
	}
}

// Seed fills an empty database; fast and strong are the models' names.
func Seed(ctx context.Context, st *store.Store, keys *crypto.Keyring, fast, strong string, now time.Time) error {
	hash, err := web.HashPassword(ctx, Password)
	if err != nil {
		return err
	}
	// Whole days back at fixed times, so the page looks the same all day.
	at := func(daysAgo, hour, min int) time.Time {
		return time.Date(now.Year(), now.Month(), now.Day()-daysAgo, hour, min, 0, 0, now.Location())
	}
	ptr := func(t time.Time) *time.Time { return &t }
	device := func(name, scope, hint string, created time.Time, used, revoked *time.Time) store.DemoDevice {
		_, h, _ := intake.NewToken() // nobody knows the token, so none of these can be used
		return store.DemoDevice{Name: name, Scope: scope, Hint: hint, Hash: h, Created: created, LastUsed: used, Revoked: revoked}
	}
	user, err := st.SeedDemo(ctx, Username, "Demo", hash, []store.DemoDevice{
		device("phone", store.ScopeCapture, "k3Qx", at(60, 9, 0), ptr(at(1, 18, 42)), nil),
		device("phone widgets", store.ScopeWidget, "9fTa", at(58, 9, 0), ptr(at(1, 21, 15)), nil),
		device("old phone", store.ScopeCapture, "Zp7c", at(300, 9, 0), ptr(at(61, 8, 5)), ptr(at(60, 9, 5))),
	}, []store.DemoCapture{
		{Device: "phone", Route: "siri", Text: "water the ferns on Saturday", At: at(1, 18, 42), InboxError: "Vikunja didn't answer in time."},
		{Route: web.RouteThink, Text: "Plan the garden shed: clear the corner, measure it, decide between a kit and building it, check whether it needs a permit, and work out what it costs.",
			At: at(1, 17, 5), Task: 118, Sort: "pending", Lane: "strong", Why: "asked to think"},
		{Device: "phone", Route: "siri", Text: "remind me to call the dentist next week about the cleaning", At: at(1, 12, 20), Task: 117,
			Sort: "pending", Lane: "strong", Why: "nightly check", Model: fast},
		{Device: "phone", Route: "siri", Text: "buy lightbulbs, return the library books and ask Sam about the ladder", At: at(1, 8, 3), Task: 114, Extra: []int64{115, 116},
			Sort: "strong", Lane: "strong", Model: strong},
		{Route: web.RouteWeb, Text: "The bike's back brake squeaks", At: at(2, 19, 30), Task: 113, Sort: "fast", Lane: "fast", Model: fast},
		{Device: "phone", Route: "siri", Text: "that thing from the meeting, you know, the blue one", At: at(2, 14, 11), Task: 112,
			Sort: "failed", Lane: "strong", Model: strong, SortErr: "No answer that fits after three tries."},
		{Route: web.RouteWeb, Text: "Descale the kettle", At: at(3, 7, 50), Task: 111},
	})
	if err != nil {
		return err
	}
	sealed, err := keys.Seal(inbox.TokenContext(user), "demo")
	if err != nil {
		return err
	}
	return st.SetVikunjaToken(ctx, user, sealed)
}
