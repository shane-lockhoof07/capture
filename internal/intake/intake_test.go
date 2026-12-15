package intake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"capture/internal/store"
)

type fakeStore struct {
	devices  map[string]store.Device // by hex-less raw hash string
	captures []string
	routes   []string
	failDB   bool
}

func (f *fakeStore) DeviceByTokenHash(_ context.Context, h []byte) (store.Device, error) {
	if f.failDB {
		return store.Device{}, errors.New("db down")
	}
	d, ok := f.devices[string(h)]
	if !ok {
		return d, store.ErrNotFound
	}
	return d, nil
}
func (f *fakeStore) TouchDevice(context.Context, int64) error { return nil }
func (f *fakeStore) InsertCapture(_ context.Context, _ int64, _ *int64, route, text string) (int64, error) {
	f.captures = append(f.captures, text)
	f.routes = append(f.routes, route)
	return int64(len(f.captures)), nil
}

func newHandler(t *testing.T, deliver func(context.Context, int64) error) (*Handler, *fakeStore, string) {
	t.Helper()
	tok, hash, _ := NewToken()
	fs := &fakeStore{devices: map[string]store.Device{string(hash): {ID: 7, UserID: 3, Name: "iphone", Scope: store.ScopeCapture}}}
	if deliver == nil {
		deliver = func(context.Context, int64) error { return nil }
	}
	h := &Handler{
		Store: fs, Deliver: deliver, Async: func(f func()) { f() },
		PerDevice: NewLimiter(10, time.Minute), Global: NewLimiter(100, time.Second),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	return h, fs, tok
}

func post(h *Handler, path, token, body string) (*httptest.ResponseRecorder, reply) {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.Mux().ServeHTTP(w, r)
	var rep reply
	_ = json.Unmarshal(w.Body.Bytes(), &rep)
	return w, rep
}

func TestCaptureSavedToInbox(t *testing.T) {
	h, fs, tok := newHandler(t, nil)
	w, rep := post(h, "/api/capture", tok, `{"text":"  buy milk  ","route":"Siri"}`)
	if w.Code != http.StatusOK || rep.Message != "Got it." || rep.CaptureID != 1 {
		t.Fatalf("got %d %+v", w.Code, rep)
	}
	if fs.captures[0] != "buy milk" || fs.routes[0] != "siri" {
		t.Fatalf("stored %q via %q", fs.captures[0], fs.routes[0])
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Error("reply must not be cached")
	}
}

func TestDefaultRouteIsAPI(t *testing.T) {
	h, fs, tok := newHandler(t, nil)
	post(h, "/api/capture", tok, `{"text":"x"}`)
	if fs.routes[0] != "api" {
		t.Fatalf("route %q", fs.routes[0])
	}
}

func TestAlexaRoute(t *testing.T) {
	h, fs, tok := newHandler(t, nil)
	w, _ := post(h, "/api/capture", tok, `{"text":"call the dentist","route":"alexa"}`)
	if w.Code != http.StatusOK || fs.routes[0] != "alexa" {
		t.Fatalf("got %d via %v", w.Code, fs.routes)
	}
}

func TestDeliveryFailureStillSucceeds(t *testing.T) {
	var delivered int64
	h, fs, tok := newHandler(t, func(_ context.Context, id int64) error {
		delivered = id
		return errors.New("vikunja down")
	})
	w, rep := post(h, "/api/capture", tok, `{"text":"call mom"}`)
	if w.Code != http.StatusOK || rep.Message != "Got it." || len(fs.captures) != 1 || delivered != 1 {
		t.Fatalf("got %d %+v, delivered %d", w.Code, rep, delivered)
	}
}

func TestReplyDoesNotWaitForDelivery(t *testing.T) {
	release := make(chan struct{})
	done := make(chan struct{})
	h, _, tok := newHandler(t, func(context.Context, int64) error {
		<-release // Vikunja hangs
		close(done)
		return nil
	})
	h.Async = nil // real goroutine
	start := time.Now()
	w, _ := post(h, "/api/capture", tok, `{"text":"slow"}`)
	if w.Code != http.StatusOK || time.Since(start) > time.Second {
		t.Fatalf("got %d after %v", w.Code, time.Since(start))
	}
	close(release)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("background delivery never ran")
	}
}

func TestRefusals(t *testing.T) {
	h, fs, tok := newHandler(t, nil)
	other, _, _ := NewToken()
	long := strings.Repeat("a", MaxTextRunes+1)
	huge := `{"text":"` + strings.Repeat("a", MaxBody) + `"}`
	cases := []struct {
		name, token, body string
		want              int
	}{
		{"no token", "", `{"text":"x"}`, 401},
		{"junk token", "hello", `{"text":"x"}`, 401},
		{"unknown token", other, `{"text":"x"}`, 401},
		{"bad json", tok, `{"text":`, 400},
		{"unknown field", tok, `{"text":"x","admin":true}`, 400},
		{"empty", tok, `{"text":"   "}`, 400},
		{"too long", tok, `{"text":"` + long + `"}`, 400},
		{"too big", tok, huge, 400},
		{"bad route", tok, `{"text":"x","route":"telegram"}`, 400},
	}
	for _, c := range cases {
		w, rep := post(h, "/api/capture", c.token, c.body)
		if w.Code != c.want {
			t.Errorf("%s: got %d, want %d", c.name, w.Code, c.want)
		}
		if rep.Message == "" || strings.Contains(strings.ToLower(rep.Message), "sql") {
			t.Errorf("%s: reply %q", c.name, rep.Message)
		}
	}
	if len(fs.captures) != 0 {
		t.Fatalf("refused requests stored %d captures", len(fs.captures))
	}
}

