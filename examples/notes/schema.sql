-- Optional CRUD example schema. Apply once to a new development database.
-- No migration runner or automatic startup schema changes are involved.
CREATE TABLE notes (
    id BIGINT PRIMARY KEY,
    owner_id BIGINT NOT NULL REFERENCES users(id),
    title VARCHAR(200) NOT NULL CHECK (length(btrim(title)) > 0),
    content TEXT NOT NULL DEFAULT '' CHECK (length(content) <= 10000),
    completed BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    deleted_at TIMESTAMPTZ
);
CREATE UNIQUE INDEX uk_notes_owner_title ON notes(owner_id, title) WHERE deleted_at IS NULL;
CREATE INDEX idx_notes_owner_created ON notes(owner_id, created_at DESC, id DESC) WHERE deleted_at IS NULL;
