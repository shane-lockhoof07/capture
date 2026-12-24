package web

// The pages are plain HTML forms: no JavaScript, so the Content Security
// Policy can forbid scripts entirely.

const layoutHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="referrer" content="same-origin">
{{if .Refresh}}<meta http-equiv="refresh" content="{{.Refresh}};url=/settings/update">
{{end}}<title>{{.Title}} · capture</title>
<link rel="stylesheet" href="/app.css">
<link rel="icon" type="image/svg+xml" href="/favicon.svg">
<link rel="apple-touch-icon" sizes="180x180" href="/apple-touch-icon.png">
</head>
<body>
<header>
  <a class="brand" href="/">capture</a>
  {{if .User}}
  <nav>
    <a href="/">Capture</a>
    <a href="/settings">Settings</a>
    <form method="post" action="/logout" class="inline">
      <input type="hidden" name="csrf" value="{{.CSRF}}">
      <button class="link">Sign out ({{.User.Username}})</button>
    </form>
  </nav>
  {{end}}
</header>
<main>
{{if .Notice}}<p class="notice" role="status">{{.Notice}}</p>{{end}}
{{if .Error}}<p class="error" role="alert">{{.Error}}</p>{{end}}
{{template "body" .}}
</main>
</body>
</html>`

const loginHTML = `{{define "body"}}
<section class="narrow">
<h1>Sign in</h1>
<form method="post" action="/login">
  <label>Username <input name="username" value="{{.Username}}" autocomplete="username" required autofocus></label>
  <label>Password <input name="password" type="password" autocomplete="current-password" required></label>
  <button>Sign in</button>
</form>
{{if .Config.Demo}}<p class="hint">This is a demo with made-up data. Sign in as <code>demo</code> / <code>demo-password</code>.</p>
{{else}}<p class="hint">No password yet? On the Pi: <code>capture set-password &lt;username&gt;</code></p>{{end}}
</section>
{{end}}`

const homeHTML = `{{define "body"}}
<section>
<h1>New capture</h1>
<form method="post" action="/capture" class="capture">
  <input type="hidden" name="csrf" value="{{.CSRF}}">
  <textarea name="text" rows="8" maxlength="{{.MaxText}}" required
    placeholder="Type or paste anything: a to-do, a few of them, or a long brain dump.">{{.Text}}</textarea>
  <div class="row">
    {{if .Config.ModelPass}}
    <label class="check"><input type="checkbox" name="think"{{if .Think}} checked{{end}}>
      Think hard: skip the fast model; the large one ({{.Config.StrongModel}}) sorts it tonight</label>
    {{end}}
    <button>Capture</button>
  </div>
</form>
</section>

<section>
<h2>Recent captures</h2>
{{if not .Captures}}<p class="hint">Nothing captured yet.</p>{{end}}
<ol class="captures">
{{range .Captures}}
<li id="c{{.ID}}" class="{{.Class}}">
  <div class="meta">{{.When}} · {{.From}}</div>
  <blockquote>{{.Text}}</blockquote>
  <div class="status"><span class="dot"></span>{{.Status}}</div>
  {{if .Detail}}<div class="detail">{{.Detail}}</div>{{end}}
  <div class="actions">
    {{range .Tasks}}{{if .URL}}<a href="{{.URL}}" target="_blank" rel="noopener noreferrer">Task #{{.ID}}</a>{{else}}<span>Task #{{.ID}}</span>{{end}} {{end}}
    {{if .CanInbox}}
    <form method="post" action="/captures/{{.ID}}/retry" class="inline">
      <input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="inbox">
      <button class="small">Try Vikunja again</button>
    </form>
    {{end}}
    {{if .CanResort}}
    <form method="post" action="/captures/{{.ID}}/retry" class="inline">
      <input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="fast">
      <button class="small">Sort again now</button>
    </form>
    <form method="post" action="/captures/{{.ID}}/retry" class="inline">
      <input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="strong">
      <button class="small">Large model tonight</button>
    </form>
    {{end}}
  </div>
