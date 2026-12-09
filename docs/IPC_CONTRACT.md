# Shostakovich Local IPC & Runtime Snapshot Contract (v1)

**License:** `GPL-3.0`  
**Scope:** Local inter-process communication between `shostakovich-control` (Go), `shostakovich-runner` (Go), `shostakovich-engine` (Rust), and `shostakovich-nginx-reload`.

---

## 1. Design Principles

1. **Unix Domain Sockets Only for Control:** All local control channels use filesystem-permission-fenced Unix Domain Sockets (`AF_UNIX` `SOCK_STREAM`). No TCP control ports are exposed on loopback or external interfaces.
2. **Autonomous Snapshot Persistence:** Whenever `shostakovich-control` pushes configuration or a materialized schedule window to a station, `shostakovich-runner` atomically writes a signed/checksummed `station_snapshot.json` inside the station's runtime folder before forwarding it to `shostakovich-engine`. If `shostakovich-control` or PostgreSQL is stopped or restarting, stations boot and continue broadcasting from their last known-good snapshot.
3. **Never Block Audio on IPC:** Inside `shostakovich-engine`, a dedicated non-realtime IPC thread reads socket commands, validates Lua hooks in a staging VM, and swaps immutable `Arc<StationGraphConfig>` snapshots into the `48 kHz` audio engine via lock-free atomic pointers / bounded SPSC channels.

---

## 2. Socket Paths & Permissions

Default runtime root (configurable via `--runtime-dir`, e.g. `/var/run/shostakovich` on FreeBSD/Linux):

| Socket / File | Owner : Group | Mode | Purpose |
| --- | --- | --- | --- |
| `<run>/runner.sock` | `shostakovich:shostakovich` | `0660` | `shostakovich-control` (and CLI) ↔ `shostakovich-runner` station lifecycle & commands. |
| `<run>/stations/<slug>/engine.sock` | `shost-st-<N>:shostakovich` | `0660` | `shostakovich-runner` ↔ per-station `shostakovich-engine` control & telemetry events. |
| `<run>/stations/<slug>/snapshot.json` | `shost-st-<N>:shostakovich` | `0640` | Last-known-good autonomous station configuration & materialized track lookahead queue. |
| `<run>/stations/<slug>/public/nowplaying.json` | `shost-st-<N>:www` (`nginx`) | `0644` | Atomically renamed (`tmp` → `nowplaying.json`) static Now-Playing payload served directly by `nginx`. |
| `<run>/stations/<slug>/hls/` | `shost-st-<N>:www` (`nginx`) | `0755` / `0644` | MPEG-TS segments (`.ts`) and atomically renamed `.m3u8` playlists served directly by `nginx`. |
| `<run>/nginx-reload.sock` | `root:shostakovich` | `0660` | Minimal privilege-separated helper accepting a single parameterless `reload` request (`nginx -t && nginx -s reload`). |

---

## 3. Wire Framing (`JSON-RPC 2.0` over Length-Prefixed Frames)

Every message on `runner.sock` and `engine.sock` is framed as:
- **Header:** 4-byte big-endian unsigned integer (`u32be`) giving payload byte length (`1 <= len <= 4_194_304`).
- **Body:** UTF-8 JSON-RPC 2.0 object (`"jsonrpc": "2.0"`), carrying `"protocol_version": 1`.

### 3.1 Runner → Engine Methods

> **v0.1 implementation status:** the engine implements `engine.ping`, `engine.apply_snapshot`, `engine.validate_lua`, `engine.queue_next`, `engine.skip_track`, `engine.skip_unit` and `engine.shutdown_graceful`. `engine.enqueue_immediate` and `engine.kick_live_dj` below are **planned, not implemented**.
- `engine.ping` → Returns uptime, monotonic sample counter (`samples_rendered_48k`), active DSP preset, memory stats, and per-output ring occupancy.
- `engine.apply_snapshot` → Delivers updated mounts, HLS variants, `share_encoders`, DSP preset/chain parameters, Lua hook scripts (`top`, `pre_playlists`, `pre_live`, `pre_crossfade`, `main`, `bottom`), and materialized track lookahead entries (with local file paths, cue points, BS.1770 track/album LUFS, and `clipped_play_count`). Invalid Lua scripts return error `-32010` (`LUA_VALIDATION_FAILED`) while keeping the active broadcast untouched.
- `engine.enqueue_immediate` → Inserts a high-priority interrupting announcement, listener request, or operator skip command.
- `engine.kick_live_dj` → Cleanly disconnects an active DJ session and crossfades back to scheduled programming.
- `engine.shutdown_graceful` → Flushes recordings, closes Icecast source mounts cleanly, and exits.

### 3.2 Engine → Runner Asynchronous Notifications

> **v0.1 implementation status: not implemented.** The engine does not emit any `event.*` notifications yet and `runner.sock` does not exist; it only writes `public/nowplaying.json`. Play history and `clipped_play_count` are therefore not updated (remediation plan item 2.2).
- `event.track_started` → Emitted at exact transition boundary (`media_id`, `started_at_utc`, `gain_applied_db`, `was_gapless`).
- `event.clipped_file_aired` → Increments `clipped_play_count` in PostgreSQL; once `clipped_play_count >= 2`, control plane and local snapshot quarantine the file from future rotation.
- `event.live_dj_state` → `connected` / `on_air` / `grace_wait` / `disconnected` (with DJ account ID and remote address).
- `event.output_health` → Mount or HLS variant status transitions (`streaming`, `reconnecting`, `faulted`).
- `event.lua_warning` → Script deadline exceeded, instruction budget exhausted, or runtime error handled by fallback.
