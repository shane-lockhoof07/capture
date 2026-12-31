// Package web is capture's page on the tailnet: a form for typing (or
// pasting) a capture, with a "think hard" box that sends it straight to the
// large model; the status of recent captures, with retry buttons; and
// settings: password, device tokens, the daily notification.
//
// It is served on the private listener only (never the public intake).
// Sign-in is a password per person (argon2id), set with `capture
// set-password`; the session is a random token in a __Host- cookie (Secure,
// HttpOnly, SameSite=Strict), stored only as its SHA-256. Every form carries
// the session's CSRF token, and a POST from another origin is refused.
package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"capture/internal/intake"
	"capture/internal/store"
)

//go:embed static/favicon.svg
var faviconSVG []byte

//go:embed static/apple-touch-icon.png
var touchIconPNG []byte

const (
	CookieName = "__Host-capture"
	// A session ends 30 days after sign-in, or after 7 days unused.
	sessionLife = 30 * 24 * time.Hour
	sessionIdle = 7 * 24 * time.Hour

	MaxTextRunes = 20000 // a long brain dump; the phone's limit is 2000
	maxForm      = 256 << 10

	RouteWeb   = "web"
	RouteThink = "think" // must match sortlane.RouteThink
)

type Config struct {
	Version       string // the running build, shown on the settings page
	ModelPass     bool   // the model pass is on (model-hub configured)
	FastModel     string
	StrongModel   string
	NightlyCheck  bool
	DigestDefault string // HH:MM
	VikunjaLink   string // Vikunja's address in the browser, for task links ("" = no links)
	Demo          bool   // made-up data: the sign-in page shows the account
	UpdateCommand string // how this install is updated by hand, "{version}" filled in ("" = see the README)
}

type Handler struct {
	Store   *store.Store
	Deliver func(ctx context.Context, captureID int64) error
	Kick    func() // wakes the model pass; nil when it's off
	// NewNtfyTopic makes, seals and saves a new topic and returns it (shown once).
	NewNtfyTopic func(ctx context.Context, userID int64) (string, error)
	// NtfyTest sends the daily notification now and returns what it said.
	NtfyTest func(ctx context.Context, userID int64) (string, error)
	Updater  Updater // nil when none is set up
	Log      *slog.Logger
	Config   Config

	// Sign-in attempts: per person (by user id) and all together (key 0).
	PerUser *intake.Limiter
	Global  *intake.Limiter
	// Async runs work after the reply; nil means a goroutine.
	Async func(func())
}

func (h *Handler) Mux(health http.HandlerFunc) *http.ServeMux {
	m := http.NewServeMux()
	if health != nil {
		m.HandleFunc("GET /healthz", health)
	}
	m.HandleFunc("GET /app.css", h.css)
	// No sign-in: iOS may fetch the home screen icon without the cookie.
	m.HandleFunc("GET /favicon.svg", icon("image/svg+xml", faviconSVG))
	m.HandleFunc("GET /apple-touch-icon.png", icon("image/png", touchIconPNG))
	m.HandleFunc("GET /login", h.loginPage)
	m.HandleFunc("POST /login", h.login)
	m.HandleFunc("POST /logout", h.auth(h.logout))
	m.HandleFunc("GET /{$}", h.auth(h.home))
	m.HandleFunc("POST /capture", h.auth(h.capture))
	m.HandleFunc("POST /captures/{id}/retry", h.auth(h.retry))
	m.HandleFunc("GET /settings", h.auth(h.settings))
	m.HandleFunc("GET /settings/update", h.auth(h.updatePage))
	m.HandleFunc("POST /settings/update", h.auth(h.updateStart))
	m.HandleFunc("POST /settings/password", h.auth(h.password))
	m.HandleFunc("POST /settings/digest", h.auth(h.digest))
	m.HandleFunc("POST /settings/ntfy", h.auth(h.ntfy))
	m.HandleFunc("POST /settings/devices", h.auth(h.deviceAdd))
	m.HandleFunc("POST /settings/devices/{id}/revoke", h.auth(h.deviceRevoke))
	return m
}

// ---- sessions

type reqCtx struct {
	User    store.User
	Session store.Session
	hash    []byte
}

type handlerFunc func(w http.ResponseWriter, r *http.Request, rc *reqCtx)

func hashToken(t string) []byte {
	s := sha256.Sum256([]byte(t))
	return s[:]
}

func randToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// auth signs the request in from its cookie, and for a POST checks the
// origin and the CSRF token. Without a session, a GET goes to the sign-in
// page and a POST is refused.
func (h *Handler) auth(next handlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		headers(w)
		c, err := r.Cookie(CookieName)
		var rc reqCtx
		if err == nil && len(c.Value) == 43 {
			rc.hash = hashToken(c.Value)
			rc.Session, rc.User, err = h.Store.SessionByHash(r.Context(), rc.hash, sessionIdle)
		} else {
			err = store.ErrNotFound
		}
		if errors.Is(err, store.ErrNotFound) {
			if r.Method == http.MethodGet {
				http.Redirect(w, r, "/login", http.StatusSeeOther)
				return
			}
			http.Error(w, "Signed out. Sign in again.", http.StatusUnauthorized)
			return
		}
		if err != nil {
			h.Log.Error("session lookup", "err", err)
			http.Error(w, "Capture is unavailable right now.", http.StatusServiceUnavailable)
			return
		}
		if r.Method == http.MethodPost {
			if !sameOrigin(r) {
				http.Error(w, "Refused: the form came from another site.", http.StatusForbidden)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, maxForm)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "That form couldn't be read.", http.StatusBadRequest)
				return
			}
			if subtle.ConstantTimeCompare([]byte(r.PostForm.Get("csrf")), []byte(rc.Session.CSRF)) != 1 {
				http.Error(w, "Refused: the form has expired. Reload the page and try again.", http.StatusForbidden)
				return
			}
		}
		next(w, r, &rc)
	}
}

// sameOrigin: a browser sends Origin (or at least Referer) with a POST; if
// either is there it must be this host. SameSite=Strict and the CSRF token
// are the other two locks.
func sameOrigin(r *http.Request) bool {
	src := r.Header.Get("Origin")
	if src == "" || src == "null" {
		src = r.Header.Get("Referer")
	}
	if src == "" {
		return true
	}
	u, err := url.Parse(src)
	if err != nil {
		return false
	}
	// Behind a proxy (Tailscale Serve) the browser's host may arrive as
	// X-Forwarded-Host. A browser can't set that header itself, so it can't
	// be used to forge a cross-site form.
	return u.Host == r.Host || u.Host == r.Header.Get("X-Forwarded-Host")
}

func headers(w http.ResponseWriter) {
	hd := w.Header()
	hd.Set("Cache-Control", "no-store")
	hd.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; img-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Referrer-Policy", "same-origin")
	hd.Set("X-Frame-Options", "DENY")
}

func (h *Handler) loginPage(w http.ResponseWriter, r *http.Request) {
	headers(w)
	h.render(w, http.StatusOK, "login", page{Title: "Sign in", Config: h.Config})
}

