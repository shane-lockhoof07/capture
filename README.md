# capture

Say a thought to Siri and find it as a tidy task in [Vikunja](https://vikunja.io),
sorted by a language model running on your own computer.

```
"Hey Siri, Capture"  →  "remind me to call the dentist next week about the cleaning"
                     →  Vikunja: "Call the dentist about the cleaning", project Health, due Monday
```

> **Status: early.** Captures reach the Vikunja Inbox, a fast model sorts
> them within seconds, and a large model checks them overnight (see
> [Roadmap](#roadmap)).

## How it works

1. An iPhone Shortcut dictates the text and posts it to `POST /api/capture`
   with the phone's own token.
2. The service stores the text, then creates the task in your Vikunja
   **Inbox** straight away, before any model is involved, so nothing is lost
   when the model's computer is asleep.
3. A small, fast model tidies the task within seconds: title, project, due
   date, priority, and subtasks as a checklist. A capture holding several
   unrelated things becomes several tasks. The model calls go through
   [model-hub](https://github.com/shane-lockhoof07/model-hub)'s GPU queue.
4. Overnight (model-hub runs large models 23:00-06:00), a large model sorts
   each of the day's captures again and corrects the task where it
   disagrees. Where it agrees, the task isn't touched
   (`CAPTURE_NIGHTLY_CHECK=off` turns this off).

The model picks projects by their **Vikunja descriptions**: write a line or
two in each project's description saying what belongs there (and what
doesn't). A project called "Today" (`CAPTURE_TODAY_PROJECT`) collects small
to-dos due today.

Nothing you changed is overwritten: if you edit a task before a model
finishes, its suggestion is added as a comment instead, and only if it
differs from what you made it. Tasks you've completed or deleted are left
alone.

The input form decides which model goes first: a quick dictation gets the
fast model now and the large one overnight; a long brain dump (over 120
words), or one that starts with "think about", "plan" or "break down", goes
straight to the large model, which runs at night. So does a capture the fast
model wasn't sure about.

### Two listeners

| Listener | Port | Serves | Expose |
|---|---|---|---|
| intake | 8081 | `POST /api/capture` (capture tokens), `GET /api/agenda` (widget tokens) | to the internet (e.g. Tailscale Funnel), so the phone needs no VPN |
| web | 8080 | the web page (below) and health | LAN / VPN only, over HTTPS (e.g. Tailscale Serve) |

See [SECURITY.md](SECURITY.md).

### The web page

On the private listener, after signing in (`capture set-password <you>` sets
the password; it's asked for, hidden):

- **Capture**: a box for typing or pasting anything, up to 20,000 characters
  (the phone's limit is 2,000). Tick **Think hard** to skip the fast model:
  the large one sorts it at night.
- **Recent captures**: where each one is (waiting for Vikunja, sorted by
  which model, waiting for tonight's check, given up and why), a link to its
  task(s), and buttons to try Vikunja again, sort again now, or queue it for
  the large model.
- **Settings**: make and revoke device tokens (shown once), turn the daily
  notification on or off, replace its topic, send a test, pick its time;
  change your password. Which models run is shown; it's set on the server.
- **Version** (admins, in Settings): which version runs and, with
  [app-updater](https://github.com/shane-lockhoof07/updater) set up, whether there is a
  newer one and a button to install it. It backs up first and puts the old version back
  if the new one isn't healthy. `capture set-admin <you> on` makes someone an admin.

The button needs `CAPTURE_UPDATER_URL` and `CAPTURE_UPDATER_TOKEN`, and works on
Kubernetes for now. `CAPTURE_UPDATE_COMMAND` (optional, `{version}` is filled in) is shown
when an update has to be done by hand.

The session cookie is `Secure`, so the page needs HTTPS: put it behind a TLS
proxy (the homelab uses Tailscale Serve).

## Try it

A demo with made-up data: no Vikunja, no model, nothing sent anywhere.

```sh
docker compose -f compose.demo.yaml up --build
```

Open <http://localhost:8080> and sign in as `demo` / `demo-password`. It is gone after
`docker compose -f compose.demo.yaml down`.

## Run it

It needs a [Vikunja](https://vikunja.io/docs/installing/) instance you already run.

### Docker Compose

On any machine with Docker. Postgres is included:

```sh
git clone https://github.com/shane-lockhoof07/capture.git && cd capture
cp .env.example .env            # fill it in; each setting says how
docker compose up -d
```

Then [set up a person](#set-up-a-person). The web page is at
http://localhost:8080. Both ports listen on this machine only, so put an HTTPS
proxy in front to reach them from a phone.

**Update:** set `CAPTURE_VERSION` in `.env` to a
[release](https://github.com/shane-lockhoof07/capture/releases), back up, then
`git pull && docker compose pull && docker compose up -d`. Going back to an older
image doesn't undo database changes; restore the backup for that.

**Back up** the database, and keep a copy of `.env` (it holds the master key):

```sh
docker compose exec -T postgres pg_dump -U capture -d capture -Fc > capture.dump
```

To run the code you have checked out instead of a release:
`docker compose up -d --build`.

### Kubernetes

Built for a single-node k3s; it includes Postgres and a nightly dump:

```sh
cp deploy/k8s/secrets.example.yaml /tmp/secrets.yaml   # fill in, apply, delete
kubectl apply -f deploy/k8s/base/namespace.yaml && kubectl apply -f /tmp/secrets.yaml
deploy/k8s-update.sh --version v1.2.0   # a release; or also --overlay <your overlay>
```

**Update** with the button in Settings (see [app-updater](https://github.com/shane-lockhoof07/updater)),
or by hand: make a backup, check out the new version, and run the script with it.

```sh
kubectl -n capture create job --from=cronjob/db-backup before-update
git fetch --tags && git checkout v1.3.0
deploy/k8s-update.sh --version v1.3.0
```

Without `--version` the script applies the manifests and keeps the version that runs.

### Set up a person

Run these inside the container: `docker compose exec capture /capture …`, or
`kubectl -n capture exec -it deploy/capture -- /capture …`.

```sh
capture user-add alex --admin
capture vikunja-token alex           # paste a Vikunja API token; it's checked, then stored sealed
capture projects alex                # optional: pick an Inbox project
capture inbox-project alex 12        # (otherwise your project called "Inbox" is used)
capture device-add alex iphone       # prints the phone's token, once
capture set-password alex            # for the web page (asked for, hidden)
```

The Vikunja API token (Vikunja → Settings → API Tokens) needs: tasks,
projects, labels, task comments and task relations.

### The Siri Shortcut

In the Shortcuts app, a new shortcut named **Capture**:

1. **Dictate Text**
2. **Get Contents of URL**: `https://<your intake address>/api/capture`, method
   POST, header `Authorization: Bearer <device token>`, request body JSON:
   `text` = *Dictated Text*, `route` = `siri`
3. **Get Dictionary Value**: `message` from *Contents of URL*
4. **Speak Text**: *Dictionary Value*

"Hey Siri, Capture" now runs it.

### From an Alexa: the Atlas skill

"Alexa, ask Atlas to write down call the dentist tomorrow" sends the note to
capture like the Shortcut does, with route `alexa`. Alexa Voice ID can pick
whose Inbox it goes to. A private skill plus a small AWS Lambda function; set-up
in [integrations/alexa](integrations/alexa/README.md).

### On the iPhone: widgets, a typed "Add Task", a daily notification

**Widgets** ([phone/capture-widgets.js](phone/capture-widgets.js), for the
free [Scriptable](https://scriptable.app) app): a task widget (everything due
today or overdue, across all projects, with a **+** that opens "Add Task")
and a countdown widget (the tasks of your **Countdowns** project, each an
event on its due date, shown as "2W 3D").

1. Make a widget token, which can only read: `capture device-add <you> iphone-widget --widget`.
2. In Scriptable, a new script with the file's contents; run it once and
   enter your intake address and the token (they go into the iPhone Keychain).
3. Add Scriptable widgets to the home screen, choose the script, and set the
   Parameter to `tasks` (any size; on the small one a tap anywhere opens Add Task) or `countdowns`.

**Add Task** (what the + opens), a shortcut named exactly that:

1. **Ask for Input**: Text, prompt "New task"
2. **Get Contents of URL**: as in the Siri Shortcut, with `text` = *Provided Input*, `route` = `widget`
3. **Show Notification**: *Contents of URL*

Typed tasks are sorted by the model like spoken ones.

**Daily notification** at 07:00 (`CAPTURE_DIGEST_AT`) through
[ntfy](https://ntfy.sh): "3 due today · 1 overdue", only counts, nothing on a
day with neither. `capture ntfy-topic <you>` makes a random topic and shows it
once; subscribe to it in the ntfy app. `capture ntfy-test <you>` sends one now.

## Develop

```sh
docker run -d --name capture-pg -e POSTGRES_USER=ci -e POSTGRES_PASSWORD=ci -e POSTGRES_DB=ci -p 127.0.0.1:55432:5432 postgres:17-alpine
export TEST_DATABASE_URL=postgres://ci:ci@127.0.0.1:55432/ci?sslmode=disable
go test -p 1 ./...
```

Tests that need the database skip without `TEST_DATABASE_URL`, and refuse to
run against a database whose name doesn't contain `test` (or is `ci`).

## Release

```sh
git tag -a v1.2.3 -m "v1.2.3" && git push origin v1.2.3     # a commit on main
```

The tag runs CI, publishes `ghcr.io/shane-lockhoof07/capture:v1.2.3` for amd64 and
arm64, and creates the GitHub release. `capture version`, the startup log and the
settings page show what is running; builds that aren't releases say `dev`.

Each release carries an `update.json`: the image by digest, whether the database
changes, and whether more than the image changed (manifests, settings, `compose.yaml`),
in which case follow the release notes instead of only swapping the image.

## Roadmap

- [x] Intake, device tokens, raw capture into the Vikunja Inbox, retries
- [x] Evaluation set and harness to choose the models by measurement (`capture eval`)
- [x] Fast pass (local model via model-hub's queue), escalation rules
- [x] iPhone widgets (today and overdue, countdowns) and a daily ntfy notification
- [x] Overnight pass with the large model; edits made by people are respected
- [x] Web form for long text ("think hard"), status and settings page
- [x] Wake-on-LAN for the model machine (through model-hub)
- [x] Alexa skill "Atlas" (private skill + Lambda; Voice ID picks the Inbox)

## License

MIT
