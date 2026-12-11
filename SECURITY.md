# Security

## What is exposed

Only the **intake** listener is meant to be reachable from the internet. It
serves two endpoints, each for one kind of token:

| Endpoint | Token scope | A stolen token can |
|---|---|---|
| `POST /api/capture` | `capture` | add text to its owner's Vikunja Inbox |
| `GET /api/agenda` | `widget` (`device-add … --widget`) | read the titles of its owner's tasks due today or overdue, and the countdowns |

A token works on its own endpoint only: a widget token can't add tasks, and
a capture token can't read them. Everything else (health and the web page)
is on the private listener; keep it on your LAN or VPN.

Both endpoints:
- require a per-device bearer token (`cap_` + 256 random bits). Only its
  SHA-256 is stored; it is shown once, when made, and can be revoked
  (`capture device-revoke`); `capture devices` shows each token's scope and
  when it was last used;
- are rate limited per token and overall;
- answer with fixed messages, never error details.

The capture endpoint accepts a JSON body of at most 4 KB and text of at most
2,000 characters, and refuses unknown fields. The agenda returns titles,
project names, due dates and priorities, never descriptions.

The Scriptable widget keeps its token in the iPhone Keychain, not in the
script, so sharing the script shares no secret.

### The daily notification

It goes through ntfy.sh, where the **topic name is the only protection**:
whoever knows it can read and send messages on it. So the topic is random
(about 124 bits), stored sealed like the Vikunja token, shown once, never
logged, and only counts are sent ("3 due today · 1 overdue"), never task
names. Replace it with `capture ntfy-topic` if it leaks; turn it off with
`capture ntfy-topic <you> off`. The service's only internet access is HTTPS
for this (see the network policy).

### The web page (private listener)

- **Sign-in** is a password per person, hashed with argon2id (64 MiB, 3
  passes), at least 12 characters. It's set with `capture set-password`
  (asked for twice, hidden) or changed on the page (which needs the current
  one). A wrong username takes as long as a wrong password. Sign-in is rate
  limited per person (5, then one a minute) and overall.
- **Sessions** are 256-bit random tokens in a `__Host-` cookie (`Secure`,
  `HttpOnly`, `SameSite=Strict`); only their SHA-256 is stored. A session
  ends 30 days after sign-in, after 7 days unused, on sign-out, and for every
  device when the password changes or is removed (`set-password <you> off`).
- **Forms**: every POST needs the session's CSRF token and is refused if its
  `Origin`/`Referer` names another site. Pages carry a Content Security Policy
  with no scripts at all (the page uses none), no framing, and `no-store`.
- **Isolation**: each person sees and acts on only their own captures,
  devices and settings; asking for someone else's gets 404.
- Device tokens and the ntfy topic made on the page are shown once, on the
  reply to the form that made them, and are never stored in plain text.

## Secrets

- Each person's Vikunja API token is stored sealed (AES-256-GCM) with a
  master key from `CAPTURE_MASTER_KEYS`, bound to that person's record. Give
  the token only the permissions the service needs (tasks, projects, labels,
  task comments, task relations).
- The service connects to Postgres as an owner of its own database only, never
  as the superuser.
- `capture vikunja-token` reads the token from standard input, so it never
  appears in a command line or shell history.

## Reporting

Please open a private security advisory on this repository rather than a
public issue.
