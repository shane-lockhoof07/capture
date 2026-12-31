// capture: say a thought to Siri, find it as a task in Vikunja.
//
// Settings (environment):
//
//	CAPTURE_DATABASE_URL   postgres://user:pass@host:5432/db?sslmode=disable   (required)
//	CAPTURE_MASTER_KEYS    "1:<base64 32 bytes>"; seals Vikunja tokens (`capture new-master-key`)
//	CAPTURE_VIKUNJA_URL    Vikunja's base URL as this service reaches it (required for serve)
//	CAPTURE_WEB_ADDR       private listener: the web page and health     (default :8080)
//	CAPTURE_INTAKE_ADDR    public listener: POST /api/capture only       (default :8081)
//	TZ                     time zone for "captured at" lines (default: the system's)
//	MODELHUB_URL           model-hub, for the model lane and `eval` (e.g. http://10.43.77.79:8080)
//	MODELHUB_TOKEN         capture's app token there; with MODELHUB_URL, turns on the model pass
//	CAPTURE_FAST_MODEL     the fast lane's model                         (default qwen3.5:9b)
//	CAPTURE_STRONG_MODEL   the strong lane's model, "+think" to think    (default qwen3.5:35b)
//	CAPTURE_TODAY_PROJECT  the project for to-dos due today              (default Today)
//	CAPTURE_NIGHTLY_CHECK  "off": the strong model only gets unsure captures (default on)
//	CAPTURE_COUNTDOWN_PROJECT  the project whose tasks are countdowns    (default Countdowns)
//	CAPTURE_NTFY_URL       ntfy server for the daily notification        (default https://ntfy.sh)
//	CAPTURE_DIGEST_AT      when the daily notification goes out, HH:MM   (default 07:00; each person can change theirs)
//	CAPTURE_UPDATER_URL    app-updater, for the Update button in the settings (with CAPTURE_UPDATER_TOKEN)
//	CAPTURE_UPDATER_TOKEN  capture's token there
//	CAPTURE_UPDATE_COMMAND how to update this install by hand, shown to admins; {version} is filled in
//	CAPTURE_DEMO           "true": made-up data in an empty database, nothing sent anywhere (compose.demo.yaml)
//	CAPTURE_VIKUNJA_LINK   what tapping the notification opens (e.g. Vikunja's address on the phone)
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"capture/internal/agenda"
	"capture/internal/crypto"
	"capture/internal/demo"
	"capture/internal/evalrun"
	"capture/internal/inbox"
	"capture/internal/intake"
	"capture/internal/modelhub"
	"capture/internal/notify"
	"capture/internal/sortlane"
	"capture/internal/store"
	"capture/internal/updater"
	"capture/internal/vikunja"
	"capture/internal/web"
)

// version is set by the release build (-ldflags "-X main.version=v1.2.3").
// Anything built another way says "dev".
var version = "dev"

const usage = `capture: voice notes into Vikunja

  capture serve                                 run the service
  capture migrate                               apply database migrations and exit
  capture new-master-key                        print a key for CAPTURE_MASTER_KEYS
  capture version                               print the version
  capture user-add <username> [--admin] [--name "Display Name"]
  capture users
  capture set-admin <username> <on|off>         admins can update capture from the settings page
  capture set-password <username> [off]         set the password for the web page (asked for, hidden); off: no web sign-in
  capture vikunja-token <username>              read the person's Vikunja API token from stdin, check it, save it sealed
  capture inbox-project <username> <id|auto>    where raw captures land (auto: the project called "Inbox")
  capture projects <username>                   list the person's Vikunja projects (ids for inbox-project)
  capture device-add <username> <device-name> [--widget]
                                                make a device token (shown once); --widget: one that can
                                                only read the agenda, for the phone's widgets
  capture agenda <username>                     print what the widgets show (today, overdue, countdowns)
  capture ntfy-topic <username> [off]           make the daily notification's ntfy topic (shown once)
  capture ntfy-test <username>                  send today's notification now
  capture devices <username>
  capture device-revoke <username> <device-name>
  capture eval -models a,b[+think] [-cases file]  sort sample captures with each model (via model-hub) and score them
`

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cmd, args := os.Args[1], os.Args[2:]
	if cmd == "new-master-key" {
		fmt.Println("1:" + crypto.NewKey())
		return
	}
	if cmd == "version" {
		fmt.Println(version)
		return
	}
	if cmd == "eval" {
		if err := runEval(ctx, args); err != nil {
			fail(err)
		}
		return
	}
	if cmd == "help" || cmd == "-h" || cmd == "--help" {
		fmt.Print(usage)
		return
	}

	st, err := store.Open(ctx, mustEnv("CAPTURE_DATABASE_URL"))
	if err != nil {
		fail(err)
	}
	defer st.Close()

	switch cmd {
	case "migrate":
		fmt.Println("schema up to date")
	case "serve":
		err = serve(ctx, log, st)
	case "user-add":
		err = userAdd(ctx, st, args)
	case "users":
		err = users(ctx, st)
	case "set-admin":
		err = setAdmin(ctx, st, args)
	case "set-password":
		err = setPassword(ctx, st, args)
	case "vikunja-token":
		err = vikunjaToken(ctx, st, args)
	case "inbox-project":
		err = inboxProject(ctx, st, args)
	case "projects":
		err = projects(ctx, st, args)
	case "agenda":
		err = showAgenda(ctx, st, args)
	case "ntfy-topic":
		err = ntfyTopic(ctx, st, args)
	case "ntfy-test":
		err = ntfyTest(ctx, st, args)
	case "device-add":
		err = deviceAdd(ctx, st, args)
	case "devices":
		err = devices(ctx, st, args)
	case "device-revoke":
		err = deviceRevoke(ctx, st, args)
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fail(err)
	}
}