func (h *Handler) login(w http.ResponseWriter, r *http.Request) {
	headers(w)
	if !sameOrigin(r) {
		http.Error(w, "Refused: the form came from another site.", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "That form couldn't be read.", http.StatusBadRequest)
		return
	}
	username := strings.TrimSpace(r.PostForm.Get("username"))
	pw := r.PostForm.Get("password")
	fail := func(status int, msg string) {
		h.render(w, status, "login", page{Title: "Sign in", Error: msg, Username: username, Config: h.Config})
	}
	if !h.Global.Allow(0) {
		fail(http.StatusTooManyRequests, "Too many sign-in attempts. Wait a few minutes.")
		return
	}
	u, hash, err := h.Store.PasswordHash(r.Context(), username)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		h.Log.Error("sign-in lookup", "err", err)
		fail(http.StatusServiceUnavailable, "Capture is unavailable right now.")
		return
	}
	if err == nil && !h.PerUser.Allow(u.ID) {
		h.Log.Warn("sign-in rate limited", "user", u.ID)
		fail(http.StatusTooManyRequests, "Too many sign-in attempts. Wait a few minutes.")
		return
	}
	if hash == "" {
		hash = dummyHash // same work whether or not the person exists
	}
	ok, verr := VerifyPassword(r.Context(), hash, pw)
	if errors.Is(verr, ErrBusy) {
		w.Header().Set("Retry-After", "5")
		fail(http.StatusServiceUnavailable, busyMsg)
		return
	}
	if verr != nil {
		h.Log.Error("password hash unreadable", "user", u.ID)
	}
	if err != nil || !ok || verr != nil {
		h.Log.Info("sign-in failed", "user", u.ID)
		fail(http.StatusUnauthorized, "Wrong username or password.")
		return
	}
	token := randToken()
	expires := time.Now().Add(sessionLife)
	if err := h.Store.CreateSession(r.Context(), hashToken(token), u.ID, randToken(), expires); err != nil {
		h.Log.Error("creating session", "err", err)
		fail(http.StatusServiceUnavailable, "Capture is unavailable right now.")
		return
	}
	h.Log.Info("signed in", "user", u.ID)
	http.SetCookie(w, &http.Cookie{
		Name: CookieName, Value: token, Path: "/", Expires: expires,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

const busyMsg = "Too many people are signing in at once. Try again in a moment."

func (h *Handler) logout(w http.ResponseWriter, r *http.Request, rc *reqCtx) {
	if err := h.Store.DeleteSession(r.Context(), rc.hash); err != nil {
		h.Log.Error("signing out", "err", err)
	}
	http.SetCookie(w, &http.Cookie{Name: CookieName, Value: "", Path: "/", MaxAge: -1,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// ---- home: the form and the status of recent captures

func (h *Handler) home(w http.ResponseWriter, r *http.Request, rc *reqCtx) {
	cs, err := h.Store.RecentCaptures(r.Context(), rc.User.ID, 40)
	if err != nil {
		h.Log.Error("listing captures", "err", err)
		http.Error(w, "Capture is unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	p := h.page(rc, "Capture")
	p.Notice = notices[r.URL.Query().Get("m")]
	for _, c := range cs {
		p.Captures = append(p.Captures, h.row(c))
	}
	h.render(w, http.StatusOK, "home", p)
}

func (h *Handler) capture(w http.ResponseWriter, r *http.Request, rc *reqCtx) {
	text := strings.TrimSpace(strings.ReplaceAll(r.PostForm.Get("text"), "\r\n", "\n"))
	think := r.PostForm.Get("think") == "on"
	p := h.page(rc, "Capture")
	p.Text, p.Think = text, think
	switch {
	case text == "":
		p.Error = "Nothing to capture: the box is empty."
	case !utf8.ValidString(text):
		p.Error = "That text couldn't be read."
	case utf8.RuneCountInString(text) > MaxTextRunes:
		p.Error = fmt.Sprintf("That's too long for one capture (%d characters at most).", MaxTextRunes)
	}
	if p.Error != "" {
		h.render(w, http.StatusBadRequest, "home", p)
		return
	}
	route := RouteWeb
	if think {
		route = RouteThink
	}
	id, err := h.Store.InsertCapture(r.Context(), rc.User.ID, nil, route, text)
	if err != nil {
		h.Log.Error("storing capture", "err", err)
		p.Error = "Capture is unavailable right now. Your text is still in the box."
		h.render(w, http.StatusServiceUnavailable, "home", p)
		return
	}
	h.Log.Info("capture received", "capture", id, "route", route, "chars", len(text))
	h.async(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := h.Deliver(ctx, id); err != nil {
			h.Log.Warn("inbox delivery deferred to the retry loop", "capture", id, "err", err)
		}
	})
	m := "saved"
	if think {
		m = "saved-think"
	}
	http.Redirect(w, r, "/?m="+m, http.StatusSeeOther)
}

func (h *Handler) retry(w http.ResponseWriter, r *http.Request, rc *reqCtx) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	c, err := h.Store.CaptureStatusFor(r.Context(), rc.User.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		h.Log.Error("reading capture", "err", err)
		http.Error(w, "Capture is unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	action := r.PostForm.Get("action")
	m := ""
	switch {
	case action == "inbox" && c.State == "received":
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		err = h.Deliver(ctx, id)
		cancel()
		m = "inboxed"
		if err != nil {
			h.Log.Warn("inbox retry failed", "capture", id, "err", err)
			m = "inbox-failed"
		}
	case (action == "fast" || action == "strong") && h.Config.ModelPass && c.State == "in_inbox" && c.SortState != "pending":
		if err := h.Store.QueueSort(r.Context(), id, action, "asked again"); err != nil {
			h.Log.Error("re-queueing capture", "capture", id, "err", err)
			http.Error(w, "Capture is unavailable right now.", http.StatusServiceUnavailable)
			return
		}
		if h.Kick != nil {
			h.Kick()
		}
		m = "queued-" + action
	default:
		m = "nothing"
	}
	http.Redirect(w, r, "/?m="+m+"#c"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}

var notices = map[string]string{
	"saved":         "Saved. It's in your Vikunja Inbox, and the fast model sorts it in a few seconds.",
	"saved-think":   "Saved. It's in your Vikunja Inbox; the large model sorts it tonight (23:00 to 06:00).",
	"inboxed":       "It's in your Vikunja Inbox now.",
	"inbox-failed":  "Vikunja still isn't taking it. It will keep trying every minute.",
	"queued-fast":   "Sorting it again with the fast model.",
	"queued-strong": "Queued for the large model, which runs tonight (23:00 to 06:00).",
	"nothing":       "Nothing to do for that capture right now.",
	"password":      "Password changed. You're signed out everywhere else.",
	"digest":        "Notification time saved.",
	"ntfy-off":      "Daily notification off.",
	"revoked":       "Token revoked. Anything using it stops working now.",
}

// row is one capture on the status page.
type row struct {
	ID        int64
	When      string
	From      string
	Text      string
	Long      bool
	Status    string
	Detail    string
	Class     string // ok | wait | bad
	Tasks     []taskLink
	CanInbox  bool
	CanResort bool
}

type taskLink struct {
	ID  int64
	URL string
}

func (h *Handler) row(c store.CaptureStatus) row {
	r := row{ID: c.ID, When: c.ReceivedAt.Local().Format("Mon Jan 2, 3:04 PM"), Text: c.RawText}
	r.From = map[string]string{"siri": "Siri", "web": "this page", "think": "this page (think hard)",
		"widget": "widget", "api": "API", "alexa": "Alexa"}[c.Route]
	if r.From == "" {
		r.From = c.Route
	}
	if c.Device != "" {
		r.From += " · " + c.Device
	}
	if rs := []rune(c.RawText); len(rs) > 280 {
		r.Text, r.Long = string(rs[:280])+"…", true
	}
	for _, id := range append([]int64{c.VikunjaTaskID}, c.ExtraTasks...) {
		if id > 0 {
			t := taskLink{ID: id}
			if h.Config.VikunjaLink != "" {
				t.URL = strings.TrimRight(h.Config.VikunjaLink, "/") + "/tasks/" + strconv.FormatInt(id, 10)
			}
			r.Tasks = append(r.Tasks, t)
		}
	}
	model := c.SortModel
	switch {
	case c.State == "received":
		r.Status, r.Class, r.CanInbox = "Waiting for Vikunja", "bad", true
		r.Detail = c.InboxError
	case c.SortState == "":
		r.Status, r.Class = "In Vikunja", "ok"
		if h.Config.ModelPass {
			r.Detail = "Not sorted by a model."
		}
	case c.SortState == "pending" && c.SortLane == "fast":
		r.Status, r.Class = "Fast model sorting…", "wait"
	case c.SortState == "pending":
		r.Class = "wait"
		if c.SortWhy == "nightly check" && model != "" {
			r.Status = "Sorted by " + model + "; the large model checks it tonight"
		} else {
			r.Status = "Waiting for the large model (runs 23:00 to 06:00)"
			if c.SortWhy != "" {
				r.Detail = "Why: " + c.SortWhy + "."
			}
		}
	case c.SortState == "fast" || c.SortState == "strong":
		r.Status, r.Class = "Sorted by "+model, "ok"
	case c.SortState == "failed":
		r.Status, r.Class = "The model gave up; the task stays as you said it", "bad"
		r.Detail = c.SortError
	case c.SortState == "skipped":
		r.Status, r.Class = "Not sorted (its task was missing)", "bad"
	default:
		r.Status = c.SortState
	}
	if c.SortState == "pending" && c.SortAttempts > 0 && c.SortError != "" {
		r.Detail = strings.TrimSpace(r.Detail + " Retrying after: " + c.SortError)
	}
	r.CanResort = h.Config.ModelPass && c.State == "in_inbox" && c.SortState != "pending"
	return r
}

// ---- settings

type deviceRow struct {
	ID      int64
	Name    string
	Kind    string
	Hint    string
	Created string
	Last    string
	Revoked string
}

func (h *Handler) settings(w http.ResponseWriter, r *http.Request, rc *reqCtx) {
	p := h.page(rc, "Settings")
	p.Notice = notices[r.URL.Query().Get("m")]
	h.renderSettings(w, r, rc, http.StatusOK, p)
}

func (h *Handler) renderSettings(w http.ResponseWriter, r *http.Request, rc *reqCtx, status int, p page) {
	ds, err := h.Store.Devices(r.Context(), rc.User.ID)
	if err != nil {
		h.Log.Error("listing devices", "err", err)
		http.Error(w, "Capture is unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	for _, d := range ds {
		dr := deviceRow{ID: d.ID, Name: d.Name, Hint: d.Hint, Created: d.CreatedAt.Local().Format("Jan 2, 2006"), Last: "never"}
		dr.Kind = map[string]string{store.ScopeCapture: "adds captures", store.ScopeWidget: "reads the agenda (widgets)"}[d.Scope]
		if d.LastUsedAt != nil {
			dr.Last = d.LastUsedAt.Local().Format("Jan 2, 3:04 PM")
		}
		if d.RevokedAt != nil {
			dr.Revoked = d.RevokedAt.Local().Format("Jan 2, 2006")
		}
		p.Devices = append(p.Devices, dr)
	}
	p.DigestAt = rc.User.DigestAt
	if p.DigestAt == "" {
		p.DigestAt = h.Config.DigestDefault
	}
	p.NtfyOn = rc.User.NtfySealed != ""
	if rc.User.IsAdmin {
		p.Update = h.updateView(r.Context(), 3*time.Second) // the rest of the page shouldn't wait long
	}
	h.render(w, status, "settings", p)
}

func (h *Handler) password(w http.ResponseWriter, r *http.Request, rc *reqCtx) {
	p := h.page(rc, "Settings")
	cur, nw, again := r.PostForm.Get("current"), r.PostForm.Get("new"), r.PostForm.Get("again")
	_, hash, err := h.Store.PasswordHash(r.Context(), rc.User.Username)
	if err != nil {
		h.Log.Error("reading password", "err", err)
		http.Error(w, "Capture is unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	if !h.PerUser.Allow(rc.User.ID) {
		p.Error = "Too many attempts. Wait a few minutes."
		h.renderSettings(w, r, rc, http.StatusTooManyRequests, p)
		return
	}
	busy := func() {
		w.Header().Set("Retry-After", "5")
		p.Error = busyMsg
		h.renderSettings(w, r, rc, http.StatusServiceUnavailable, p)
	}
	ok, err := VerifyPassword(r.Context(), hash, cur)
	if errors.Is(err, ErrBusy) {
		busy()
		return
	}
	if !ok {
		p.Error = "Your current password is wrong."
	} else if nw != again {
		p.Error = "The two new passwords differ."
	} else if err := CheckNewPassword(nw); err != nil {
		p.Error = upperFirst(err.Error()) + "."
	}
	if p.Error != "" {
		h.renderSettings(w, r, rc, http.StatusBadRequest, p)
		return
	}
	nh, err := HashPassword(r.Context(), nw)
	if errors.Is(err, ErrBusy) {
		busy()
		return
	}
	if err == nil {
		err = h.Store.SetPassword(r.Context(), rc.User.ID, nh)
	}
	if err != nil {
		h.Log.Error("saving password", "err", err)
		http.Error(w, "Capture is unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	h.Log.Info("password changed", "user", rc.User.ID)
	// Every session ended with the change, this one too: start a new one.
	token := randToken()
	expires := time.Now().Add(sessionLife)
	if err := h.Store.CreateSession(r.Context(), hashToken(token), rc.User.ID, randToken(), expires); err != nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: CookieName, Value: token, Path: "/", Expires: expires,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, "/settings?m=password", http.StatusSeeOther)
}

var hhmm = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

func (h *Handler) digest(w http.ResponseWriter, r *http.Request, rc *reqCtx) {
	at := strings.TrimSpace(r.PostForm.Get("at"))
	if at == h.Config.DigestDefault {
		at = ""
	}
	if at != "" && !hhmm.MatchString(at) {
		p := h.page(rc, "Settings")
		p.Error = "The time must look like 07:00."
		h.renderSettings(w, r, rc, http.StatusBadRequest, p)
		return
	}
	if err := h.Store.SetDigestAt(r.Context(), rc.User.ID, at); err != nil {
		h.Log.Error("saving notification time", "err", err)
		http.Error(w, "Capture is unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	http.Redirect(w, r, "/settings?m=digest", http.StatusSeeOther)
}

func (h *Handler) ntfy(w http.ResponseWriter, r *http.Request, rc *reqCtx) {
	p := h.page(rc, "Settings")
	switch r.PostForm.Get("action") {
	case "new":
		topic, err := h.NewNtfyTopic(r.Context(), rc.User.ID)
		if err != nil {
			h.Log.Error("making ntfy topic", "err", err)
			p.Error = "Couldn't make a new topic. Try again."
			break
		}
		p.Secret = &secret{Kind: "ntfy", Value: topic}
		rc.User.NtfySealed = "set"
	case "test":
		msg, err := h.NtfyTest(r.Context(), rc.User.ID)
		if err != nil {
			h.Log.Warn("ntfy test", "err", err)
			p.Error = "The test notification didn't go out. Is there a topic? (Details are in the service's log.)"
			break
		}
		p.Notice = "Sent: " + msg
	case "off":
		if err := h.Store.SetNtfyTopic(r.Context(), rc.User.ID, ""); err != nil {
			h.Log.Error("turning ntfy off", "err", err)
			p.Error = "Couldn't turn it off. Try again."
			break
		}
		http.Redirect(w, r, "/settings?m=ntfy-off", http.StatusSeeOther)
		return
	}
	h.renderSettings(w, r, rc, http.StatusOK, p)
}

var deviceName = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N} ._-]{0,39}$`)

func (h *Handler) deviceAdd(w http.ResponseWriter, r *http.Request, rc *reqCtx) {
	p := h.page(rc, "Settings")
	name := strings.TrimSpace(r.PostForm.Get("name"))
	scope := r.PostForm.Get("scope")
	if scope != store.ScopeCapture && scope != store.ScopeWidget {
		scope = store.ScopeCapture
	}
	if !deviceName.MatchString(name) {
		p.Error = "A device name is 1 to 40 letters, digits, spaces, dots, dashes or underscores."
		h.renderSettings(w, r, rc, http.StatusBadRequest, p)
		return
	}
	token, hash, hint := intake.NewToken()
	if _, err := h.Store.CreateDevice(r.Context(), rc.User.ID, name, scope, hash, hint); err != nil {
		if strings.Contains(err.Error(), "duplicate key") {
			p.Error = "You already have a device called " + strconv.Quote(name) + ". Pick another name."
			h.renderSettings(w, r, rc, http.StatusBadRequest, p)
			return
		}
		h.Log.Error("adding device", "err", err)
		http.Error(w, "Capture is unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	h.Log.Info("device added", "user", rc.User.ID, "scope", scope)
	p.Secret = &secret{Kind: scope, Name: name, Value: token}
	h.renderSettings(w, r, rc, http.StatusOK, p)
}

func (h *Handler) deviceRevoke(w http.ResponseWriter, r *http.Request, rc *reqCtx) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := h.Store.RevokeDeviceByID(r.Context(), rc.User.ID, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		h.Log.Error("revoking device", "err", err)
		http.Error(w, "Capture is unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	h.Log.Info("device revoked", "user", rc.User.ID, "device", id)
	http.Redirect(w, r, "/settings?m=revoked", http.StatusSeeOther)
}

// ---- rendering

type secret struct {
	Kind  string // capture | widget | ntfy
	Name  string
	Value string
}

type page struct {
	Title    string
	User     *store.User
	CSRF     string
	Notice   string
	Error    string
	Username string // sign-in form, after a failure
	Config   Config

	Text     string
	Think    bool
	Captures []row
	MaxText  int

	Devices  []deviceRow
	DigestAt string
	NtfyOn   bool
	Secret   *secret

	Update  *updateView
	Refresh int // seconds until the browser loads the page again; 0: never
}

func (h *Handler) page(rc *reqCtx, title string) page {
	u := rc.User
	return page{Title: title, User: &u, CSRF: rc.Session.CSRF, Config: h.Config, MaxText: MaxTextRunes}
}

func (h *Handler) render(w http.ResponseWriter, status int, name string, p page) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := pages[name].ExecuteTemplate(w, "layout", p); err != nil {
		h.Log.Error("rendering page", "page", name, "err", err)
	}
}

func (h *Handler) css(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "max-age=3600")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	fmt.Fprint(w, css)
}

func icon(contentType string, data []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "max-age=3600")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Write(data)
	}
}

func (h *Handler) async(f func()) {
	if h.Async != nil {
		h.Async(f)
		return
	}
	go f()
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	r, n := utf8.DecodeRuneInString(s)
	return strings.ToUpper(string(r)) + s[n:]
}

var pages = func() map[string]*template.Template {
	out := map[string]*template.Template{}
	for name, body := range map[string]string{"login": loginHTML, "home": homeHTML, "settings": settingsHTML, "update": updateHTML} {
		out[name] = template.Must(template.Must(template.New("layout").Parse(layoutHTML)).Parse(body))
	}
	return out
}()
