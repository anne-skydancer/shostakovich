# Shostakovich Architecture Specification (Edition 2.1)

**License:** GNU General Public License v3.0 (`GPL-3.0`)  
**Status:** Baseline Architecture Blueprint (Clean-Room Specification)

> **This document describes the target design, not v0.1.** Several parts (ACME TLS, roles and API keys, PostgreSQL as the source of truth, Landlock and seccomp, relays, analytics, restore, lookahead caching, the engine event channel) are not implemented yet. See the README sections *What works today*, *In progress* and *Roadmap* for the current state.

---

## 1. Executive Summary

**Shostakovich** is a ground-up, clean-room internet radio and personal/public audio broadcasting platform functionally equivalent to AzuraCast, built natively for **FreeBSD jails** and **Linux chroots** (including WSL2) without Docker.

- **Lua 5.4** replaces **Liquidsoap**: station broadcast logic and custom operator hooks live in sandboxed Lua scripts embedded inside each station's engine.
- **Rust** powers the **per-station real-time audio engine**: deterministic `48 kHz` float PCM sample clock, decoding, gapless classical album playback, built-in open broadcast DSP (`master_me` + native Rust blocks replacing proprietary Stereo Tool), live DJ takeover, multi-mount Icecast encoding, and multi-bitrate HLS packaging.
- **Go** replaces **PHP, Redis, and Supervisor**: control plane, REST/WebSocket API, PostgreSQL-backed background job queue, embedded SFTP server for bulk media management, ACME certificate automation, and per-station process supervision.
- **PostgreSQL** replaces MariaDB/SQLite/Redis as the single relational and job-queue data store.
- **Stock `nginx`** is the mandatory public edge: TLS termination, hostname-based virtual hosting, zero-downtime `/listen/*` proxying, static HLS segment serving, `X-Accel-Redirect` media downloads, and TLS SNI routing for live DJ clients.
- **Icecast** remains the continuous stream server, running one isolated loopback instance per station.

Nothing proprietary is shipped, and no upload hooks exist for closed-source binaries (no Stereo Tool, no Shoutcast, no Rocket Streaming Audio Server, no `fdk-aac`).

---

## 2. Settled Architectural Decisions

| Area | Decision | Rationale |
| --- | --- | --- |
| **Project License** | `GPL-3.0` (clean-room, zero copied AGPL code) | Strong open-source copyleft for binary packages without AGPL network-clause contamination from AzuraCast. |
| **Station Scripting** | Lua 5.4 embedded in Rust (`mlua`, MIT) | Replaces Liquidsoap (which is absent from FreeBSD packages), covering both built-in graph wiring and AzuraCast's 6 custom hook points. |
| **Audio Engine** | Rust (one process per station) | Real-time `48 kHz f32` stereo mixer/DSP/encoder loop; memory-safe; never blocks on GC, DB, or network I/O. |
| **Control Plane** | Go (loopback/UDS only, never on listener path) | Replaces PHP/Symfony, Redis queue, and Python `supervisord` in one static binary with embedded SFTP server. |
| **Public Edge** | Mandatory stock `nginx` (no OpenResty requirement) | Keeps Go out of the audio path; restarts/upgrades of Go drop zero listeners; available in official core repos on every target OS. |
| **Stream Server** | Icecast (one loopback process per station) | Per-station failure isolation, ICY metadata interleaving, listener ring buffers, fallback mounts, and relay support. |
| **Outputs** | Icecast mounts (`MP3`, `Ogg Vorbis`, `AAC-LC`) + separate `HLS` (`AAC-LC` in MPEG-TS) | Full multi-mount and multi-bitrate parity behind a Rust `AudioEncoder` trait: pure-Rust crates (`rusty_mp3`, `oxivorbis`) immediately, with a parallel safe-Rust port of `libmp3lame` swapping in once qualified (`FFmpeg` native AAC-LC for AAC/HLS). |
| **Inputs** | All standard formats incl. FLAC, WAV, MP3, Vorbis, Opus, ALAC, M4A/AAC | Non-DRM M4A/AAC plays natively; DRM/encrypted tracks are flagged `"encrypted, cannot play"` during scan and excluded from rotation. |
| **Audio Processing** | Built-in GPL-3.0 DSP (`master_me` Faust→Rust + custom blocks + `ebur128`) | Open replacement for Stereo Tool with `Classical` (album-gain preserving dynamic range) and `General Radio` presets. |
| **Clipped Files Rule** | Offline clip detection; air at most **2 times**, then quarantine from rotation | Protects broadcast quality without deleting operator files; quarantined tracks appear on an operator review list. |
| **Storage Model** | Named Storage Locations: In-jail/chroot, Off-jail/chroot host mount, SFTP, WebDAV | Supports new folders and existing host music libraries in place (read-only or shared-group read-write) with guided host instructions. |
| **Online Metadata** | MusicBrainz/Cover Art Archive, GnuDB (titles), Last.fm (encrypted API key) | **All OFF by default**; operator explicitly enables each via Web UI or CLI. Embedded track tags and folder images always checked first. |
| **Target Platforms** | FreeBSD VNET jail (ZFS or UFS), Linux hardened chroot, WSL2 chroot lane | Native `pkg`, `DEB`, `RPM`, Arch `PKGBUILD`, and source builds. First-class service files for FreeBSD `rc.d`, `s6`, `dinit`, OpenRC, and `systemd`. |
| **Setup & Admin** | Parity between Web UI and `shostakovich` CLI | Admin names jails/paths freely (e.g. `streaming-server`); one-time initial owner setup permanently disables setup routes after claim. |

