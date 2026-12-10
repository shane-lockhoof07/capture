package evalrun

import (
	"testing"
	"time"

	"capture/internal/sorter"
)

func TestScore(t *testing.T) {
	loc, _ := time.LoadLocation("America/Denver")
	due := time.Date(2026, 12, 10, 17, 0, 0, 0, loc)
	late := due.Add(2 * time.Hour)
	want := []Expected{{Title: "Pick up groceries", Project: "Inbox"}, {Title: "Call the plumber", Project: "Inbox", Due: &due}}
	got := []sorter.Task{{Title: "Call plumber", Project: "Inbox", Due: &late}, {Title: "Pick up the groceries", Project: "Daily"}}
	c, d := Score(want, got, loc)
	if !c.Count || !c.Title || c.Project || c.Due || !c.DueDay || !c.Priority || c.All() {
		t.Fatalf("%+v %v", c, d)
	}
	c, _ = Score(want[:1], []sorter.Task{{Title: "Remind me to pick up groceries", Project: "Inbox"}}, loc)
	if c.Title {
		t.Fatal("filler in a title must fail")
	}
	if v := ParseVariants("qwen3.5:9b, gemma4:26b+think"); len(v) != 2 || v[1].Model != "gemma4:26b" || !v[1].Think {
		t.Fatalf("variants %+v", v)
	}
}
