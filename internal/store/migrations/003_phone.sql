-- Phone features: widget tokens and the daily notification.
--
-- A device token has one scope. "capture" may only post captures; "widget"
-- may only read the agenda (today's and overdue tasks, countdowns). A token
-- copied off a widget can't add tasks, and a capture token can't read them.
ALTER TABLE devices
    ADD COLUMN scope TEXT NOT NULL DEFAULT 'capture' CHECK (scope IN ('capture', 'widget'));

-- The ntfy topic the daily count goes to (sealed like the Vikunja token: the
-- topic name is the only secret protecting it), and the last day it was sent.
ALTER TABLE users
    ADD COLUMN ntfy_topic_sealed TEXT,
    ADD COLUMN digest_sent_on    DATE;
