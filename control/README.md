# `control/` — Go Control Plane, CLI, SFTP & Station Runner

This directory houses the Go services and command-line tooling:

- **`shostakovich-control`:** Loopback/UDS-only web API, authentication/RBAC, station configuration, schedule materialization, PostgreSQL-backed background job queue, ACME TLS management, and validated `nginx` vhost rendering.
- **Embedded Bulk SFTP Server:** Station-scoped SSH/SFTP access (`x/crypto/ssh` + `pkg/sftp`) for bulk media management.
- **Storage & Metadata Workers:** Guided Off-Jail/Off-Chroot storage verification (FreeBSD UFS/ZFS & Linux), SFTP/WebDAV lookahead caching, `kqueue`/`inotify` content-hash sync, and opt-in metadata/artwork clients (MusicBrainz Cover Art Archive, GnuDB, Last.fm — all disabled by default).
- **`shostakovich-runner`:** Init-agnostic per-station supervisor managing each station's Rust audio engine and loopback Icecast process.
- **`shostakovich` CLI:** Full command-line parity with Web UI setup, storage preparation, metadata settings, and account recovery.

See [../docs/ARCHITECTURE.md](../docs/ARCHITECTURE.md) for full contracts.