func serve(ctx context.Context, log *slog.Logger, st *store.Store) error {
	log.Info("capture", "version", version)
	demoMode := os.Getenv("CAPTURE_DEMO") == "true"
	var keys *crypto.Keyring
	var vikunjaURL string
	if demoMode {
		// A key for this run only: it seals nothing but the demo's own token.
		var err error
		if keys, err = crypto.Parse("1:" + crypto.NewKey()); err != nil {
			return err
		}
		if vikunjaURL, err = demo.Start(ctx); err != nil {
			return err
		}
	} else {
		keys, vikunjaURL = mustKeys(), mustEnv("CAPTURE_VIKUNJA_URL")
	}
	if !keys.Configured() {
		return crypto.ErrNoKey
	}
	d := &inbox.Deliverer{
		Store:   st,
		Vikunja: vikunja.New(vikunjaURL),
		Keys:    keys,
		Log:     log,
	}
	wcfg := web.Config{
		Version:       version,
		DigestDefault: env("CAPTURE_DIGEST_AT", "07:00"),
		VikunjaLink:   os.Getenv("CAPTURE_VIKUNJA_LINK"),
		UpdateCommand: os.Getenv("CAPTURE_UPDATE_COMMAND"),
	}
	var kick func()
	if demoMode {
		cfg := sortlane.DefaultConfig()
		if err := demo.Seed(ctx, st, keys, cfg.FastModel, cfg.StrongModel, time.Now()); err != nil {
			return err
		}
		// The page as with a model, though none runs.
		wcfg.Demo, wcfg.VikunjaLink = true, ""
		wcfg.ModelPass, wcfg.FastModel, wcfg.StrongModel, wcfg.NightlyCheck = true, cfg.FastModel, cfg.StrongModel, cfg.NightlyCheck
		log.Warn("demo mode: made-up data, nothing is sent anywhere")
	} else if os.Getenv("MODELHUB_URL") != "" && os.Getenv("MODELHUB_TOKEN") != "" {
		cfg := sortlane.DefaultConfig()
		cfg.FastModel = env("CAPTURE_FAST_MODEL", cfg.FastModel)
		cfg.StrongModel = env("CAPTURE_STRONG_MODEL", cfg.StrongModel)
		cfg.TodayProject = env("CAPTURE_TODAY_PROJECT", cfg.TodayProject)
		cfg.NightlyCheck = env("CAPTURE_NIGHTLY_CHECK", "on") != "off"
		sw := &sortlane.Worker{
			Store:   st,
			Hub:     modelhub.New(os.Getenv("MODELHUB_URL"), os.Getenv("MODELHUB_TOKEN")),
			Vikunja: d.Vikunja.(*vikunja.Client),
			Keys:    keys,
			Log:     log,
			Config:  cfg,
		}
		d.Inboxed = sw.Queue
		kick = sw.Kick
		wcfg.ModelPass, wcfg.FastModel, wcfg.StrongModel, wcfg.NightlyCheck = true, cfg.FastModel, cfg.StrongModel, cfg.NightlyCheck
		go sw.Run(ctx, 15*time.Second)
		log.Info("model pass on", "fast", cfg.FastModel, "strong", cfg.StrongModel, "nightly_check", cfg.NightlyCheck)
	} else {
		log.Info("model pass off: MODELHUB_URL / MODELHUB_TOKEN not set; captures stay as said")
	}
	if !demoMode { // the demo keeps one capture waiting, to show it
		go d.RetryLoop(ctx, time.Minute)
	}

	vk := d.Vikunja.(*vikunja.Client)
	agendaFor := func(ctx context.Context, userID int64) (agenda.Agenda, error) {
		u, err := st.UserByID(ctx, userID)
		if err != nil {
			return agenda.Agenda{}, err
		}
		token, err := userToken(keys, u)
		if err != nil {
			return agenda.Agenda{}, err
		}
		return agenda.Build(ctx, vk, token, time.Now(), env("CAPTURE_COUNTDOWN_PROJECT", "Countdowns"))
	}
	if !demoMode {
		go dailyNotice(ctx, log, st, keys, agendaFor)
	}

	in := &intake.Handler{
		Store:   st,
		Deliver: d.Deliver,
		// A person dictating: ten in a row, then one every two minutes.
		PerDevice: intake.NewLimiter(10, 2*time.Minute),
		// Everyone together: thirty in a row, then two a minute.
		Global: intake.NewLimiter(30, 30*time.Second),
		Log:    log,
		Agenda: func(ctx context.Context, userID int64) (any, error) { return agendaFor(ctx, userID) },
		// Widgets refresh every 15 minutes or so; opening them a lot adds a few.
		Widgets: intake.NewLimiter(20, 2*time.Minute),
	}

	health := func(w http.ResponseWriter, r *http.Request) {
		c, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := st.Ping(c); err != nil {
			http.Error(w, "database unreachable", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	}
	nt := notify.New(env("CAPTURE_NTFY_URL", "https://ntfy.sh"))
	page := &web.Handler{
		Store:   st,
		Deliver: d.Deliver,
		Kick:    kick,
		NewNtfyTopic: func(ctx context.Context, userID int64) (string, error) {
			topic := notify.NewTopic()
			sealed, err := keys.Seal(ntfyContext(userID), topic)
			if err != nil {
				return "", err
			}
			return topic, st.SetNtfyTopic(ctx, userID, sealed)
		},
		NtfyTest: func(ctx context.Context, userID int64) (string, error) {
			if demoMode {
				return "", errors.New("the demo sends no notifications")
			}
			u, err := st.UserByID(ctx, userID)
			if err != nil {
				return "", err
			}
			if u.NtfySealed == "" {
				return "", errors.New("no ntfy topic")
			}
			topic, err := keys.Open(ntfyContext(u.ID), u.NtfySealed)
			if err != nil {
				return "", err
			}
			a, err := agendaFor(ctx, u.ID)
			if err != nil {
				return "", err
			}
			msg := a.Summary()
			if msg == "" {
				msg = "Nothing due today, nothing overdue."
			}
			return msg, nt.Send(ctx, topic, "Today", msg, wcfg.VikunjaLink)
		},
		Log:    log,
		Config: wcfg,
		// Sign-in: five tries per person, then one a minute; twenty in all,
		// then one every ten seconds.
		PerUser: intake.NewLimiter(5, time.Minute),
		Global:  intake.NewLimiter(20, 10*time.Second),
	}

	if u, t := os.Getenv("CAPTURE_UPDATER_URL"), os.Getenv("CAPTURE_UPDATER_TOKEN"); u != "" && t != "" && !demoMode {
		page.Updater = updater.New(u, t)
		log.Info("update button on", "updater", u)
	}

	servers := []*http.Server{
		newServer(env("CAPTURE_WEB_ADDR", ":8080"), page.Mux(health)),
		newServer(env("CAPTURE_INTAKE_ADDR", ":8081"), in.Mux()),
	}
	errc := make(chan error, len(servers))
	for _, s := range servers {
		go func(s *http.Server) {
			log.Info("listening", "addr", s.Addr)
			if err := s.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errc <- err
			}
		}(s)
	}
	select {
	case <-ctx.Done():
	case err := <-errc:
		return err
	}
	sctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for _, s := range servers {
		_ = s.Shutdown(sctx)
	}
	return nil
}

func newServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
}

