"""Atlas: an Alexa skill that hands what you say to capture.

    "Alexa, ask Atlas to write down call the dentist tomorrow"
      -> POST <CAPTURE_URL> {"text": "call the dentist tomorrow", "route": "alexa"}
      -> "Atlas has it."

An AWS Lambda function (Python, standard library only). Settings, all as
environment variables:

    ATLAS_SKILL_ID  the skill's ID (amzn1.ask.skill....); other skills are refused
    CAPTURE_URL     capture's intake, https://<host>/api/capture
    ATLAS_TOKENS    JSON object of capture device tokens:
                      {"default": "<token>", "<Alexa personId>": "<token>", ...}
                    A recognised voice (Alexa Voice ID) uses its own token;
                    anyone else uses "default". Without "default", unknown
                    voices are refused.
    ATLAS_NAME      optional, the name it answers with (default "Atlas")

The log never holds what was said. It does hold an unknown voice's personId,
so you can add it to ATLAS_TOKENS.
"""

import json
import os
import time
import urllib.error
import urllib.request
from datetime import datetime

# Alexa's own limit for HTTPS skills; checked here too, so an old request
# replayed into the function is refused.
MAX_REQUEST_AGE = 150  # seconds
HTTP_TIMEOUT = 5  # seconds; Alexa gives a skill about 8 in total
LEAD_WORDS = ("to ", "that ")


def name():
    return os.environ.get("ATLAS_NAME", "Atlas")


def handler(event, context=None):
    check_skill(event)
    check_age(event)

    req = event.get("request", {})
    kind = req.get("type")
    if kind == "LaunchRequest":
        return speak(
            f"What should {name()} write down? Start with: write down.",
            end=False,
            reprompt="Say write down, then what to remember.",
        )
    if kind == "SessionEndedRequest":
        return {"version": "1.0", "response": {}}
    if kind != "IntentRequest":
        return speak("Sorry, I didn't get that.")

    intent = req.get("intent", {})
    iname = intent.get("name")
    if iname == "WriteDownIntent":
        return write_down(event, intent)
    if iname == "AMAZON.HelpIntent":
        return speak(
            f"{name()} writes things down for later. "
            f"Say: ask {name()} to write down, then what to remember.",
            end=False,
            reprompt="What should I write down?",
        )
    if iname in ("AMAZON.StopIntent", "AMAZON.CancelIntent", "AMAZON.NavigateHomeIntent"):
        return speak("Okay.")
    return speak(f"{name()} only writes things down. Say: write down, then what to remember.",
                 end=False, reprompt="What should I write down?")


def write_down(event, intent):
    text = clean(((intent.get("slots") or {}).get("text") or {}).get("value", ""))
    if not text:
        return speak("I didn't catch what to write down.", end=False,
                     reprompt="Say write down, then what to remember.")

    person = (event.get("context", {}).get("System", {}).get("person") or {}).get("personId")
    token, who = pick_token(person)
    if token is None:
        log("refused", person=person)
        return speak(f"{name()} doesn't know your voice yet.")

    status = post(text, token)
    log("capture", status=status, who=who, person=person if who == "unknown" else None)
    return speak(reply_for(status))


def clean(text):
    text = " ".join(text.split())
    low = text.lower()
    for w in LEAD_WORDS:
        if low.startswith(w):
            return text[len(w):].strip()
    return text


def pick_token(person):
    """The device token for this voice: its own, else the default."""
    tokens = json.loads(os.environ.get("ATLAS_TOKENS", "{}"))
    if person and person in tokens:
        return tokens[person], "known"
    return tokens.get("default"), "unknown" if person else "default"


def post(text, token):
    """POSTs the capture; returns the HTTP status, or 0 if capture can't be reached."""
    url = os.environ["CAPTURE_URL"]
    if not url.startswith("https://"):
        raise ValueError("CAPTURE_URL must be https")
    body = json.dumps({"text": text, "route": "alexa"}).encode()
    r = urllib.request.Request(url, data=body, method="POST", headers={
        "Content-Type": "application/json",
        "Authorization": "Bearer " + token,
        "User-Agent": "atlas-alexa",
    })
    try:
        with urllib.request.urlopen(r, timeout=HTTP_TIMEOUT) as resp:
            return resp.status
    except urllib.error.HTTPError as e:
        return e.code
    except (urllib.error.URLError, TimeoutError, OSError):
        return 0


def reply_for(status):
    if status == 200:
        return f"{name()} has it."
    if status == 400:
        return f"{name()} couldn't write that down. Try saying it differently."
    if status == 401:
        return f"{name()} isn't allowed to write things down. Check its token."
    if status == 429:
        return "That's a lot of notes. Try again in a few minutes."
    return f"{name()} can't reach your notes right now. Try again in a minute."


def check_skill(event):
    want = os.environ["ATLAS_SKILL_ID"]
    got = (event.get("context", {}).get("System", {}).get("application", {}).get("applicationId")
           or event.get("session", {}).get("application", {}).get("applicationId"))
    if got != want:
        raise PermissionError("request is not for this skill")


def check_age(event, now=None):
    ts = event.get("request", {}).get("timestamp")
    if not ts:
        raise PermissionError("request has no timestamp")
    sent = datetime.fromisoformat(ts.replace("Z", "+00:00")).timestamp()
    if abs((now or time.time()) - sent) > MAX_REQUEST_AGE:
        raise PermissionError("request is too old")


def speak(text, end=True, reprompt=None):
    resp = {"outputSpeech": {"type": "PlainText", "text": text}, "shouldEndSession": end}
    if reprompt:
        resp["reprompt"] = {"outputSpeech": {"type": "PlainText", "text": reprompt}}
    return {"version": "1.0", "response": resp}


def log(event, **fields):
    print(json.dumps({"event": event, **{k: v for k, v in fields.items() if v is not None}}))


# AWS Lambda's handler setting: atlas.lambda_handler
lambda_handler = handler