---

## 3. Process Topology & Failure Domains

```mermaid
flowchart TD
    Listeners["Listeners & Browsers (IPv4 / IPv6)"] -->|"HTTPS :443 (Host-based routing)"| Nginx["nginx Public Edge (TLS, HTTP/2, static HLS, stream SNI)"]
    DJs["Live DJ Clients (BUTT, Mixxx, etc.)"] -->|"TLS SNI :8443 (SOURCE/PUT) or HTTPS PUT :443"| Nginx
    SFTPClients["Bulk Media SFTP Clients"] -->|"SSH/SFTP Port"| GoControl["Go Control Plane (shostakovich-control)"]

    Nginx -->|"/ , /api/* , /ws/*"| GoControl
    Nginx -->|"/listen/*.mp3, *.ogg, *.m4a (proxy_buffering off)"| Icecast["Per-Station Icecast (127.0.0.1:port)"]
    Nginx -->|"/listen/hls/*.m3u8, *.ts (static sendfile)"| HLSDir["Station Runtime HLS Dir (tmpfs/disk)"]
    Nginx -->|"SNI stream passthrough"| RustEngine["Per-Station Rust Audio Engine"]

    GoControl <-->|"Unix Socket / Loopback SQL"| PG[("PostgreSQL (State + Job Queue)")]
    GoControl -->|"Validated vhost write + privsep helper"| NginxReload["shostakovich-nginx-reload (nginx -t && reload)"]
    GoControl <-->|"Control IPC (UDS)"| Runner["Per-Station Runner (shostakovich-runner)"]

    Runner -->|"Supervises"| RustEngine
    Runner -->|"Supervises"| Icecast
    RustEngine -->|"Persistent local source feeds"| Icecast
    RustEngine -->|"Atomic MPEG-TS & M3U8 writes"| HLSDir
    RustEngine -.->|"Read-only media/cache access"| Storage["Assigned Media / Local Lookahead Cache"]
```

### Failure-Domain Invariants
1. **Control-Plane Independence:** `shostakovich-control` binds loopback/Unix sockets only and never proxies listener audio. Restarting or upgrading the Go control plane drops **zero** listener connections and **zero** active broadcasts.
2. **Autonomous Station Playback:** Each station's Rust engine holds a persisted schedule/playlist snapshot and direct **read-only** filesystem access to its assigned media/cache roots (and read-write access only to its own `runtime/hls/` and `recordings/` folders). A station continues transitioning cleanly across tracks and symphony movements even while `shostakovich-control` or PostgreSQL is offline for maintenance.
3. **Single Supervision Hierarchy:** The OS init system supervises `shostakovich-control` and `shostakovich-runner`; `shostakovich-runner` alone supervises per-station `{rust-engine, icecast}` children. No two supervisors ever race over the same child PID.
4. **Privilege-Separated Edge Reloads:** `shostakovich-control` runs unprivileged, renders strictly validated station vhost files into an included directory (never `/etc/nginx/nginx.conf`), and invokes a minimal privileged helper whose sole action is `nginx -t` followed by `nginx -s reload` (with automatic rollback to last-known-good on failure).
5. **Portless External Stream URLs (`http(s)://<host>/<station>/stream/<mount>`):** Icecast binds loopback (`127.0.0.1:<station_port>`) only—never exposing port numbers externally. Stock `nginx` exposes `http://<host>/<station>/stream/<mount>` on `:80` (without forcing an HTTPS redirect so legacy/external stream players work directly) and `https://<host>/<station>/stream/<mount>` on `:443` (while redirecting `/` and `/api/*` on `:80` to HTTPS `:443`). Stream locations enforce `proxy_buffering off;`, forward `Icy-MetaData: 1`, and pass `X-Forwarded-For` paired with `<x-forwarded-for>127.0.0.1</x-forwarded-for>` in `icecast.xml`.

