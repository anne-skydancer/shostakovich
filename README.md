# Shostakovich

**Shostakovich** is a clean-room internet radio platform in the spirit of AzuraCast, built natively for **FreeBSD jails** and **Linux chroots** with **no Docker, no PHP, no Liquidsoap and no Redis**. It is designed around classical music: whole albums, gapless movements and preserved dynamic range.

Licensed under **GNU GPL-3.0** ([LICENSE](LICENSE)).

> [!IMPORTANT]
> **Status: v0.1 private preview.** Shostakovich is meant for a single owner on a trusted network. There is **no TLS** and **no per-user permission checks** yet, so do not expose the management UI to the internet. The FreeBSD package is the supported install path; the Linux packages are not yet installable as shipped. See [What works today](#what-works-today) and [`TODO.md`](TODO.md).

---

## Architecture

- **Rust (`engine/`)**: one real-time `48 kHz f32` audio engine per station. Handles album playback, the broadcast DSP chain (including a dynamic-range-preserving `Classical` preset), live DJ and WebDJ takeover, Icecast encoding (`MP3`, `Ogg Vorbis`, `AAC-LC`) and `HLS`.
- **Lua 5.4 (`mlua`)**: sandboxed station hook scripts, used where AzuraCast uses Liquidsoap.
- **Go (`control/`)**: control plane with REST and WebSocket API, background job queue, embedded SFTP server, station runner, nginx reload helper and the `shostakovich` CLI.
- **State**: a JSON state file (`platform_state.json`) under the data folder. PostgreSQL is optional and currently only mirrors that file.
- **Stock `nginx`**: the public front door, with hostname routing, stream proxying and static HLS. The Go control plane stays off the listener audio path.
- **Icecast**: one isolated loopback stream server per station.
- **Web UI**: a Vue 3 management UI, WebDJ and public player embedded in the control plane (`control/internal/web/ui/`). It is plain JavaScript with Vue vendored locally, needs no build step, and loads nothing from external CDNs.

## What works today

- **Playback.** Autonomous per-station engine runs from its last snapshot and resumes mid-album after a crash or reboot. Albums play in disc and track order, with album-level loudness gain (ITU-R BS.1770-4) and a true-peak ceiling.
- **Outputs.** Several Icecast mounts per station (`MP3` with a choice of Classical reference or fast encoder, `Ogg Vorbis`, and `AAC-LC` via ffmpeg), plus optional multi-bitrate `HLS` that can be switched on and off.
- **Media library.** Browser upload with progress, SFTP upload on port `2022` using normal Studio logins (per-user SFTP switch), folder browser, audition, metadata and disc-order editor, waveform cue editor, and clipped or DRM-protected file detection.
- **Playlists.** Four modes (random or sequential, albums or tracks), anti-repeat cooldowns, and either Dynamic Folders or a full-library selection list.
- **Live.** Browser WebDJ with crossfade and optional recording. Icecast-compatible DJ sources (BUTT, Mixxx) reach the engine only on loopback for now.
- **Metadata services.** MusicBrainz and Cover Art Archive, GnuDB and Last.fm, all **off by default**. There are no social-media hooks and no outbound webhooks.
- **Podcast feed.** An RSS 2.0 feed is generated per station.
- **Packaging.** FreeBSD port and `pkg`, `rc.d` service, and a VNET jail bootstrap that wires nginx.

## In progress

Tracked in [`TODO.md`](TODO.md) (audit remediation, stages 2, 3 and L):

- **TLS.** Certificates from an external ACME client first, then built-in ACME. Until then streams and the UI are plain HTTP.
- **Roles.** Admin and per-station permission checks on every API route. Today any logged-in user can do anything.
- **Streamed decoding.** Today each track is decoded whole into memory at track change, which stalls long movements.
- **Play history and replanning.** Engine events (`event.*` in [`docs/IPC_CONTRACT.md`](docs/IPC_CONTRACT.md)) are not implemented yet, so anti-repeat history and clipped-file quarantine counts are not recorded, and the plan of upcoming units is not refreshed automatically.
- **Encrypted secrets at rest.** Remote storage credentials and stream passwords are stored in plain text in owner-only files.
- **Linux packages.** Debian, RPM and Arch builds and the chroot service files need fixes before they install and start.

## Roadmap (not implemented)

- API keys
- Icecast relays
- Listener analytics (DB-IP Lite)
- Backup **restore** (backup create and verify exist)
- SFTP/WebDAV lookahead caching for remote storage
- Linux kernel sandboxing (Landlock and seccomp-bpf). The service files set `no_new_privs`, but the daemons apply no sandbox policy of their own.
- AzuraCast importer beyond the current **dry run**

## Known limitations

- **Podcast audio** lives under `/var/db/shostakovich` (mode `0750`), which nginx cannot read, so enclosure downloads fail until this is moved.
- The `qualify` self-test uses an embedded stand-in for Icecast when none is installed. A pass does not prove that the installed services work together.

## Target platforms

- **FreeBSD (supported):** VNET jails on ZFS or UFS, `pkg` package, `rc.d` service.
- **Linux (not yet installable):** chroot layout with `s6`, `dinit`, OpenRC and `systemd` service definitions, plus `DEB`, `RPM` and Arch `PKGBUILD` specs.
- **WSL2:** development and qualification lane.

## Repository layout

- [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md): the target design and phased roadmap. It describes the finished system, not v0.1.
- [`engine/`](engine/): Rust audio engine, DSP chain and Lua runtime
- [`control/`](control/): Go control plane, runner, SFTP server, web UI and CLI
- [`packaging/`](packaging/): FreeBSD port, Linux packaging specs, nginx templates and service definitions

## License

Copyright (C) Shostakovich Contributors.  
Distributed under the terms of the **GNU General Public License v3.0**. See [LICENSE](LICENSE) for details.
