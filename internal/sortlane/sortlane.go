// Package sortlane is the model pass: once a capture is a raw task in the
// Inbox, a model sorts it (package sorter) and the task is rewritten with a
// clean title, the right project, a due date, a priority and subtasks. A
// capture that held several unrelated things becomes several tasks.
//
// Two lanes, both through model-hub's GPU queue:
//   - fast: a small model, queued at once at interactive priority; the task
//     is tidy a few seconds after it was said (when the PC is awake).
//   - strong: a large model, which model-hub runs at night (23:00-06:00).
//     A capture goes here straight away when it is long or starts with
//     "think about", "plan", "break down". Every capture the fast lane
//     sorted comes here too, as the nightly check: the large model sorts it
//     again and corrects the task if it disagrees.
//
// Nothing a person changed is overwritten: if the task was edited after this
// service last wrote it, the model's suggestion is added as a comment instead
// (and only when it differs from the task as it now is). A task that is done
// or deleted is left alone.
package sortlane

import (
	"context"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"capture/internal/crypto"
	"capture/internal/inbox"
	"capture/internal/modelhub"
	"capture/internal/sorter"
	"capture/internal/store"
	"capture/internal/vikunja"
)

type Hub interface {
	Submit(ctx context.Context, r modelhub.Request) (modelhub.State, error)
	Get(ctx context.Context, id int64, wait time.Duration) (modelhub.State, error)
	Heartbeat(ctx context.Context, waiting int, oldest *time.Time) error
}

type Vikunja interface {
	Projects(ctx context.Context, token string) ([]vikunja.Project, error)
	CreateTaskFields(ctx context.Context, token string, projectID int64, fields map[string]any) (vikunja.Task, error)
	GetTask(ctx context.Context, token string, id int64) (vikunja.Task, map[string]any, error)
	UpdateTask(ctx context.Context, token string, id int64, task map[string]any) (vikunja.Task, error)
	Comment(ctx context.Context, token string, taskID int64, html string) error
}

type Config struct {
	FastModel   string // e.g. qwen3.5:9b
	StrongModel string // e.g. qwen3.5:35b; add "+think" to let it think
	// LongWords: a capture longer than this goes straight to the strong lane.
	LongWords int
	// Triggers: a capture starting with one goes straight to the strong lane.
	Triggers []string
	// MinConfidence: a fast answer less sure than this is applied, and the
	// capture is queued for the strong lane too.
	MinConfidence float64
	// TodayProject: the project for to-dos due today ("Today"), if it exists.
	TodayProject string
	// FastWait: how long one pass waits on a fast request before moving on.
	FastWait time.Duration
	// NightlyCheck: every fast-sorted capture is also queued for the strong
	// model, which model-hub runs at night. Off: only unsure answers are.
	NightlyCheck bool
}

func DefaultConfig() Config {
	return Config{
		FastModel:     "qwen3.5:9b",
		StrongModel:   "qwen3.5:35b",
		LongWords:     120,
		Triggers:      []string{"think about", "think hard", "plan", "break down"},
		MinConfidence: 0.6,
		TodayProject:  "Today",
		FastWait:      60 * time.Second,
		NightlyCheck:  true,
	}
}

type Worker struct {
	Store   *store.Store
	Hub     Hub
	Vikunja Vikunja
	Keys    *crypto.Keyring
	Log     *slog.Logger
	Loc     *time.Location
	Config  Config

	kick chan struct{}
}

const maxAttempts = 4

// Lane picks where a new capture starts, and why.
func (w *Worker) Lane(text string) (lane, why string) {
	words := strings.Fields(text)
	if w.Config.LongWords > 0 && len(words) > w.Config.LongWords {
		return "strong", "long"
	}
	ws := strings.Fields(strings.ToLower(punct.ReplaceAllString(text, " ")))
	// Skip how people start talking to Siri: "okay so", "I want to", "let's".
	for len(ws) > 0 {
		if filler[ws[0]] {
			ws = ws[1:]
		} else if len(ws) > 2 && ws[0] == "i" && (ws[1] == "want" || ws[1] == "need") && ws[2] == "to" {
			ws = ws[3:]
		} else {
			break
		}
	}
	norm := strings.Join(ws, " ") + " "
	for _, t := range w.Config.Triggers {
		if t = strings.ToLower(strings.TrimSpace(t)); t != "" && strings.HasPrefix(norm, t+" ") {
			return "strong", "asked to think"
		}
	}
	return "fast", ""
}

