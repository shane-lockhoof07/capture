// Package sorter turns a capture (what someone said) into tidy Vikunja
// tasks with a model: a short title, a project, a due date, a priority and,
// when asked for, subtasks. One capture can become several tasks when it
// holds unrelated things.
//
// It builds the model request (an Ollama /api/chat body with a JSON schema,
// so the reply always parses) and checks the reply. The evaluation (package
// evalrun) and the live lane use the same code, so what is measured is what
// runs.
package sorter

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Project is a place a task can go. About says what belongs there; the
// model reads it, so write it for a person.
type Project struct {
	Name  string `json:"name"`
	About string `json:"about"`
}

// Input is one capture to sort.
type Input struct {
	Text     string
	Now      time.Time // when it was said, in the person's time zone
	Projects []Project // the first is where anything unplaceable goes (the Inbox)
	// Today names the project for to-dos due today (e.g. "Today"), or "".
	// A task due today that would land in the first project goes there,
	// and a task there that isn't due today goes back to the first project.
	Today string
	Think bool // let a thinking model think first (slower)
}

// Task is one sorted task.
type Task struct {
	Title    string     `json:"title"`
	Project  string     `json:"project"`
	Due      *time.Time `json:"due"`
	Priority int        `json:"priority"`
	Subtasks []string   `json:"subtasks"`
}

// Result is the model's answer, checked.
type Result struct {
	Tasks      []Task  `json:"tasks"`
	Confidence float64 `json:"confidence"`
	// Problems found while checking (an unknown project, an unreadable date).
	// The result is still usable: the bad field was replaced by a safe value.
	Problems []string `json:"problems,omitempty"`
}

const MaxTasks = 5

const rules = `You turn a short voice note into to-do tasks for a task app.

Tasks
- Usually one note is one task. If the note holds things that are unrelated to each other, make one task for each. If the parts belong together (same errand, same person, same topic), keep them as one task.
- Title: short and in the imperative ("Call the dentist", "Fix the login crash"). Drop filler ("um", "remind me to", "I need to", "idea for ...") and drop the date and time words; they go in "due". Keep names and specifics. Start with a capital letter. No full stop.
- Subtasks: only when the note asks to break something down or lists steps; otherwise [].
- A note that is information rather than a to-do still becomes a task, titled as the fact.

Project
- Pick the project whose description fits best, by its exact name.
- A topic project beats the daily list: something about an app or about upkeep goes to that project even if it is for today.
- If nothing fits, use the first project.

Due date (local time, "YYYY-MM-DD HH:MM", or "" for none)
- No date or time mentioned: "".
- A day with no time ("tomorrow", "Friday", "the 15th"): that day at 17:00.
- "today" with no time: today at 17:00; if it is already past 17:00, today at 21:00.
- "tonight" or "this evening": 20:00. "morning": 09:00. "afternoon": 15:00. "noon": 12:00.
- "this weekend": Saturday 17:00. "end of the week" or "this week": that week's Friday 17:00. "next week": next Monday 17:00. "end of the month": the month's last day 17:00.
- "in N minutes/hours": exactly that long after now.
- A weekday name means the next one after today; said on that same weekday, it means a week later.
- If the note corrects itself ("Thursday, no actually Friday"), use the correction.
- Use the calendar below; do not compute dates yourself. Its notes say which day "this weekend", "end of the week", "next week" and each weekday name mean.
- time_words: copy the exact words from the note that say when (e.g. "tomorrow morning"). If the note says nothing about when, time_words is "" and due is "".

Priority (0-5)
- "urgent", "ASAP", "right away": 4. "important", "high priority": 3. "someday", "no rush", "not important", "when I get a chance": 1. Otherwise 0.
- priority_words: copy the exact words from the note that say how urgent it is. If there are none, priority_words is "" and priority is 0. Never guess urgency from the topic.

Confidence: 0 to 1, how sure you are of the whole answer.`

// Request builds the Ollama /api/chat body for a capture.
func Request(in Input, model string) map[string]any {
	names := make([]string, len(in.Projects))
	var pl strings.Builder
	for i, p := range in.Projects {
		names[i] = p.Name
		fmt.Fprintf(&pl, "- %s: %s\n", p.Name, p.About)
	}
	sys := rules + "\n\nProjects (the first is the default)\n" + pl.String() +
		"\nNow: " + in.Now.Format("Monday 2006-01-02 15:04") + "\n\nCalendar\n" + calendar(in.Now)
	return map[string]any{
		"model": model,
		"messages": []map[string]string{
			{"role": "system", "content": sys},
			{"role": "user", "content": in.Text},
		},
		"format":  schema(names),
		"think":   in.Think,
		"stream":  false,
		"options": map[string]any{"temperature": 0},
	}
}