</li>
{{end}}
</ol>
<p class="hint">A model never overwrites a task you've edited: it adds its suggestion as a comment instead.</p>
</section>
{{end}}`

const settingsHTML = `{{define "body"}}
{{with .Secret}}
<section class="secret">
  {{if eq .Kind "ntfy"}}
  <h2>Your new ntfy topic</h2>
  <p>In the ntfy app: tap <b>+</b>, type this topic, leave "Use another server" off, and subscribe.
  It's shown only now; anyone who knows it can read your notifications, so don't share it.
  The old topic no longer gets anything.</p>
  {{else}}
  <h2>Token for "{{.Name}}"</h2>
  <p>{{if eq .Kind "widget"}}It can only read today's and overdue tasks and your countdowns (for the Scriptable widgets).
  {{else}}It can only add captures (for a Shortcut: header <code>Authorization: Bearer</code> followed by the token).{{end}}
  It's shown only now. Copy it into the device, then leave this page.</p>
  {{end}}
  <input class="token" readonly value="{{.Value}}" aria-label="the secret, shown once">
</section>
{{end}}

<section>
<h1>Settings</h1>
<h2>Models</h2>
{{if .Config.ModelPass}}
<ul class="plain">
  <li>Fast pass: <b>{{.Config.FastModel}}</b>, a few seconds after each capture.</li>
  <li>Large model: <b>{{.Config.StrongModel}}</b>, at night (23:00 to 06:00): long captures, "think hard"{{if .Config.NightlyCheck}}, and a nightly check of everything the fast model sorted{{else}}, and captures the fast model wasn't sure of{{end}}.</li>
</ul>
<p class="hint">Models are set on the Pi (CAPTURE_FAST_MODEL, CAPTURE_STRONG_MODEL, CAPTURE_NIGHTLY_CHECK).</p>
{{else}}
<p>The model pass is off: captures stay as you said them.</p>
{{end}}
</section>

<section>
<h2>Daily notification</h2>
<p>{{if .NtfyOn}}On: one notification a day with how many tasks are due today and overdue (never task names), on days with any.{{else}}Off.{{end}}</p>
<form method="post" action="/settings/digest" class="row">
  <input type="hidden" name="csrf" value="{{.CSRF}}">
  <label>Time <input type="time" name="at" value="{{.DigestAt}}" required></label>
  <button>Save time</button>
</form>
<div class="row">
  <form method="post" action="/settings/ntfy" class="inline">
    <input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="new">
    <button>{{if .NtfyOn}}Replace topic{{else}}Turn on (new topic){{end}}</button>
  </form>
  {{if .NtfyOn}}
  <form method="post" action="/settings/ntfy" class="inline">
    <input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="test">
    <button>Send a test</button>
  </form>
  <form method="post" action="/settings/ntfy" class="inline">
    <input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="off">
    <button class="danger">Turn off</button>
  </form>
  {{end}}
</div>
</section>

<section>
<h2>Devices and tokens</h2>
<table>
<thead><tr><th>Name</th><th>Can</th><th>Ends in</th><th>Made</th><th>Last used</th><th></th></tr></thead>
<tbody>
{{range .Devices}}
<tr{{if .Revoked}} class="revoked"{{end}}>
  <td>{{.Name}}</td><td>{{.Kind}}</td><td><code>…{{.Hint}}</code></td><td>{{.Created}}</td><td>{{.Last}}</td>
  <td>{{if .Revoked}}revoked {{.Revoked}}{{else}}
    <form method="post" action="/settings/devices/{{.ID}}/revoke" class="inline">
      <input type="hidden" name="csrf" value="{{$.CSRF}}"><button class="small danger">Revoke</button>
    </form>{{end}}</td>
</tr>
{{else}}
<tr><td colspan="6" class="hint">No devices yet.</td></tr>
{{end}}
</tbody>
</table>
<form method="post" action="/settings/devices" class="row">
  <input type="hidden" name="csrf" value="{{.CSRF}}">
  <label>Name <input name="name" maxlength="40" required placeholder="iphone-shortcut"></label>
  <label>Can <select name="scope">
    <option value="capture">add captures (Siri, Shortcuts)</option>
    <option value="widget">read the agenda (widgets)</option>
  </select></label>
  <button>Make a token</button>
</form>
<p class="hint">A token is shown once, when it's made. Only a fingerprint is kept, so a lost token can't be shown again: revoke it and make a new one.</p>
</section>

<section>
<h2>Password</h2>
<form method="post" action="/settings/password" class="narrow">
  <input type="hidden" name="csrf" value="{{.CSRF}}">
  <input type="hidden" name="username" value="{{.User.Username}}" autocomplete="username">
  <label>Current password <input name="current" type="password" autocomplete="current-password" required></label>
  <label>New password (12 or more characters) <input name="new" type="password" autocomplete="new-password" minlength="12" required></label>
  <label>New password again <input name="again" type="password" autocomplete="new-password" minlength="12" required></label>
  <button>Change password</button>
</form>
<p class="hint">Changing it signs you out everywhere else.</p>
</section>