var punct = regexp.MustCompile(`[^\p{L}\p{N}' ]+`)

var filler = map[string]bool{"hey": true, "okay": true, "ok": true, "so": true, "um": true, "uh": true,
	"please": true, "let's": true, "lets": true, "siri": true}

// RouteThink is the web page's "think hard" box: straight to the strong lane.
const RouteThink = "think"

// Queue is called once a capture is in the Inbox: it marks it for a lane
// and wakes the worker.
func (w *Worker) Queue(ctx context.Context, captureID int64, route, text string) {
	lane, why := w.Lane(text)
	if route == RouteThink {
		lane, why = "strong", "asked to think"
	}
	if err := w.Store.QueueSort(ctx, captureID, lane, why); err != nil {
		w.Log.Error("queueing capture for the model", "capture", captureID, "err", err)
		return
	}
	w.Kick()
}

func (w *Worker) Kick() {
	select {
	case w.kicks() <- struct{}{}:
	default:
	}
}

func (w *Worker) kicks() chan struct{} {
	if w.kick == nil {
		w.kick = make(chan struct{}, 1)
	}
	return w.kick
}

// Run works through pending captures whenever kicked, and every `every`
// (results of queued requests are collected then). It also tells model-hub
// how many captures wait, once a minute.
func (w *Worker) Run(ctx context.Context, every time.Duration) {
	kick := w.kicks()
	t := time.NewTicker(every)
	defer t.Stop()
	var lastBeat, lastStrong time.Time
	for {
		// Requests out to the strong model are asked about once a minute, not
		// each time: it runs at night, so by day they only wait, and a
		// person's new capture shouldn't wait behind them.
		if time.Since(lastStrong) >= strongEvery {
			lastStrong = time.Now()
			w.Step(ctx)
		} else {
			w.step(ctx, false)
		}
		if time.Since(lastBeat) >= time.Minute {
			w.heartbeat(ctx)
			lastBeat = time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-kick:
		case <-t.C:
		}
	}
}

const strongEvery = time.Minute

func (w *Worker) heartbeat(ctx context.Context) {
	n, oldest, err := w.Store.SortWaiting(ctx)
	if err != nil {
		return
	}
	hctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := w.Hub.Heartbeat(hctx, n, oldest); err != nil {
		w.Log.Debug("model-hub heartbeat", "err", err)
	}
}

// Step handles every pending capture once: submit what has no request out,
// collect what has finished.
func (w *Worker) Step(ctx context.Context) { w.step(ctx, true) }

// step is Step; without `strong` it leaves out requests already out to the
// strong model.
func (w *Worker) step(ctx context.Context, strong bool) {
	cs, err := w.Store.PendingSorts(ctx, 50)
	if err != nil {
		w.Log.Error("listing captures to sort", "err", err)
		return
	}
	for _, c := range cs {
		if ctx.Err() != nil {
			return
		}
		if !strong && c.Lane == "strong" && c.RequestID != 0 {
			continue
		}
		if err := w.one(ctx, c); err != nil {
			wait := time.Duration(1<<min(c.SortAttempt, 6)) * time.Minute
			gaveUp, rerr := w.Store.SortRetry(ctx, c.ID, err.Error(), wait, maxAttempts)
			if rerr != nil {
				w.Log.Error("recording a failed sort", "capture", c.ID, "err", rerr)
			}
			if gaveUp {
				w.Log.Error("gave up sorting capture; its task stays as captured", "capture", c.ID, "err", err)
			} else {
				w.Log.Warn("sorting capture failed; will retry", "capture", c.ID, "lane", c.Lane, "in", wait, "err", err)
			}
		}
	}
}

func (w *Worker) model(lane string) (name string, think bool) {
	m := w.Config.FastModel
	if lane == "strong" {
		m = w.Config.StrongModel
	}
	name, plus := strings.CutSuffix(m, "+think")
	return name, plus
}