// ---- admin commands

func setAdmin(ctx context.Context, st *store.Store, args []string) error {
	if len(args) != 2 || (args[1] != "on" && args[1] != "off") {
		return errors.New("usage: capture set-admin <username> <on|off>")
	}
	if err := st.SetAdmin(ctx, args[0], args[1] == "on"); err != nil {
		return err
	}
	fmt.Printf("admin %s for %s\n", args[1], args[0])
	return nil
}

func userAdd(ctx context.Context, st *store.Store, args []string) error {
	fs := flag.NewFlagSet("user-add", flag.ExitOnError)
	admin := fs.Bool("admin", false, "may manage other users")
	name := fs.String("name", "", "display name")
	if len(args) < 1 {
		return errors.New("usage: capture user-add <username> [--admin] [--name ...]")
	}
	username := args[0]
	_ = fs.Parse(args[1:])
	id, err := st.CreateUser(ctx, username, *name, *admin)
	if err != nil {
		return err
	}
	fmt.Printf("user %q created (id %d)\nnext: capture vikunja-token %s\n", username, id, username)
	return nil
}

func users(ctx context.Context, st *store.Store) error {
	us, err := st.Users(ctx)
	if err != nil {
		return err
	}
	for _, u := range us {
		tok := "no Vikunja token"
		if u.TokenSealed != "" {
			tok = "Vikunja token saved"
		}
		inbox := "auto (\"Inbox\")"
		if u.InboxProjectID > 0 {
			inbox = fmt.Sprintf("project %d", u.InboxProjectID)
		}
		pw := "no web password"
		if u.HasPassword {
			pw = "web password set"
		}
		fmt.Printf("%-4d %-16s admin=%-5v active=%-5v %s, %s, inbox: %s\n", u.ID, u.Username, u.IsAdmin, u.Active, tok, pw, inbox)
	}
	return nil
}