---

## 4. Per-Station Audio Engine, Mounts & HLS

### 4.1 Real-Time Audio Contract
- **Internal Domain:** Fixed `48 kHz`, 2-channel interleaved/planar `f32` PCM, driven by a monotonic sample-clock render loop.
- **Non-Blocking Rule:** The render thread never allocates unbounded memory, blocks on mutexes held by I/O threads, touches sockets/filesystems directly, or invokes Lua. Dedicated background threads decode upcoming tracks into lock-free ring buffers seconds ahead and drain encoded output rings asynchronously. A stalled downstream relay or Icecast mount drops/reconnects its own consumer ring without stalling the master mix or sibling outputs.

### 4.2 Input Decoding, Gapless Playback & Source Hygiene
- **Decoder Strategy:** Memory-safe pure-Rust decoding (`Symphonia`, MPL-2.0) handles standard library formats in-process (FLAC, WAV, AIFF, MP3, Ogg Vorbis, Opus, ALAC, AAC-LC/M4A). Exotic or patent-legacy formats supported by FFmpeg (HE-AAC v1/v2, WMA, APE) decode via an isolated `ffmpeg` (LGPL) decode worker/ingest pipeline so C demuxer vulnerabilities cannot corrupt the live mixer process.
- **Gapless Trimming:** Sample-accurate encoder delay and padding removal using LAME/Xing headers, Vorbis/Opus granule positions, FLAC sample counts, and MP4 `iTunSMPB`/edit-list atoms.
- **DRM / Copy-Protection Detection:** Encrypted containers (such as FairPlay-locked Apple Music subscription `.m4p`/`.m4a` files) are detected during media scan, marked `"encrypted, cannot play"` in the media catalog, and excluded from rotation rather than failing on air.
- **Clipped Source Files Quarantine:** Offline ingest analysis measures true-peak and consecutive clipped sample runs. Files flagged as clipped are permitted to air **at most twice** (`clipped_play_count <= 2`); once the count reaches 2, AutoDJ automatically skips the file, marks it inactive in rotation (without deleting or altering the file on disk), and surfaces it in the station's **Quarantined / Clipped Media** operator review list.

### 4.3 Multi-Mount Icecast & Independent Multi-Bitrate HLS
Stations match AzuraCast's output model using open GPL-compatible codecs:

| Output Family | Codec / Container | Encoder | Key Capabilities |
| --- | --- | --- | --- |
| **Icecast Mounts** | MP3 (`.mp3`), Ogg Vorbis (`.ogg`), AAC-LC in ADTS (`.m4a` / `.aac`) | `rusty_mp3` → safe-Rust `libmp3lame` port (`Apache-2.0` / `LGPL-2.0+`), `oxivorbis` (`Apache-2.0`), `FFmpeg` native AAC-LC (`LGPL`) | Multiple mounts per station (e.g. `/stream.mp3` 128k, `/stream-hq.mp3` 320k, `/stream.ogg`, `/stream.m4a`); behind a trait so the parallel safe-Rust `libmp3lame` port drops in seamlessly once qualified. |
| **HLS Streams** | AAC-LC in `MPEG-TS` (`.ts` + master/variant `.m3u8`) | `FFmpeg` native AAC-LC + TS segmenter | Independent of Icecast. Multiple bitrate variants per station; defaults: **4 s** segments, **5** in playlist + **2** retained on disk; served statically by `nginx`. |

- **Per-Mount Settings (AzuraCast Parity):** Mount path, display name, format, bitrate/VBR quality, `is_default` (drives web player & default now-playing listen URL), `is_visible_on_public_pages`, `is_public` (YP directories), `fallback_mount`, `enable_autodj` (when off, mount carries live DJs or relay only), `relay_url`, `intro_path`, `max_listener_duration`, `custom_listen_url`, and advanced Icecast mount overrides.
- **Platform Limits & Encoder Sharing:** Platform admins can set per-station `max_mounts`, `max_hls_streams`, and `max_bitrate` (`0` = unlimited). By default, every mount, relay, and HLS variant runs its own encoder instance. Enabling the per-station **"Share encoders between streams"** option (off by default) shares a single encoder across outputs with identical codec, sample rate, and bitrate—including across Icecast AAC-LC mounts and HLS AAC-LC variants—while keeping HLS segmentation and manifests independent.

