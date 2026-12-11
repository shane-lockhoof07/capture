// capture widgets for Scriptable (https://scriptable.app), iPhone home screen.
//
// One script, two widgets. Add a Scriptable widget, choose this script, and
// set its Parameter:
//   tasks       (or empty)  today's and overdue tasks across all projects,
//                           with a + to add one (on the small size, tapping anywhere adds one)
//   countdowns              days to the dates in your Countdowns project,
//                           as "2W 3D" (any size)
//
// Setup: run the script once inside Scriptable. It asks for the address of
// capture's intake (e.g. https://your-pi.your-tailnet.ts.net:10000) and a
// *widget* token (`capture device-add <you> iphone-widget --widget`). Both
// are kept in the iPhone's Keychain, not in this file. A widget token can
// only read the agenda; it can't add or change anything. To replace it, run
// the script in Scriptable again and choose "Change token".

// What the + opens. A Shortcut named "Add Task" that asks for text and posts
// it to capture (see the README); or put Vikunja's address here instead.
const ADD_URL = "shortcuts://run-shortcut?name=" + encodeURIComponent("Add Task")
// What tapping elsewhere on the task widget opens ("" for nothing).
const OPEN_URL = ""

const KEY_URL = "capture.url"
const KEY_TOKEN = "capture.widgetToken"

const C = {
  text: Color.dynamic(new Color("#1c1c1e"), new Color("#f2f2f7")),
  dim: Color.dynamic(new Color("#6e6e73"), new Color("#98989d")),
  red: new Color("#ff3b30"),
  orange: new Color("#ff9500"),
  accent: new Color("#0a84ff"),
}

async function setup(force) {
  if (!force && Keychain.contains(KEY_URL) && Keychain.contains(KEY_TOKEN)) return true
  const a = new Alert()
  a.title = "capture widgets"
  a.message = "The intake address, and a widget token (capture device-add <you> <name> --widget)."
  a.addTextField("https://…ts.net:10000", Keychain.contains(KEY_URL) ? Keychain.get(KEY_URL) : "")
  a.addSecureTextField("cap_…", "")
  a.addAction("Save")
  a.addCancelAction("Cancel")
  if ((await a.present()) === -1) return false
  const url = a.textFieldValue(0).trim().replace(/\/+$/, "")
  const token = a.textFieldValue(1).trim()
  if (!/^https:\/\//.test(url) || !/^cap_[A-Za-z0-9_-]{43}$/.test(token)) {
    const e = new Alert()
    e.title = "That doesn't look right"
    e.message = "The address must start with https://, and the token with cap_ (47 characters)."
    e.addAction("OK")
    await e.present()
    return false
  }
  Keychain.set(KEY_URL, url)
  Keychain.set(KEY_TOKEN, token)
  return true
}

async function load() {
  const r = new Request(Keychain.get(KEY_URL) + "/api/agenda")
  r.headers = { Authorization: "Bearer " + Keychain.get(KEY_TOKEN) }
  r.timeoutInterval = 20
  const data = await r.loadJSON()
  const code = r.response && r.response.statusCode
  if (code === 401) throw new Error("Token refused. Run the script in Scriptable to change it.")
  if (code !== 200) throw new Error((data && data.error) || "capture answered " + code)
  return data
}

function rowsFor(family, kind) {
  const big = family === "large" || family === "extraLarge"
  if (kind === "countdowns") return big ? 12 : 4
  return big ? 11 : 4
}

function time(iso) {
  const f = new DateFormatter()
  f.dateFormat = "h:mm a"
  return f.string(new Date(iso))
}

function shortDate(iso) {
  const f = new DateFormatter()
  f.dateFormat = "MMM d"
  return f.string(new Date(iso))
}

function header(w, title, sub, plus) {
  const h = w.addStack()
  h.layoutHorizontally()
  h.centerAlignContent()
  const t = h.addText(title)
  t.font = Font.boldSystemFont(15)
  t.textColor = C.text
  if (sub) {
    h.addSpacer(6)
    const s = h.addText(sub)
    s.font = Font.mediumSystemFont(12)
    s.textColor = sub.includes("overdue") ? C.red : C.dim
    s.lineLimit = 1
  }
  h.addSpacer()
  if (plus) {
    const img = h.addImage(SFSymbol.named("plus.circle.fill").image)
    img.imageSize = new Size(22, 22)
    img.tintColor = C.accent
    img.url = ADD_URL
  }
  w.addSpacer(6)
}

