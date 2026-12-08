-- Shostakovich Phase 5.2 Schema: Pure-Random Toggle, Podcasts RSS & Media Cue Overlays
-- Copyright (C) 2026 Anne Skydancer and Shostakovich Contributors
-- SPDX-License-Identifier: GPL-3.0-only

BEGIN;

-- 1. Per-Playlist Pure-Random Toggle (Memoryless 1/N Dice Roll vs Deck-Style Shuffle)
ALTER TABLE playlists
    ADD COLUMN pure_random BOOLEAN NOT NULL DEFAULT FALSE;

-- 2. Native Station Podcasts & Recorded-Broadcast RSS Syndication (Pure Audio, Zero Social Media)
CREATE TABLE station_podcasts (
    id                  BIGSERIAL PRIMARY KEY,
    station_id          BIGINT NOT NULL UNIQUE REFERENCES stations(id) ON DELETE CASCADE,
    title               TEXT NOT NULL,
    subtitle            TEXT NOT NULL DEFAULT '',
    description         TEXT NOT NULL DEFAULT '',
    author              TEXT NOT NULL DEFAULT '',
    language            TEXT NOT NULL DEFAULT 'en',
    category            TEXT NOT NULL DEFAULT 'Music',
    is_enabled          BOOLEAN NOT NULL DEFAULT FALSE,
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE podcast_episodes (
    id                  BIGSERIAL PRIMARY KEY,
    podcast_id          BIGINT NOT NULL REFERENCES station_podcasts(id) ON DELETE CASCADE,
    guid                TEXT NOT NULL UNIQUE,
    title               TEXT NOT NULL,
    description         TEXT NOT NULL DEFAULT '',
    audio_filename      TEXT NOT NULL,
    mime_type           TEXT NOT NULL DEFAULT 'audio/mpeg',
    file_size_bytes     BIGINT NOT NULL DEFAULT 0 CHECK (file_size_bytes >= 0),
    duration_seconds    INTEGER NOT NULL DEFAULT 0 CHECK (duration_seconds >= 0),
    published_at        TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_podcast_episodes_pub ON podcast_episodes (podcast_id, published_at DESC);

COMMIT;
