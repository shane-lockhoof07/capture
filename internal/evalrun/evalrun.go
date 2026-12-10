// Package evalrun measures models on a set of sample captures: each case is
// sorted by each model (through model-hub's queue), and the answer is
// compared with the expected tasks.
package evalrun

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"capture/internal/modelhub"
	"capture/internal/sorter"
)

// Set is the cases file.
type Set struct {
	Timezone string           `json:"timezone"`
	Projects []sorter.Project `json:"projects"`
	Today    string           `json:"today_project"`
	Cases    []Case           `json:"cases"`
}

type Case struct {
	ID     int        `json:"id"`
	Now    time.Time  `json:"now"`
	Text   string     `json:"text"`
	Expect []Expected `json:"expect"`
	Note   string     `json:"note"`
}

type Expected struct {
	Title    string     `json:"title"`
	Project  string     `json:"project"`
	Due      *time.Time `json:"due"`
	Priority int        `json:"priority"`
	Subtasks []string   `json:"subtasks"`
}

// Variant is a model to measure; "+think" after the name lets it think.
type Variant struct {
	Name  string
	Model string
	Think bool
}

func ParseVariants(s string) []Variant {
	var out []Variant
	for _, v := range strings.Split(s, ",") {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		m, think := strings.CutSuffix(v, "+think")
		out = append(out, Variant{Name: v, Model: m, Think: think})
	}
	return out
}

// Outcome is one case for one variant.
type Outcome struct {
	Case    int
	Err     string
	Took    time.Duration
	Checks  Checks
	Got     []sorter.Task
	Details []string
}

type Checks struct {
	Count, Title, Project, Due, DueDay, Priority, Subtasks bool
}

func (c Checks) All() bool {
	return c.Count && c.Title && c.Project && c.Due && c.Priority && c.Subtasks
}