// one moves one capture forward. An error counts as a failed attempt.
func (w *Worker) one(ctx context.Context, c store.Sorting) error {
	if c.VikunjaTaskID == nil {
		return w.Store.FinishSort(ctx, c.ID, "skipped", "")
	}
	model, think := w.model(c.Lane)
	if c.RequestID == 0 {
		token, err := w.token(ctx, c.UserID)
		if err != nil {
			return err
		}
		in, _, err := w.input(ctx, token, c)
		if err != nil {
			return err
		}
		in.Think = think
		prio := "interactive"
		if c.Lane == "strong" {
			prio = "bulk"
		}
		st, err := w.Hub.Submit(ctx, modelhub.Request{
			Model: model, Endpoint: "chat", Priority: prio, Kind: "sort",
			Ref:  fmt.Sprintf("capture:%d", c.ID),
			Body: sorter.Request(in, model),
		})
		if err != nil {
			return fmt.Errorf("queueing at model-hub: %w", err)
		}
		if err := w.Store.SetSortRequest(ctx, c.ID, st.ID); err != nil {
			return err
		}
		c.RequestID = st.ID
	}

	wait := time.Duration(0)
	if c.Lane == "fast" {
		wait = w.Config.FastWait
	}
	st, err := w.Hub.Get(ctx, c.RequestID, wait)
	if err != nil {
		if strings.Contains(err.Error(), " 404 ") {
			// model-hub lost it (pruned): ask again.
			return w.Store.SetSortRequest(ctx, c.ID, 0)
		}
		return nil // model-hub unreachable for now: try again next pass, no attempt used
	}
	switch {
	case !st.Finished():
		return nil
	case st.State != "done":
		return fmt.Errorf("model request %d %s: %s", st.ID, st.State, st.Error)
	case st.ResultGone || len(st.Result) == 0:
		return w.Store.SetSortRequest(ctx, c.ID, 0)
	}
	// The projects are read again: the answer is checked against what
	// exists now (a project may have been renamed while it waited).
	token, err := w.token(ctx, c.UserID)
	if err != nil {
		return err
	}
	in, ids, err := w.input(ctx, token, c)
	if err != nil {
		return err
	}
	content, err := modelhub.ChatContent(st.Result)
	if err != nil {
		return fmt.Errorf("model reply: %w", err)
	}
	res, err := sorter.Parse(content, in)
	if err != nil {
		return fmt.Errorf("%s: %w", model, err)
	}
	if err := w.apply(ctx, token, c, in, ids, res, model); err != nil {
		return err
	}
	w.Log.Info("capture sorted", "capture", c.ID, "lane", c.Lane, "model", model,
		"tasks", len(res.Tasks), "confidence", res.Confidence, "took", st.Took().Round(100*time.Millisecond))
	if c.Lane == "fast" {
		why := ""
		switch {
		case res.Confidence < w.Config.MinConfidence:
			why = "unsure"
		case w.Config.NightlyCheck:
			why = "nightly check"
		}
		if why != "" {
			if err := w.Store.QueueSort(ctx, c.ID, "strong", why); err != nil {
				w.Log.Error("queueing a capture for the strong model", "capture", c.ID, "why", why, "err", err)
			}
		}
	}
	return nil
}

func (w *Worker) token(ctx context.Context, userID int64) (string, error) {
	u, err := w.Store.UserByID(ctx, userID)
	if err != nil {
		return "", err
	}
	if u.TokenSealed == "" {
		return "", inbox.ErrNoToken
	}
	return w.Keys.Open(inbox.TokenContext(u.ID), u.TokenSealed)
}

