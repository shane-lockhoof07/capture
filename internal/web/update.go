package web

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"capture/internal/updater"
)

// Updater is what the update page needs; nil when none is set up.
type Updater interface {
	Status(ctx context.Context) (*updater.Status, error)
	Update(ctx context.Context, to string) error
}

// updateView is the version part of the settings page, and the update page.
type updateView struct {
	*updater.Status
	Failed  bool   // the updater didn't answer
	Command string // how to update by hand, if this install has its own way
	Phase   string // what a running update is doing, for people
	Result  string // how the last one ended
	Bad     bool   // it ended badly
	Refresh int    // seconds until the page loads itself again; 0: never
}

var releaseVersion = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)

func (h *Handler) updateView(ctx context.Context, limit time.Duration) *updateView {
	if h.Updater == nil {
		return &updateView{Command: h.updateCommand("")}
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	st, err := h.Updater.Status(ctx)
	if err != nil {
		h.Log.Warn("asking the updater", "err", err)
		return &updateView{Failed: true, Command: h.updateCommand("")}
	}
	v := &updateView{Status: st, Command: h.updateCommand(st.Latest)}
	j := st.Job
	switch {
	case j == nil:
	case j.Running():
		// The page needs no script: the browser loads it again by itself.
		// Capture is away for a few seconds when the images change, so wait
		// until that is surely over.
		v.Refresh = 60
		switch j.Phase {
		case "backing-up":
			v.Phase = "Backing up the database"
		case "changing":
			v.Phase = "Starting the new version"
		case "watching":
			v.Phase, v.Refresh = "Running; watching it for a few minutes to be sure", 20
		case "rolling-back":
			v.Phase = "Something was wrong; putting the old version back"
		default:
			v.Phase = "Waiting to start"
		}
	case j.Outcome == "deployed":
		v.Result = "Updated from " + j.From + " to " + j.To + "."
	case j.Outcome == "rolled-back":
		v.Bad, v.Result = true, "The update to "+j.To+" didn't work, so "+j.From+" was put back."
	case j.Outcome == "rollback-failed":
		v.Bad, v.Result = true, "The update to "+j.To+" didn't work, and putting "+j.From+" back failed too. Look at the Deployment."
	default:
		v.Bad, v.Result = true, "The update to "+j.To+" didn't start. Nothing was changed."
	}
	return v
}

// updateCommand fills in the version. It is shown to be copied, so anything
// that isn't plainly a version stays out of it.
func (h *Handler) updateCommand(version string) string {
	if !releaseVersion.MatchString(version) {
		version = "VERSION"
	}
	return strings.ReplaceAll(h.Config.UpdateCommand, "{version}", version)
}

func (h *Handler) updatePage(w http.ResponseWriter, r *http.Request, rc *reqCtx) {
	if !rc.User.IsAdmin || h.Updater == nil {
		http.NotFound(w, r)
		return
	}
	p := h.page(rc, "Update")
	h.renderUpdate(w, r, http.StatusOK, p)
}

func (h *Handler) renderUpdate(w http.ResponseWriter, r *http.Request, status int, p page) {
	p.Update = h.updateView(r.Context(), 8*time.Second)
	p.Refresh = p.Update.Refresh
	h.render(w, status, "update", p)
}

func (h *Handler) updateStart(w http.ResponseWriter, r *http.Request, rc *reqCtx) {
	if !rc.User.IsAdmin || h.Updater == nil {
		http.NotFound(w, r)
		return
	}
	to := r.PostForm.Get("to")
	if !releaseVersion.MatchString(to) {
		http.Error(w, "That isn't a version.", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 18*time.Second)
	defer cancel()
	err := h.Updater.Update(ctx, to)
	if err != nil {
		h.Log.Warn("update not started", "user", rc.User.ID, "to", to, "err", err)
		p := h.page(rc, "Update")
		var no *updater.Refused
		if errors.As(err, &no) {
			p.Error = "Not updating: " + no.Msg + "."
			h.renderUpdate(w, r, http.StatusConflict, p)
			return
		}
		p.Error = "The updater didn't answer. Details are in the service's log."
		h.renderUpdate(w, r, http.StatusBadGateway, p)
		return
	}
	h.Log.Info("update started", "user", rc.User.ID, "to", to)
	http.Redirect(w, r, "/settings/update", http.StatusSeeOther)
}