### 4.4 Broadcast-Unit Playlists, Album Shuffle, Recurrence & Live DJ Handover
- **Storage-Native Hierarchy (`Storage` → `Artist` → `Album Folder` → `Ordered Tracks`):** Playlists bind dynamically to storage roots, artist folders, or specific album folders (with optional exclusions), so adding a folder on disk makes it eligible immediately. Multi-disc single-folder albums reconcile embedded `DISCNUMBER`/`TRACKNUMBER` tags with flexible filename prefixes (`1-01`, `1 - 01`, `01 - 01`, `1.01`, `1_01`, `CD1 - 01`, `Disc 2 – 03`, or bare `01`) so Disc 1 and Disc 2 never interleave even when disc tags are missing.
- **Broadcast-Unit Playback Modes:**
  - **`Track Shuffle` (`track_shuffle`) & `Track Sequential` (`track_sequential`):** Each individual track is an atomic **Broadcast Unit**.
  - **`Album Shuffle` (`album_shuffle`) & `Album Sequential` (`album_sequential`):** Each album folder is selected as a single atomic **Broadcast Unit** and plays front-to-back in true disc/track order with **100% gapless** intra-album transitions, one coherent BS.1770 album-level loudness gain, and a configurable **inter-album pause** (default `2.5 s` silence *between* albums).
- **Sacred Album Completion & Intermission Protection:** Schedule transitions, higher-priority playlist handoffs, manual `"Queue Next"` items, and station IDs/jingles trigger **only at Broadcast Unit boundaries**—a started album always plays to completion before switching to the next scheduled playlist, and jingles never interrupt mid-album unless a playlist explicitly opts in (`allow_mid_album_intermissions`). Operators retain both `skip_track` (next track inside album) and `skip_unit` (explicitly abort current album).
- **Mid-Album Crash / Reboot Recovery:** Each station's engine atomically persists its active `BroadcastUnit` cursor (`cursor.json`) on every track advance so a host/jail reboot mid-opera (e.g., Act III, Disc 2 Track 4 of *Aida*) resumes the committed album in order rather than dropping it or restarting Act I.
- **Strict Priority Tiers, Anti-Repeat & Recurrence:**
  - Active playlists are filtered to the highest `priority` tier (`1..100`); equal-priority playlists share airtime proportionally by `weight`.
  - Per-playlist anti-repeat cooldowns (`avoid_same_track_minutes`, `avoid_same_album_minutes`, `avoid_same_artist_minutes`, plus opt-in `avoid_same_composer` disabled by default so single-composer specials like an All-Verdi program work effortlessly) combine deck-style cycle exhaustion with automatic graceful relaxation (`composer` → `artist` → `album` → `track`) so small or single-artist playlists never produce dead air.
  - Multiple schedule rules per playlist evaluate in the station's IANA timezone across `daily`, `weekly` (days-of-week + N-week interval), `monthly_nth_weekday`, `monthly_day`, and `once` recurrences, including overnight windows crossing midnight and optional `start_date`..`end_date` bounds.
- **Arbitration Priority:** `Live DJ > Active Committed Album Unit > Manual Operator Queue-Next > Top-Priority Scheduled/Weighted Playlist > Station Fallback > Emergency Tone/Loop`.
- **Live DJ & WebDJ:** Authenticated single-active-DJ ingress supporting legacy Icecast `SOURCE /mount ICE/1.0` and modern HTTP `PUT` (via `nginx stream` TLS SNI passthrough or dedicated DJ port) plus browser WebDJ over WebSocket. Preroll buffering verifies stable audio before smooth crossfade takeover; outbound encoders and Icecast connections remain continuously connected across takeover and signoff; short audio-bearing reconnect grace window handles Wi-Fi hiccups; return policy defaults to *follow schedule*.

---

## 5. Open Broadcast Audio Processing (Stereo Tool Replacement)

Shostakovich embeds a full open-source broadcast processor inside the Rust engine—requiring zero external plugin hosts or closed-source binaries:

