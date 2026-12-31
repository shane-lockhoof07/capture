package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"capture/internal/intake"
	"capture/internal/store"
)

func TestPasswordHash(t *testing.T) {
	h, err := HashPassword(context.Background(), "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$m=65536,t=3,p=2$") {
		t.Fatalf("hash %s", h)
	}
	if ok, err := VerifyPassword(context.Background(), h, "correct horse battery"); !ok || err != nil {
		t.Fatal("right password refused", err)
	}
	if ok, _ := VerifyPassword(context.Background(), h, "correct horse batterY"); ok {
		t.Fatal("wrong password accepted")
	}
	if _, err := HashPassword(context.Background(), "short"); err == nil {
		t.Fatal("short password accepted")
	}
	if _, err := VerifyPassword(context.Background(), "$argon2id$v=19$m=999999999,t=1,p=1$AAAA$AAAA", "x"); err == nil {
		t.Fatal("absurd parameters accepted")
	}
}

type rig struct {
	h         *Handler
	mux       http.Handler
	st        *store.Store
	uid, uid2 int64
	mu        sync.Mutex
	delivered []int64
	kicks     int
}

const pw = "a long enough password"

func setup(t *testing.T) *rig {
	t.Helper()
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	st, err := store.Open(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := store.ResetForTests(ctx, st); err != nil {
		t.Fatal(err)
	}
	r := &rig{st: st}
	r.uid, _ = st.CreateUser(ctx, "alex", "", false)
	r.uid2, _ = st.CreateUser(ctx, "sam", "", false)
	hash, _ := HashPassword(context.Background(), pw)
	if err := st.SetPassword(ctx, r.uid, hash); err != nil {
		t.Fatal(err)
	}
	r.h = &Handler{
		Store: st,
		Deliver: func(ctx context.Context, id int64) error {
			r.mu.Lock()
			r.delivered = append(r.delivered, id)
			r.mu.Unlock()
			return nil
		},
		Kick: func() { r.kicks++ },
		NewNtfyTopic: func(ctx context.Context, userID int64) (string, error) {
			return "cap-testtopic", st.SetNtfyTopic(ctx, userID, "sealed")
		},
		NtfyTest: func(ctx context.Context, userID int64) (string, error) { return "1 due today", nil },
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		Config:   Config{ModelPass: true, FastModel: "f", StrongModel: "s", DigestDefault: "07:00", Version: "v9.8.7", VikunjaLink: "https://vk.example/"},
		PerUser:  intake.NewLimiter(5, time.Minute),
		Global:   intake.NewLimiter(50, time.Second),
		Async:    func(f func()) { f() },
	}
	r.mux = r.h.Mux(nil)
	return r
}

// client keeps the session cookie by hand (it is Secure; tests run on http).
type client struct {
	r      *rig
	cookie string
	csrf   string
}

func (c *client) do(t *testing.T, method, path string, form url.Values, origin string) *httptest.ResponseRecorder {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, "http://capture.example"+path, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if c.cookie != "" {
		req.AddCookie(&http.Cookie{Name: CookieName, Value: c.cookie})
	}
	w := httptest.NewRecorder()
	c.r.mux.ServeHTTP(w, req)
	for _, ck := range w.Result().Cookies() {
		if ck.Name == CookieName {
			if !ck.Secure || !ck.HttpOnly || ck.SameSite != http.SameSiteStrictMode {
				t.Fatalf("cookie flags %+v", ck)
			}
			c.cookie = ck.Value
		}
	}
	if m := csrfField.FindStringSubmatch(w.Body.String()); m != nil {
		c.csrf = m[1]
	}
	return w
}

var csrfField = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

func (c *client) post(t *testing.T, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	if form == nil {
		form = url.Values{}
	}
	form.Set("csrf", c.csrf)
	return c.do(t, "POST", path, form, "http://capture.example")
}

func signIn(t *testing.T, r *rig) *client {
	t.Helper()
	c := &client{r: r}
	w := c.do(t, "POST", "/login", url.Values{"username": {"alex"}, "password": {pw}}, "http://capture.example")
	if w.Code != http.StatusSeeOther || c.cookie == "" {
		t.Fatalf("sign-in: %d %s", w.Code, w.Body)
	}
	if w := c.do(t, "GET", "/", nil, ""); w.Code != 200 || c.csrf == "" {
		t.Fatalf("home: %d", w.Code)
	}
	return c
}

func TestSignIn(t *testing.T) {
	r := setup(t)
	c := &client{r: r}
	if w := c.do(t, "GET", "/", nil, ""); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
		t.Fatalf("signed out home: %d", w.Code)
	}
	for _, f := range []url.Values{
		{"username": {"alex"}, "password": {"wrong password!!"}},
		{"username": {"nobody"}, "password": {pw}},
		{"username": {"sam"}, "password": {pw}}, // no password set
	} {
		if w := c.do(t, "POST", "/login", f, ""); w.Code != http.StatusUnauthorized || c.cookie != "" {
			t.Fatalf("bad sign-in %v: %d", f, w.Code)
		}
	}
	if w := c.do(t, "POST", "/login", url.Values{"username": {"alex"}, "password": {pw}}, "https://evil.example"); w.Code != http.StatusForbidden {
		t.Fatalf("cross-site sign-in: %d", w.Code)
	}
	signIn(t, r)

	// Five tries per person, then a wait.
	r2 := setup(t)
	c2 := &client{r: r2}
	for i := 0; i < 5; i++ {
		c2.do(t, "POST", "/login", url.Values{"username": {"alex"}, "password": {"wrong password!!"}}, "")
	}
	if w := c2.do(t, "POST", "/login", url.Values{"username": {"alex"}, "password": {pw}}, ""); w.Code != http.StatusTooManyRequests {
		t.Fatalf("after 5 wrong tries: %d", w.Code)
	}
}

