-- Shostakovich Phase 5 Schema: Unified-Account SFTP Toggle, Station RBAC & Live DJ Accounts
-- Copyright (C) 2026 Anne Skydancer and Shostakovich Contributors
-- SPDX-License-Identifier: GPL-3.0-only

BEGIN;

-- 1. Unified User SFTP Toggle & Optional Per-User SSH Public Keys (No Separate SFTP Users Needed)
ALTER TABLE users
    ADD COLUMN can_use_sftp        BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN ssh_authorized_keys TEXT[] NOT NULL DEFAULT '{}'::TEXT[];

-- Per-station RBAC permissions scoping both Web UI and unified virtual-root SFTP access
CREATE TABLE user_station_permissions (
    user_id             BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    station_id          BIGINT NOT NULL REFERENCES stations(id) ON DELETE CASCADE,
    role_name           TEXT NOT NULL DEFAULT 'manager' CHECK (role_name IN ('manager', 'dj_manager', 'media_editor', 'viewer')),
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (user_id, station_id)
);

-- 2. Live DJ Streamer Credentials (Icecast SOURCE / HTTP PUT)
CREATE TABLE station_dj_accounts (
    id                  BIGSERIAL PRIMARY KEY,
    station_id          BIGINT NOT NULL REFERENCES stations(id) ON DELETE CASCADE,
    username            TEXT NOT NULL,
    password_argon2id   TEXT NOT NULL,
    display_name        TEXT NOT NULL DEFAULT '',
    is_enabled          BOOLEAN NOT NULL DEFAULT TRUE,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (station_id, username)
);

COMMIT;
