-- SPDX-License-Identifier: GPL-3.0-only
-- Migration 0006: Curated playlist track items & non-destructive media metadata overrides

CREATE TABLE IF NOT EXISTS playlist_items (
    id              BIGSERIAL PRIMARY KEY,
    playlist_id     BIGINT NOT NULL REFERENCES playlists(id) ON DELETE CASCADE,
    position        INTEGER NOT NULL CHECK (position >= 0),
    relative_path   TEXT NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (playlist_id, position)
);

ALTER TABLE media_files
    ADD COLUMN IF NOT EXISTS override_title        TEXT,
    ADD COLUMN IF NOT EXISTS override_artist       TEXT,
    ADD COLUMN IF NOT EXISTS override_album        TEXT,
    ADD COLUMN IF NOT EXISTS override_composer     TEXT,
    ADD COLUMN IF NOT EXISTS override_disc_number  SMALLINT,
    ADD COLUMN IF NOT EXISTS override_track_number INTEGER;
