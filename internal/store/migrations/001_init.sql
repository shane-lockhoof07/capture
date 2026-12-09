-- People who capture. Each has their own Vikunja API token, sealed with the
-- master key (internal/crypto), so a capture lands in that person's Vikunja.
CREATE TABLE users (
    id                    BIGSERIAL PRIMARY KEY,
    username              TEXT NOT NULL UNIQUE,
    display_name          TEXT NOT NULL DEFAULT '',
    is_admin              BOOLEAN NOT NULL DEFAULT false,
    active                BOOLEAN NOT NULL DEFAULT true,
    vikunja_token_sealed  TEXT,
    -- NULL: use the person's default project in Vikunja.
    inbox_project_id      BIGINT,
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- A phone, a desk display, a script: anything that posts captures. Only the
-- SHA-256 of its token is stored; the token is shown once, when it's made.
CREATE TABLE devices (
    id            BIGSERIAL PRIMARY KEY,
    user_id       BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name          TEXT NOT NULL,
    token_hash    BYTEA NOT NULL UNIQUE,
    token_hint    TEXT NOT NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_used_at  TIMESTAMPTZ,
    revoked_at    TIMESTAMPTZ,
    UNIQUE (user_id, name)
);

-- Every capture, from the moment it arrives. The raw text is kept for good:
-- it is what the models are rerun on.
--
-- state: received  stored, not yet in Vikunja
--        in_inbox  the task exists in Vikunja (vikunja_task_id)
-- Later milestones add the model passes.
CREATE TABLE captures (
    id               BIGSERIAL PRIMARY KEY,
    user_id          BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    device_id        BIGINT REFERENCES devices(id) ON DELETE SET NULL,
    route            TEXT NOT NULL,
    raw_text         TEXT NOT NULL,
    state            TEXT NOT NULL DEFAULT 'received'
                     CHECK (state IN ('received', 'in_inbox')),
    vikunja_task_id  BIGINT,
    -- Whoever delivers a capture claims it first, so the request handler and
    -- the retry loop never both create the task.
    claimed_until    TIMESTAMPTZ,
    inbox_attempts   INT NOT NULL DEFAULT 0,
    inbox_error      TEXT,
    received_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    inboxed_at       TIMESTAMPTZ,
    -- When this service last changed the Vikunja task. A task updated after
    -- this was edited by a person, and the overnight pass leaves it alone.
    last_write_at    TIMESTAMPTZ
);

CREATE INDEX captures_waiting ON captures (received_at) WHERE state = 'received';
CREATE INDEX captures_by_user ON captures (user_id, received_at DESC);
