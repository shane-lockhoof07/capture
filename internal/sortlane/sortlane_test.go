package sortlane

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"capture/internal/crypto"
	"capture/internal/inbox"
	"capture/internal/modelhub"
	"capture/internal/sorter"
	"capture/internal/store"
	"capture/internal/vikunja"
)

func TestLane(t *testing.T) {
	w := &Worker{Config: DefaultConfig()}
	cases := map[string]string{
		"buy milk":               "fast",
		"Plan the holiday party": "strong",
		"okay so, think about how the alarm should work": "strong",
		"I want to break down the garage cleanup":        "strong",
		"plant the tulips":                               "fast",
		"call mom about the plan":                        "fast",
		strings.Repeat("word ", 121):                     "strong",
	}
	for text, want := range cases {
		if got, _ := w.Lane(text); got != want {
			t.Errorf("Lane(%q) = %s, want %s", text, got, want)
		}
	}
}

func TestAbout(t *testing.T) {
	got := About(`<p>The app I build &amp; run.</p><p>Repo: <a href="https://github.com/x/y">github.com/x/y</a></p>`)
	if got != "The app I build & run. Repo: github.com/x/y" {
		t.Fatalf("About = %q", got)
	}
}

func TestDescriptionEscapes(t *testing.T) {
	d := Description(sorter.Task{Subtasks: []string{"<b>guests</b>"}}, "plan <party>", "siri",
		time.Date(2026, 12, 10, 17, 0, 0, 0, time.UTC), "m", 0, 2)
	if strings.Contains(d, "<b>") || strings.Contains(d, "<party>") || !strings.Contains(d, `data-type="taskItem"`) ||
		!strings.Contains(d, "Part 1 of 2") {
		t.Fatalf("description %s", d)
	}
}

// ---- the whole pass, against Postgres, a fake Vikunja and a fake model-hub

type fakeVikunja struct {
	srv   *httptest.Server
	mu    sync.Mutex
	next  int64
	tasks map[int64]map[string]any
	notes map[int64][]string
}