// vikunjaToken reads the token from stdin (hidden when typed), so it never
// appears in a command line, shell history or process list.
func vikunjaToken(ctx context.Context, st *store.Store, args []string) error {
	u, err := oneUser(ctx, st, args, "capture vikunja-token <username>")
	if err != nil {
		return err
	}
	keys := mustKeys()
	if !keys.Configured() {
		return crypto.ErrNoKey
	}
	var token string
	if term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprint(os.Stderr, "Vikunja API token (input hidden): ")
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return err
		}
		token = string(b)
	} else {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && line == "" {
			return err
		}
		token = line
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return errors.New("no token given")
	}
	vk := vikunja.New(mustEnv("CAPTURE_VIKUNJA_URL"))
	// An API token can't read /api/v1/user, so listing projects is the check.
	ps, err := vk.Projects(ctx, token)
	if err != nil {
		return fmt.Errorf("checking the token with Vikunja: %w", err)
	}
	sealed, err := keys.Seal(inbox.TokenContext(u.ID), token)
	if err != nil {
		return err
	}
	if err := st.SetVikunjaToken(ctx, u.ID, sealed); err != nil {
		return err
	}
	fmt.Printf("saved: token …%s works and sees %d project(s)\n", crypto.Last4(token), len(ps))
	if u.InboxProjectID != 0 {
		fmt.Printf("captures go to project %d (change with `capture inbox-project`)\n", u.InboxProjectID)
		return nil
	}
	if id := inbox.FindInbox(ps); id != 0 {
		if err := st.SetInboxProject(ctx, u.ID, id); err != nil {
			return err
		}
		fmt.Printf("captures go to your \"Inbox\" project (%d)\n", id)
		return nil
	}
	fmt.Println("no project called \"Inbox\": list them with `capture projects` and pick one with `capture inbox-project`")
	return nil
}

func inboxProject(ctx context.Context, st *store.Store, args []string) error {
	if len(args) != 2 {
		return errors.New("usage: capture inbox-project <username> <project-id|auto>")
	}
	u, err := st.UserByUsername(ctx, args[0])
	if err != nil {
		return fmt.Errorf("user %q: %w", args[0], err)
	}
	var id int64
	if args[1] != "auto" {
		if id, err = strconv.ParseInt(args[1], 10, 64); err != nil || id <= 0 {
			return errors.New("project id must be a positive number, or 'auto'")
		}
	}
	return st.SetInboxProject(ctx, u.ID, id)
}

