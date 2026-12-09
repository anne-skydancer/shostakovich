# Shostakovich — Roadmap & Upcoming Work (`TODO.md`)

## 0. Readiness Audit Remediation (9 Dec 2026 audit of `v0.1.0-r13`)

**Stage 1: a private FreeBSD station that plays** (done in `v0.1.0-r14`)
- [x] CI: Rust fmt, clippy and tests; Go vet and `-race` tests; shellcheck; FreeBSD 15.1 VM job; docs claims check
- [x] Deep-copy station data in getters (fixes the concurrent map crash)
- [x] Unique-temp atomic writes and a per-station materialise lock
- [x] Library scans after web uploads without SFTP; coalesced scan jobs; finished jobs purged
- [x] Validate public host at claim, DSP preset and timezone at station create
- [x] Root `shostakovich-nginx-reload --watch` service; bootstrap wires the nginx `conf.d` include
- [x] Runtime tree recreated at boot; crash-resume cursor kept in `/var/db/shostakovich`
- [x] Runner finds `icecast` or `icecast2`, logs exits, backs off
- [x] Icecast admin and source endpoints blocked at nginx
- [x] Continuous soft-clipper knee; `snapshot.json` written `0600`; bounded live DJ headers and connections
- [x] HTTP body limits and read deadlines; SFTP handshake deadline and lockout fixes
- [x] README and docs aligned with what ships

**Stage L: Linux packaging** (after Stage 2)
- [ ] One chroot model (packages install into `/srv/shostakovich`); populate step; `dinit` order fix; init-managed runtime folders
- [ ] Vendored release tarball (`cargo vendor` + `go mod vendor`); `debian/changelog`, `postinst`; RPM and Arch tags bumped; `.deb` build in CI
- [ ] Linux chroot bootstrap: stop symlinking the nginx include into `/var/run`

**Stage 2: a station that runs for weeks** (before the AzuraCast benchmark)
- [ ] Streamed decoding with a bounded ring and gapless next-track preopen
- [ ] Engine event channel and play history; periodic replanning; keep position by `unit_id`
- [ ] Writer threads per mount and per ffmpeg child; Ogg reconnect with fresh headers; per-mount status
- [ ] Windowed-sinc resampler per album; look-ahead true-peak limiter
- [ ] Runner: graceful stop, Icecast restart on config change, stop removed stations, orphan protection
- [ ] Storage verification outside the global lock; CLI talks to the daemon
- [ ] `qualify --real` against installed services; 168-hour soak
- [ ] Serve podcast audio from a folder nginx can read

**Stage 3: a public release**
- [ ] TLS (certificate paths, then ACME); Secure cookies
- [ ] Roles: admin and per-station checks on every route
- [ ] Login hardening: argon2id, rate limits, session expiry and logout, Origin checks
- [ ] Secrets encrypted at rest; usable Last.fm key
- [ ] Landlock and seccomp policies (or keep the claim out of the docs)

## 1. FreeBSD VNET Jail Deployment & Side-by-Side AzuraCast Evaluation
- [x] Run `poudriere bulk` on `bsdbuild` to publish `shostakovich-0.1.0.pkg` into the local FreeBSD 15.1 package repository.
- [ ] Provision a dedicated FreeBSD 15.1 VNET jail (`ZFS` or `UFS`) and bootstrap via `packaging/freebsd/vnet-jail-bootstrap.sh` (install smoke test).
- [ ] Benchmark side-by-side against the live AzuraCast reference instance (after Stage 2 streamed decoding):
  - Steady-state CPU, memory, and disk I/O footprint under multi-mount (`MP3` + `Ogg Vorbis` + `AAC-LC`) and adaptive `HLS` load.
  - Gapless classical/orchestral album playback, `Classical` BS.1770-4 loudness & True-Peak ceiling behavior, and `Classical & Acoustic Reference` MP3 psychoacoustic quality (`64`–`320 kbps`).
  - Day-to-day library upload (`Media › Music Files` browser drag-and-drop vs. SFTP port `2022`) and `Media › Playlists` (`Dynamic Folders` vs. `Library Selection List`) ergonomics.

## 2. Turnkey BUTT & Mixxx Live DJ Connectivity (Unified Studio Identity)
- [ ] **Unified `Live DJ Access` User Toggle (No Separate DJ Usernames):**
  - Add a per-user **`Live DJ Access`** toggle directly alongside **`SFTP Access`** on Studio user accounts, removing separate per-station DJ streamer credential tables.
  - Authenticate **WebDJ**, **BUTT**, and **Mixxx** directly against the user's single Studio login, `Live DJ Access` capability flag, and station RBAC permissions (revoking the toggle or station access immediately disables live streaming in one place).
  - Accept both modern Icecast 2.4+ Basic Auth (`username` + `password` over `HTTP/1.1 PUT`) and legacy Icecast `SOURCE` client conventions (`source` username with `username:password` in the password field).
- [ ] **`nginx` DJ Edge TLS Termination & Optional LAN Ingress:**
  - Update `packaging/nginx/stream-dj-sni.conf.tmpl` so `nginx` terminates TLS on `:8443` after SNI hostname routing (`SSL/TLS` enabled in BUTT / Mixxx) and forwards decrypted `SOURCE` / `PUT` streams to the station engine's loopback DJ port, alongside an optional plain-TCP LAN port.
- [ ] **Live Mid-Broadcast Track Metadata (`/admin/metadata?mode=updinfo`):**
  - Handle out-of-band Icecast `/admin/metadata?mode=updinfo&mount=...&song=...` updates sent by Mixxx (on deck crossfades) and BUTT so `nowplaying.json`, Icecast ICY stream titles, and the public listener page update in real time.
- [ ] **Studio Live DJ Connection Card & `.butt` Export:**
  - Add a clean connection card in the Studio UI displaying ready-to-copy Server, Port, Mount, TLS setting, and Studio login instructions for **BUTT** and **Mixxx**, plus a one-click `.butt` configuration file download.

## 3. Original Art & Visual Identity for the Web Interface
- [ ] **Brand Mark & Wordmark:** Design an original Shostakovich emblem, header wordmark, and crisp multi-size favicons / PWA icons matching the warm classical-studio aesthetic.
- [ ] **Default Album & Station Cover Artwork:** Create distinctive, high-resolution fallback cover art (for tracks/albums without embedded artwork when opt-in external metadata services are disabled, and for live DJ / station branding).
- [ ] **Studio Empty-State & Hero Artwork:** Design lightweight, 100% self-hosted SVG/PNG visual assets (zero external CDNs or third-party font/icon requests) for the login screen, public station player page, and empty media/playlist states.