func TestOnlyCaptureIsServed(t *testing.T) {
	h, _, tok := newHandler(t, nil)
	for _, p := range []string{"/", "/healthz", "/api/status", "/api/capture/"} {
		w, _ := post(h, p, tok, `{"text":"x"}`)
		if w.Code != http.StatusNotFound {
			t.Errorf("POST %s: %d", p, w.Code)
		}
	}
	r := httptest.NewRequest(http.MethodGet, "/api/capture", nil)
	w := httptest.NewRecorder()
	h.Mux().ServeHTTP(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET /api/capture: %d", w.Code)
	}
}

func TestDatabaseDownIs503(t *testing.T) {
	h, fs, tok := newHandler(t, nil)
	fs.failDB = true
	w, rep := post(h, "/api/capture", tok, `{"text":"x"}`)
	if w.Code != http.StatusServiceUnavailable || strings.Contains(rep.Message, "db down") {
		t.Fatalf("got %d %+v", w.Code, rep)
	}
}

func TestRateLimitPerDevice(t *testing.T) {
	h, _, tok := newHandler(t, nil)
	h.PerDevice = NewLimiter(3, time.Hour)
	codes := []int{}
	for i := 0; i < 4; i++ {
		w, _ := post(h, "/api/capture", tok, `{"text":"x"}`)
		codes = append(codes, w.Code)
	}
	if codes[2] != 200 || codes[3] != http.StatusTooManyRequests {
		t.Fatalf("codes %v", codes)
	}
}

func TestLimiterRefills(t *testing.T) {
	l := NewLimiter(2, time.Minute)
	now := time.Unix(0, 0)
	l.now = func() time.Time { return now }
	if !l.Allow(1) || !l.Allow(1) || l.Allow(1) {
		t.Fatal("burst of 2")
	}
	if !l.Allow(2) {
		t.Fatal("keys are separate")
	}
	now = now.Add(time.Minute)
	if !l.Allow(1) || l.Allow(1) {
		t.Fatal("one refilled after a minute")
	}
	now = now.Add(time.Hour)
	if !l.Allow(1) || !l.Allow(1) || l.Allow(1) {
		t.Fatal("refill is capped at the burst")
	}
}

func TestTokens(t *testing.T) {
	a, ha, hint := NewToken()
	b, hb, _ := NewToken()
	if a == b || bytes.Equal(ha, hb) {
		t.Fatal("tokens repeat")
	}
	if !wellFormed(a) || !strings.HasSuffix(a, hint) || len(hint) != 4 {
		t.Fatalf("token %q hint %q", a, hint)
	}
	for _, bad := range []string{"", "cap_", a + "x", "cat_" + a[4:], a[:len(a)-1] + "!"} {
		if wellFormed(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

// ---- the widget endpoint and token scopes

func widgetHandler(t *testing.T) (*Handler, string, string) {
	t.Helper()
	h, fs, capTok := newHandler(t, nil)
	wTok, wHash, _ := NewToken()
	fs.devices[string(wHash)] = store.Device{ID: 8, UserID: 3, Name: "widget", Scope: store.ScopeWidget}
	h.Widgets = NewLimiter(5, time.Minute)
	h.Agenda = func(_ context.Context, uid int64) (any, error) {
		return map[string]any{"user": uid, "due_today": 2}, nil
	}
	return h, capTok, wTok
}

func get(h *Handler, path, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.Mux().ServeHTTP(w, r)
	return w
}

func TestWidgetTokenReadsAgenda(t *testing.T) {
	h, _, wTok := widgetHandler(t)
	w := get(h, "/api/agenda", wTok)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"user":3`) || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestScopesDontMix(t *testing.T) {
	h, capTok, wTok := widgetHandler(t)
	if w := get(h, "/api/agenda", capTok); w.Code != 401 {
		t.Fatalf("capture token read the agenda: %d", w.Code)
	}
	if w, _ := post(h, "/api/capture", wTok, `{"text":"x"}`); w.Code != 401 {
		t.Fatalf("widget token captured: %d", w.Code)
	}
	if w := get(h, "/api/agenda", ""); w.Code != 401 {
		t.Fatalf("no token: %d", w.Code)
	}
}

func TestWidgetIsRateLimited(t *testing.T) {
	h, _, wTok := widgetHandler(t)
	codes := ""
	for i := 0; i < 6; i++ {
		codes += string(rune('0' + get(h, "/api/agenda", wTok).Code/100))
	}
	if codes != "222224" {
		t.Fatalf("status classes %s", codes)
	}
}

func TestNoAgendaWithoutTheFeature(t *testing.T) {
	h, _, wTok := widgetHandler(t)
	h.Agenda = nil
	if w := get(h, "/api/agenda", wTok); w.Code != 404 && w.Code != 405 {
		t.Fatalf("%d", w.Code)
	}
}
