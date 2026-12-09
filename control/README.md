# `control/`: Go Control Plane, CLI, SFTP and Station Runner

This directory holds the Go services and command-line tools:

- **`shostakovich-control`:** loopback-only web API and embedded web UI, login sessions, station configuration, schedule planning, background job queue (local file, or PostgreSQL when `--postgres-dsn` is given), and validated `nginx` config rendering. Roles and TLS are not implemented yet (see the top-level README).
- **`shostakovich-nginx-reload`:** small root helper that installs the rendered nginx config, runs `nginx -t` with rollback, and reloads nginx when the control plane asks.
- **Embedded SFTP server:** SSH/SFTP access for bulk media management (`x/crypto/ssh` and `pkg/sftp`), using normal Studio logins with a per-user switch.
- **Storage and metadata:** guided off-jail/off-chroot storage verification (FreeBSD UFS/ZFS and Linux) and opt-in metadata and artwork clients (MusicBrainz and Cover Art Archive, GnuDB, Last.fm, all off by default). Lookahead caching for remote storage is not implemented yet.
- **`shostakovich-runner`:** init-agnostic per-station supervisor for each station's Rust audio engine and loopback Icecast process.
- **`shostakovich` CLI:** setup, storage preparation, metadata settings and account recovery.

See [../docs/ARCHITECTURE.md](../docs/ARCHITECTURE.md) for the target design.