1. **Core Mastering & Leveling Chain (`master_me`, GPL-3.0):** Written in **Faust** and compiled directly to checked-in Rust DSP modules (`faust -lang rust`). Provides pre-filtering, noise gate, tilt/parametric EQ, loudness-gated slow broadcast leveler (AGC), soft-knee compressor, 8-band mid/side compressor, look-ahead peak limiter, and brickwall ceiling.
2. **Broadcast Enhancement Blocks (Native Rust, informed by LGPL-3.0+ LSP Plugins & Calf designs):**
   - Phase rotator (cascaded all-pass filters for asymmetric voice waveform symmetry).
   - Low-frequency mono-bass crossover and stereo width control.
   - Optional sub-harmonic deep-bass enhancer.
   - Wideband and multiband soft/hard clipper stages ahead of true-peak limiting.
3. **Offline Loudness Analysis (`ebur128`, MIT):** ITU-R BS.1770-4 / EBU R128 integrated loudness (`LUFS`), loudness range (`LRA`), and sample/true-peak measurement computed per track and per album at scan time.

### Built-In Station Presets (Customizable & Lua-Scriptable)
- **`Classical` (Dynamic-Range Preserving):** Applies **one static BS.1770 album-level gain** across all movements of a work (falling back to track gain for singles), bypasses multiband compression, clippers, and bass synthesis, and engages only the transparent true-peak brickwall limiter to prevent `0 dBFS` digital overs.
- **`General Radio`:** Engages phase rotation, mono-bass below crossover, slow gated AGC, 8-band mid/side compression, clipper, and true-peak brickwall limiter.
- **`Talk / Podcast`:** Voice gate, speech EQ, phase rotator, leveler, knee compressor, and brickwall limiter.

---

## 6. Lua 5.4 Scripting (Liquidsoap Replacement)

Lua 5.4 is embedded in each station's Rust engine via `mlua` (MIT):

- **Execution Model:** *"Lua describes and decides; Rust processes audio."* Lua scripts assemble and reconfigure native Rust audio graph nodes and respond to asynchronous lifecycle events on a dedicated worker thread with bounded timeouts. If a script exceeds its instruction budget or deadline, the engine logs a station warning and applies the deterministic native fallback without dropping a single PCM frame.
- **AzuraCast-Equivalent Hook Points:** Six structured configuration slots mirror AzuraCast's custom Liquidsoap insertion points (`top`, `pre_playlists`, `pre_live`, `pre_crossfade`, `main`, `bottom`), alongside event callbacks (`on_track_select`, `on_track_start`, `on_metadata`, `on_dj_connect`, `on_dj_disconnect`, `on_crossfade`, `on_output_fault`, `on_schedule_change`).
- **Sandbox & Governance:**
  - `os`, `io`, `debug`, `package`/dynamic library loading, and raw sockets are stripped.
  - Per-VM memory ceiling and per-call instruction quota enforced by `mlua`.
  - Outbound HTTP (if enabled by platform admin) routes solely through an engine-provided SSRF-filtered client.
  - Custom Lua editing is restricted to **Platform Administrators** by default.
  - Syntax and load-time validation runs in a staging VM; invalid scripts are rejected while the last working configuration continues running.
  - An AzuraCast importer inventories existing custom Liquidsoap blocks and links to a built-in **Liquidsoap → Lua Migration Cookbook**.

---

## 7. Storage Locations, External Libraries & Metadata Services

### 7.1 Named Storage Locations
Stations assign their **Media**, **Recordings**, and **Podcasts** to named Storage Locations (multiple stations may share a Media location; platform **Backups** use a platform-wide location):

| Kind | Backing Storage | Setup & Behavior |
| --- | --- | --- |
| **In-Jail / In-Chroot (Default)** | Package-managed data directory inside the jail or chroot | Zero host setup; ready immediately after install. |
| **Off-Jail / Off-Chroot Local** | Host folder or ZFS dataset outside the jail/chroot (new folder or existing music library in place) | Three-step guided flow (Web UI or CLI):<br>1. Shostakovich displays exact host commands (including ownership/modes/mounts) filled in with the admin's real names.<br>2. The admin sets up the folder for access by Shostakovich.<br>3. Shostakovich verifies mount identity, permissions, and read/write access before saving. |
| **SFTP** | Remote SSH/SFTP server (`pkg/sftp`, BSD-2) | Configured with host, port, user, SSH key/password, and path; tested before save. |
| **WebDAV** | Remote HTTPS WebDAV server (`gowebdav`, BSD-3) | Configured with URL, credentials, and path; tested before save. |

