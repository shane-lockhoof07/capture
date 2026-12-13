package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"capture/internal/updater"
)

type fakeUpdater struct {
	answer string // what GET /v1/app says
	err    error
	asked  []string
}

func (f *fakeUpdater) Status(context.Context) (*updater.Status, error) {
	s := &updater.Status{}
	if f.answer == "" {
		return nil, errors.New("no answer")
	}
	return s, json.Unmarshal([]byte(f.answer), s)
}

func (f *fakeUpdater) Update(_ context.Context, to string) error {
	f.asked = append(f.asked, to)
	return f.err
}

const available = `"current":"v1.0.0","latest":"v1.1.0","update_available":true,"release_url":"https://github.com/x/y"`

func TestUpdatePages(t *testing.T) {
	r := setup(t)
	f := &fakeUpdater{answer: `{` + available + `,"can_update":true}`}
	r.h.Config.UpdateCommand = "~/update.sh --version {version}"
	c := signIn(t, r)
	form := url.Values{"to": {"v1.1.0"}}

	// Not an admin, or no updater: there is no such page.
	r.h.Updater = f
	for _, admin := range []bool{false, true} {
		if admin {
			r.h.Updater = nil
		}
		if err := r.st.SetAdmin(context.Background(), "alex", admin); err != nil {
			t.Fatal(err)
		}
		if w := c.do(t, "GET", "/settings/update", nil, ""); w.Code != 404 {
			t.Fatalf("admin=%v page: %d", admin, w.Code)
		}
		c.do(t, "GET", "/settings", nil, "")
		if w := c.post(t, "/settings/update", form); w.Code != 404 {
			t.Fatalf("admin=%v start: %d", admin, w.Code)
		}
	}
	if len(f.asked) != 0 {
		t.Fatal("the updater was asked", f.asked)
	}
	if b := c.do(t, "GET", "/settings", nil, "").Body.String(); !strings.Contains(b, "--version VERSION") || !strings.Contains(b, "capture v9.8.7") {
		t.Fatal("without an updater, admins see the version and how to update by hand")
	}

	r.h.Updater = f
	const button = `<button>Update to v1.1.0</button>`
	for name, x := range map[string]struct {
		answer   string
		settings string
		page     []string
		not      string
	}{
		"available":   {`{` + available + `,"can_update":true}`, "v1.1.0 is available", []string{button, "backed up first"}, "changes the database"},
		"schema":      {`{` + available + `,"can_update":true,"schema_change":true}`, "Update to v1.1.0", []string{button, "changes the database"}, "http-equiv"},
		"manual":      {`{` + available + `,"manual_steps":true,"why":["v1.1.0 <b>changes</b> more"]}`, "How to update", []string{"~/update.sh --version v1.1.0", "&lt;b&gt;changes"}, button},
		"on hold":     {`{` + available + `,"why":["on hold: v1.1.0 failed"],"hold":{"reason":"x"},"job":{"from":"v1.0.0","to":"v1.1.0","phase":"done","outcome":"rolled-back","reasons":["it crashed"]}}`, "it crashed", []string{"v1.0.0 was put back", "it crashed", "release-hold capture"}, button},
		"newest":      {`{"current":"v1.1.0","latest":"v1.1.0","job":{"from":"v1.0.0","to":"v1.1.0","phase":"done","outcome":"deployed"}}`, "the newest release", []string{"Updated from v1.0.0 to v1.1.0."}, "<button>Update"},
		"running":     {`{` + available + `,"job":{"from":"v1.0.0","to":"v1.1.0","phase":"backing-up"}}`, "Backing up the database", []string{`content="60;url=/settings/update"`, "Backing up"}, button},
		"watching":    {`{"current":"v1.1.0","latest":"v1.1.0","job":{"from":"v1.0.0","to":"v1.1.0","phase":"watching"}}`, "watching it", []string{`content="20;`}, button},
		"no answer":   {``, "didn't answer", []string{"didn't answer", "Look again"}, button},
		"odd version": {`{"current":"v1.0.0","latest":"v9; rm -rf","update_available":true,"manual_steps":true}`, "How to update", []string{"--version VERSION"}, "--version v9"},
	} {
		f.answer = x.answer
		s, p := c.do(t, "GET", "/settings", nil, ""), c.do(t, "GET", "/settings/update", nil, "")
		body := strings.ReplaceAll(p.Body.String(), "&#39;", "'")
		if s.Code != 200 || !strings.Contains(strings.ReplaceAll(s.Body.String(), "&#39;", "'"), x.settings) || strings.Contains(s.Body.String(), "http-equiv") {
			t.Errorf("%s: settings %d\n%s", name, s.Code, s.Body)
		}
		for _, want := range x.page {
			if p.Code != 200 || !strings.Contains(body, want) {
				t.Errorf("%s: page %d lacks %q\n%s", name, p.Code, want, body)
			}
		}
		if strings.Contains(body, x.not) || !strings.HasSuffix(strings.TrimSpace(body), "</html>") {
			t.Errorf("%s: page has %q, or is cut off\n%s", name, x.not, body)
		}
	}

	f.answer = `{` + available + `,"can_update":true}`
	c.do(t, "GET", "/settings/update", nil, "")
	if w := c.post(t, "/settings/update", form); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/settings/update" {
		t.Fatalf("start: %d", w.Code)
	}
	if w := c.do(t, "POST", "/settings/update", url.Values{"to": {"v1.1.0"}}, ""); w.Code != http.StatusForbidden {
		t.Fatalf("without the CSRF token: %d", w.Code)
	}
	if w := c.post(t, "/settings/update", url.Values{"to": {"latest"}}); w.Code != http.StatusBadRequest {
		t.Fatalf("not a version: %d", w.Code)
	}
	if len(f.asked) != 1 || f.asked[0] != "v1.1.0" {
		t.Fatal("asked", f.asked)
	}
	f.err = &updater.Refused{Msg: "the newest release is v1.2.0"}
	if w := c.post(t, "/settings/update", form); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "newest release is v1.2.0") {
		t.Fatalf("refused: %d", w.Code)
	}
	f.err = errors.New("secret detail")
	if w := c.post(t, "/settings/update", form); w.Code != http.StatusBadGateway || strings.Contains(w.Body.String(), "secret detail") {
		t.Fatalf("no answer: %d", w.Code)
	}
}

func TestUpdaterClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("Authorization") != "Bearer tok":
			w.WriteHeader(401)
		case r.Method == "GET" && r.URL.Path == "/v1/app":
			w.Write([]byte(`{"current":"v1.0.0","job":{"phase":"watching"}}`))
		default:
			w.WriteHeader(409)
			w.Write([]byte(`{"error":"busy","code":"busy"}`))
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	if s, err := updater.New(srv.URL+"/", "tok").Status(ctx); err != nil || s.Current != "v1.0.0" || !s.Job.Running() {
		t.Error(s, err)
	}
	var no *updater.Refused
	if err := updater.New(srv.URL, "tok").Update(ctx, "v1.1.0"); !errors.As(err, &no) || no.Msg != "busy" {
		t.Error(err)
	}
	if _, err := updater.New(srv.URL, "bad").Status(ctx); err == nil || errors.As(err, &no) {
		t.Error(err)
	}
}
