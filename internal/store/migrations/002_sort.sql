-- The model pass (M4). A capture in the Inbox is sorted by a model: the fast
-- lane right away, the strong lane (a large model, run at night) for long or
-- "think about ..." captures and for fast answers the model wasn't sure of.
--
-- sort_state: pending   waiting for a model (sort_lane says which)
--             fast      sorted by the fast model
--             strong    sorted by the strong model
--             failed    gave up (sort_error); the raw task stays as it was
--             skipped   nothing to do (the task is gone or done)
ALTER TABLE captures
    ADD COLUMN sort_state      TEXT CHECK (sort_state IN ('pending', 'fast', 'strong', 'failed', 'skipped')),
    ADD COLUMN sort_lane       TEXT CHECK (sort_lane IN ('fast', 'strong')),
    ADD COLUMN sort_why        TEXT,           -- why this lane: "long", "asked to think", "unsure"
    ADD COLUMN sort_request_id BIGINT,         -- model-hub's request id while one is out
    ADD COLUMN sort_model      TEXT,           -- the model that sorted it
    ADD COLUMN sort_attempts   INT NOT NULL DEFAULT 0,
    ADD COLUMN sort_error      TEXT,
    ADD COLUMN sort_next_at    TIMESTAMPTZ,    -- back-off after a failure
    ADD COLUMN sorted_at       TIMESTAMPTZ,
    -- Tasks made when one capture held several unrelated things.
    ADD COLUMN extra_task_ids  BIGINT[] NOT NULL DEFAULT '{}';

-- Captures already in Vikunja when this ships are left as they are.
CREATE INDEX captures_sorting ON captures (received_at) WHERE sort_state = 'pending';