### 7.2 Broadcast Safety & Sync Rules
- **Never Stream Live Over the Network:** Remote SFTP/WebDAV tracks are pre-fetched ahead of schedule into a bounded local disk cache. Recordings write locally first and upload asynchronously upon completion.
- **Missing Mount Protection:** Every local storage location stores a hidden mount-identity sentinel and device fingerprint. If a host mount or ZFS dataset is unmounted or unreachable, the location enters `UNAVAILABLE` state, scanning halts, zero database records are purged, and stations play local cached/fallback audio until the mount passes verification again.
- **Move-Safe Two-Way Sync:** Real-time filesystem watchers (`kqueue` on FreeBSD, `inotify` on Linux) plus scheduled reconciliation scans match files by content hash so renaming or reorganizing folders on the host preserves playlist entries, cue points, and play history.
- **Zero-Downtime Location Migration:** Moving a station between locations copies and checksum-verifies every file in the background before atomically switching the station pointer; old files are deleted only after explicit admin confirmation.
- **Built-In SFTP Server for Bulk Management:** `shostakovich-control` embeds an SSH/SFTP server (`golang.org/x/crypto/ssh` + `pkg/sftp`) on a dedicated port, scoping station managers strictly to their station's writable media roots and triggering immediate ingest scans on upload.

### 7.3 Host Preparation Matrix: FreeBSD (UFS & ZFS) and Init-Neutral Linux
Shostakovich never assumes hardcoded names (e.g. an admin may name a FreeBSD jail `streaming-server` and store media under `/tank/streaming-server/media`). Before rendering instructions, the Web UI or CLI asks for the jail/chroot name and root path, filesystem type (**UFS** vs **ZFS** on FreeBSD), and FreeBSD jail config layout (`/etc/jail.<name>.conf`, `/etc/jail.conf.d/<name>.conf`, central `/etc/jail.conf`, `mount.fstab`, or jail manager such as BastilleBSD/pot/AppJail).

1. **Dedicated Off-Jail Storage (Owned by Shostakovich UID/GID):**
   - **FreeBSD UFS:** `mkdir -p`, numeric `chown` to the jail app UID:GID, modes `0750` (dirs) / `0640` (files), mounted via `mount -t nullfs -o rw,nosuid,noexec` and persisted via `mount += "...";` in the jail's config block (or `mount.fstab`).
   - **FreeBSD ZFS:** Creates a dedicated dataset (`zfs create -o setuid=off -o exec=off -o atime=off -o recordsize=1M <pool>/<dataset>`) rather than a plain directory, sets numeric ownership/modes, and mounts via `nullfs` into the jail. `zfs jail` delegation is intentionally **not** used so the jail never needs filesystem-mount privileges and the host retains visibility for snapshots and shared libraries.
   - **Linux Chroot (All Init Systems):** Creates host folder with numeric UID:GID (`0750`/`0640`) and persists a standard `/etc/fstab` bind line (`none bind,nosuid,nodev,noexec 0 0`) mounted before services start—never relying on `systemd`-only `BindPaths=`.
2. **Existing Host Music Library Used In Place (Zero Duplication):**
   - **Read-Only Mode:** Existing file owners and permissions stay untouched (read granted via world-read, supplementary group, or read-only ACL); mounted `ro,nosuid,noexec`. Tag edits, cue points, and fetched artwork live in Shostakovich's database and internal storage.
   - **Read-Write Shared Mode (Two-Way Host + Shostakovich Maintenance):** Uses a shared numeric group (e.g. `music`, GID `1001`) on the host (and inside the FreeBSD jail via `jexec <jail> pw groupadd`), directory mode **`2775`** (`setgid` group inheritance), file mode **`0664`**, and `umask 002`. On FreeBSD ZFS datasets, `zfs set aclmode=passthrough aclinherit=passthrough` ensures group-write bits (`0664`) are preserved. Both host tools (Picard, beets, SMB/NFS) and Shostakovich (Web UI / built-in SFTP) can add, retag, and remove songs seamlessly without permission conflicts.

### 7.4 Metadata & Album Art Services (All OFF by Default)
1. **Always-On Local Resolution (Offline):**
   - First: artwork and metadata embedded in the track's own tags (FLAC/Ogg `METADATA_BLOCK_PICTURE`, MP3 ID3v2 `APIC`, M4A `covr`, etc.).
   - Second: album folder artwork (`cover.jpg`, `folder.jpg`, `front.png`, etc.).
