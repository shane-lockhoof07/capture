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
		`Now: Wednesday 2026-12-09 10:15`, `Thu 2026-12-10 (tomorrow)`, `"temperature":0`} {
		if !strings.Contains(s, want) {
			t.Errorf("request lacks %s", want)
		}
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
