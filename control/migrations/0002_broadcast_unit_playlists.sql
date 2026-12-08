-- Shostakovich Phase 2 Schema: Storage-Native Hierarchy & Broadcast-Unit Playlists
-- Copyright (C) 2026 Anne Skydancer and Shostakovich Contributors
-- SPDX-License-Identifier: GPL-3.0-only

BEGIN;

-- 1. Storage-Native Album Folders (Storage -> Artist -> Album Folder -> Ordered Tracks)
CREATE TABLE media_albums (
    id                          BIGSERIAL PRIMARY KEY,
    storage_location_id         BIGINT NOT NULL REFERENCES storage_locations(id) ON DELETE CASCADE,
    relative_dir                TEXT NOT NULL,
    artist_folder               TEXT NOT NULL,
    album_folder                TEXT NOT NULL,
    display_artist              TEXT NOT NULL DEFAULT '',
    display_composer            TEXT NOT NULL DEFAULT '',
    display_album               TEXT NOT NULL DEFAULT '',
    track_count                 INTEGER NOT NULL DEFAULT 0 CHECK (track_count >= 0),
    total_duration_samples_48k  BIGINT NOT NULL DEFAULT 0 CHECK (total_duration_samples_48k >= 0),
    album_integrated_lufs       REAL,
    updated_at                  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (storage_location_id, relative_dir)
);

ALTER TABLE media_files
    ADD COLUMN album_id               BIGINT REFERENCES media_albums(id) ON DELETE SET NULL,
    ADD COLUMN composer               TEXT NOT NULL DEFAULT '',
    ADD COLUMN effective_disc_number  SMALLINT NOT NULL DEFAULT 1 CHECK (effective_disc_number >= 1),
    ADD COLUMN effective_track_number INTEGER NOT NULL DEFAULT 1 CHECK (effective_track_number >= 0);

CREATE INDEX idx_media_files_album_order
    ON media_files (album_id, effective_disc_number, effective_track_number, relative_path);

-- 2. Broadcast-Unit Playlists (Priority Tiers, Equal-Tier Weights, Album Shuffle, Anti-Repeat)
ALTER TABLE playlists
    DROP CONSTRAINT IF EXISTS playlists_play_mode_check,
    DROP CONSTRAINT IF EXISTS playlists_weight_check;

ALTER TABLE playlists
    ADD COLUMN priority                       SMALLINT NOT NULL DEFAULT 10 CHECK (priority BETWEEN 1 AND 100),
    ADD COLUMN inter_album_pause_ms           INTEGER NOT NULL DEFAULT 2500 CHECK (inter_album_pause_ms BETWEEN 0 AND 30000),
    ADD COLUMN allow_mid_album_intermissions  BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN avoid_same_track_minutes       INTEGER NOT NULL DEFAULT 180 CHECK (avoid_same_track_minutes >= 0),
    ADD COLUMN avoid_same_album_minutes       INTEGER NOT NULL DEFAULT 720 CHECK (avoid_same_album_minutes >= 0),
    ADD COLUMN avoid_same_artist_minutes      INTEGER NOT NULL DEFAULT 60 CHECK (avoid_same_artist_minutes >= 0),
    ADD COLUMN avoid_same_composer            BOOLEAN NOT NULL DEFAULT FALSE;

ALTER TABLE playlists
    ALTER COLUMN play_mode SET DEFAULT 'track_shuffle',
    ADD CONSTRAINT playlists_play_mode_check
        CHECK (play_mode IN ('track_shuffle', 'album_shuffle', 'track_sequential', 'album_sequential')),
    ADD CONSTRAINT playlists_weight_check
        CHECK (weight BETWEEN 1 AND 100);

-- Dynamic Storage -> Artist -> Album Folder scopes bound to a playlist
CREATE TABLE playlist_scopes (
    id                          BIGSERIAL PRIMARY KEY,
    playlist_id                 BIGINT NOT NULL REFERENCES playlists(id) ON DELETE CASCADE,
    storage_location_id         BIGINT REFERENCES storage_locations(id) ON DELETE CASCADE,
    artist_folder               TEXT NOT NULL DEFAULT '',
    album_folder                TEXT NOT NULL DEFAULT '',
    is_exclude                  BOOLEAN NOT NULL DEFAULT FALSE,
    created_at                  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_playlist_scopes_playlist ON playlist_scopes (playlist_id);

-- 3. Rich Station-Timezone Schedule Recurrence
ALTER TABLE schedule_rules
    DROP CONSTRAINT IF EXISTS schedule_rules_boundary_policy_check;

ALTER TABLE schedule_rules
    ADD COLUMN recurrence_kind      TEXT NOT NULL DEFAULT 'weekly'
        CHECK (recurrence_kind IN ('daily', 'weekly', 'monthly_nth_weekday', 'monthly_day', 'once')),
    ADD COLUMN week_interval        SMALLINT NOT NULL DEFAULT 1 CHECK (week_interval BETWEEN 1 AND 52),
    ADD COLUMN nth_weekday          SMALLINT CHECK (nth_weekday IN (-1, 1, 2, 3, 4, 5)),
    ADD COLUMN day_of_month         SMALLINT CHECK (day_of_month BETWEEN 1 AND 31);

ALTER TABLE schedule_rules
    ALTER COLUMN boundary_policy SET DEFAULT 'finish_unit',
    ADD CONSTRAINT schedule_rules_boundary_policy_check
        CHECK (boundary_policy IN ('finish_unit', 'finish_track', 'strict'));

-- 4. Play History & Crash-Resilient Active Broadcast-Unit Cursor
CREATE TABLE station_play_history (
    id                          BIGSERIAL PRIMARY KEY,
    station_id                  BIGINT NOT NULL REFERENCES stations(id) ON DELETE CASCADE,
    playlist_id                 BIGINT REFERENCES playlists(id) ON DELETE SET NULL,
    unit_kind                   TEXT NOT NULL CHECK (unit_kind IN ('track', 'album', 'intermission')),
    unit_key                    TEXT NOT NULL,
    album_id                    BIGINT REFERENCES media_albums(id) ON DELETE SET NULL,
    media_file_id               BIGINT REFERENCES media_files(id) ON DELETE SET NULL,
    artist_key                  TEXT NOT NULL DEFAULT '',
    composer_key                TEXT NOT NULL DEFAULT '',
    aired_at                    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_station_play_history_lookup
    ON station_play_history (station_id, aired_at DESC);

CREATE TABLE station_unit_cursors (
    station_id                  BIGINT PRIMARY KEY REFERENCES stations(id) ON DELETE CASCADE,
    active_unit_id              TEXT NOT NULL,
    active_unit_kind            TEXT NOT NULL CHECK (active_unit_kind IN ('track', 'album', 'intermission')),
    track_index_in_unit         INTEGER NOT NULL DEFAULT 0 CHECK (track_index_in_unit >= 0),
    updated_at                  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

COMMIT;