2. **Opt-In Online Services (`Metadata Services` Admin Page & CLI — All Disabled by Default):**
   - **MusicBrainz & Cover Art Archive:** On/off switch + required operator contact string for `User-Agent`. Matches exact MusicBrainz Release IDs first, then high-confidence artist/album/track-count queries; ambiguous hits go to an **Art to Review** queue.
   - **GnuDB (CDDB Track Titles):** On/off switch + configurable GnuDB endpoint. Fills missing song titles, artist, and album names using stored disc IDs or track-length-computed disc IDs; never overwrites populated tags; uncertain matches go to review.
   - **Last.fm:** On/off switch + write-only encrypted API key field (masked in UI, redacted from logs, tested on save).
   - Manual operator artwork/tags always take precedence over automated lookups.

---

## 8. Cross-Platform Packaging, Init Systems & Security

### 8.1 Deployment Lanes & Init-System Neutrality

| Platform Lane | Isolation Boundary | Supported Service Managers | Packaging Formats |
| --- | --- | --- | --- |
| **FreeBSD** | VNET jail (`epair` + `pf`) on ZFS or UFS | FreeBSD `rc.d` (`rc.subr` + `daemon(8)`, enabled via `sysrc shostakovich_enable=YES`) | Prebuilt signed `pkg` + ports/source build |
| **Linux (Debian/Ubuntu, Fedora/RHEL/openSUSE)** | Hardened chroot + self-applied kernel sandboxing | **`s6`**, **`dinit`**, **OpenRC**, and **`systemd`** (shipped as first-class peers) | Prebuilt signed `DEB` and `RPM` |
| **Arch & Rolling / Init-Diverse Linux (Artix, Void, Gentoo, Alpine)** | Same hardened chroot + self-applied kernel sandboxing | **`s6`**, **`dinit`**, **OpenRC**, and **`systemd`** | **`PKGBUILD`** + signed source tarball build |
| **WSL2** | Linux chroot profile on WSL2 kernel | Direct-launch supervisor mode (no PID 1 init assumption; documented NAT caveats) | `DEB`, `PKGBUILD`, or source build |

### 8.2 Self-Applied Linux Isolation
Linux security **never** depends on `systemd` unit directives:
- Host service definitions place accounts/groups on the host (where OpenRC `start-stop-daemon --chroot`, `dinit` + `setpriv`/`chroot`, `s6-envuidgid` + `chroot`, and `systemd` `RootDirectory=` resolve supplementary groups consistently before entering the chroot).
- At startup on Linux, every Shostakovich daemon applies `prctl(PR_SET_NO_NEW_PRIVS)`, **Landlock** filesystem path restrictions, and a **`seccomp-bpf`** syscall allowlist, combined with per-station UID separation from a pre-allocated system account pool.

### 8.3 Setup Lifecycle & Account Recovery (Web UI or CLI)
- **Initial Claim:** Fresh installs boot in `UNCLAIMED` mode. The first owner can be created either directly via `shostakovich setup` in a root shell inside the jail/chroot, or via the browser bound to loopback using a one-time host-readable claim secret.
- **Permanent Disarm:** Claiming writes an atomic completion state and permanently unregisters setup HTTP handlers. An empty users table, corrupted database, or restore failure **never** re-opens the public setup flow (failing closed instead).
- **Recovery:** Handled exclusively through offline one-time owner recovery codes, additional platform admin accounts, or an audited `shostakovich admin recover` CLI command executed inside the jail/chroot.

---

## 9. Licensing & Dependency Governance (`GPL-3.0`)

Shostakovich is distributed under **GNU GPL-3.0**. Every binary package release is accompanied by complete corresponding source code (tagged Git release + reproducible source archive).

- **Clean-Room Rule:** AzuraCast (`AGPL-3.0`) and `azuracast-bsd` (`AGPL-3.0`) serve strictly as functional/behavioral references. Zero source code, SQL migrations, Liquidsoap scripts, or Vue components may be copied into Shostakovich, preventing AGPL-3.0 §13 propagation.