func newFakeVikunja(t *testing.T) *fakeVikunja {
	f := &fakeVikunja{next: 100, tasks: map[int64]map[string]any{}, notes: map[int64][]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/projects", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `[{"id":5,"title":"Inbox"},{"id":6,"title":"Daily"},
			{"id":7,"title":"Garden","description":"<p>Plants &amp; the yard</p>"},
			{"id":8,"title":"Old","is_archived":true},{"id":-1,"title":"Saved filter"}]`)
	})
	create := func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.next++
		body["id"] = f.next
		body["project_id"], _ = json.Number(r.PathValue("id")).Int64()
		body["done"] = false
		body["updated"] = time.Now().UTC().Format(time.RFC3339)
		f.tasks[f.next] = body
		f.mu.Unlock()
		json.NewEncoder(w).Encode(body)
	}
	mux.HandleFunc("PUT /api/v1/projects/{id}/tasks", create)
	mux.HandleFunc("GET /api/v1/tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, _ := json.Number(r.PathValue("id")).Int64()
		f.mu.Lock()
		defer f.mu.Unlock()
		task, ok := f.tasks[id]
		if !ok {
			w.WriteHeader(404)
			return
		}
		json.NewEncoder(w).Encode(task)
	})
	mux.HandleFunc("POST /api/v1/tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, _ := json.Number(r.PathValue("id")).Int64()
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		body["updated"] = time.Now().UTC().Format(time.RFC3339)
		f.mu.Lock()
		f.tasks[id] = body
		f.mu.Unlock()
		json.NewEncoder(w).Encode(body)
	})
	mux.HandleFunc("PUT /api/v1/tasks/{id}/comments", func(w http.ResponseWriter, r *http.Request) {
		id, _ := json.Number(r.PathValue("id")).Int64()
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.notes[id] = append(f.notes[id], body["comment"].(string))
		f.mu.Unlock()
		io.WriteString(w, `{}`)
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeVikunja) task(id int64) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tasks[id]
}

// fakeHub answers every request with the next canned reply.
type fakeHub struct {
	mu      sync.Mutex
	replies []string // model reply contents, in order
	state   string   // "" = done; "queued" holds every request
	subs    []modelhub.Request
	beats   int
	gets    map[int64]int // how often each request was asked about
}

func (h *fakeHub) Submit(ctx context.Context, r modelhub.Request) (modelhub.State, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.subs = append(h.subs, r)
	return modelhub.State{ID: int64(len(h.subs)), State: "queued"}, nil
}

func (h *fakeHub) Get(ctx context.Context, id int64, wait time.Duration) (modelhub.State, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.gets == nil {
		h.gets = map[int64]int{}
	}
	h.gets[id]++
	if h.state == "queued" || int(id) > len(h.replies) {
		return modelhub.State{ID: id, State: "queued"}, nil
	}
	res, _ := json.Marshal(map[string]any{"message": map[string]any{"content": h.replies[id-1]}})
	return modelhub.State{ID: id, State: "done", Result: res}, nil
}

func (h *fakeHub) Heartbeat(ctx context.Context, waiting int, oldest *time.Time) error {
	h.mu.Lock()
	h.beats++
	h.mu.Unlock()
	return nil
}

func reply(conf float64, tasks ...map[string]any) string {
	for _, t := range tasks {
		for k, v := range map[string]any{"time_words": "", "due": "", "priority_words": "", "priority": 0, "subtasks": []string{}} {
			if _, ok := t[k]; !ok {
				t[k] = v
			}
		}
	}
	b, _ := json.Marshal(map[string]any{"tasks": tasks, "confidence": conf})
	return string(b)
}

type rig struct {
	w   *Worker
	d   *inbox.Deliverer
	fv  *fakeVikunja
	hub *fakeHub
	uid int64
}

func setup(t *testing.T) *rig {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	s, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := store.ResetForTests(ctx, s); err != nil {
		t.Fatal(err)
	}
	fv := newFakeVikunja(t)
	keys, _ := crypto.Parse("1:" + crypto.NewKey())
	uid, _ := s.CreateUser(ctx, "alex", "", true)
	sealed, _ := keys.Seal(inbox.TokenContext(uid), "tk")
	s.SetVikunjaToken(ctx, uid, sealed)
	loc, _ := time.LoadLocation("America/Denver")
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	hub := &fakeHub{}
	w := &Worker{Store: s, Hub: hub, Vikunja: vikunja.New(fv.srv.URL), Keys: keys, Log: log, Loc: loc, Config: DefaultConfig()}
	d := &inbox.Deliverer{Store: s, Vikunja: vikunja.New(fv.srv.URL), Keys: keys, Log: log, Loc: loc, Inboxed: w.Queue}
	return &rig{w: w, d: d, fv: fv, hub: hub, uid: uid}
}

// capture delivers a capture to the fake Inbox, which queues it for a lane.
func (r *rig) capture(t *testing.T, text string) (captureID, taskID int64) {
	t.Helper()
	ctx := context.Background()
	id, err := r.d.Store.InsertCapture(ctx, r.uid, nil, "siri", text)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.d.Deliver(ctx, id); err != nil {
		t.Fatal(err)
	}
	c, _ := r.d.Store.CaptureByID(ctx, id)
	return id, *c.VikunjaTaskID
}

func (r *rig) sortState(t *testing.T, id int64) (state, lane string) {
	t.Helper()
	cs, _ := r.d.Store.PendingSorts(context.Background(), 100)
	for _, c := range cs {
		if c.ID == id {
			return "pending", c.Lane
		}
	}
	return "done", ""
}

func TestFastLaneRewritesTheTask(t *testing.T) {
	r := setup(t)
	ctx := context.Background()
	r.hub.replies = []string{reply(0.9, map[string]any{
		"title": "Water the tomatoes", "project": "Garden",
		"time_words": "tomorrow", "due": "2030-01-02 17:00",
		"priority_words": "urgent", "priority": 4,
		"subtasks": []string{"Fill the can"},
	})}
	_, task := r.capture(t, "uh water the tomatoes tomorrow it's urgent")
	r.w.Step(ctx)

	got := r.fv.task(task)
	if got["title"] != "Water the tomatoes" || got["project_id"].(float64) != 7 || got["priority"].(float64) != 4 {
		t.Fatalf("task %v", got)
	}
	if got["due_date"] != "2030-01-03T00:00:00Z" { // 17:00 Denver
		t.Fatalf("due %v", got["due_date"])
	}
	desc := got["description"].(string)
	if !strings.Contains(desc, "Fill the can") || !strings.Contains(desc, "water the tomatoes tomorrow") || !strings.Contains(desc, "Sorted by qwen3.5:9b") {
		t.Fatalf("description %s", desc)
	}
	sub := r.hub.subs[0]
	if sub.Priority != "interactive" || sub.Model != "qwen3.5:9b" || sub.Kind != "sort" {
		t.Fatalf("request %+v", sub)
	}
	// The model saw the projects with their descriptions, Inbox first, the
	// archived project and the saved filter left out.
	sys := sub.Body.(map[string]any)["messages"].([]map[string]string)[0]["content"]
	if !strings.Contains(sys, "- Inbox:") || !strings.Contains(sys, "- Garden: Plants & the yard") || strings.Contains(sys, "Old") || strings.Contains(sys, "Saved filter") {
		t.Fatalf("projects in prompt:\n%s", sys)
	}
	// Sorted now, and queued for the strong model's nightly check.
	if st, lane := r.sortState(t, 1); st != "pending" || lane != "strong" {
		t.Fatalf("after the fast lane: %s %s", st, lane)
	}
	var why string
	if err := store.QueryRowForTests(ctx, r.d.Store, `SELECT sort_why FROM captures WHERE id = 1`).Scan(&why); err != nil || why != "nightly check" {
		t.Fatalf("why %q %v", why, err)
	}
}

func TestNightlyCheckOff(t *testing.T) {
	r := setup(t)
	r.w.Config.NightlyCheck = false
	r.hub.replies = []string{reply(0.9, map[string]any{"title": "Buy milk", "project": "Inbox"})}
	id, _ := r.capture(t, "buy milk")
	r.w.Step(context.Background())
	if st, _ := r.sortState(t, id); st != "done" {
		t.Fatal("queued for the strong model with the nightly check off")
	}
}

// The nightly check corrects a task the person hasn't touched, and changes
// nothing (no write, no comment) where it agrees with the task as it is now,
// even if the person edited it.
func TestNightlyCheck(t *testing.T) {
	r := setup(t)
	ctx := context.Background()
	fast := reply(0.9, map[string]any{"title": "Call the plumber", "project": "Inbox"})
	r.hub.replies = []string{fast, fast}
	_, task := r.capture(t, "call the plumber")
	r.w.Step(ctx) // fast
	before := r.fv.task(task)["updated"]
	time.Sleep(1100 * time.Millisecond)
	r.w.Step(ctx) // strong, same answer
	if got := r.fv.task(task); got["updated"] != before || !strings.Contains(got["description"].(string), "Sorted by qwen3.5:9b") {
		t.Fatalf("an agreeing check rewrote the task: %v", got)
	}

	// Another capture: the strong model disagrees and the task is untouched.
	r.hub.replies = append(r.hub.replies,
		reply(0.9, map[string]any{"title": "Rake the leaves", "project": "Inbox"}),
		reply(0.9, map[string]any{"title": "Rake the leaves", "project": "Garden", "time_words": "saturday", "due": "2030-01-05 17:00"}))
	_, task2 := r.capture(t, "rake the leaves saturday")
	r.w.Step(ctx)
	r.w.Step(ctx)
	got := r.fv.task(task2)
	if got["project_id"].(float64) != 7 || got["due_date"] != "2030-01-06T00:00:00Z" || !strings.Contains(got["description"].(string), "Sorted by qwen3.5:35b") {
		t.Fatalf("the check didn't correct the task: %v", got)
	}

	// A third: the person edits it to what the strong model will say: no comment.
	r.hub.replies = append(r.hub.replies,
		reply(0.9, map[string]any{"title": "Email Sam", "project": "Inbox"}),
		reply(0.9, map[string]any{"title": "Email Sam about the trip", "project": "Inbox"}))
	_, task3 := r.capture(t, "email sam about the trip")
	r.w.Step(ctx)
	time.Sleep(3 * time.Second)
	r.fv.mu.Lock()
	r.fv.tasks[task3]["title"] = "Email Sam about the trip"
	r.fv.tasks[task3]["updated"] = time.Now().UTC().Format(time.RFC3339)
	r.fv.mu.Unlock()
	r.w.Step(ctx)
	if n := r.fv.notes[task3]; len(n) != 0 {
		t.Fatalf("commented though the task already agrees: %v", n)
	}
}

func TestSame(t *testing.T) {
	due, _ := time.Parse(time.RFC3339, "2030-01-03T00:00:30Z")
	cur := vikunja.Task{Title: "Plan the party", ProjectID: 5, Priority: 2, DueDate: due,
		Description: `<ul data-type="taskList"><li data-checked="true" data-type="taskItem"><p>Guests &amp; food</p></li></ul><blockquote><p>x</p></blockquote>`}
	f := map[string]any{"title": "Plan the party", "project_id": int64(5), "priority": 2, "due_date": "2030-01-03T00:00:00Z"}
	if !Same(cur, f, []string{"Guests & food"}) {
		t.Fatal("same task not seen as same")
	}
	if Same(cur, f, []string{"Guests & food", "Music"}) || Same(cur, f, nil) {
		t.Fatal("different checklist seen as same")
	}
	f["due_date"] = vikunja.NoDate
	if Same(cur, f, []string{"Guests & food"}) {
		t.Fatal("removed due date seen as same")
	}
	cur.DueDate = time.Time{}
	if !Same(cur, f, []string{"Guests & food"}) {
		t.Fatal("no due date on both not seen as same")
	}
}

func TestSplitMakesExtraTasksOnce(t *testing.T) {
	r := setup(t)
	ctx := context.Background()
	two := reply(0.9,
		map[string]any{"title": "Buy milk", "project": "Inbox"},
		map[string]any{"title": "Rake the leaves", "project": "Garden"})
	r.hub.replies = []string{two}
	id, task := r.capture(t, "buy milk and also rake the leaves")
	r.w.Step(ctx)
	if len(r.fv.tasks) != 2 || r.fv.task(task)["title"] != "Buy milk" || r.fv.task(task + 1)["title"] != "Rake the leaves" {
		t.Fatalf("tasks %v", r.fv.tasks)
	}
	// A second pass (the strong lane) updates the same two tasks, no third.
	r.hub.replies = append(r.hub.replies, two)
	if err := r.d.Store.QueueSort(ctx, id, "strong", "test"); err != nil {
		t.Fatal(err)
	}
	r.w.Step(ctx)
	if len(r.fv.tasks) != 2 {
		t.Fatalf("second pass made new tasks: %v", r.fv.tasks)
	}
	if r.hub.subs[1].Priority != "bulk" || r.hub.subs[1].Model != "qwen3.5:35b" {
		t.Fatalf("strong request %+v", r.hub.subs[1])
	}
}

func TestEditedTaskGetsAComment(t *testing.T) {
	r := setup(t)
	ctx := context.Background()
	r.hub.state = "queued"
	_, task := r.capture(t, "call the plumber")
	r.w.Step(ctx) // submitted, still queued
	// The person edits the task while the model works.
	time.Sleep(3 * time.Second)
	r.fv.mu.Lock()
	r.fv.tasks[task]["title"] = "Call Joe the plumber"
	r.fv.tasks[task]["updated"] = time.Now().UTC().Format(time.RFC3339)
	r.fv.mu.Unlock()

	r.hub.mu.Lock()
	r.hub.state = ""
	r.hub.replies = []string{reply(0.9, map[string]any{"title": "Call the plumber", "project": "Inbox"})}
	r.hub.mu.Unlock()
	r.w.Step(ctx)
	if r.fv.task(task)["title"] != "Call Joe the plumber" {
		t.Fatal("an edited task was overwritten")
	}
	if n := r.fv.notes[task]; len(n) != 1 || !strings.Contains(n[0], "Call the plumber") {
		t.Fatalf("comments %v", n)
	}
}

func TestUnsureGoesToTheStrongLane(t *testing.T) {
	r := setup(t)
	ctx := context.Background()
	r.hub.replies = []string{reply(0.3, map[string]any{"title": "Something", "project": "Inbox"})}
	id, _ := r.capture(t, "the thing with the stuff")
	r.w.Step(ctx)
	if st, lane := r.sortState(t, id); st != "pending" || lane != "strong" {
		t.Fatalf("after an unsure answer: %s %s", st, lane)
	}
}

func TestLongCaptureStartsStrongAndWaits(t *testing.T) {
	r := setup(t)
	ctx := context.Background()
	r.hub.state = "queued"
	id, _ := r.capture(t, "plan the garden for next spring")
	r.w.Step(ctx)
	r.w.Step(ctx)
	if len(r.hub.subs) != 1 {
		t.Fatalf("submitted %d times, want once", len(r.hub.subs))
	}
	if st, lane := r.sortState(t, id); st != "pending" || lane != "strong" {
		t.Fatalf("%s %s", st, lane)
	}
	n, oldest, err := r.d.Store.SortWaiting(ctx)
	if err != nil || n != 1 || oldest == nil {
		t.Fatalf("waiting %d %v %v", n, oldest, err)
	}
}

func TestUnreadableReplyIsRetriedThenGivenUp(t *testing.T) {
	r := setup(t)
	ctx := context.Background()
	r.hub.replies = []string{"not json", "not json", "not json", "not json"}
	id, task := r.capture(t, "feed the cat")
	for i := 0; i < maxAttempts; i++ {
		r.w.Step(ctx)
		// skip the back-off
		if _, err := store.ExecForTests(ctx, r.d.Store, `UPDATE captures SET sort_next_at = NULL WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
	}
	if st, _ := r.sortState(t, id); st != "done" {
		t.Fatal("still pending after max attempts")
	}
	var state string
	if err := store.QueryRowForTests(ctx, r.d.Store, `SELECT sort_state FROM captures WHERE id = $1`, id).Scan(&state); err != nil || state != "failed" {
		t.Fatalf("state %q %v", state, err)
	}
	if r.fv.task(task)["title"] != "Feed the cat" {
		t.Fatal("a failed sort must leave the raw task alone")
	}
}

