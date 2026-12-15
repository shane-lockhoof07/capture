import io
import json
import os
import time
import unittest
import urllib.error
from datetime import datetime, timezone
from unittest import mock

import atlas

SKILL = "amzn1.ask.skill.test"
ME = "amzn1.ask.person.me"
ENV = {
    "ATLAS_SKILL_ID": SKILL,
    "CAPTURE_URL": "https://capture.example/api/capture",
    "ATLAS_TOKENS": json.dumps({"default": "household-token", ME: "my-token"}),
}


def event(kind="IntentRequest", intent=None, text=None, person=None, skill=SKILL, ts=None):
    req = {"type": kind, "timestamp": ts or datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")}
    if intent:
        req["intent"] = {"name": intent}
        if text is not None:
            req["intent"]["slots"] = {"text": {"name": "text", "value": text}}
    system = {"application": {"applicationId": skill}}
    if person:
        system["person"] = {"personId": person}
    return {"version": "1.0", "context": {"System": system}, "request": req}


class FakeResponse:
    def __init__(self, status):
        self.status = status

    def __enter__(self):
        return self

    def __exit__(self, *a):
        return False


def said(resp):
    return resp["response"]["outputSpeech"]["text"]


@mock.patch.dict(os.environ, ENV, clear=True)
class AtlasTest(unittest.TestCase):
    def capture(self, status=200, error=None):
        """Patches the HTTP call; returns the list of requests it saw."""
        seen = []

        def fake(req, timeout):
            seen.append(req)
            if error:
                raise error
            if status != 200:
                raise urllib.error.HTTPError(req.full_url, status, "x", {}, io.BytesIO())
            return FakeResponse(200)

        p = mock.patch.object(atlas.urllib.request, "urlopen", fake)
        p.start()
        self.addCleanup(p.stop)
        return seen

    def test_write_down_posts_to_capture(self):
        seen = self.capture()
        r = atlas.handler(event(intent="WriteDownIntent", text="to call the dentist tomorrow"))
        self.assertEqual(said(r), "Atlas has it.")
        self.assertTrue(r["response"]["shouldEndSession"])
        req = seen[0]
        self.assertEqual(req.full_url, ENV["CAPTURE_URL"])
        self.assertEqual(req.get_header("Authorization"), "Bearer household-token")
        self.assertEqual(json.loads(req.data), {"text": "call the dentist tomorrow", "route": "alexa"})

    def test_known_voice_uses_its_own_token(self):
        seen = self.capture()
        atlas.handler(event(intent="WriteDownIntent", text="buy stamps", person=ME))
        self.assertEqual(seen[0].get_header("Authorization"), "Bearer my-token")

    def test_unknown_voice_uses_default(self):
        seen = self.capture()
        atlas.handler(event(intent="WriteDownIntent", text="buy stamps", person="amzn1.ask.person.guest"))
        self.assertEqual(seen[0].get_header("Authorization"), "Bearer household-token")

    def test_no_default_refuses_unknown_voice(self):
        seen = self.capture()
        with mock.patch.dict(os.environ, {"ATLAS_TOKENS": json.dumps({ME: "my-token"})}):
            r = atlas.handler(event(intent="WriteDownIntent", text="buy stamps"))
        self.assertIn("doesn't know your voice", said(r))
        self.assertEqual(seen, [])

    def test_other_skill_refused(self):
        seen = self.capture()
        with self.assertRaises(PermissionError):
            atlas.handler(event(intent="WriteDownIntent", text="x", skill="amzn1.ask.skill.other"))
        self.assertEqual(seen, [])

    def test_old_request_refused(self):
        old = datetime.fromtimestamp(time.time() - 600, timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
        with self.assertRaises(PermissionError):
            atlas.handler(event(intent="WriteDownIntent", text="x", ts=old))

    def test_empty_text_asks_again(self):
        seen = self.capture()
        r = atlas.handler(event(intent="WriteDownIntent", text="  "))
        self.assertFalse(r["response"]["shouldEndSession"])
        self.assertEqual(seen, [])

    def test_errors_are_spoken_plainly(self):
        for status, words in [(401, "isn't allowed"), (429, "lot of notes"), (503, "can't reach"), (400, "couldn't")]:
            with self.subTest(status=status):
                self.capture(status=status)
                self.assertIn(words, said(atlas.handler(event(intent="WriteDownIntent", text="x"))))

    def test_unreachable(self):
        self.capture(error=urllib.error.URLError("down"))
        self.assertIn("can't reach", said(atlas.handler(event(intent="WriteDownIntent", text="x"))))

    def test_http_url_refused(self):
        self.capture()
        with mock.patch.dict(os.environ, {"CAPTURE_URL": "http://capture.example/api/capture"}):
            with self.assertRaises(ValueError):
                atlas.handler(event(intent="WriteDownIntent", text="x"))

    def test_launch_keeps_session_open(self):
        r = atlas.handler(event(kind="LaunchRequest"))
        self.assertFalse(r["response"]["shouldEndSession"])
        self.assertIn("write down", said(r))

    def test_stop_and_session_end(self):
        self.assertEqual(said(atlas.handler(event(intent="AMAZON.StopIntent"))), "Okay.")
        self.assertEqual(atlas.handler(event(kind="SessionEndedRequest"))["response"], {})

    def test_name_is_configurable(self):
        self.capture()
        with mock.patch.dict(os.environ, {"ATLAS_NAME": "George"}):
            self.assertEqual(said(atlas.handler(event(intent="WriteDownIntent", text="x"))), "George has it.")

    def test_log_never_holds_the_text(self):
        self.capture()
        with mock.patch("builtins.print") as p:
            atlas.handler(event(intent="WriteDownIntent", text="secret dentist plan", person="amzn1.ask.person.guest"))
        logged = " ".join(str(c) for c in p.call_args_list)
        self.assertNotIn("dentist", logged)
        self.assertIn("amzn1.ask.person.guest", logged)  # so it can be added to ATLAS_TOKENS


class ModelTest(unittest.TestCase):
    def test_interaction_model(self):
        path = os.path.join(os.path.dirname(__file__), "..", "interaction-model.json")
        with open(path, encoding="utf-8") as f:
            m = json.load(f)["interactionModel"]["languageModel"]
        self.assertEqual(m["invocationName"], "atlas")
        wd = next(i for i in m["intents"] if i["name"] == "WriteDownIntent")
        samples = wd["samples"]
        self.assertEqual(len(samples), len(set(samples)))
        for s in samples:
            # AMAZON.SearchQuery needs words around the slot (a carrier phrase).
            self.assertIn("{text}", s)
            self.assertNotEqual(s.strip(), "{text}")
        # The "to"/"that" variants keep those words out of the slot; clean()
        # strips them too, for when Alexa matches the plain sample instead.
        self.assertIn("write down to {text}", samples)
        self.assertEqual(atlas.clean("that  the car needs oil"), "the car needs oil")


if __name__ == "__main__":
    unittest.main()