| Component / Library | Role | License | GPL-3.0 Compatibility |
| --- | --- | --- | --- |
| `Symphonia` | Pure-Rust audio decoding & container demuxing | `MPL-2.0` | Compatible |
| `mlua` + Lua 5.4 | Embedded station scripting engine | `MIT` | Compatible |
| `master_me` (Faust → Rust) | Broadcast leveler, EQ, multiband M/S compressor, limiters | `GPL-3.0` | Native |
| `ebur128` / `rubato` | BS.1770-4 loudness metering / sample-rate conversion | `MIT` | Compatible |
| `rusty_mp3` → parallel safe-Rust `libmp3lame` port | Pure-Rust MP3 stream encoding (trait-backed swap once LAME port qualifies) | `Apache-2.0` / `LGPL-2.0+` or `GPL-3.0` | Compatible |
| `oxivorbis` | Pure-Rust Ogg Vorbis stream encoding (bit-exact with `libvorbis 1.3.7`) | `Apache-2.0` | Compatible |
| `FFmpeg` (baseline build, no `fdk-aac`) | AAC-LC decode/encode, MPEG-TS HLS muxing, legacy input ingest | `LGPL-2.1+` / `GPL-3.0` | Compatible |
| `pgx` + PostgreSQL queue (`River` or native `SKIP LOCKED`) | Go PostgreSQL driver & transactional background jobs | `MIT` / `MPL-2.0` | Compatible |
| `golang.org/x/crypto/ssh`, `pkg/sftp`, `gowebdav` | Embedded bulk SFTP server & remote SFTP/WebDAV storage clients | `BSD-3-Clause` / `BSD-2-Clause` | Compatible |
| `go-acme/lego` | Automated ACME / Let's Encrypt TLS certificates | `MIT` | Compatible |
| `DB-IP Lite` | Privacy-respecting listener GeoIP analytics | `CC-BY-4.0` | Compatible (data) |
| `Vue 3` + TypeScript (clean-room UI) | Ahead-of-time compiled management & public player SPA | `MIT` | Compatible |
| `nginx`, `PostgreSQL`, `Icecast` | Separate OS-packaged processes (never linked) | `BSD-2`, `PostgreSQL`, `GPL-2.0` | Separate programs |

---

## 10. Phased Implementation Roadmap & 7-Day RC Qualification

1. **Phase 0 — Contracts & Skeleton:** Repo workspace layout (`engine/` Rust, `control/` Go, web UI embedded in `control/`, `packaging/`), IPC schema (Unix sockets), PostgreSQL baseline schema, license/dependency CI audit, and `nginx`/init templates.
2. **Phase 1 — End-to-End Vertical Slice:** Install inside FreeBSD VNET jail and Linux chroot (`rc.d`, `s6`, `dinit`, OpenRC, `systemd`) → Web/CLI owner claim (setup permanently disarmed) → create station → decode FLAC/WAV/MP3/M4A → stream MP3/Vorbis/AAC-LC via loopback Icecast + static HLS via `nginx` → verify zero listener drop across `shostakovich-control` restart.
3. **Phase 2 — Audio Engine, DSP & Live DJ:** Gapless album playback, BS.1770 loudness scan, 2-play clipped-file quarantine, DRM detection, `master_me` + native broadcast DSP (`Classical` & `General Radio` presets), live DJ SNI/PUT ingress + WebDJ takeover/return, stream recording, and encoder-sharing toggle.
4. **Phase 3 — Lua 5.4 Engine, Scheduling & Storage Locations:** Embedded `mlua` sandbox + 6 hook slots + event callbacks; IANA timezone/DST scheduler (`strict`/`finish-track`/`finish-album`/`fit`); listener requests & jingles; guided Off-Jail/Chroot UFS/ZFS/Linux storage workflows, in-place shared libraries, SFTP/WebDAV lookahead caching, and embedded bulk SFTP server.
5. **Phase 4 — Full Platform Breadth:** RBAC & API keys, public player/embeds/on-demand, opt-in Metadata Services (MusicBrainz CAA, GnuDB, Last.fm), podcasts, Icecast relays, and DB-IP Lite listener analytics. (No outbound webhooks or social-media pushes, by design.)
6. **Phase 5 — Operations, Migration & Packaging:** Backup/restore, zero-stream-drop package upgrades, AzuraCast dry-run importer + Liquidsoap-to-Lua cookbook, signed `pkg`/`DEB`/`RPM`/`PKGBUILD` + source distribution.
7. **Phase 6 — Frozen 7-Day (168-Hour) RC Qualification:** Frozen release candidate runs continuously for **168 hours** across FreeBSD VNET jail (ZFS & UFS) and Linux chroot lanes under scheduled DST transitions, classical gapless suites, repeated DJ takeovers, control-plane restarts, and simulated mount/relay faults. Any code change resets the 168-hour clock.
