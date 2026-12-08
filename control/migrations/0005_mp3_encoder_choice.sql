-- SPDX-License-Identifier: GPL-3.0-only
-- Migration 0005: Selectable per-mount MP3 encoder engine (`rusty_mp3` vs `mp3lame_rs`)

ALTER TABLE station_mounts
    ADD COLUMN IF NOT EXISTS mp3_encoder TEXT NOT NULL DEFAULT 'rusty_mp3'
    CHECK (mp3_encoder IN ('rusty_mp3', 'mp3lame_rs'));
