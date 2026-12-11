-- The web page (tailnet only): sign-in with a password, a session cookie,
-- and each person's own time for the daily notification.

-- argon2id, in the PHC string format ($argon2id$v=19$m=...,t=...,p=...$salt$hash).
-- NULL: this person can't sign in to the web page (set with `capture set-password`).
ALTER TABLE users ADD COLUMN password_hash TEXT;
-- "HH:MM"; NULL: the service default (CAPTURE_DIGEST_AT).
ALTER TABLE users ADD COLUMN digest_at TEXT CHECK (digest_at ~ '^([01][0-9]|2[0-3]):[0-5][0-9]$');

-- Only the SHA-256 of a session token is stored, like device tokens: a copy
-- of the database can't be used to sign in.
CREATE TABLE sessions (
    token_hash  BYTEA PRIMARY KEY,
    user_id     BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    -- Sent back in every form; a form without it is refused.
    csrf        TEXT NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    seen_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at  TIMESTAMPTZ NOT NULL
);
CREATE INDEX sessions_by_user ON sessions (user_id);
