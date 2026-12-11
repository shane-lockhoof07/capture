// Package agenda is what the phone shows and is told: tasks due today and
// overdue, across all projects, and countdowns to dates (the tasks of a
// project called "Countdowns", each one an event on its due date).
package agenda

import (
	"context"
	"fmt"
	"strings"
	"time"

	"capture/internal/vikunja"
)

type Vikunja interface {
	Projects(ctx context.Context, token string) ([]vikunja.Project, error)
	Tasks(ctx context.Context, token, filter, tz string, max int) ([]vikunja.Task, error)
}

// Task is one line of the task widget.
type Task struct {
	Title    string    `json:"title"`
	Project  string    `json:"project"`
	Due      time.Time `json:"due"`
	Overdue  bool      `json:"overdue"`  // due before today
	Late     bool      `json:"late"`     // due earlier today
	Priority int       `json:"priority"` // 0-5
}

// Countdown is one line of the countdown widget.
type Countdown struct {
	Title string `json:"title"`
	Date  string `json:"date"` // YYYY-MM-DD
	Days  int    `json:"days"`
	Label string `json:"label"` // "2W 3D"
}

type Agenda struct {
	At         time.Time   `json:"at"`
	DueToday   int         `json:"due_today"`
	Overdue    int         `json:"overdue"`
	Tasks      []Task      `json:"tasks"` // overdue first, then today, by due time
	Countdowns []Countdown `json:"countdowns"`
}

const (
	MaxTasks      = 25
	MaxCountdowns = 12
	maxRead       = 500
)

// Build reads the person's Vikunja and makes the agenda for `now` (in the
// person's time zone). countdowns names the countdown project ("" for none).
func Build(ctx context.Context, vk Vikunja, token string, now time.Time, countdowns string) (Agenda, error) {
	ps, err := vk.Projects(ctx, token)
	if err != nil {
		return Agenda{}, err
	}
	names := map[int64]string{}
	var cdID int64
	for _, p := range ps {
		names[p.ID] = p.Title
		if countdowns != "" && !p.IsArchived && strings.EqualFold(strings.TrimSpace(p.Title), countdowns) {
			cdID = p.ID
		}
	}
	loc := now.Location()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	tomorrow := today.AddDate(0, 0, 1)

	// Everything open with a due date before tomorrow; dates are matched in
	// the person's time zone.
	filter := fmt.Sprintf("done = false && due_date < '%s'", tomorrow.Format("2006-01-02 15:04"))
	ts, err := vk.Tasks(ctx, token, filter, loc.String(), maxRead)
	if err != nil {
		return Agenda{}, err
	}
	a := Agenda{At: now, Tasks: []Task{}, Countdowns: []Countdown{}}
	var over, due []Task
	for _, t := range ts {
		if t.Done || t.DueDate.Year() < 2 || t.ProjectID == cdID {
			continue
		}
		d := t.DueDate.In(loc)
		if !d.Before(tomorrow) {
			continue
		}
		it := Task{Title: t.Title, Project: names[t.ProjectID], Due: d, Priority: t.Priority}
		if d.Before(today) {
			it.Overdue = true
			over = append(over, it)
		} else {
			it.Late = d.Before(now)
			due = append(due, it)
		}
	}
	a.Overdue, a.DueToday = len(over), len(due)
	a.Tasks = append(a.Tasks, over...)
	a.Tasks = append(a.Tasks, due...)
	if len(a.Tasks) > MaxTasks {
		a.Tasks = a.Tasks[:MaxTasks]
	}

	if cdID != 0 {
		cs, err := vk.Tasks(ctx, token, fmt.Sprintf("done = false && project = %d", cdID), loc.String(), maxRead)
		if err != nil {
			return Agenda{}, err
		}
		for _, t := range cs {
			if t.Done || t.DueDate.Year() < 2 || t.ProjectID != cdID {
				continue
			}
			d := t.DueDate.In(loc)
			day := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, loc)
			n := Days(today, day)
			if n < 0 {
				continue
			}
			a.Countdowns = append(a.Countdowns, Countdown{Title: t.Title, Date: day.Format("2006-01-02"), Days: n, Label: Label(n)})
			if len(a.Countdowns) == MaxCountdowns {
				break
			}
		}
	}
	return a, nil
}

// Days counts calendar days from one midnight to another, so a change to or
// from daylight saving time doesn't make a 23- or 25-hour day count wrong.
func Days(from, to time.Time) int {
	a := time.Date(from.Year(), from.Month(), from.Day(), 12, 0, 0, 0, time.UTC)
	b := time.Date(to.Year(), to.Month(), to.Day(), 12, 0, 0, 0, time.UTC)
	return int(b.Sub(a).Hours() / 24)
}

// Label writes a number of days as weeks and days: "2W 3D".
func Label(days int) string {
	return fmt.Sprintf("%dW %dD", days/7, days%7)
}

// Summary is the daily notification's text, or "" when there's nothing.
func (a Agenda) Summary() string {
	var parts []string
	if a.DueToday > 0 {
		parts = append(parts, fmt.Sprintf("%d due today", a.DueToday))
	}
	if a.Overdue > 0 {
		parts = append(parts, fmt.Sprintf("%d overdue", a.Overdue))
	}
	return strings.Join(parts, " · ")
}
