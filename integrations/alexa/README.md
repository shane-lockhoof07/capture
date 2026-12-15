# Atlas: capture from an Alexa

A private Alexa skill named **Atlas** that hands what you say to capture,
the same way the Siri Shortcut does.

```
"Alexa, ask Atlas to write down call the dentist tomorrow"
  → capture: "call the dentist tomorrow", route alexa  → Vikunja Inbox, sorted as usual
  ← "Atlas has it."
```

It's a small AWS Lambda function ([lambda/atlas.py](lambda/atlas.py), Python,
standard library only) between Alexa and capture's intake. Capture needs no
Alexa code of its own: the function posts to `POST /api/capture` with a
device token, like a phone does.

```
Echo ──▶ Alexa ──▶ Lambda "atlas" ──HTTPS──▶ capture intake (/api/capture)
                    checks the skill ID          device token, route "alexa"
                    and the request's age
                    picks a token by voice
```

## What to say

`ask` or `tell`, then **Atlas**, then one of the lead-ins, then the note:

| Lead-in | Example |
|---|---|
| write down (to / that) | "Alexa, ask Atlas to write down call the dentist tomorrow" |
| jot down, take down | "Alexa, tell Atlas to jot down the car needs oil" |
| note (to / that), make a note (to / that) | "Alexa, ask Atlas to make a note that the lease ends in June" |
| remember (to / that) | "Alexa, ask Atlas to remember to water the plants" |
| add a task (to), capture | "Alexa, tell Atlas to add a task to renew the passport" |

Alexa only accepts its own words between "Alexa" and the skill's name (ask,
tell, open, use, …), so "Alexa, **have** Atlas …" doesn't work. "Alexa, open
Atlas" asks what to write down; answer starting with "write down".

The lead-ins are in [interaction-model.json](interaction-model.json). Alexa
needs some words before the free text (a "carrier phrase"), so a note can't
be just the bare sentence.

## Whose Inbox: Alexa Voice ID

If people in the house have set up Voice ID in the Alexa app (and allowed the
skill to recognise them), each request carries a `personId`. The function
maps it to that person's capture device token. Anyone it doesn't recognise
gets the `default` token, e.g. a household user's. Leave `default` out and
unrecognised voices are refused ("Atlas doesn't know your voice yet").

This is for picking an Inbox, not for security: a voice can be imitated.

## Set it up

You need: an Amazon developer account (the same Amazon account as your
Echos), an AWS account, and capture's intake reachable over HTTPS from the
internet (in the homelab: the Tailscale Funnel address).

### 1. Capture: a token per person

```sh
capture device-add <you> alexa          # prints the token once
capture device-add household alexa      # for voices it doesn't know (optional)
```

### 2. The skill (developer.amazon.com → Alexa → Console)

1. **Create Skill**: name "Atlas", type Custom, your locale (e.g. English
   (US)), hosting **Provision your own**, template **Start from scratch**.
2. **Build → Interaction Model → JSON Editor**: paste
   [interaction-model.json](interaction-model.json), **Save**, **Build skill**.
   - If the console refuses the one-word invocation name, use two words
     (e.g. "atlas notes") and say that instead.
3. Copy the **Skill ID** (amzn1.ask.skill.…) from the skill list.

The skill stays in development: only Echos on your Amazon account (and your
Amazon Household) can use it. Don't submit it for certification.

### 3. The Lambda function (console.aws.amazon.com → Lambda)

1. Region: **US East (N. Virginia)** for North America. (Alexa triggers
   exist only in a few regions: us-east-1, us-west-2, eu-west-1,
   ap-northeast-1.)
2. **Create function**: name `atlas`, runtime Python 3.13 (or newer), arm64.
3. Code: paste [lambda/atlas.py](lambda/atlas.py) as `atlas.py`, delete the
   default `lambda_function.py`, and set **Runtime settings → Handler** to
   `atlas.lambda_handler`. **Deploy**.
4. **Configuration → General**: timeout 7 seconds.
5. **Configuration → Environment variables**:

   | Key | Value |
   |---|---|
   | `ATLAS_SKILL_ID` | the Skill ID from step 2 |
   | `CAPTURE_URL` | `https://<your intake address>/api/capture` |
   | `ATLAS_TOKENS` | `{"default": "<household token>"}` for now; voices come in step 5 |

   Lambda encrypts environment variables at rest. Anyone with access to the
   function in your AWS account can read them, so keep that account to
   yourself.
6. **Add trigger → Alexa** (Alexa Skills Kit), **Skill ID verification**
   on, paste the Skill ID. Other skills now can't call it (the code checks
   too).
7. Copy the function's **ARN**.

### 4. Connect them

Back in the skill: **Build → Endpoint → AWS Lambda ARN**, paste the ARN as
the default region, **Save**. Then **Test** tab → enable testing in
**Development**, and type: `ask atlas to write down test from alexa`. It
should say "Atlas has it." and the note should appear in the Inbox (route
"Alexa" on capture's page).

Then say it to an Echo.

### 5. Voices (optional)

1. Each person: Alexa app → Settings → Your Profile → Voice ID.
2. In the developer console, turn on the skill's personalization (it lets the
   skill receive the `personId`), and allow it in the Alexa app where the
   app asks.
3. Say a note. CloudWatch Logs (the function's **Monitor** tab) shows a line
   like `{"event": "capture", "who": "unknown", "person": "amzn1.ask.person.…"}`.
   That ID is the voice that spoke.
4. Add it to `ATLAS_TOKENS`:
   `{"default": "<household token>", "amzn1.ask.person.…": "<your token>"}`.

The log never contains what was said: only the outcome, the HTTP status, and
the ID of a voice it doesn't know yet.

## Answers

| What happened | Alexa says |
|---|---|
| stored | "Atlas has it." |
| capture refused the token | "Atlas isn't allowed to write things down. Check its token." |
| too many captures | "That's a lot of notes. Try again in a few minutes." |
| capture unreachable or down | "Atlas can't reach your notes right now. Try again in a minute." |
| no text heard | "I didn't catch what to write down." (and listens again) |

`ATLAS_NAME` changes the name it answers with; the name you *say* is the
invocation name in the interaction model.

## Develop

```sh
python -I -B -m unittest discover -s integrations/alexa/lambda -v
```

The tests stub the HTTP call; nothing reaches Alexa or capture. CI runs them
and checks the interaction model.

## Known limits

- Amazon is moving Echos to Alexa+, which may change how custom skills are
  invoked. Try your phrasing on your own devices.
- A note has to start with a lead-in. "Alexa, ask Atlas call the dentist"
  isn't matched.
- Alexa sometimes mishears unusual words. What it heard is what capture gets;
  the original is kept in the task's description, as for Siri.