// Run sorts every case with every variant. All requests are queued at once
// (bulk), so model-hub can group them by model; big models wait for their
// window. progress, if set, gets a line per finished request.
func Run(ctx context.Context, hub *modelhub.Client, set Set, variants []Variant, progress io.Writer) (map[string][]Outcome, error) {
	loc, err := time.LoadLocation(set.Timezone)
	if err != nil {
		return nil, err
	}
	type job struct {
		v  Variant
		c  Case
		id int64
		in sorter.Input
	}
	var jobs []job
	for _, v := range variants {
		for _, c := range set.Cases {
			in := sorter.Input{Text: c.Text, Now: c.Now.In(loc), Projects: set.Projects, Today: set.Today, Think: v.Think}
			st, err := hub.Submit(ctx, modelhub.Request{Model: v.Model, Endpoint: "chat", Priority: "bulk",
				Kind: "eval", Ref: fmt.Sprintf("eval-%s-%d", v.Name, c.ID), Body: sorter.Request(in, v.Model)})
			if err != nil {
				return nil, fmt.Errorf("%s case %d: %w", v.Name, c.ID, err)
			}
			jobs = append(jobs, job{v, c, st.ID, in})
		}
	}
	// If the run is stopped, withdraw what it queued, so the GPU doesn't
	// work on answers nobody will read.
	defer func() {
		if ctx.Err() == nil {
			return
		}
		cctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		n := 0
		for _, j := range jobs {
			if hub.Cancel(cctx, j.id) == nil {
				n++
			}
		}
		if progress != nil {
			fmt.Fprintf(progress, "stopped: withdrew %d queued requests\n", n)
		}
	}()
	out := map[string][]Outcome{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for _, j := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			o := Outcome{Case: j.c.ID}
			st, err := hub.Wait(ctx, j.id)
			switch {
			case err != nil:
				o.Err = err.Error()
			case st.State != "done":
				o.Err = st.State + ": " + st.Error
			default:
				o.Took = st.Took()
				content, err := modelhub.ChatContent(st.Result)
				var res sorter.Result
				if err == nil {
					res, err = sorter.Parse(content, j.in)
				}
				if err != nil {
					o.Err = "unreadable reply"
				} else {
					o.Got = res.Tasks
					o.Checks, o.Details = Score(j.c.Expect, res.Tasks, j.in.Now.Location())
				}
			}
			mu.Lock()
			out[j.v.Name] = append(out[j.v.Name], o)
			if progress != nil {
				fmt.Fprintf(progress, "%s #%d %s %s\n", j.v.Name, j.c.ID, mark(o), o.Took.Round(100*time.Millisecond))
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	for _, list := range out {
		sort.Slice(list, func(a, b int) bool { return list[a].Case < list[b].Case })
	}
	return out, nil
}

func mark(o Outcome) string {
	switch {
	case o.Err != "":
		return "ERROR " + o.Err
	case o.Checks.All():
		return "ok"
	}
	return "miss"
}

var stop = map[string]bool{"a": true, "an": true, "the": true, "to": true, "my": true, "for": true, "of": true,
	"on": true, "about": true, "and": true, "at": true, "in": true, "with": true}

var word = regexp.MustCompile(`[a-z0-9]+`)

func words(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range word.FindAllString(strings.ToLower(s), -1) {
		if !stop[w] {
			m[w] = true
		}
	}
	return m
}

// TitleScore is the word-overlap F1 of two titles, ignoring small words.
func TitleScore(got, want string) float64 {
	g, w := words(got), words(want)
	if len(g) == 0 || len(w) == 0 {
		return 0
	}
	both := 0
	for x := range g {
		if w[x] {
			both++
		}
	}
	if both == 0 {
		return 0
	}
	p, r := float64(both)/float64(len(g)), float64(both)/float64(len(w))
	return 2 * p * r / (p + r)
}

var filler = regexp.MustCompile(`(?i)\b(remind me|i need to|um|uh|idea for)\b`)

// Score compares the tasks a model made with the expected ones. Tasks are
// paired by title.
func Score(want []Expected, got []sorter.Task, loc *time.Location) (Checks, []string) {
	c := Checks{Count: len(got) == len(want), Title: true, Project: true, Due: true, DueDay: true, Priority: true, Subtasks: true}
	var d []string
	if !c.Count {
		d = append(d, fmt.Sprintf("made %d task(s), want %d", len(got), len(want)))
	}
	used := map[int]bool{}
	for _, w := range want {
		best, bestScore := -1, -1.0
		for i, g := range got {
			if s := TitleScore(g.Title, w.Title); !used[i] && s > bestScore {
				best, bestScore = i, s
			}
		}
		if best < 0 {
			c.Title, c.Project, c.Due, c.DueDay, c.Priority = false, false, false, false, false
			d = append(d, fmt.Sprintf("missing %q", w.Title))
			continue
		}
		used[best] = true
		g := got[best]
		if bestScore < 0.5 || filler.MatchString(g.Title) {
			c.Title = false
			d = append(d, fmt.Sprintf("title %q, want like %q", g.Title, w.Title))
		}
		if !strings.EqualFold(g.Project, w.Project) {
			c.Project = false
			d = append(d, fmt.Sprintf("project %s, want %s", g.Project, w.Project))
		}
		if !sameTime(g.Due, w.Due) {
			c.Due = false
			if !sameDay(g.Due, w.Due, loc) {
				c.DueDay = false
			}
			d = append(d, fmt.Sprintf("due %s, want %s", show(g.Due, loc), show(w.Due, loc)))
		}
		if g.Priority != w.Priority {
			c.Priority = false
			d = append(d, fmt.Sprintf("priority %d, want %d", g.Priority, w.Priority))
		}
		if (len(g.Subtasks) > 0) != (len(w.Subtasks) > 0) {
			c.Subtasks = false
			d = append(d, fmt.Sprintf("%d subtasks, want %d", len(g.Subtasks), len(w.Subtasks)))
		}
	}
	return c, d
}

func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

func sameDay(a, b *time.Time, loc *time.Location) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.In(loc).Format("2006-01-02") == b.In(loc).Format("2006-01-02")
}

func show(t *time.Time, loc *time.Location) string {
	if t == nil {
		return "none"
	}
	return t.In(loc).Format("Mon 01-02 15:04")
}

// Report writes the comparison as Markdown: a table per variant, then
// what each one got wrong.
func Report(w io.Writer, set Set, variants []Variant, out map[string][]Outcome) {
	pct := func(n, of int) string {
		if of == 0 {
			return "—"
		}
		return fmt.Sprintf("%d%%", (100*n+of/2)/of)
	}
	fmt.Fprintf(w, "## Sorting eval: %d cases\n\n", len(set.Cases))
	fmt.Fprintln(w, "| model | all right | tasks split | title | project | due exact | due day | priority | subtasks | errors | median | slowest |")
	fmt.Fprintln(w, "|---|--:|--:|--:|--:|--:|--:|--:|--:|--:|--:|--:|")
	for _, v := range variants {
		list := out[v.Name]
		var all, cnt, ti, pr, du, dd, pri, sub, errs, ok int
		var took []time.Duration
		for _, o := range list {
			if o.Err != "" {
				errs++
				continue
			}
			ok++
			took = append(took, o.Took)
			ch := o.Checks
			for _, x := range []struct {
				b bool
				n *int
			}{{ch.All(), &all}, {ch.Count, &cnt}, {ch.Title, &ti}, {ch.Project, &pr}, {ch.Due, &du}, {ch.DueDay, &dd},
				{ch.Priority, &pri}, {ch.Subtasks, &sub}} {
				if x.b {
					*x.n++
				}
			}
		}
		sort.Slice(took, func(a, b int) bool { return took[a] < took[b] })
		med, slow := "—", "—"
		if len(took) > 0 {
			med = took[len(took)/2].Round(100 * time.Millisecond).String()
			slow = took[len(took)-1].Round(100 * time.Millisecond).String()
		}
		n := len(list)
		fmt.Fprintf(w, "| %s | %s | %s | %s | %s | %s | %s | %s | %s | %d | %s | %s |\n", v.Name,
			pct(all, n), pct(cnt, ok), pct(ti, ok), pct(pr, ok), pct(du, ok), pct(dd, ok), pct(pri, ok), pct(sub, ok), errs, med, slow)
	}
	fmt.Fprintln(w, "\n\"slowest\" includes loading the model. Percentages after \"all right\" are of the answers that came back.")
	for _, v := range variants {
		fmt.Fprintf(w, "\n### %s: misses\n\n", v.Name)
		any := false
		for _, o := range out[v.Name] {
			if o.Err != "" {
				fmt.Fprintf(w, "- #%d error: %s\n", o.Case, o.Err)
				any = true
			} else if !o.Checks.All() {
				fmt.Fprintf(w, "- #%d %s\n", o.Case, strings.Join(o.Details, "; "))
				any = true
			}
		}
		if !any {
			fmt.Fprintln(w, "- none")
		}
	}
}

// Load reads a cases file.
func Load(r io.Reader) (Set, error) {
	var s Set
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return s, err
	}
	if len(s.Projects) == 0 || len(s.Cases) == 0 {
		return s, fmt.Errorf("the cases file needs projects and cases")
	}
	if s.Timezone == "" {
		s.Timezone = "UTC"
	}
	return s, nil
}
