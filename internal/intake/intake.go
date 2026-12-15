// Package intake is the public listener: POST /api/capture (capture
// tokens) and GET /api/agenda (widget tokens), nothing else.
//
// It is served on its own listener, which is all that is published to the
// internet (Tailscale Funnel), so it does as little as possible: check the
// device token, store the text, answer. Everything after that (the Vikunja
// Inbox, the models) happens in the background, so the phone never waits on
// Vikunja or a GPU. Replies are short sentences meant to be read aloud by
// Siri, and never carry error details.
package intake

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"capture/internal/store"
)

const (
	MaxBody      = 4 << 10 // bytes
	MaxTextRunes = 2000
)

// Routes a capture may name. The route decides the model policy (later
// milestones); an unknown one is refused rather than guessed.
var Routes = map[string]bool{"siri": true, "web": true, "api": true, "widget": true, "alexa": true}

type Store interface {
	DeviceByTokenHash(ctx context.Context, hash []byte) (store.Device, error)
	TouchDevice(ctx context.Context, id int64) error
	InsertCapture(ctx context.Context, userID int64, deviceID *int64, route, text string) (int64, error)
}

type Handler struct {
	Store   Store
	Deliver func(ctx context.Context, captureID int64) error
	// Async runs the post-reply work; nil means a goroutine. If it's lost
	// (the pod stops), the retry loop picks the capture up from the database.
	Async     func(func())
	PerDevice *Limiter // per device
	Global    *Limiter // all devices together (key 0)
	Log       *slog.Logger

	// Agenda, if set, serves GET /api/agenda to widget tokens: what the
	// phone's widgets show for the token's owner.
	Agenda  func(ctx context.Context, userID int64) (any, error)
	Widgets *Limiter // per widget token
}

type request struct {
	Text  string `json:"text"`
	Route string `json:"route"`
}

type reply struct {
	Message   string `json:"message"`
	CaptureID int64  `json:"capture_id,omitempty"`
}

// Mux serves only the capture endpoint; everything else is 404.
func (h *Handler) Mux() *http.ServeMux {
	m := http.NewServeMux()
	m.HandleFunc("POST /api/capture", h.capture)
	if h.Agenda != nil {
		m.HandleFunc("GET /api/agenda", h.agenda)
	}
	return m
}

func (h *Handler) capture(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")

	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !wellFormed(token) {
		h.deny(w, r, "malformed token")
		return
	}
	dev, err := h.Store.DeviceByTokenHash(ctx, HashToken(token))
	if errors.Is(err, store.ErrNotFound) {
		h.deny(w, r, "unknown or revoked token")
		return
	}
	if err != nil {
		h.Log.Error("device lookup", "err", err)
		write(w, http.StatusServiceUnavailable, reply{Message: "Capture is unavailable right now. Try again in a minute."})
		return
	}
	if dev.Scope != store.ScopeCapture {
		h.deny(w, r, "token is not for capturing")
		return
	}
	if !h.PerDevice.Allow(dev.ID) || !h.Global.Allow(0) {
		h.Log.Warn("rate limited", "device", dev.ID)
		write(w, http.StatusTooManyRequests, reply{Message: "Too many captures. Try again in a few minutes."})
		return
	}

	var in request
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		h.bad(w, dev.ID, "unreadable JSON", "That capture couldn't be read.")
		return
	}
	text := strings.TrimSpace(in.Text)
	route := strings.ToLower(strings.TrimSpace(in.Route))
	if route == "" {
		route = "api"
	}
	switch {
	case text == "":
		h.bad(w, dev.ID, "empty text", "I didn't get any text.")
		return
	case !utf8.ValidString(text) || utf8.RuneCountInString(text) > MaxTextRunes:
		h.bad(w, dev.ID, "text too long", "That's too long for one capture.")
		return
	case !Routes[route]:
		h.bad(w, dev.ID, "unknown route", "Unknown route.")
		return
	}

	devID := dev.ID
	id, err := h.Store.InsertCapture(ctx, dev.UserID, &devID, route, text)
	if err != nil {
		h.Log.Error("storing capture", "err", err)
		write(w, http.StatusServiceUnavailable, reply{Message: "Capture is unavailable right now. Try again in a minute."})
		return
	}
	if err := h.Store.TouchDevice(ctx, dev.ID); err != nil {
		h.Log.Warn("touching device", "device", dev.ID, "err", err)
	}
	h.Log.Info("capture received", "capture", id, "device", dev.ID, "route", route, "chars", len(text))

	// The capture is safe in the database: that's the success the phone
	// hears about. The Inbox comes next, off the request.
	write(w, http.StatusOK, reply{Message: "Got it.", CaptureID: id})
	h.async(func() {
		dctx, cancel := context.WithTimeout(context.Background(), deliverTimeout)
		defer cancel()
		if err := h.Deliver(dctx, id); err != nil {
			h.Log.Warn("inbox delivery deferred to the retry loop", "capture", id, "err", err)
		}
	})
}

// agenda answers a widget: today's and overdue tasks and the countdowns.
// Only a widget-scoped token is accepted; details of failures stay in the log.
func (h *Handler) agenda(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !wellFormed(token) {
		h.denyRead(w, r, "malformed token")
		return
	}
	dev, err := h.Store.DeviceByTokenHash(ctx, HashToken(token))
	if errors.Is(err, store.ErrNotFound) {
		h.denyRead(w, r, "unknown or revoked token")
		return
	}
	if err != nil {
		h.Log.Error("device lookup", "err", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "unavailable"})
		return
	}
	if dev.Scope != store.ScopeWidget {
		h.denyRead(w, r, "token is not a widget token")
		return
	}
	if !h.Widgets.Allow(dev.ID) || !h.Global.Allow(0) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many requests"})
		return
	}
	actx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	a, err := h.Agenda(actx, dev.UserID)
	if err != nil {
		h.Log.Warn("agenda", "device", dev.ID, "err", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "Vikunja unavailable"})
		return
	}
	if err := h.Store.TouchDevice(ctx, dev.ID); err != nil {
		h.Log.Warn("touching device", "device", dev.ID, "err", err)
	}
	writeJSON(w, http.StatusOK, a)
}

func (h *Handler) denyRead(w http.ResponseWriter, r *http.Request, why string) {
	h.Log.Warn("agenda refused", "reason", why, "remote", r.RemoteAddr)
	writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "not allowed"})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// deliverTimeout bounds the background delivery; slower than this and the
// retry loop takes over.
const deliverTimeout = 30 * time.Second

func (h *Handler) async(f func()) {
	if h.Async != nil {
		h.Async(f)
		return
	}
	go f()
}

// bad answers 400 and logs why, never the text itself.
func (h *Handler) bad(w http.ResponseWriter, device int64, why, msg string) {
	h.Log.Warn("capture rejected", "device", device, "reason", why)
	write(w, http.StatusBadRequest, reply{Message: msg})
}

func (h *Handler) deny(w http.ResponseWriter, r *http.Request, why string) {
	h.Log.Warn("capture refused", "reason", why, "remote", r.RemoteAddr)
	write(w, http.StatusUnauthorized, reply{Message: "This device isn't allowed to capture."})
}

func write(w http.ResponseWriter, status int, v reply) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