func projects(ctx context.Context, st *store.Store, args []string) error {
	u, err := oneUser(ctx, st, args, "capture projects <username>")
	if err != nil {
		return err
	}
	if u.TokenSealed == "" {
		return inbox.ErrNoToken
	}
	token, err := mustKeys().Open(inbox.TokenContext(u.ID), u.TokenSealed)
	if err != nil {
		return err
	}
	ps, err := vikunja.New(mustEnv("CAPTURE_VIKUNJA_URL")).Projects(ctx, token)
	if err != nil {
		return err
	}
	for _, p := range ps {
		if p.ID > 0 && !p.IsArchived { // negative ids are Vikunja's saved filters
			fmt.Printf("%6d  %s\n", p.ID, p.Title)
		}
	}
	return nil
}

func deviceAdd(ctx context.Context, st *store.Store, args []string) error {
	scope := store.ScopeCapture
	if len(args) == 3 && args[2] == "--widget" {
		scope, args = store.ScopeWidget, args[:2]
	}
	if len(args) != 2 {
		return errors.New("usage: capture device-add <username> <device-name> [--widget]")
	}
	u, err := st.UserByUsername(ctx, args[0])
	if err != nil {
		return fmt.Errorf("user %q: %w", args[0], err)
	}
	token, hash, hint := intake.NewToken()
	if _, err := st.CreateDevice(ctx, u.ID, args[1], scope, hash, hint); err != nil {
		return err
	}
	what := "It can only post captures."
	if scope == store.ScopeWidget {
		what = "It can only read the agenda (today's and overdue tasks, countdowns)."
	}
	fmt.Fprintf(os.Stderr, "device %q added for %s. %s Its token, shown only this once:\n", args[1], u.Username, what)
	fmt.Println(token)
	return nil
}

func devices(ctx context.Context, st *store.Store, args []string) error {
	u, err := oneUser(ctx, st, args, "capture devices <username>")
	if err != nil {
		return err
	}
	ds, err := st.Devices(ctx, u.ID)
	if err != nil {
		return err
	}
	for _, d := range ds {
		state := "active"
		if d.RevokedAt != nil {
			state = "revoked " + d.RevokedAt.Format("2006-01-02")
		}
		last := "never used"
		if d.LastUsedAt != nil {
			last = "last used " + d.LastUsedAt.Format("2006-01-02 15:04")
		}
		fmt.Printf("%-20s %-8s …%s  %s, %s\n", d.Name, d.Scope, d.Hint, state, last)
	}
	return nil
}

func deviceRevoke(ctx context.Context, st *store.Store, args []string) error {
	if len(args) != 2 {
		return errors.New("usage: capture device-revoke <username> <device-name>")
	}
	u, err := st.UserByUsername(ctx, args[0])
	if err != nil {
		return fmt.Errorf("user %q: %w", args[0], err)
	}
	if err := st.RevokeDevice(ctx, u.ID, args[1]); err != nil {
		return fmt.Errorf("no active device %q for %s", args[1], u.Username)
	}
	fmt.Println("revoked")
	return nil
}

// ---- the phone: agenda and the daily notification

func userToken(keys *crypto.Keyring, u store.User) (string, error) {
	if u.TokenSealed == "" {
		return "", inbox.ErrNoToken
	}
	return keys.Open(inbox.TokenContext(u.ID), u.TokenSealed)
}

func ntfyContext(userID int64) string { return fmt.Sprintf("user:%d:ntfy_topic", userID) }

func cliAgenda(ctx context.Context, st *store.Store, u store.User) (agenda.Agenda, error) {
	token, err := userToken(mustKeys(), u)
	if err != nil {
		return agenda.Agenda{}, err
	}
	vk := vikunja.New(mustEnv("CAPTURE_VIKUNJA_URL"))
	return agenda.Build(ctx, vk, token, time.Now(), env("CAPTURE_COUNTDOWN_PROJECT", "Countdowns"))
}

