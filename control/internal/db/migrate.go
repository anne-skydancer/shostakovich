// SPDX-License-Identifier: GPL-3.0-only

// Package db provides pure-Go (CGO_ENABLED=0) PostgreSQL connection management,
// advisory-locked schema migration execution, state snapshot persistence, and
// transactional FOR UPDATE SKIP LOCKED background job processing (replacing Redis + Supervisor).
package db

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/anne-skydancer/shostakovich/control/migrations"
	_ "github.com/lib/pq"
)

// Advisory lock key ("SHOSTAKO" in ASCII hex truncated to int64) serializing concurrent migrators.
const migrationAdvisoryLockID int64 = 0x53484f5354414b4f

// OpenPostgres opens and verifies a pure-Go PostgreSQL connection pool supporting
// both Unix Domain Sockets (e.g. `host=/tmp dbname=shostakovich sslmode=disable`)
// inside a FreeBSD jail / Linux chroot and TCP/TLS DSNs.
func OpenPostgres(ctx context.Context, dsn string) (*sql.DB, error) {
	conn, err := sql.Open("postgres", dsn)
	if err != nil {
		return nil, fmt.Errorf("db open: %w", err)
	}
	conn.SetMaxOpenConns(16)
	conn.SetMaxIdleConns(4)
	conn.SetConnMaxLifetime(30 * time.Minute)

	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := conn.PingContext(pingCtx); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("db ping: %w", err)
	}
	return conn, nil
}

// ApplyMigrations applies any unapplied embedded SQL migrations in lexical order
// under a PostgreSQL session advisory lock, plus ensures the platform KV mirror
// table exists for hybrid atomic state sync.
func ApplyMigrations(ctx context.Context, conn *sql.DB) ([]string, error) {
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, migrationAdvisoryLockID); err != nil {
		return nil, fmt.Errorf("acquire migration advisory lock: %w", err)
	}
	defer func() {
		_, _ = conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock($1)`, migrationAdvisoryLockID)
	}()

	if _, err := conn.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version    TEXT PRIMARY KEY,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		);
		CREATE TABLE IF NOT EXISTS platform_document_mirror (
			singleton_id SMALLINT PRIMARY KEY DEFAULT 1 CHECK (singleton_id = 1),
			payload_json JSONB NOT NULL,
			updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
		);
	`); err != nil {
		return nil, fmt.Errorf("ensure schema_migrations: %w", err)
	}

	all, err := migrations.All()
	if err != nil {
		return nil, err
	}

	var applied []string
	for _, m := range all {
		var exists bool
		if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version = $1)`, m.Version).Scan(&exists); err != nil {
			return applied, fmt.Errorf("check migration %s: %w", m.Version, err)
		}
		if exists {
			continue
		}
		if _, err := conn.ExecContext(ctx, m.SQL); err != nil {
			return applied, fmt.Errorf("apply migration %s: %w", m.Version, err)
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, m.Version); err != nil {
			return applied, fmt.Errorf("record migration %s: %w", m.Version, err)
		}
		applied = append(applied, m.Version)
	}
	return applied, nil
}

// SavePlatformDocument atomically persists the serialized platform document into PostgreSQL
// alongside enforcing the irreversible platform_state OWNED lock inside PostgreSQL.
func SavePlatformDocument(ctx context.Context, conn *sql.DB, jsonBytes []byte, isOwned bool, instanceHost string) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO platform_document_mirror (singleton_id, payload_json, updated_at)
		VALUES (1, $1::jsonb, NOW())
		ON CONFLICT (singleton_id) DO UPDATE
		SET payload_json = EXCLUDED.payload_json, updated_at = NOW()
	`, string(jsonBytes)); err != nil {
		return fmt.Errorf("upsert platform_document_mirror: %w", err)
	}

	if isOwned {
		if _, err := tx.ExecContext(ctx, `
			UPDATE platform_state
			SET lifecycle_state = 'OWNED',
			    claimed_at = COALESCE(claimed_at, NOW()),
			    instance_name = $1
			WHERE singleton_id = 1
		`, instanceHost); err != nil {
			return fmt.Errorf("lock postgres platform_state OWNED: %w", err)
		}
	}

	return tx.Commit()
}

// LoadPlatformDocument retrieves the persisted platform document and PostgreSQL's
// independent OWNED lock state so DB-level and disk-level OWNED locks reinforce each other.
func LoadPlatformDocument(ctx context.Context, conn *sql.DB) (payload []byte, pgOwned bool, err error) {
	var lifecycle string
	if err := conn.QueryRowContext(ctx, `SELECT lifecycle_state FROM platform_state WHERE singleton_id = 1`).Scan(&lifecycle); err == nil {
		pgOwned = (lifecycle == "OWNED")
	}

	var raw string
	qErr := conn.QueryRowContext(ctx, `SELECT payload_json::text FROM platform_document_mirror WHERE singleton_id = 1`).Scan(&raw)
	if qErr == sql.ErrNoRows {
		return nil, pgOwned, nil
	}
	if qErr != nil {
		return nil, pgOwned, qErr
	}
	return []byte(raw), pgOwned, nil
}