// input builds what the model sees: the capture, when it was said, and the
// person's projects with their Vikunja descriptions (the Inbox first). ids
// maps project names back to Vikunja ids.
func (w *Worker) input(ctx context.Context, token string, c store.Sorting) (sorter.Input, map[string]int64, error) {
	u, err := w.Store.UserByID(ctx, c.UserID)
	if err != nil {
		return sorter.Input{}, nil, err
	}
	ps, err := w.Vikunja.Projects(ctx, token)
	if err != nil {
		return sorter.Input{}, nil, err
	}
	in := sorter.Input{Text: c.RawText, Now: c.ReceivedAt.In(w.loc())}
	ids := map[string]int64{}
	var inboxP *vikunja.Project
	for i, p := range ps {
		if p.ID == u.InboxProjectID {
			inboxP = &ps[i]
		}
	}
	if inboxP == nil {
		if id := inbox.FindInbox(ps); id != 0 {
			for i := range ps {
				if ps[i].ID == id {
					inboxP = &ps[i]
				}
			}
		}
	}
	if inboxP == nil {
		return in, nil, inbox.ErrNoInbox
	}
	add := func(p vikunja.Project, about string) {
		name := strings.TrimSpace(p.Title)
		if _, dup := ids[strings.ToLower(name)]; dup || name == "" {
			return
		}
		ids[strings.ToLower(name)] = p.ID
		in.Projects = append(in.Projects, sorter.Project{Name: name, About: about})
	}
	add(*inboxP, firstNonEmpty(About(inboxP.Description), "anything that fits no other project"))
	for _, p := range ps {
		if p.ID <= 0 || p.IsArchived || p.ID == inboxP.ID { // negative ids are saved filters
			continue
		}
		about := About(p.Description)
		if strings.EqualFold(strings.TrimSpace(p.Title), w.Config.TodayProject) {
			in.Today = strings.TrimSpace(p.Title)
			about = firstNonEmpty(about, "today's to-do list: small things to do today")
		}
		add(p, about)
	}
	return in, ids, nil
}

var tags = regexp.MustCompile(`<[^>]*>`)