func showAgenda(ctx context.Context, st *store.Store, args []string) error {
	u, err := oneUser(ctx, st, args, "capture agenda <username>")
	if err != nil {
		return err
	}
	a, err := cliAgenda(ctx, st, u)
	if err != nil {
		return err
	}
	fmt.Printf("%d due today, %d overdue\n", a.DueToday, a.Overdue)
	for _, t := range a.Tasks {
		mark := "today  "
		if t.Overdue {
			mark = "overdue"
		}
		fmt.Printf("  %s %s  %s  (%s)\n", mark, t.Due.Format("Mon Jan 2 15:04"), t.Title, t.Project)
	}
	fmt.Printf("%d countdowns\n", len(a.Countdowns))
	for _, c := range a.Countdowns {
		fmt.Printf("  %-7s %s  %s\n", c.Label, c.Date, c.Title)
	}
	return nil
}

// ntfyTopic makes a new random topic, saves it sealed and shows it once: it
// is the only thing protecting the notifications, so it is never logged.
func ntfyTopic(ctx context.Context, st *store.Store, args []string) error {
	off := len(args) == 2 && args[1] == "off"
	if off {
		args = args[:1]
	}
	u, err := oneUser(ctx, st, args, "capture ntfy-topic <username> [off]")
	if err != nil {
		return err
	}
	if off {
		if err := st.SetNtfyTopic(ctx, u.ID, ""); err != nil {
			return err
		}
		fmt.Println("daily notification off")
		return nil
	}
	keys := mustKeys()
	topic := notify.NewTopic()
	sealed, err := keys.Seal(ntfyContext(u.ID), topic)
	if err != nil {
		return err
	}
	if err := st.SetNtfyTopic(ctx, u.ID, sealed); err != nil {
		return err
	}
	server := env("CAPTURE_NTFY_URL", "https://ntfy.sh")
	fmt.Fprintf(os.Stderr, "In the ntfy app: + , server %s, topic below (shown only this once; a new one replaces it):\n", server)
	fmt.Println(topic)
	return nil
}

func ntfyTest(ctx context.Context, st *store.Store, args []string) error {
	u, err := oneUser(ctx, st, args, "capture ntfy-test <username>")
	if err != nil {
		return err
	}
	if u.NtfySealed == "" {
		return errors.New("no ntfy topic: run `capture ntfy-topic` first")
	}
	topic, err := mustKeys().Open(ntfyContext(u.ID), u.NtfySealed)
	if err != nil {
		return err
	}
	a, err := cliAgenda(ctx, st, u)
	if err != nil {
		return err
	}
	msg := a.Summary()
	if msg == "" {
		msg = "Nothing due today, nothing overdue."
	}
	if err := notify.New(env("CAPTURE_NTFY_URL", "https://ntfy.sh")).Send(ctx, topic, "Today", msg, os.Getenv("CAPTURE_VIKUNJA_LINK")); err != nil {
		return err
	}
	fmt.Println("sent:", msg)
	return nil
}

// dailyNotice sends each person with an ntfy topic one notification a day at
// CAPTURE_DIGEST_AT: how many tasks are due today and how many are overdue.
// Nothing is sent on a day with neither. A missed morning (the service down)
// is caught up until noon, then skipped.
func dailyNotice(ctx context.Context, log *slog.Logger, st *store.Store, keys *crypto.Keyring,
	agendaFor func(context.Context, int64) (agenda.Agenda, error)) {
	def := env("CAPTURE_DIGEST_AT", "07:00")
	if _, err := time.Parse("15:04", def); err != nil {
		log.Error("CAPTURE_DIGEST_AT must be HH:MM; daily notification off", "value", def)
		return
	}
	nt := notify.New(env("CAPTURE_NTFY_URL", "https://ntfy.sh"))
	link := os.Getenv("CAPTURE_VIKUNJA_LINK")
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		now := time.Now()
		day := now.Format("2006-01-02")
		us, err := st.Users(ctx)
		if err != nil {
			continue
		}
		for _, u := range us {
			if !u.Active || u.NtfySealed == "" || u.DigestSentOn == day || !digestDue(now, firstNonEmpty(u.DigestAt, def)) {
				continue
			}
			topic, err := keys.Open(ntfyContext(u.ID), u.NtfySealed)
			if err != nil {
				log.Error("ntfy topic won't open", "user", u.ID, "err", err)
				continue
			}
			actx, cancel := context.WithTimeout(ctx, 30*time.Second)
			a, err := agendaFor(actx, u.ID)
			if err == nil {
				if msg := a.Summary(); msg != "" {
					err = nt.Send(actx, topic, "Today", msg, link)
				}
			}
			cancel()
			if err != nil {
				log.Warn("daily notification not sent; will retry", "user", u.ID, "err", err)
				continue
			}
			if err := st.MarkDigestSent(ctx, u.ID, day); err != nil {
				log.Error("recording the daily notification", "user", u.ID, "err", err)
			}
		}
	}
}

