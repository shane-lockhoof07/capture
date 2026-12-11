// Package inbox puts a capture into Vikunja as a raw task, before any model
// has looked at it. This is the step that makes a capture safe: once it's
// here, a slow or sleeping model can't lose it.
package inbox

import (
	"context"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"capture/internal/crypto"
	"capture/internal/store"
	"capture/internal/vikunja"
)

// ErrNoToken: the person hasn't given the service a Vikunja token yet.
var ErrNoToken = errors.New("no Vikunja token saved for this user")

// TokenContext is the associated data a user's Vikunja token is sealed with:
// a sealed token copied to another user's row won't open.
// ErrNoInbox: no inbox project chosen, and no project called "Inbox" to fall back on.
var ErrNoInbox = errors.New("no inbox project: none is called \"Inbox\"; choose one with `capture inbox-project`")

// FindInbox returns the id of the person's unarchived project titled
// "Inbox" (any case), or 0 if there isn't exactly one.
func FindInbox(ps []vikunja.Project) int64 {
	var id int64
	for _, p := range ps {
		if !p.IsArchived && strings.EqualFold(strings.TrimSpace(p.Title), "inbox") {
			if id != 0 {
				return 0
			}
			id = p.ID
		}
	}
	return id
}

func TokenContext(userID int64) string { return fmt.Sprintf("user:%d:vikunja_token", userID) }

type Vikunja interface {
	Projects(ctx context.Context, token string) ([]vikunja.Project, error)
	CreateTask(ctx context.Context, token string, projectID int64, title, descriptionHTML string) (vikunja.Task, error)
}

type Deliverer struct {
	Store   *store.Store
	Vikunja Vikunja
	Keys    *crypto.Keyring
	Log     *slog.Logger
	Loc     *time.Location // for the "captured at" line
	// Inboxed, if set, is called once a capture is in Vikunja (the model pass).
	Inboxed func(ctx context.Context, captureID int64, route, text string)
}

// claimHold is how long a deliverer holds a capture: longer than a Vikunja
// call can take, so a slow call isn't doubled by the retry loop.
const claimHold = 2 * time.Minute

// Deliver creates the Vikunja task for one capture. It returns nil if the
// capture is already delivered or another deliverer holds it.
func (d *Deliverer) Deliver(ctx context.Context, captureID int64) error {
	c, err := d.Store.ClaimForInbox(ctx, captureID, claimHold)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	taskID, err := d.create(ctx, c)
	if err != nil {
		// A fresh context: the caller's may be the one that ran out.
		rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if rerr := d.Store.ReleaseInbox(rctx, c.ID, err.Error()); rerr != nil {
			d.Log.Error("releasing capture", "capture", c.ID, "err", rerr)
		}
		return err
	}
	// If this write fails, the task exists but the capture still reads
	// "received", and a retry would add a second task. Retry it here on a
	// context of its own before giving up.
	for i := 0; i < 3; i++ {
		mctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err = d.Store.MarkInboxed(mctx, c.ID, taskID)
		cancel()
		if err == nil {
			if d.Inboxed != nil {
				qctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				d.Inboxed(qctx, c.ID, c.Route, c.RawText)
				cancel()
			}
			return nil
		}
		time.Sleep(time.Duration(i+1) * 500 * time.Millisecond)
	}
	d.Log.Error("task created but not recorded; a retry may duplicate it", "capture", c.ID, "task", taskID, "err", err)
	return err
}

func (d *Deliverer) create(ctx context.Context, c store.Capture) (int64, error) {
	u, err := d.Store.UserByID(ctx, c.UserID)
	if err != nil {
		return 0, err
	}
	if u.TokenSealed == "" {
		return 0, ErrNoToken
	}
	token, err := d.Keys.Open(TokenContext(u.ID), u.TokenSealed)
	if err != nil {
		return 0, err
	}
	project := u.InboxProjectID
	if project == 0 {
		// Vikunja won't tell an API token its owner's default project
		// (/api/v1/user takes only a login session), so look for the project
		// Vikunja makes for every new account, "Inbox", and remember it.
		ps, err := d.Vikunja.Projects(ctx, token)
		if err != nil {
			return 0, err
		}
		if project = FindInbox(ps); project == 0 {
			return 0, ErrNoInbox
		}
		if err := d.Store.SetInboxProject(ctx, u.ID, project); err != nil {
			return 0, err
		}
	}
	t, err := d.Vikunja.CreateTask(ctx, token, project, Title(c.RawText), Description(c.RawText, c.Route, c.ReceivedAt.In(d.loc())))
	if err != nil {
		return 0, err
	}
	return t.ID, nil
}

func (d *Deliverer) loc() *time.Location {
	if d.Loc != nil {
		return d.Loc
	}
	return time.Local
}

// RetryLoop delivers captures the request handler couldn't (Vikunja down, a
// token problem), with a back-off that grows with the attempts, up to an hour.
func (d *Deliverer) RetryLoop(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		d.retryOnce(ctx)
	}
}

func (d *Deliverer) retryOnce(ctx context.Context) {
	waiting, err := d.Store.WaitingForInbox(ctx, time.Now().Add(-30*time.Second), 50)
	if err != nil {
		d.Log.Error("listing waiting captures", "err", err)
		return
	}
	for _, c := range waiting {
		if time.Since(c.ReceivedAt) < Backoff(c.Attempts) {
			continue
		}
		if err := d.Deliver(ctx, c.ID); err != nil {
			d.Log.Warn("capture still not in Vikunja", "capture", c.ID, "attempts", c.Attempts+1, "err", err)
		} else {
			d.Log.Info("capture delivered on retry", "capture", c.ID)
		}
	}
}

// Backoff is how long after arrival a capture with n failed attempts waits
// before the next: 0, 1, 2, 4 ... minutes, at most 60.
func Backoff(attempts int) time.Duration {
	if attempts <= 0 {
		return 0
	}
	m := 1 << min(attempts-1, 6)
	return time.Duration(min(m, 60)) * time.Minute
}

// Title makes a task title from dictated text: one line, first letter
// capitalised, at most 80 characters, cut at a word.
func Title(raw string) string {
	s := strings.Join(strings.Fields(raw), " ")
	if s == "" {
		return "(empty capture)"
	}
	r, size := utf8.DecodeRuneInString(s)
	s = string(unicode.ToUpper(r)) + s[size:]
	const max = 80
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)[:max]
	cut := string(runes)
	if i := strings.LastIndex(cut, " "); i > max/2 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,.;:-") + "…"
}

// Description keeps the full text (titles are cut) and says where it came
// from. Vikunja descriptions are HTML, so the text is escaped.
func Description(raw, route string, at time.Time) string {
	var b strings.Builder
	for _, para := range strings.Split(strings.TrimSpace(raw), "\n") {
		if para = strings.TrimSpace(para); para != "" {
			b.WriteString("<p>" + html.EscapeString(para) + "</p>")
		}
	}
	fmt.Fprintf(&b, "<p><em>Captured via %s, %s. Not yet sorted by the model.</em></p>",
		html.EscapeString(route), at.Format("Mon Jan 2, 3:04 PM"))
	return b.String()
}