// While strong requests wait for the night, a new capture is sent on without
// asking about each of them again.
func TestNewCaptureSkipsWaitingStrongRequests(t *testing.T) {
	r := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.hub.state = "queued"
	const waiting = 3
	for range waiting {
		r.capture(t, "think about the garden")
	}
	subs := func() int {
		r.hub.mu.Lock()
		defer r.hub.mu.Unlock()
		return len(r.hub.subs)
	}
	until := func(n int) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); subs() < n; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%d requests submitted, want %d", subs(), n)
			}
		}
	}
	done := make(chan struct{})
	go func() { r.w.Run(ctx, time.Hour); close(done) }()
	until(waiting)
	r.capture(t, "think about the roof") // a strong one is still sent at once
	until(waiting + 1)
	r.capture(t, "buy milk")
	until(waiting + 2)
	cancel()
	<-done
	for id := int64(1); id <= waiting; id++ {
		if n := r.hub.gets[id]; n != 1 {
			t.Errorf("strong request %d was asked about %d times, want 1", id, n)
		}
	}
	// A full step asks about them all.
	r.w.Step(context.Background())
	for id := int64(1); id <= waiting; id++ {
		if n := r.hub.gets[id]; n != 2 {
			t.Errorf("after a full step: request %d asked about %d times, want 2", id, n)
		}
	}
}
