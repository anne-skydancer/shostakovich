# `engine/` — Per-Station Rust Audio Engine & Lua 5.4 Runtime

This directory houses the real-time per-station audio engine written in Rust:

- **Audio Render Loop:** Monotonic `48 kHz` stereo `f32` PCM sample clock with non-blocking lock-free ring buffers.
- **Lua 5.4 Scripting (`mlua`):** Sandboxed replacement for Liquidsoap (graph wiring, AzuraCast-equivalent 6 hook slots, and asynchronous event callbacks).
- **Decoding & Hygiene:** Pure-Rust `Symphonia` decoding + isolated `FFmpeg` ingest/AAC support, gapless album trimming, DRM detection, and the 2-play clipped-file quarantine rule.
- **Open Broadcast DSP:** Built-in `master_me` (Faust → Rust) + native Rust processing chain (`Classical`, `General Radio`, and `Talk / Podcast` presets) and `ebur128` BS.1770-4 metering.
- **Outputs & Live Ingress:** Multi-mount Icecast feeds (`MP3`, `Ogg Vorbis`, `AAC-LC`) behind a pluggable `AudioEncoder` trait—using pure-Rust `rusty_mp3` and `oxivorbis` immediately while a dedicated safe-Rust port of `libmp3lame` is built in parallel and swapped in upon qualification—plus independent multi-bitrate `HLS` (`AAC-LC` in `MPEG-TS`), optional encoder sharing, and live DJ / WebDJ takeover.

See [../docs/ARCHITECTURE.md](../docs/ARCHITECTURE.md) for full contracts.
