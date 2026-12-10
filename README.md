# capture

Say a thought to Siri and find it as a tidy task in [Vikunja](https://vikunja.io),
sorted by a language model running on your own computer.

```
"Hey Siri, Capture"  →  "remind me to call the dentist next week about the cleaning"
                     →  Vikunja: "Call the dentist about the cleaning", project Health, due Monday
```

> **Status: early.** Captures reach the Vikunja Inbox and a fast model sorts
> them. The overnight pass is next (see [Roadmap](#roadmap)).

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
4. *(Coming)* Overnight, a large model goes over the day's captures again.

The model picks projects by their **Vikunja descriptions**: write a line or
two in each project's description saying what belongs there (and what
doesn't). A project called "Daily" (`CAPTURE_TODAY_PROJECT`) collects small
to-dos due today.

Nothing you changed is overwritten: if you edit a task before the model
finishes, its suggestion is added as a comment instead.

The input form decides which model goes first: a quick dictation gets the
fast model now and the large one overnight; a long brain dump (over 120
words), or one that starts with "think about", "plan" or "break down", goes
straight to the large model, which runs at night. So does a capture the fast
model wasn't sure about.

### Two listeners

| Listener | Port | Serves | Expose |
|---|---|---|---|
| intake | 8081 | `POST /api/capture` only | to the internet (e.g. Tailscale Funnel), so the phone needs no VPN |
| web | 8080 | health; later the status page and settings | LAN / VPN only |

See [SECURITY.md](SECURITY.md).

## Run it

It needs Postgres and a Vikunja instance. On Kubernetes (built for a
single-node k3s with a local registry):

```sh
cp deploy/k8s/secrets.example.yaml /tmp/secrets.yaml   # fill in, apply, delete
kubectl apply -f deploy/k8s/base/namespace.yaml && kubectl apply -f /tmp/secrets.yaml
deploy/k8s-update.sh            # or --overlay <your overlay>
```

Then, inside the pod (`kubectl -n capture exec -it deploy/capture -- /capture …`):

```sh
capture user-add alex --admin
capture vikunja-token alex           # paste a Vikunja API token; it's checked, then stored sealed
capture projects alex                # optional: pick an Inbox project
capture inbox-project alex 12        # (otherwise your project called "Inbox" is used)
capture device-add alex iphone       # prints the phone's token, once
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

## Develop

```sh
docker run -d --name capture-pg -e POSTGRES_USER=ci -e POSTGRES_PASSWORD=ci -e POSTGRES_DB=ci -p 127.0.0.1:55432:5432 postgres:17-alpine
export TEST_DATABASE_URL=postgres://ci:ci@127.0.0.1:55432/ci?sslmode=disable
go test -p 1 ./...
```

Tests that need the database skip without `TEST_DATABASE_URL`, and refuse to
run against a database whose name doesn't contain `test` (or is `ci`).

## Roadmap

- [x] Intake, device tokens, raw capture into the Vikunja Inbox, retries
- [x] Evaluation set and harness to choose the models by measurement (`capture eval`)
- [x] Fast pass (local model via model-hub's queue), escalation rules
- [ ] Overnight pass with the large model; edits made by people are respected
- [ ] Web form for long text ("think hard"), status and settings page
- [ ] Wake-on-LAN for the model machine; a desk-display card to start a missed night's run

## License

MIT