// About turns a Vikunja project description (HTML) into one line of text
// for the model, at most 400 characters.
func About(desc string) string {
	s := tags.ReplaceAllString(strings.NewReplacer("</p>", " ", "<br>", " ", "</li>", "; ").Replace(desc), "")
	s = strings.Join(strings.Fields(html.UnescapeString(s)), " ")
	if r := []rune(s); len(r) > 400 {
		s = string(r[:399]) + "…"
	}
	return s
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (w *Worker) loc() *time.Location {
	if w.Loc != nil {
		return w.Loc
	}
	return time.Local
}

// sortedMark is in the description of every task this service has sorted.
const sortedMark = "Sorted by "

// editSlack allows for clocks a little apart between Vikunja and this service.
const editSlack = 2 * time.Second

// apply writes the sorted result to Vikunja: the first task rewrites the
// captured one, the others are new tasks (or, on a second pass, the ones the
// first pass made).
func (w *Worker) apply(ctx context.Context, token string, c store.Sorting, in sorter.Input, ids map[string]int64, res sorter.Result, model string) error {
	lane := c.Lane
	n := len(res.Tasks)
	var suggestions []string
	for i, t := range res.Tasks {
		var taskID int64
		switch {
		case i == 0:
			taskID = *c.VikunjaTaskID
		case i-1 < len(c.ExtraTasks):
			taskID = c.ExtraTasks[i-1]
		}
		fields := w.fields(t, ids, c, model, i, n)
		if taskID == 0 {
			project := fields["project_id"].(int64)
			nt, err := w.Vikunja.CreateTaskFields(ctx, token, project, fields)
			if err != nil {
				return err
			}
			if err := w.Store.AddExtraTask(ctx, c.ID, nt.ID); err != nil {
				return err
			}
			continue
		}
		cur, raw, err := w.Vikunja.GetTask(ctx, token, taskID)
		if errors.Is(err, vikunja.ErrNotFound) {
			continue // deleted: the person dealt with it
		}
		if err != nil {
			return err
		}
		if cur.Done {
			continue
		}
		edited := cur.Updated.After(c.LastWriteAt.Add(editSlack))
		if Same(cur, fields, t.Subtasks) && (edited || strings.Contains(cur.Description, sortedMark)) {
			// The model agrees with the task as it is (already sorted, or
			// made so by hand): nothing to write. A task never sorted still
			// gets its first write, for the description.
			continue
		}
		if edited {
			// Someone changed it since we last wrote it: suggest, don't overwrite.
			if err := w.Vikunja.Comment(ctx, token, taskID, Suggestion(t, model, w.loc())); err != nil {
				return err
			}
			suggestions = append(suggestions, fmt.Sprint(taskID))
			continue
		}
		for k, v := range fields {
			raw[k] = v
		}
		if _, err := w.Vikunja.UpdateTask(ctx, token, taskID, raw); err != nil {
			return err
		}
		if err := w.Store.TouchWrite(ctx, c.ID); err != nil {
			return err
		}
	}
	if len(suggestions) > 0 {
		w.Log.Info("task edited by hand; model's answer added as a comment", "capture", c.ID, "tasks", strings.Join(suggestions, ","))
	}
	return w.Store.FinishSort(ctx, c.ID, lane, model)
}

var checkItem = regexp.MustCompile(`<li[^>]*data-type="taskItem"[^>]*>\s*<p>(.*?)</p>`)

// Same reports whether the task already says what the model decided: title,
// project, due date (to the minute), priority and the checklist. The
// description's other text (the quote, the "Sorted by" line) doesn't count.
func Same(cur vikunja.Task, fields map[string]any, subtasks []string) bool {
	if cur.Title != fields["title"] || cur.ProjectID != fields["project_id"] || cur.Priority != fields["priority"] {
		return false
	}
	due := ""
	if !cur.DueDate.IsZero() && cur.DueDate.Year() > 1 {
		due = cur.DueDate.UTC().Truncate(time.Minute).Format(time.RFC3339)
	}
	want := ""
	if d := fields["due_date"].(string); d != vikunja.NoDate {
		if t, err := time.Parse(time.RFC3339, d); err == nil {
			want = t.UTC().Truncate(time.Minute).Format(time.RFC3339)
		}
	}
	if due != want {
		return false
	}
	items := checkItem.FindAllStringSubmatch(cur.Description, -1)
	if len(items) != len(subtasks) {
		return false
	}
	for i, m := range items {
		if html.UnescapeString(tags.ReplaceAllString(m[1], "")) != subtasks[i] {
			return false
		}
	}
	return true
}

// fields is what the model decides about one task, in Vikunja's terms.
func (w *Worker) fields(t sorter.Task, ids map[string]int64, c store.Sorting, model string, i, n int) map[string]any {
	project := ids[strings.ToLower(t.Project)]
	due := vikunja.NoDate
	if t.Due != nil {
		due = t.Due.UTC().Format(time.RFC3339)
	}
	return map[string]any{
		"title":       t.Title,
		"project_id":  project,
		"due_date":    due,
		"priority":    t.Priority,
		"description": Description(t, c.RawText, c.Route, c.ReceivedAt.In(w.loc()), model, i, n),
	}
}

// Description: the subtasks as a checklist, then what was said, then where
// it came from. Vikunja descriptions are HTML; everything is escaped.
func Description(t sorter.Task, raw, route string, at time.Time, model string, i, n int) string {
	var b strings.Builder
	if len(t.Subtasks) > 0 {
		b.WriteString(`<ul data-type="taskList">`)
		for _, s := range t.Subtasks {
			b.WriteString(`<li data-checked="false" data-type="taskItem"><p>` + html.EscapeString(s) + `</p></li>`)
		}
		b.WriteString(`</ul>`)
	}
	for _, para := range strings.Split(strings.TrimSpace(raw), "\n") {
		if para = strings.TrimSpace(para); para != "" {
			b.WriteString("<blockquote><p>" + html.EscapeString(para) + "</p></blockquote>")
		}
	}
	part := ""
	if n > 1 {
		part = fmt.Sprintf(" Part %d of %d from this capture.", i+1, n)
	}
	fmt.Fprintf(&b, "<p><em>Captured via %s, %s. "+sortedMark+"%s.%s</em></p>",
		html.EscapeString(route), at.Format("Mon Jan 2, 3:04 PM"), html.EscapeString(model), part)
	return b.String()
}

var priorityNames = []string{"none", "low", "medium", "high", "urgent", "do now"}

// Suggestion is the comment left on a task someone already edited.
func Suggestion(t sorter.Task, model string, loc *time.Location) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<p>You changed this task before the model (%s) finished, so it is left as you made it. The model suggests:</p><ul>", html.EscapeString(model))
	fmt.Fprintf(&b, "<li>Title: %s</li><li>Project: %s</li>", html.EscapeString(t.Title), html.EscapeString(t.Project))
	if t.Due != nil {
		fmt.Fprintf(&b, "<li>Due: %s</li>", t.Due.In(loc).Format("Mon Jan 2, 3:04 PM"))
	}
	if t.Priority > 0 {
		fmt.Fprintf(&b, "<li>Priority: %s</li>", priorityNames[min(t.Priority, 5)])
	}
	for _, s := range t.Subtasks {
		fmt.Fprintf(&b, "<li>Step: %s</li>", html.EscapeString(s))
	}
	b.WriteString("</ul>")
	return b.String()
}