function tasksWidget(w, a, family) {
  const sub = [a.due_today ? a.due_today + " today" : "", a.overdue ? a.overdue + " overdue" : ""]
    .filter(Boolean).join(" · ")
  header(w, "Today", sub, true)
  // A small widget can't have its own buttons (iOS gives it one tap action),
  // so there the whole widget opens Add Task, as its + shows.
  if (family === "small") w.url = ADD_URL
  else if (OPEN_URL) w.url = OPEN_URL
  const n = rowsFor(family, "tasks")
  if (!a.tasks.length) {
    const t = w.addText("Nothing due. 🎉")
    t.font = Font.systemFont(13)
    t.textColor = C.dim
  }
  for (const t of a.tasks.slice(0, n)) {
    const row = w.addStack()
    row.layoutHorizontally()
    row.centerAlignContent()
    const dot = row.addText(t.priority >= 4 ? "!" : "•")
    dot.font = Font.boldSystemFont(13)
    dot.textColor = t.overdue || t.priority >= 4 ? C.red : t.priority === 3 ? C.orange : C.dim
    row.addSpacer(6)
    const title = row.addText(t.title)
    title.font = Font.systemFont(13)
    title.textColor = C.text
    title.lineLimit = 1
    row.addSpacer()
    const when = row.addText(t.overdue ? shortDate(t.due) : time(t.due))
    when.font = Font.systemFont(11)
    when.textColor = t.overdue || t.late ? C.red : C.dim
    w.addSpacer(3)
  }
  if (a.tasks.length > n) {
    const more = w.addText("+" + (a.tasks.length - n) + " more")
    more.font = Font.systemFont(11)
    more.textColor = C.dim
  }
}

function countdownsWidget(w, a, family) {
  header(w, "Countdowns", "", false)
  const n = rowsFor(family, "countdowns")
  if (!a.countdowns.length) {
    const t = w.addText("Add dated tasks to your Countdowns project.")
    t.font = Font.systemFont(12)
    t.textColor = C.dim
  }
  for (const c of a.countdowns.slice(0, n)) {
    const row = w.addStack()
    row.layoutHorizontally()
    row.centerAlignContent()
    const title = row.addText(c.title)
    title.font = Font.systemFont(13)
    title.textColor = C.text
    title.lineLimit = 1
    row.addSpacer()
    const label = row.addText(c.days === 0 ? "Today" : c.label)
    label.font = Font.boldMonospacedSystemFont(13)
    label.textColor = c.days === 0 ? C.red : c.days <= 7 ? C.orange : C.accent
    w.addSpacer(3)
  }
}

function errorWidget(w, msg) {
  header(w, "capture", "", false)
  const t = w.addText(msg)
  t.font = Font.systemFont(12)
  t.textColor = C.dim
}

async function main() {
  if (!config.runsInWidget) {
    if (Keychain.contains(KEY_TOKEN)) {
      const m = new Alert()
      m.title = "capture widgets"
      m.addAction("Preview tasks")
      m.addAction("Preview countdowns")
      m.addAction("Change token")
      m.addDestructiveAction("Forget token")
      m.addCancelAction("Cancel")
      const i = await m.present()
      if (i === 2 && !(await setup(true))) return
      if (i === 3) {
        Keychain.remove(KEY_TOKEN)
        return
      }
      if (i === -1) return
      return show(i === 1 ? "countdowns" : "tasks", "medium")
    }
    if (!(await setup(false))) return
    return show("tasks", "medium")
  }
  const kind = (args.widgetParameter || "tasks").trim().toLowerCase()
  return show(kind, config.widgetFamily)
}

async function show(kind, family) {
  const w = new ListWidget()
  w.setPadding(12, 14, 12, 14)
  w.refreshAfterDate = new Date(Date.now() + 15 * 60 * 1000)
  if (!Keychain.contains(KEY_URL) || !Keychain.contains(KEY_TOKEN)) {
    errorWidget(w, "Open this script in Scriptable once to set it up.")
  } else {
    try {
      const a = await load()
      if (kind === "countdowns") countdownsWidget(w, a, family)
      else tasksWidget(w, a, family)
    } catch (e) {
      errorWidget(w, String(e.message || e))
    }
  }
  w.addSpacer()
  if (config.runsInWidget) Script.setWidget(w)
  else if (family === "large") await w.presentLarge()
  else await w.presentMedium()
}

await main()
Script.complete()
