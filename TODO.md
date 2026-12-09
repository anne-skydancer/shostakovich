# Shostakovich — Roadmap & Upcoming Work (`TODO.md`)

## 1. FreeBSD VNET Jail Deployment & Side-by-Side AzuraCast Evaluation
- [ ] Run `poudriere bulk` on `bsdbuild` to publish `shostakovich-0.1.0.pkg` into the local FreeBSD 15.1 package repository.
- [ ] Provision a dedicated FreeBSD 15.1 VNET jail (`ZFS` or `UFS`, isolated loopback + `sysvipc` for local PostgreSQL) and bootstrap via `packaging/freebsd/vnet-jail-bootstrap.sh`.
- [ ] Benchmark side-by-side against the live AzuraCast reference instance:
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