// calendar lists today and the next 40 days with their weekdays, so the
// model looks dates up instead of computing them.
func calendar(now time.Time) string {
	var b strings.Builder
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	for i := 0; i <= 40; i++ {
		d := day.AddDate(0, 0, i)
		var notes []string
		switch i {
		case 0:
			notes = append(notes, "today")
		case 1:
			notes = append(notes, "tomorrow")
		}
		// The week runs Monday to Sunday.
		thisWeek := i < 7-weekdayIndex(day)
		switch {
		case d.Weekday() == time.Saturday && thisWeek:
			notes = append(notes, `"this weekend"`)
		case d.Weekday() == time.Friday && thisWeek:
			notes = append(notes, `"end of the week", "this week"`)
		case d.Weekday() == time.Monday && i > 0 && i <= 7:
			notes = append(notes, `"next week"`)
		}
		if d.AddDate(0, 0, 1).Day() == 1 {
			notes = append(notes, `"end of the month"`)
		}
		// A weekday name is the next one after today, so said on that same
		// weekday it is a week away. Models got this wrong when left to the
		// rule alone, so the calendar spells it out.
		if i >= 1 && i <= 7 {
			notes = append(notes, `"`+d.Weekday().String()+`"`)
		}
		line := d.Format("Mon 2006-01-02")
		if len(notes) > 0 {
			line += " (" + strings.Join(notes, "; ") + ")"
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}

// weekdayIndex is 0 for Monday ... 6 for Sunday.
func weekdayIndex(t time.Time) int { return (int(t.Weekday()) + 6) % 7 }

func schema(projects []string) map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"tasks": map[string]any{
				"type": "array", "minItems": 1, "maxItems": MaxTasks,
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"title":          map[string]any{"type": "string"},
						"project":        map[string]any{"type": "string", "enum": projects},
						"time_words":     map[string]any{"type": "string"},
						"due":            map[string]any{"type": "string"},
						"priority_words": map[string]any{"type": "string"},
						"priority":       map[string]any{"type": "integer", "minimum": 0, "maximum": 5},
						"subtasks":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					},
					"required": []string{"title", "project", "time_words", "due", "priority_words", "priority", "subtasks"},
				},
			},
			"confidence": map[string]any{"type": "number", "minimum": 0, "maximum": 1},
		},
		"required": []string{"tasks", "confidence"},
	}
}

var ErrUnreadable = errors.New("the model's reply is not the expected JSON")

// Parse reads the model's reply content (the JSON the schema asked for) and
// checks it against the capture.
func Parse(content string, in Input) (Result, error) {
	var raw struct {
		Tasks []struct {
			Title         string   `json:"title"`
			Project       string   `json:"project"`
			TimeWords     *string  `json:"time_words"`
			Due           string   `json:"due"`
			PriorityWords *string  `json:"priority_words"`
			Priority      int      `json:"priority"`
			Subtasks      []string `json:"subtasks"`
		} `json:"tasks"`
		Confidence float64 `json:"confidence"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(content)), &raw); err != nil || len(raw.Tasks) == 0 {
		return Result{}, ErrUnreadable
	}
	res := Result{Confidence: min(max(raw.Confidence, 0), 1)}
	known := map[string]string{}
	for _, p := range in.Projects {
		known[strings.ToLower(p.Name)] = p.Name
	}
	def := ""
	if len(in.Projects) > 0 {
		def = in.Projects[0].Name
	}
	for i, t := range raw.Tasks {
		if i == MaxTasks {
			res.Problems = append(res.Problems, "more than 5 tasks; kept the first 5")
			break
		}
		out := Task{Title: cleanTitle(t.Title), Priority: min(max(t.Priority, 0), 5), Subtasks: []string{}}
		if out.Title == "" {
			out.Title = cleanTitle(in.Text)
			res.Problems = append(res.Problems, "empty title")
		}
		if name, ok := known[strings.ToLower(strings.TrimSpace(t.Project))]; ok {
			out.Project = name
		} else {
			out.Project = def
			if t.Project != "" {
				res.Problems = append(res.Problems, fmt.Sprintf("unknown project %q", t.Project))
			}
		}
		// A due date or priority needs words in the note behind it: a model
		// that quotes nothing (or words that aren't there) is guessing.
		if t.PriorityWords != nil && !said(*t.PriorityWords, in.Text) {
			out.Priority = 0
		}
		if t.TimeWords != nil && !said(*t.TimeWords, in.Text) {
			t.Due = ""
		}
		if d := strings.TrimSpace(t.Due); d != "" {
			if when, err := time.ParseInLocation("2006-01-02 15:04", d, in.Now.Location()); err == nil {
				out.Due = &when
			} else if when, err := time.ParseInLocation("2006-01-02T15:04", d, in.Now.Location()); err == nil {
				out.Due = &when
			} else {
				res.Problems = append(res.Problems, fmt.Sprintf("unreadable due date %q", d))
			}
		}
		for _, s := range t.Subtasks {
			if s = cleanTitle(s); s != "" {
				out.Subtasks = append(out.Subtasks, s)
			}
		}
		if in.Today != "" {
			dueToday := out.Due != nil && out.Due.In(in.Now.Location()).Format("2006-01-02") == in.Now.Format("2006-01-02")
			switch {
			case dueToday && out.Project == def:
				out.Project = in.Today
			case out.Project == in.Today && out.Due != nil && !dueToday:
				out.Project = def
			}
		}
		res.Tasks = append(res.Tasks, out)
	}
	return res, nil
}

// said reports whether a quote comes from the note: at least one of its
// real words (not "at", "the", ...) occurs there, ignoring case. Models
// paraphrase quotes a little ("tomorrow (Thursday)"), so one word is
// enough; an empty or made-up quote is "nothing said".
func said(quote, text string) bool {
	have := map[string]bool{}
	for _, w := range wordsOf(text) {
		have[w] = true
	}
	for _, w := range wordsOf(quote) {
		if !small[w] && have[w] {
			return true
		}
	}
	return false
}

var small = map[string]bool{"a": true, "an": true, "the": true, "at": true, "on": true, "in": true, "by": true,
	"of": true, "to": true, "for": true, "it": true, "is": true, "and": true, "or": true}

func wordsOf(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r > 127)
	})
}

// cleanTitle trims a title to one tidy line of at most 120 characters.
func cleanTitle(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	s = strings.TrimRight(s, ".")
	if r := []rune(s); len(r) > 120 {
		s = string(r[:119]) + "…"
	}
	if s != "" {
		r := []rune(s)
		r[0] = []rune(strings.ToUpper(string(r[0])))[0]
		s = string(r)
	}
	return s
}