{{with .Update}}
<section>
<h2>Version</h2>
<p>capture {{$.Config.Version}}{{if .Status}}{{if .Available}}. <b>{{.Latest}} is available.</b>{{else if .Latest}}, the newest release.{{end}}{{end}}</p>
{{if .Phase}}
<p class="notice">Updating to {{.Job.To}}: {{.Phase}}. <a href="/settings/update">Follow it</a></p>
{{else if .Status}}
  {{if .Result}}<p class="{{if .Bad}}error{{else}}notice{{end}}">{{.Result}}{{if .Bad}}{{range .Job.Reasons}} Reason: {{.}}.{{end}}{{end}}</p>{{end}}
  {{if .CanUpdate}}<p><a class="button" href="/settings/update">Update to {{.Latest}}</a></p>
  {{else if .Hold}}<p>Updates are on hold. <a href="/settings/update">Details</a></p>
  {{else if .Available}}<p><a href="/settings/update">How to update</a></p>{{end}}
  {{if .CheckError}}<p class="hint">Looking for new releases failed: {{.CheckError}}</p>{{end}}
{{else}}
  {{if .Failed}}<p class="hint">The updater didn't answer, so this page can't tell whether there is a newer release.</p>{{end}}
  <p><a href="https://github.com/shane-lockhoof07/capture/releases" target="_blank" rel="noopener noreferrer">Releases</a></p>
  {{if .Command}}<p>To update, run this with the version you want:</p><pre>{{.Command}}</pre>{{end}}
{{end}}
</section>
{{else}}
{{if .Config.Version}}<p class="hint">capture {{.Config.Version}}</p>{{end}}
{{end}}
{{end}}`

const updateHTML = `{{define "body"}}
{{with .Update}}
<section>
<h1>Update</h1>
{{if .Failed}}
<p>The updater didn't answer. If an update is running, that can be normal for a moment.</p>
<p><a class="button" href="/settings/update">Look again</a></p>
{{else if .Phase}}
<p class="notice" role="status">Updating from {{.Job.From}} to {{.Job.To}}: <b>{{.Phase}}</b>.</p>
<p>This page reloads by itself. Capture is away for a few seconds while the new version starts;
if you land on an error page, load it again. Nothing you've captured is lost.</p>
<p><a class="button" href="/settings/update">Look now</a></p>
{{else}}
  {{if .Result}}<p class="{{if .Bad}}error{{else}}notice{{end}}" role="status">{{.Result}}</p>
  {{if .Bad}}{{range .Job.Reasons}}<p>Reason: {{.}}</p>{{end}}{{end}}{{end}}
  {{if not .Available}}
  <p>Running {{.Current}}{{if .Latest}}, the newest release{{end}}.</p>
  {{else}}
  <p>Running <b>{{.Current}}</b>. <b>{{.Latest}}</b> is available{{if .URL}}:
  <a href="{{.URL}}" target="_blank" rel="noopener noreferrer">what changed</a>{{end}}.</p>
  {{if .CanUpdate}}
  <ul class="plain">
    <li>The database is backed up first.</li>
    {{if .SchemaChange}}<li><b>This release changes the database.</b> If the update fails, the old version comes back but the database keeps the change.</li>{{end}}
    <li>Capture is away for a few seconds. If the new version isn't healthy, the old one is put back.</li>
  </ul>
  <form method="post" action="/settings/update">
    <input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="to" value="{{.Latest}}">
    <button>Update to {{.Latest}}</button>
  </form>
  {{else if .Hold}}
  <p><b>Updates are on hold</b> until someone has looked at what went wrong{{if not .Bad}}: {{.Hold.Reason}}{{end}}.
  A fixed release can be installed once the hold is lifted:</p>
  <pre>kubectl -n app-updater exec deploy/app-updater -- /app-updater release-hold capture</pre>
  {{else}}
  <p>The button isn't available for this one:</p>
  <ul class="plain">{{range .Why}}<li>{{.}}</li>{{end}}</ul>
  {{if .ManualSteps}}
  <p>Read what changed, then {{if .Command}}run:</p><pre>{{.Command}}</pre>{{else}}follow "Update" in the README.</p>{{end}}
  {{end}}
  {{end}}
  {{end}}
  {{if .CheckError}}<p class="hint">Looking for new releases failed: {{.CheckError}}</p>{{end}}
{{end}}
<p><a href="/settings">Back to settings</a></p>
</section>
{{end}}
{{end}}`

const css = `:root { color-scheme: light dark; --fg: #1c1c1e; --bg: #f7f7f8; --card: #fff; --dim: #6e6e73;
  --line: #d9d9de; --accent: #0a84ff; --ok: #30a46c; --wait: #f5a524; --bad: #e5484d; }
@media (prefers-color-scheme: dark) { :root { --fg: #ececf0; --bg: #111113; --card: #1c1c1f; --dim: #9a9aa2; --line: #2f2f35; } }
* { box-sizing: border-box; }
body { margin: 0; font: 16px/1.45 system-ui, -apple-system, "Segoe UI", sans-serif; color: var(--fg); background: var(--bg); }
header { display: flex; align-items: center; justify-content: space-between; gap: 1rem; flex-wrap: wrap;
  padding: .75rem 1.25rem; border-bottom: 1px solid var(--line); background: var(--card); }
.brand { font-weight: 700; color: var(--fg); text-decoration: none; }
nav { display: flex; gap: 1rem; align-items: center; }
nav a { color: var(--fg); text-decoration: none; }
main { max-width: 52rem; margin: 0 auto; padding: 1rem 1.25rem 3rem; }
section { background: var(--card); border: 1px solid var(--line); border-radius: 12px; padding: 1rem 1.25rem; margin: 1rem 0; }
h1 { font-size: 1.35rem; margin: .2rem 0 .8rem; } h2 { font-size: 1.1rem; margin: .2rem 0 .7rem; }
label { display: block; margin: .5rem 0; color: var(--dim); font-size: .9rem; }
input, textarea, select { font: inherit; color: var(--fg); background: var(--bg); border: 1px solid var(--line);
  border-radius: 8px; padding: .5rem .6rem; }
label input, label select { display: block; width: 100%; margin-top: .25rem; }
textarea { width: 100%; resize: vertical; min-height: 10rem; }
button { font: inherit; border: 0; border-radius: 8px; padding: .5rem .9rem; background: var(--accent); color: #fff; cursor: pointer; }
a.button { display: inline-block; border-radius: 8px; padding: .5rem .9rem; background: var(--accent); color: #fff; text-decoration: none; }
pre { background: var(--bg); border: 1px solid var(--line); border-radius: 8px; padding: .6rem .8rem; overflow-x: auto; }
button.small { padding: .25rem .6rem; font-size: .85rem; }
button.link { background: none; color: var(--dim); padding: 0; }
button.danger { background: var(--bad); }
form.inline { display: inline; }
.row { display: flex; gap: .75rem; align-items: end; flex-wrap: wrap; margin-top: .5rem; }
.row label { margin: 0; }
.row label.check { display: flex; gap: .5rem; align-items: center; flex: 1; color: var(--fg); }
.capture .row { justify-content: space-between; }
.narrow { max-width: 26rem; }
.notice, .error { border-radius: 10px; padding: .6rem .9rem; }
.notice { background: color-mix(in srgb, var(--ok) 15%, transparent); }
.error { background: color-mix(in srgb, var(--bad) 18%, transparent); }
.hint { color: var(--dim); font-size: .88rem; }
ol.captures { list-style: none; padding: 0; margin: 0; }
ol.captures li { border-top: 1px solid var(--line); padding: .75rem 0; }
.meta { color: var(--dim); font-size: .85rem; }
blockquote { margin: .3rem 0; white-space: pre-wrap; overflow-wrap: anywhere; }
.status { font-weight: 600; font-size: .92rem; }
.dot { display: inline-block; width: .6rem; height: .6rem; border-radius: 50%; margin-right: .45rem; background: var(--dim); }
li.ok .dot { background: var(--ok); } li.wait .dot { background: var(--wait); } li.bad .dot { background: var(--bad); }
.detail { color: var(--dim); font-size: .85rem; overflow-wrap: anywhere; }
.actions { display: flex; gap: .5rem; flex-wrap: wrap; align-items: center; margin-top: .35rem; font-size: .9rem; }
.actions a { color: var(--accent); }
table { width: 100%; border-collapse: collapse; font-size: .9rem; }
th, td { text-align: left; padding: .4rem .3rem; border-bottom: 1px solid var(--line); }
tr.revoked td { color: var(--dim); text-decoration: line-through; } tr.revoked td:last-child { text-decoration: none; }
ul.plain { padding-left: 1.1rem; }
.secret { border-color: var(--wait); }
input.token { width: 100%; font-family: ui-monospace, Menlo, Consolas, monospace; }
code { font-family: ui-monospace, Menlo, Consolas, monospace; font-size: .9em; }`
