# Shostakovich

**Shostakovich** is a ground-up, clean-room internet radio and personal/public audio broadcasting platform functionally equivalent to AzuraCast—built natively for **FreeBSD jails** and **Linux chroots** (including WSL2) with **no Docker, no PHP, no Liquidsoap, no Redis, and no proprietary components**.

Licensed under **GNU GPL-3.0** ([LICENSE](LICENSE)).

---

## Core Architecture

- **Lua 5.4 (`mlua`)** — Embedded station broadcast scripting and custom operator hook slots, replacing Liquidsoap.
- **Rust (`engine/`)** — Per-station real-time `48 kHz f32` audio engine: gapless album playback, built-in open broadcast DSP (`master_me` + native Rust blocks replacing Stereo Tool, including a dynamic-range-preserving `Classical` preset), live DJ & WebDJ takeover, multi-mount Icecast encoding (`MP3`, `Ogg Vorbis`, `AAC-LC`), and independent multi-bitrate `HLS` (`AAC-LC` in `MPEG-TS`).
- **Go (`control/`)** — Control plane, REST/WebSocket API, PostgreSQL job queue, embedded bulk SFTP server, ACME TLS management, init-agnostic station runner, and `shostakovich` CLI.
- **PostgreSQL** — Single source of truth for configuration, media catalog, schedules, analytics, and transactional background jobs.
- **Stock `nginx`** — Mandatory public front door (TLS, hostname routing, zero-downtime `/listen/*` proxying, static HLS serving, and TLS SNI DJ ingress) keeping the Go control plane completely off the listener audio path.
- **Icecast** — One isolated loopback stream server per station.
- **Vue 3 + TypeScript (`web/`)** — Clean-room management UI, WebDJ, and public station player pages.

## Key Broadcast Capabilities (`v0.1.0`)

- **Dedicated Visual Media & Playlist Studio (Zero External CDNs):**
  - **Media › Music Files:** Directory breadcrumb explorer, browser drag-and-drop / folder upload with live progress bar, bulk SFTP upload option (`port 2022` using unified Studio logins with per-user SFTP toggle), inline audio auditioning, non-destructive metadata & multi-disc ordering editor, sample-accurate `48 kHz` SVG waveform cue editor, and batch playlist assignment.
  - **Media › Playlists:** Four playback modes (`Random Albums`, `Random Tracks`, `Sequential Albums`, `Sequential Tracks`) with mandatory deck-cycle exhaustion and anti-repeat cooldowns, sacred whole-album completion across schedule transitions, and streamlined **Either / Or** media assignment (`Dynamic Folders` auto-syncing future uploads vs. full-library `Library Selection List` with one-click whole-album and individual track checkboxes).
- **Simultaneous Multi-Mount Icecast & Toggleable Adaptive HLS:**
  - Simultaneous `64`–`320 kbps` `MP3`, `Ogg Vorbis`, and `AAC-LC` mounts per station, with selectable **Classical & Acoustic Reference** vs. **General Music / Fast** MP3 psychoacoustic profiles and live ON/OFF adaptive multi-bitrate `HLS` (`/<station>/hls/live.m3u8`).
- **ITU-R BS.1770-4 Loudness, Open 48 kHz Broadcast DSP & Browser WebDJ:**
  - Album-integrated and track-integrated LUFS + `4x` oversampled True-Peak scanning, clipped/DRM media quarantine, zero-plugin `48 kHz` stereo WebSocket WebDJ with equal-power crossfade and MP3 broadcast recording, static `nginx` RSS 2.0 podcast syndication, and three strictly opt-in online metadata services (`MusicBrainz & Cover Art Archive`, `GnuDB`, `Last.fm` — all OFF by default, zero social-media hooks).

## Target Platforms & Init Neutrality

- **FreeBSD:** VNET jails on **ZFS** or **UFS**, native `pkg` packages, and `rc.d` (`rc.subr` + `daemon(8)`) service scripts.
- **Linux:** Hardened chroot with self-applied kernel isolation (`no_new_privs`, Landlock, `seccomp-bpf`), prebuilt `DEB` & `RPM` packages, **Arch Linux `PKGBUILD`** / source builds, and first-class service definitions for **`s6`**, **`dinit`**, **OpenRC**, and **`systemd`**.
- **WSL2:** Linux chroot qualification lane with direct-launch supervision.

## Repository Layout

- [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) — Complete Architecture Specification (Edition 2.1) & 7-phase roadmap
- [`engine/`](engine/) — Rust per-station audio engine, DSP chain, and Lua 5.4 runtime
- [`control/`](control/) — Go control plane, station runner, embedded SFTP server, and CLI
- [`web/`](web/) — Clean-room Vue 3 + TypeScript web interface and public players
- [`packaging/`](packaging/) — Native packaging specs, `nginx` templates, and `rc.d` / `s6` / `dinit` / OpenRC / `systemd` service definitions

## License

Copyright (C) Shostakovich Contributors.  
Distributed under the terms of the **GNU General Public License v3.0** — see [LICENSE](LICENSE) for details.
