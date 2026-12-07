-- Shostakovich Baseline PostgreSQL Schema (Phase 0)
-- Copyright (C) 2026 Anne Skydancer and Shostakovich Contributors
-- SPDX-License-Identifier: GPL-3.0-only

BEGIN;

-- 1. Platform Setup & Permanent Claim Lock
-- Enforces one-time setup: once claimed_at is non-null, setup routes are permanently disabled
-- even if the users table is emptied or damaged.
CREATE TABLE platform_state (
    singleton_id        SMALLINT PRIMARY KEY DEFAULT 1 CHECK (singleton_id = 1),
    lifecycle_state     TEXT NOT NULL DEFAULT 'UNCLAIMED' CHECK (lifecycle_state IN ('UNCLAIMED', 'OWNED')),
    claimed_at          TIMESTAMPTZ,
    instance_name       TEXT NOT NULL DEFAULT 'Shostakovich',
    jail_or_chroot_name TEXT NOT NULL DEFAULT 'streaming-server',
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (
        (lifecycle_state = 'UNCLAIMED' AND claimed_at IS NULL) OR
        (lifecycle_state = 'OWNED' AND claimed_at IS NOT NULL)
    )
);

INSERT INTO platform_state (singleton_id, lifecycle_state) VALUES (1, 'UNCLAIMED');