// digestDue: from the person's time until noon (a missed morning is caught
// up until then); for a time after noon, until midnight.
func digestDue(now time.Time, at string) bool {
	hm, err := time.Parse("15:04", at)
	if err != nil {
		return false
	}
	start := time.Date(now.Year(), now.Month(), now.Day(), hm.Hour(), hm.Minute(), 0, 0, now.Location())
	return !now.Before(start) && !(now.Hour() >= 12 && start.Hour() < 12)
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// setPassword asks for the password twice, hidden, so it never appears in
// a command line or shell history.
func setPassword(ctx context.Context, st *store.Store, args []string) error {
	off := len(args) == 2 && args[1] == "off"
	if off {
		args = args[:1]
	}
	u, err := oneUser(ctx, st, args, "capture set-password <username> [off]")
	if err != nil {
		return err
	}
	if off {
		if err := st.SetPassword(ctx, u.ID, ""); err != nil {
			return err
		}
		fmt.Println("web sign-in off for", u.Username)
		return nil
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return errors.New("run this in a terminal (kubectl exec -it): the password is asked for, hidden")
	}
	read := func(prompt string) (string, error) {
		fmt.Fprint(os.Stderr, prompt)
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		return string(b), err
	}
	pw, err := read(fmt.Sprintf("New password for %s (%d+ characters, hidden): ", u.Username, web.MinPasswordLen))
	if err != nil {
		return err
	}
	again, err := read("Again: ")
	if err != nil {
		return err
	}
	if pw != again {
		return errors.New("the two passwords differ")
	}
	hash, err := web.HashPassword(ctx, pw)
	if err != nil {
		return err
	}
	if err := st.SetPassword(ctx, u.ID, hash); err != nil {
		return err
	}
	fmt.Println("password set; any web sessions were signed out")
	return nil
}

// ---- helpers

func oneUser(ctx context.Context, st *store.Store, args []string, use string) (store.User, error) {
	if len(args) != 1 {
		return store.User{}, errors.New("usage: " + use)
	}
	u, err := st.UserByUsername(ctx, args[0])
	if err != nil {
		return u, fmt.Errorf("user %q: %w", args[0], err)
	}
	return u, nil
}

func mustKeys() *crypto.Keyring {
	k, err := crypto.Parse(os.Getenv("CAPTURE_MASTER_KEYS"))
	if err != nil {
		fail(fmt.Errorf("CAPTURE_MASTER_KEYS: %w", err))
	}
	return k
}

func mustEnv(k string) string {
	v := os.Getenv(k)
	if v == "" {
		fail(fmt.Errorf("%s is not set", k))
	}
	return v
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "capture:", err)
	os.Exit(1)
}

// runEval sorts the sample captures with each model and prints a Markdown
// report; progress goes to stderr. Cases come from -cases or stdin.
func runEval(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("eval", flag.ExitOnError)
	models := fs.String("models", "", "comma-separated models; add +think to let one think")
	cases := fs.String("cases", "", "cases file (default: stdin)")
	fs.Parse(args)
	vs := evalrun.ParseVariants(*models)
	if len(vs) == 0 {
		return errors.New("usage: capture eval -models qwen3.5:4b,qwen3.5:9b [-cases cases.json]")
	}
	in := os.Stdin
	if *cases != "" {
		f, err := os.Open(*cases)
		if err != nil {
			return err
		}
		defer f.Close()
		in = f
	}
	set, err := evalrun.Load(in)
	if err != nil {
		return fmt.Errorf("cases: %w", err)
	}
	hub := modelhub.New(mustEnv("MODELHUB_URL"), mustEnv("MODELHUB_TOKEN"))
	start := time.Now()
	fmt.Fprintf(os.Stderr, "queueing %d cases x %d models\n", len(set.Cases), len(vs))
	out, err := evalrun.Run(ctx, hub, set, vs, os.Stderr)
	if err != nil {
		return err
	}
	evalrun.Report(os.Stdout, set, vs, out)
	fmt.Printf("\nRun took %s.\n", time.Since(start).Round(time.Second))
	return nil
}
