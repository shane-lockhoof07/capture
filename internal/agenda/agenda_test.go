package agenda

import (
	"context"
	"strings"
	"testing"
	"time"

	"capture/internal/vikunja"
)

type fakeVK struct {
	filters []string
	tasks   []vikunja.Task
	cd      []vikunja.Task
}

func (f *fakeVK) Projects(context.Context, string) ([]vikunja.Project, error) {
	return []vikunja.Project{{ID: 1, Title: "Inbox"}, {ID: 2, Title: "Daily"}, {ID: 9, Title: "Countdowns"}}, nil
}

func (f *fakeVK) Tasks(_ context.Context, _, filter, tz string, _ int) ([]vikunja.Task, error) {
	f.filters = append(f.filters, filter+" @"+tz)
	if strings.Contains(filter, "project = 9") {
		return f.cd, nil
	}
	return f.tasks, nil
}

func TestLabel(t *testing.T) {
	for d, want := range map[int]string{0: "0W 0D", 6: "0W 6D", 7: "1W 0D", 17: "2W 3D"} {
		if got := Label(d); got != want {
			t.Errorf("Label(%d) = %s, want %s", d, got, want)
		}
	}
}

func TestDaysAcrossDST(t *testing.T) {
	loc, _ := time.LoadLocation("America/Denver")
	a := time.Date(2027, 3, 13, 0, 0, 0, 0, loc) // the day before spring forward
	b := time.Date(2027, 3, 15, 0, 0, 0, 0, loc)
	if Days(a, b) != 2 {
		t.Fatalf("Days = %d", Days(a, b))
	}
}

func TestBuild(t *testing.T) {
	loc, _ := time.LoadLocation("America/Denver")
	now := time.Date(2026, 12, 10, 14, 0, 0, 0, loc)
	at := func(d, h int) time.Time { return time.Date(2026, 12, d, h, 0, 0, 0, loc).UTC() }
	f := &fakeVK{
		tasks: []vikunja.Task{
			{Title: "Old thing", ProjectID: 1, DueDate: at(8, 17)},
			{Title: "Morning thing", ProjectID: 2, DueDate: at(10, 9)},
			{Title: "Evening thing", ProjectID: 2, DueDate: at(10, 21), Priority: 3},
			{Title: "Done thing", ProjectID: 2, DueDate: at(10, 9), Done: true},
			{Title: "Event today", ProjectID: 9, DueDate: at(10, 17)},
		},
		cd: []vikunja.Task{
			{Title: "Trip", ProjectID: 9, DueDate: at(27, 17)},
			{Title: "Past", ProjectID: 9, DueDate: at(1, 17)},
			{Title: "Today", ProjectID: 9, DueDate: at(10, 17)},
		},
	}
	a, err := Build(context.Background(), f, "tk", now, "Countdowns")
	if err != nil {
		t.Fatal(err)
	}
	if a.DueToday != 2 || a.Overdue != 1 || len(a.Tasks) != 3 {
		t.Fatalf("agenda %+v", a)
	}
	if !a.Tasks[0].Overdue || a.Tasks[0].Title != "Old thing" || !a.Tasks[1].Late || a.Tasks[2].Late || a.Tasks[2].Project != "Daily" {
		t.Fatalf("tasks %+v", a.Tasks)
	}
	if len(a.Countdowns) != 2 || a.Countdowns[0].Label != "2W 3D" || a.Countdowns[1].Label != "0W 0D" {
		t.Fatalf("countdowns %+v", a.Countdowns)
	}
	if !strings.Contains(f.filters[0], "due_date < '2026-12-11 00:00'") || !strings.HasSuffix(f.filters[0], "@America/Denver") {
		t.Fatalf("filter %q", f.filters[0])
	}
	if a.Summary() != "2 due today · 1 overdue" {
		t.Fatalf("summary %q", a.Summary())
	}
}