func TestCaptureForm(t *testing.T) {
	r := setup(t)
	c := signIn(t, r)

	// Without the CSRF token, or from another site: refused, nothing stored.
	f := url.Values{"text": {"buy milk"}, "csrf": {"nope"}}
	if w := c.do(t, "POST", "/capture", f, "http://capture.example"); w.Code != http.StatusForbidden {
		t.Fatalf("bad csrf: %d", w.Code)
	}
	f.Set("csrf", c.csrf)
	if w := c.do(t, "POST", "/capture", f, "https://evil.example"); w.Code != http.StatusForbidden {
		t.Fatalf("cross-site: %d", w.Code)
	}
	if len(r.delivered) != 0 {
		t.Fatal("a refused form was stored")
	}

	long := strings.Repeat("a long brain dump about the garden. ", 200) // ~7000 characters
	if w := c.post(t, "/capture", url.Values{"text": {long}}); w.Code != http.StatusSeeOther {
		t.Fatalf("capture: %d %s", w.Code, w.Body)
	}
	if w := c.post(t, "/capture", url.Values{"text": {"plan the trip"}, "think": {"on"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("think capture: %d", w.Code)
	}
	if w := c.post(t, "/capture", url.Values{"text": {strings.Repeat("x", MaxTextRunes+1)}}); w.Code != http.StatusBadRequest {
		t.Fatalf("too long: %d", w.Code)
	}
	if len(r.delivered) != 2 {
		t.Fatalf("delivered %v", r.delivered)
	}
	ctx := context.Background()
	c1, _ := r.st.CaptureByID(ctx, r.delivered[0])
	c2, _ := r.st.CaptureByID(ctx, r.delivered[1])
	if c1.Route != RouteWeb || c1.RawText != strings.TrimSpace(long) || c2.Route != RouteThink {
		t.Fatalf("stored %q %q", c1.Route, c2.Route)
	}

	// Both on the status page, waiting for Vikunja (the fake Deliver doesn't).
	body := c.do(t, "GET", "/", nil, "").Body.String()
	if !strings.Contains(body, "plan the trip") || !strings.Contains(body, "this page (think hard)") || !strings.Contains(body, "Try Vikunja again") {
		t.Fatalf("status page:\n%s", body)
	}
	if strings.Contains(body, "<script") {
		t.Fatal("pages have no scripts")
	}
}

func TestRetryAndOwnership(t *testing.T) {
	r := setup(t)
	c := signIn(t, r)
	ctx := context.Background()
	mine, _ := r.st.InsertCapture(ctx, r.uid, nil, "siri", "call mom")
	theirs, _ := r.st.InsertCapture(ctx, r.uid2, nil, "siri", "sam's secret")
	r.st.MarkInboxed(ctx, mine, 77)
	r.st.FinishSort(ctx, mine, "fast", "f")

	if strings.Contains(c.do(t, "GET", "/", nil, "").Body.String(), "sam&#39;s secret") {
		t.Fatal("someone else's capture shown")
	}
	if w := c.post(t, "/captures/"+itoa(theirs)+"/retry", url.Values{"action": {"inbox"}}); w.Code != http.StatusNotFound {
		t.Fatalf("someone else's capture: %d", w.Code)
	}
	if w := c.post(t, "/captures/"+itoa(mine)+"/retry", url.Values{"action": {"strong"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("retry: %d", w.Code)
	}
	cs, _ := r.st.RecentCaptures(ctx, r.uid, 10)
	if cs[0].SortState != "pending" || cs[0].SortLane != "strong" || r.kicks != 1 {
		t.Fatalf("after retry: %+v kicks %d", cs[0], r.kicks)
	}
	// Already waiting: a second press does nothing.
	c.post(t, "/captures/"+itoa(mine)+"/retry", url.Values{"action": {"fast"}})
	if r.kicks != 1 {
		t.Fatal("re-queued while pending")
	}
	if body := c.do(t, "GET", "/", nil, "").Body.String(); !strings.Contains(body, `href="https://vk.example/tasks/77"`) {
		t.Fatalf("task link missing:\n%s", body)
	}
}

func TestSettings(t *testing.T) {
	r := setup(t)
	c := signIn(t, r)
	ctx := context.Background()

	w := c.post(t, "/settings/devices", url.Values{"name": {"iphone"}, "scope": {"widget"}})
	tok := regexp.MustCompile(`value="(cap_[A-Za-z0-9_-]{43})"`).FindStringSubmatch(w.Body.String())
	if w.Code != 200 || tok == nil {
		t.Fatalf("new device: %d\n%s", w.Code, w.Body)
	}
	d, err := r.st.DeviceByTokenHash(ctx, intake.HashToken(tok[1]))
	if err != nil || d.Scope != store.ScopeWidget || d.UserID != r.uid {
		t.Fatalf("device %+v %v", d, err)
	}
	if strings.Contains(c.do(t, "GET", "/settings", nil, "").Body.String(), tok[1]) {
		t.Fatal("token shown a second time")
	}
	if !strings.Contains(c.do(t, "GET", "/settings", nil, "").Body.String(), "capture v9.8.7") {
		t.Fatal("the settings page does not show the version")
	}
	if w := c.post(t, "/settings/devices", url.Values{"name": {"<script>"}}); w.Code != http.StatusBadRequest {
		t.Fatalf("bad name: %d", w.Code)
	}
	// Someone else's device can't be revoked; one's own can.
	_, h2, _ := intake.NewToken()
	other, _ := r.st.CreateDevice(ctx, r.uid2, "sams-phone", store.ScopeCapture, h2, "abcd")
	if w := c.post(t, "/settings/devices/"+itoa(other)+"/revoke", nil); w.Code != http.StatusNotFound {
		t.Fatalf("revoke someone else's: %d", w.Code)
	}
	if w := c.post(t, "/settings/devices/"+itoa(d.ID)+"/revoke", nil); w.Code != http.StatusSeeOther {
		t.Fatalf("revoke: %d", w.Code)
	}
	if _, err := r.st.DeviceByTokenHash(ctx, intake.HashToken(tok[1])); err == nil {
		t.Fatal("revoked token still works")
	}

	c.post(t, "/settings/digest", url.Values{"at": {"06:30"}})
	if u, _ := r.st.UserByID(ctx, r.uid); u.DigestAt != "06:30" {
		t.Fatalf("digest %q", u.DigestAt)
	}
	if w := c.post(t, "/settings/digest", url.Values{"at": {"25:00"}}); w.Code != http.StatusBadRequest {
		t.Fatalf("bad time: %d", w.Code)
	}
	if w := c.post(t, "/settings/ntfy", url.Values{"action": {"new"}}); !strings.Contains(w.Body.String(), "cap-testtopic") {
		t.Fatal("new topic not shown")
	}

	// Changing the password signs out every other session, keeps this one.
	other2 := signIn(t, r)
	if w := c.post(t, "/settings/password", url.Values{"current": {"wrong one"}, "new": {"new password 123"}, "again": {"new password 123"}}); w.Code != http.StatusBadRequest {
		t.Fatalf("wrong current: %d", w.Code)
	}
	if w := c.post(t, "/settings/password", url.Values{"current": {pw}, "new": {"new password 123"}, "again": {"new password 123"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("change: %d %s", w.Code, w.Body)
	}
	if w := other2.do(t, "GET", "/", nil, ""); w.Code != http.StatusSeeOther {
		t.Fatal("other session survived a password change")
	}
	if w := c.do(t, "GET", "/settings", nil, ""); w.Code != 200 {
		t.Fatalf("this session after change: %d", w.Code)
	}

	// Signing out ends the session on the server, not only the cookie.
	old := c.cookie
	c.post(t, "/logout", nil)
	if c.cookie != "" {
		t.Fatal("cookie not cleared")
	}
	if w := (&client{r: r, cookie: old}).do(t, "GET", "/", nil, ""); w.Code != http.StatusSeeOther {
		t.Fatal("session still works after signing out")
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