-- 2. Users, Recovery Codes & RBAC
CREATE TABLE users (
    id                  BIGSERIAL PRIMARY KEY,
    email               TEXT NOT NULL UNIQUE,
    display_name        TEXT NOT NULL,
    password_argon2id   TEXT NOT NULL,
    is_platform_admin   BOOLEAN NOT NULL DEFAULT FALSE,
    is_disabled         BOOLEAN NOT NULL DEFAULT FALSE,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE user_recovery_codes (
    id                  BIGSERIAL PRIMARY KEY,
    user_id             BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    code_sha256         BYTEA NOT NULL,
    used_at             TIMESTAMPTZ,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- 3. Opt-In Online Metadata & Artwork Services (All OFF by Default)
CREATE TABLE metadata_services (
    service_key         TEXT PRIMARY KEY CHECK (service_key IN ('musicbrainz', 'gnudb', 'lastfm')),
    enabled             BOOLEAN NOT NULL DEFAULT FALSE,
    endpoint_url        TEXT,
    contact_user_agent  TEXT,
    encrypted_api_key   BYTEA,
    last_ok_at          TIMESTAMPTZ,
    last_error          TEXT,
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

INSERT INTO metadata_services (service_key, enabled, endpoint_url) VALUES
    ('musicbrainz', FALSE, 'https://musicbrainz.org/ws/2'),
    ('gnudb',       FALSE, 'https://gnudb.gnudb.org/~cddb/cddb.cgi'),
    ('lastfm',      FALSE, 'https://ws.audioscrobbler.com/2.0/');

-- 4. Named Storage Locations (In-Jail/Chroot, Off-Jail Local, SFTP, WebDAV)
CREATE TABLE storage_locations (
    id                  BIGSERIAL PRIMARY KEY,
    name                TEXT NOT NULL UNIQUE,
    purpose             TEXT NOT NULL CHECK (purpose IN ('media', 'recordings', 'podcasts', 'backups')),
    backend_kind        TEXT NOT NULL CHECK (backend_kind IN ('in_jail', 'off_jail_local', 'sftp', 'webdav')),
    access_mode         TEXT NOT NULL DEFAULT 'managed' CHECK (access_mode IN ('managed', 'existing_readonly', 'existing_shared_rw')),
    local_path          TEXT NOT NULL,
    host_path_hint      TEXT,
    host_fs_kind        TEXT CHECK (host_fs_kind IN ('freebsd_ufs', 'freebsd_zfs', 'linux_fs')),
    remote_config_enc   BYTEA,
    mount_sentinel_uuid UUID NOT NULL,
    quota_bytes         BIGINT NOT NULL DEFAULT 0 CHECK (quota_bytes >= 0),
    health_state        TEXT NOT NULL DEFAULT 'healthy' CHECK (health_state IN ('healthy', 'unavailable', 'degraded')),
    last_verified_at    TIMESTAMPTZ,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- 5. Stations
CREATE TABLE stations (
    id                          BIGSERIAL PRIMARY KEY,
    slug                        TEXT NOT NULL UNIQUE,
    name                        TEXT NOT NULL,
    description                 TEXT NOT NULL DEFAULT '',
    genre                       TEXT NOT NULL DEFAULT '',
    public_url                  TEXT NOT NULL DEFAULT '',
    hostname                    TEXT NOT NULL UNIQUE,
    timezone                    TEXT NOT NULL DEFAULT 'UTC',
    is_enabled                  BOOLEAN NOT NULL DEFAULT TRUE,

    -- Loopback ports (hidden behind nginx hostname routing)
    icecast_loopback_port       INTEGER NOT NULL UNIQUE CHECK (icecast_loopback_port BETWEEN 1024 AND 65535),
    dj_loopback_port            INTEGER NOT NULL UNIQUE CHECK (dj_loopback_port BETWEEN 1024 AND 65535),

    -- Audio processing & encoder sharing
    dsp_preset                  TEXT NOT NULL DEFAULT 'classical' CHECK (dsp_preset IN ('classical', 'general_radio', 'talk_podcast', 'custom')),
    dsp_config_json             JSONB NOT NULL DEFAULT '{}'::JSONB,
    share_encoders              BOOLEAN NOT NULL DEFAULT FALSE,

    -- HLS settings (matching AzuraCast defaults: 4s segments, 5 in playlist, 2 overhead)
    enable_hls                  BOOLEAN NOT NULL DEFAULT FALSE,
    hls_enable_on_public_player BOOLEAN NOT NULL DEFAULT FALSE,
    hls_is_default              BOOLEAN NOT NULL DEFAULT FALSE,
    hls_segment_length_sec      SMALLINT NOT NULL DEFAULT 4 CHECK (hls_segment_length_sec BETWEEN 1 AND 30),
    hls_segments_in_playlist    SMALLINT NOT NULL DEFAULT 5 CHECK (hls_segments_in_playlist BETWEEN 2 AND 30),
    hls_segments_overhead       SMALLINT NOT NULL DEFAULT 2 CHECK (hls_segments_overhead BETWEEN 0 AND 20),

    -- Platform-admin caps (0 = unlimited)
    max_bitrate_kbps            SMALLINT NOT NULL DEFAULT 0 CHECK (max_bitrate_kbps >= 0),
    max_mounts                  SMALLINT NOT NULL DEFAULT 0 CHECK (max_mounts >= 0),
    max_hls_streams             SMALLINT NOT NULL DEFAULT 0 CHECK (max_hls_streams >= 0),

    -- Assigned storage locations
    media_location_id           BIGINT NOT NULL REFERENCES storage_locations(id) ON DELETE RESTRICT,
    recordings_location_id      BIGINT NOT NULL REFERENCES storage_locations(id) ON DELETE RESTRICT,
    podcasts_location_id        BIGINT NOT NULL REFERENCES storage_locations(id) ON DELETE RESTRICT,

    created_at                  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at                  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- 6. Icecast Mount Points (MP3, Ogg Vorbis, AAC-LC)
CREATE TABLE station_mounts (
    id                          BIGSERIAL PRIMARY KEY,
    station_id                  BIGINT NOT NULL REFERENCES stations(id) ON DELETE CASCADE,
    mount_path                  TEXT NOT NULL CHECK (mount_path LIKE '/%'),
    display_name                TEXT NOT NULL,
    format                      TEXT NOT NULL DEFAULT 'mp3' CHECK (format IN ('mp3', 'vorbis', 'aac_lc')),
    bitrate_kbps                SMALLINT NOT NULL DEFAULT 128 CHECK (bitrate_kbps BETWEEN 16 AND 320),
    is_default                  BOOLEAN NOT NULL DEFAULT FALSE,
    is_visible_on_public_pages  BOOLEAN NOT NULL DEFAULT TRUE,
    is_public_yp                BOOLEAN NOT NULL DEFAULT FALSE,
    fallback_mount              TEXT,
    enable_autodj               BOOLEAN NOT NULL DEFAULT TRUE,
    relay_url                   TEXT,
    intro_path                  TEXT,
    max_listener_duration_sec   INTEGER NOT NULL DEFAULT 0 CHECK (max_listener_duration_sec >= 0),
    custom_listen_url           TEXT,
    icecast_overrides_json      JSONB NOT NULL DEFAULT '{}'::JSONB,
    UNIQUE (station_id, mount_path)
);

-- 7. Independent HLS Variant Streams (AAC-LC in MPEG-TS)
CREATE TABLE station_hls_streams (
    id                          BIGSERIAL PRIMARY KEY,
    station_id                  BIGINT NOT NULL REFERENCES stations(id) ON DELETE CASCADE,
    name                        TEXT NOT NULL,
    bitrate_kbps                SMALLINT NOT NULL DEFAULT 128 CHECK (bitrate_kbps BETWEEN 16 AND 320),
    UNIQUE (station_id, name)
);

-- 8. Lua 5.4 Hook Sections (Replacing AzuraCast's 6 Custom Liquidsoap Slots)
CREATE TABLE station_lua_hooks (
    id                          BIGSERIAL PRIMARY KEY,
    station_id                  BIGINT NOT NULL REFERENCES stations(id) ON DELETE CASCADE,
    hook_slot                   TEXT NOT NULL CHECK (hook_slot IN ('top', 'pre_playlists', 'pre_live', 'pre_crossfade', 'main', 'bottom')),
    is_enabled                  BOOLEAN NOT NULL DEFAULT FALSE,
    script_source               TEXT NOT NULL DEFAULT '',
    updated_by_user_id          BIGINT REFERENCES users(id) ON DELETE SET NULL,
    updated_at                  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (station_id, hook_slot)
);

-- 9. Media Catalog (Move-Safe Content Hash, BS.1770 Loudness, DRM & 2-Play Clipping Quarantine)
CREATE TABLE media_files (
    id                          BIGSERIAL PRIMARY KEY,
    storage_location_id         BIGINT NOT NULL REFERENCES storage_locations(id) ON DELETE CASCADE,
    relative_path               TEXT NOT NULL,
    content_blake3              BYTEA NOT NULL,
    file_size_bytes             BIGINT NOT NULL,
    mtime_utc                   TIMESTAMPTZ NOT NULL,
    duration_samples_48k        BIGINT NOT NULL DEFAULT 0,

    -- Base tags from file (station-specific overrides live in station_media_overlays)
    title                       TEXT NOT NULL DEFAULT '',
    artist                      TEXT NOT NULL DEFAULT '',
    album                       TEXT NOT NULL DEFAULT '',
    album_artist                TEXT NOT NULL DEFAULT '',
    disc_number                 SMALLINT,
    track_number                SMALLINT,
    musicbrainz_release_id      TEXT,

    -- Loudness (ITU-R BS.1770-4 / EBU R128)
    integrated_lufs             REAL,
    album_integrated_lufs       REAL,
    true_peak_dbfs              REAL,

    -- Source hygiene flags
    is_encrypted                BOOLEAN NOT NULL DEFAULT FALSE,
    is_clipped                  BOOLEAN NOT NULL DEFAULT FALSE,
    is_missing                  BOOLEAN NOT NULL DEFAULT FALSE,

    scanned_at                  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (storage_location_id, relative_path)
);

CREATE INDEX idx_media_files_content_hash ON media_files (storage_location_id, content_blake3);

-- Per-station metadata overlays & 2-airing clipped-file quarantine tracking
CREATE TABLE station_media_overlays (
    station_id                  BIGINT NOT NULL REFERENCES stations(id) ON DELETE CASCADE,
    media_file_id               BIGINT NOT NULL REFERENCES media_files(id) ON DELETE CASCADE,
    title_override              TEXT,
    artist_override             TEXT,
    album_override              TEXT,
    cue_in_samples_48k          BIGINT,
    cue_out_samples_48k         BIGINT,
    crossfade_samples_48k       BIGINT,
    clipped_play_count          SMALLINT NOT NULL DEFAULT 0 CHECK (clipped_play_count >= 0),
    is_quarantined_clipped      BOOLEAN NOT NULL DEFAULT FALSE,
    quarantined_at              TIMESTAMPTZ,
    PRIMARY KEY (station_id, media_file_id)
);

-- 10. Playlists & Timezone/DST Schedule Rules
CREATE TABLE playlists (
    id                          BIGSERIAL PRIMARY KEY,
    station_id                  BIGINT NOT NULL REFERENCES stations(id) ON DELETE CASCADE,
    name                        TEXT NOT NULL,
    is_enabled                  BOOLEAN NOT NULL DEFAULT TRUE,
    play_mode                   TEXT NOT NULL DEFAULT 'shuffle' CHECK (play_mode IN ('sequential', 'shuffle', 'random', 'complete_album_ordered', 'album_shuffle')),
    gapless_album_movements     BOOLEAN NOT NULL DEFAULT TRUE,
    weight                      SMALLINT NOT NULL DEFAULT 3 CHECK (weight BETWEEN 1 AND 25),
    is_jingle                   BOOLEAN NOT NULL DEFAULT FALSE,
    is_fallback                 BOOLEAN NOT NULL DEFAULT FALSE,
    allow_requests              BOOLEAN NOT NULL DEFAULT TRUE,
    UNIQUE (station_id, name)
);

CREATE TABLE playlist_items (
    playlist_id                 BIGINT NOT NULL REFERENCES playlists(id) ON DELETE CASCADE,
    media_file_id               BIGINT NOT NULL REFERENCES media_files(id) ON DELETE CASCADE,
    position                    INTEGER NOT NULL,
    PRIMARY KEY (playlist_id, media_file_id)
);

CREATE TABLE schedule_rules (
    id                          BIGSERIAL PRIMARY KEY,
    playlist_id                 BIGINT NOT NULL REFERENCES playlists(id) ON DELETE CASCADE,
    start_time_local            TIME NOT NULL,
    end_time_local              TIME NOT NULL,
    days_of_week_mask           SMALLINT NOT NULL DEFAULT 127 CHECK (days_of_week_mask BETWEEN 1 AND 127),
    start_date                  DATE,
    end_date                    DATE,
    boundary_policy             TEXT NOT NULL DEFAULT 'finish_track' CHECK (boundary_policy IN ('strict', 'finish_track', 'finish_album', 'fit')),
    dst_policy                  TEXT NOT NULL DEFAULT 'skip_missing_run_once_ambiguous' CHECK (dst_policy IN ('skip_missing_run_once_ambiguous', 'shift_spring_forward'))
);

-- 11. PostgreSQL-Backed Transactional Background Job Queue (Replaces Redis + Supervisor)
CREATE TABLE background_jobs (
    id                          BIGSERIAL PRIMARY KEY,
    queue_name                  TEXT NOT NULL DEFAULT 'default',
    job_kind                    TEXT NOT NULL,
    payload_json                JSONB NOT NULL DEFAULT '{}'::JSONB,
    state                       TEXT NOT NULL DEFAULT 'ready' CHECK (state IN ('ready', 'running', 'completed', 'failed')),
    attempts                    SMALLINT NOT NULL DEFAULT 0,
    max_attempts                SMALLINT NOT NULL DEFAULT 5,
    run_at                      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    locked_at                   TIMESTAMPTZ,
    last_error                  TEXT,
    created_at                  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_background_jobs_claim ON background_jobs (queue_name, run_at) WHERE state = 'ready';

COMMIT;
