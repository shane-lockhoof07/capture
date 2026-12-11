package sorter

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

var denver, _ = time.LoadLocation("America/Denver")

func input() Input {
	return Input{Text: "remind me to call mom tomorrow", Now: time.Date(2026, 12, 9, 10, 15, 0, 0, denver),
		Projects: []Project{{"Inbox", "anything else"}, {"Daily", "today's to-dos"}}}
}

func TestRequest(t *testing.T) {
	b, _ := json.Marshal(Request(input(), "qwen3.5:9b"))
	s := string(b)
	for _, want := range []string{`"model":"qwen3.5:9b"`, `"think":false`, `"enum":["Inbox","Daily"]`,
		`Now: Wednesday 2026-12-09 10:15`, `Thu 2026-12-10 (tomorrow; \"Thursday\")`, `"temperature":0`} {
		if !strings.Contains(s, want) {
			t.Errorf("request lacks %s", want)
		}
	}
}

func TestCalendarNotes(t *testing.T) {
	cal := calendar(time.Date(2026, 12, 9, 10, 15, 0, 0, denver)) // a Wednesday
	for _, want := range []string{
		`Wed 2026-12-09 (today)`,
		`Thu 2026-12-10 (tomorrow; "Thursday")`,
		`Fri 2026-12-11 ("end of the week", "this week"; "Friday")`,
		`Sat 2026-12-12 ("this weekend"; "Saturday")`,
		`Mon 2026-12-14 ("next week"; "Monday")`,
		`Wed 2026-12-16 ("Wednesday")`, // said on a Wednesday: next week's
		`Thu 2026-12-17` + "\n",
		`Thu 2026-12-31 ("end of the month")`,
	} {
		if !strings.Contains(cal, want) {
			t.Errorf("calendar lacks %s", want)
		}
	}
	if strings.Count(cal, "this weekend") != 1 || strings.Count(cal, `"next week"`) != 1 {
		t.Errorf("notes repeat:\n%s", cal)
	}
}

func TestGuessesAreDropped(t *testing.T) {
	in := input() // "remind me to call mom tomorrow", a Wednesday morning
	in.Today = "Daily"
	res, _ := Parse(`{"tasks":[{"title":"Call mom","project":"Inbox","time_words":"","due":"2026-12-09 21:00",
		"priority_words":"","priority":3,"subtasks":[]}],"confidence":0.9}`, in)
	if task := res.Tasks[0]; task.Due != nil || task.Priority != 0 || task.Project != "Inbox" {
		t.Fatalf("guesses kept: %+v", task)
	}
	res, _ = Parse(`{"tasks":[{"title":"Call mom","project":"Inbox","time_words":"tomorrow","due":"2026-12-10 17:00",
		"priority_words":"urgent","priority":4,"subtasks":[]}],"confidence":0.9}`, in)
	if task := res.Tasks[0]; task.Due == nil || task.Priority != 0 {
		t.Fatalf("quoted words not in the note must not count: %+v", task)
	}
	// Due today -> Daily; in Daily but due tomorrow -> back to the Inbox.
	in.Text = "call mom at 3"
	res, _ = Parse(`{"tasks":[{"title":"Call mom","project":"Inbox","time_words":"at 3","due":"2026-12-09 15:00",
		"priority_words":"","priority":0,"subtasks":[]}],"confidence":0.9}`, in)
	if res.Tasks[0].Project != "Daily" {
		t.Fatalf("due today should be Daily: %+v", res.Tasks[0])
	}
	in.Text = "gym tomorrow at 7"
	res, _ = Parse(`{"tasks":[{"title":"Go to the gym","project":"Daily","time_words":"tomorrow at 7","due":"2026-12-10 07:00",
		"priority_words":"","priority":0,"subtasks":[]}],"confidence":0.9}`, in)
	if res.Tasks[0].Project != "Inbox" {
		t.Fatalf("not today should leave Daily: %+v", res.Tasks[0])
	}
}

func TestParse(t *testing.T) {
	in := input()
	res, err := Parse(`{"tasks":[{"title":"call mom.","project":"daily","time_words":"tomorrow","due":"2026-12-10 17:00","priority":9,"subtasks":[" "]},
		{"title":"","project":"Garage","due":"next week","priority":0,"subtasks":["  buy  tape "]}],"confidence":1.4}`, in)
	if err != nil {
		t.Fatal(err)
	}
	a, b := res.Tasks[0], res.Tasks[1]
	if a.Title != "Call mom" || a.Project != "Daily" || a.Priority != 5 || len(a.Subtasks) != 0 ||
		a.Due == nil || !a.Due.Equal(time.Date(2026, 12, 10, 17, 0, 0, 0, denver)) {
		t.Fatalf("task 1: %+v", a)
	}
	if b.Project != "Inbox" || b.Due != nil || b.Title == "" || b.Subtasks[0] != "Buy tape" {
		t.Fatalf("task 2: %+v", b)
	}
	if res.Confidence != 1 || len(res.Problems) != 3 {
		t.Fatalf("confidence %v, problems %v", res.Confidence, res.Problems)
	}
	if _, err := Parse("sorry, I can't", in); err != ErrUnreadable {
		t.Fatal("prose accepted")
	}
}
