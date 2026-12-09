// SPDX-License-Identifier: GPL-3.0-only

#![forbid(unsafe_code)]

//! `shostakovich-engine` — Per-station real-time `48 kHz` audio broadcast daemon.
//!
//! Runs autonomously from `<runtime-dir>/stations/<slug>/snapshot.json` and
//! crash-resilient `<runtime-dir>/stations/<slug>/cursor.json` while accepting live
//! control updates (`engine.ping`, `engine.apply_snapshot`, `engine.queue_next`,
//! `engine.skip_track`, `engine.skip_unit`, `engine.validate_lua`, `engine.shutdown_graceful`)
//! over `<runtime-dir>/stations/<slug>/engine.sock`.

mod analyzer;
mod livedj;
mod waveform;

use analyzer::analyze_library_directory;
use livedj::{LiveDjBridge, LiveDjCrossfader, spawn_loopback_dj_listener};
use shostakovich_codecs::decoder::decode_file_to_48k_stereo;
use shostakovich_codecs::encoders::{
    FfmpegAacAdtsStreamEncoder, HlsVariantPackager, OxiVorbisStreamEncoder, new_mp3_stream_encoder,
    write_hls_master_playlist,
};
use shostakovich_codecs::icecast::{IcecastMountConfig, IcecastSourceClient};
use shostakovich_codecs::{AudioEncoder, Mp3EncoderBackend, OutputCodec};
use shostakovich_dsp::processor::{BroadcastDspConfig, BroadcastProcessor};
use shostakovich_dsp::{
    DspPreset, ENGINE_CHANNELS, ENGINE_SAMPLE_RATE_HZ, RENDER_QUANTUM_FRAMES, TrackEligibility,
    compute_static_gain_linear, evaluate_track_eligibility,
};
use shostakovich_ipc::{
    BroadcastUnit, BroadcastUnitKind, IPC_PROTOCOL_VERSION, JsonRpcRequest, JsonRpcResponse,
    PlaybackCursorState, StationSnapshot, read_frame, write_frame,
};
use shostakovich_lua::{
    LuaAsyncWorker, LuaHookScript, LuaSandboxLimits, LuaStationRuntime, LuaTrackContext,
    LuaWorkerEvent,
};
use std::collections::VecDeque;
use std::env;
use std::fs;
use std::io::{Read, Write};
use std::path::{Path, PathBuf};
use std::process::ExitCode;
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::thread;
use std::time::{Duration, Instant};
use waveform::compute_file_waveform;

/// Shared control bridge between the Unix-socket IPC thread, Live DJ listener,
/// and the real-time `48 kHz` render loop.
pub struct EngineSharedState {
    pub snapshot: Mutex<Arc<StationSnapshot>>,
    pub manual_next_units: Mutex<VecDeque<BroadcastUnit>>,
    pub dj_bridge: Arc<LiveDjBridge>,
    pub aired_track_titles_for_test: Mutex<Vec<String>>,
    pub snapshot_revision: AtomicU64,
    pub samples_rendered_48k: AtomicU64,
    pub skip_track_requested: AtomicBool,
    pub skip_unit_requested: AtomicBool,
    pub shutdown_requested: Arc<AtomicBool>,
    pub runtime_station_dir: PathBuf,
    /// Where the crash-resume cursor lives. Defaults to the runtime station
    /// folder; `--state-dir` moves it somewhere that survives a reboot.
    pub state_station_dir: PathBuf,
}

impl EngineSharedState {
    pub fn new(initial: StationSnapshot, runtime_station_dir: PathBuf) -> Self {
        Self {
            snapshot: Mutex::new(Arc::new(initial)),
            manual_next_units: Mutex::new(VecDeque::new()),
            dj_bridge: Arc::new(LiveDjBridge::new()),
            aired_track_titles_for_test: Mutex::new(Vec::new()),
            snapshot_revision: AtomicU64::new(1),
            samples_rendered_48k: AtomicU64::new(0),
            skip_track_requested: AtomicBool::new(false),
            skip_unit_requested: AtomicBool::new(false),
            shutdown_requested: Arc::new(AtomicBool::new(false)),
            state_station_dir: runtime_station_dir.clone(),
            runtime_station_dir,
        }
    }

    /// Keeps the crash-resume cursor in `state_station_dir` instead of the
    /// runtime folder, which is wiped at boot.
    pub fn with_state_dir(mut self, state_station_dir: PathBuf) -> Self {
        self.state_station_dir = state_station_dir;
        self
    }
}

/// Processes a single JSON-RPC 2.0 control request from `shostakovich-runner` / `shostakovich-control`.
pub fn handle_rpc_request(state: &EngineSharedState, req: JsonRpcRequest) -> JsonRpcResponse {
    match req.method.as_str() {
        "engine.ping" => {
            let snap = state.snapshot.lock().expect("snapshot lock").clone();
            let manual_queued = state
                .manual_next_units
                .lock()
                .expect("manual queue lock")
                .len();
            JsonRpcResponse::ok(
                req.id,
                serde_json::json!({
                    "station_slug": snap.station_slug,
                    "samples_rendered_48k": state.samples_rendered_48k.load(Ordering::Relaxed),
                    "dsp_preset": snap.dsp_preset,
                    "share_encoders": snap.share_encoders,
                    "mounts": snap.mounts.len(),
                    "enable_hls": snap.enable_hls,
                    "planned_units": snap.effective_units().len(),
                    "manual_next_units": manual_queued,
                }),
            )
        }
        "engine.apply_snapshot" => match serde_json::from_value::<StationSnapshot>(req.params) {
            Ok(new_snap) => {
                // Validate any enabled Lua hooks in a staging VM before activating!
                if new_snap.lua_hooks.iter().any(|h| h.is_enabled)
                    && let Err(lua_err) = LuaStationRuntime::validate_staging(
                        &new_snap.lua_hooks,
                        LuaSandboxLimits::default(),
                    )
                {
                    return JsonRpcResponse::err(
                        req.id,
                        -32002,
                        format!("lua staging validation rejected snapshot: {lua_err}"),
                    );
                }
                if let Err(e) = write_atomic_json(
                    &state.runtime_station_dir.join("snapshot.json"),
                    &new_snap,
                    PRIVATE_FILE_MODE,
                ) {
                    return JsonRpcResponse::err(
                        req.id,
                        -32001,
                        format!("persist snapshot.json failed: {e}"),
                    );
                }
                *state.snapshot.lock().expect("snapshot lock") = Arc::new(new_snap);
                let rev = state.snapshot_revision.fetch_add(1, Ordering::Release) + 1;
                JsonRpcResponse::ok(req.id, serde_json::json!({ "applied_revision": rev }))
            }
            Err(e) => JsonRpcResponse::err(req.id, -32602, format!("invalid snapshot: {e}")),
        },
        "engine.validate_lua" => match serde_json::from_value::<Vec<LuaHookScript>>(req.params) {
            Ok(hooks) => {
                match LuaStationRuntime::validate_staging(&hooks, LuaSandboxLimits::default()) {
                    Ok(()) => JsonRpcResponse::ok(req.id, serde_json::json!({ "valid": true })),
                    Err(e) => JsonRpcResponse::err(req.id, -32002, e),
                }
            }
            Err(e) => JsonRpcResponse::err(req.id, -32602, format!("invalid lua hooks array: {e}")),
        },
        "engine.queue_next" => match serde_json::from_value::<BroadcastUnit>(req.params) {
            Ok(unit) => {
                let mut q = state.manual_next_units.lock().expect("manual queue lock");
                q.push_back(unit);
                JsonRpcResponse::ok(
                    req.id,
                    serde_json::json!({ "queued": true, "manual_queue_depth": q.len() }),
                )
            }
            Err(e) => JsonRpcResponse::err(req.id, -32602, format!("invalid broadcast unit: {e}")),
        },
        "engine.skip_track" => {
            state.skip_track_requested.store(true, Ordering::Release);
            JsonRpcResponse::ok(req.id, serde_json::json!({ "skipped_track": true }))
        }
        "engine.skip_unit" => {
            state.skip_unit_requested.store(true, Ordering::Release);
            JsonRpcResponse::ok(req.id, serde_json::json!({ "skipped_unit": true }))
        }
        "engine.shutdown_graceful" => {
            state.shutdown_requested.store(true, Ordering::Release);
            JsonRpcResponse::ok(req.id, serde_json::json!({ "shutting_down": true }))
        }
        other => JsonRpcResponse::err(req.id, -32601, format!("unknown method: {other}")),
    }
}

/// Atomically replaces `dst` with pretty JSON, created with `mode` on Unix.
///
/// `snapshot.json` carries the Icecast source and DJ passwords, so it and the
/// cursor are written `0600`; files nginx serves (nowplaying.json) use `0644`.
fn write_atomic_json<T: serde::Serialize>(dst: &Path, value: &T, mode: u32) -> Result<(), String> {
    if let Some(parent) = dst.parent() {
        fs::create_dir_all(parent).map_err(|e| format!("mkdir {}: {e}", parent.display()))?;
    }
    let bytes = serde_json::to_vec_pretty(value).map_err(|e| format!("serialize json: {e}"))?;
    let tmp = dst.with_extension("json.tmp");
    let _ = fs::remove_file(&tmp);
    let mut opts = fs::OpenOptions::new();
    opts.write(true).create_new(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        opts.mode(mode);
    }
    #[cfg(not(unix))]
    let _ = mode;
    let mut f = opts
        .open(&tmp)
        .map_err(|e| format!("create {}: {e}", tmp.display()))?;
    std::io::Write::write_all(&mut f, &bytes)
        .and_then(|()| f.sync_all())
        .map_err(|e| format!("write {}: {e}", tmp.display()))?;
    drop(f);
    fs::rename(&tmp, dst).map_err(|e| format!("rename {}: {e}", dst.display()))?;
    Ok(())
}

/// Mode for files holding secrets or private state.
const PRIVATE_FILE_MODE: u32 = 0o600;
/// Mode for files served to listeners through nginx.
const PUBLIC_FILE_MODE: u32 = 0o644;

fn load_persisted_cursor(station_dir: &Path) -> Option<PlaybackCursorState> {
    let raw = fs::read(station_dir.join("cursor.json")).ok()?;
    serde_json::from_slice::<PlaybackCursorState>(&raw).ok()
}

fn persist_cursor(station_dir: &Path, cursor: &PlaybackCursorState) {
    let _ = write_atomic_json(&station_dir.join("cursor.json"), cursor, PRIVATE_FILE_MODE);
}

fn output_topology_changed(old: &StationSnapshot, new: &StationSnapshot) -> bool {
    old.icecast_loopback_port != new.icecast_loopback_port
        || old.icecast_source_user != new.icecast_source_user
        || old.icecast_source_password != new.icecast_source_password
        || old.share_encoders != new.share_encoders
        || old.mounts != new.mounts
        || old.enable_hls != new.enable_hls
        || old.hls_segment_length_sec != new.hls_segment_length_sec
        || old.hls_segments_in_playlist != new.hls_segments_in_playlist
        || old.hls_segments_overhead != new.hls_segments_overhead
        || old.hls_variants != new.hls_variants
}

struct EncoderSlot {
    codec: OutputCodec,
    mp3_encoder: Mp3EncoderBackend,
    bitrate_kbps: u16,
    encoder: Option<Box<dyn AudioEncoder>>,
    encoded_packet: Vec<u8>,
}

struct MountConsumer {
    encoder_slot_idx: usize,
    client: IcecastSourceClient,
}

/// Output fanout graph supporting both isolated per-mount encoders (`share_encoders == false`)
/// and deduplicated shared encoders (`share_encoders == true`).
struct OutputGraph {
    encoder_slots: Vec<EncoderSlot>,
    mounts: Vec<MountConsumer>,
    hls_packagers: Vec<HlsVariantPackager>,
}

impl OutputGraph {
    fn build(snap: &StationSnapshot, station_dir: &Path) -> Self {
        let mut encoder_slots: Vec<EncoderSlot> = Vec::new();
        let mut mounts: Vec<MountConsumer> = Vec::new();

        for m in snap.mounts.iter().filter(|m| m.enable_autodj) {
            let effective_mp3_enc = if m.format == OutputCodec::Mp3 {
                m.mp3_encoder
            } else {
                Mp3EncoderBackend::default()
            };
            let slot_idx = if snap.share_encoders {
                encoder_slots.iter().position(|s| {
                    s.codec == m.format
                        && s.mp3_encoder == effective_mp3_enc
                        && s.bitrate_kbps == m.bitrate_kbps
                })
            } else {
                None
            };

            let encoder_slot_idx = match slot_idx {
                Some(existing_idx) => existing_idx,
                None => {
                    let encoder: Option<Box<dyn AudioEncoder>> = match m.format {
                        OutputCodec::Mp3 => {
                            Some(new_mp3_stream_encoder(effective_mp3_enc, m.bitrate_kbps))
                        }
                        OutputCodec::OggVorbis => OxiVorbisStreamEncoder::new(m.bitrate_kbps)
                            .ok()
                            .map(|e| Box::new(e) as Box<dyn AudioEncoder>),
                        OutputCodec::AacLc => FfmpegAacAdtsStreamEncoder::spawn(m.bitrate_kbps)
                            .ok()
                            .map(|e| Box::new(e) as Box<dyn AudioEncoder>),
                    };
                    let idx = encoder_slots.len();
                    encoder_slots.push(EncoderSlot {
                        codec: m.format,
                        mp3_encoder: effective_mp3_enc,
                        bitrate_kbps: m.bitrate_kbps,
                        encoder,
                        encoded_packet: Vec::with_capacity(4096),
                    });
                    idx
                }
            };

            let client = IcecastSourceClient::new(IcecastMountConfig {
                host: "127.0.0.1".into(),
                port: snap.icecast_loopback_port,
                mount_path: m.mount_path.clone(),
                source_user: snap.icecast_source_user.clone(),
                source_password: snap.icecast_source_password.clone(),
                station_name: snap.station_name.clone(),
                station_description: snap.station_description.clone(),
                station_genre: snap.station_genre.clone(),
                station_url: format!("https://{}/{}", snap.public_host, snap.station_slug),
                is_public: m.is_public,
                codec: m.format,
                bitrate_kbps: m.bitrate_kbps,
            });

            mounts.push(MountConsumer {
                encoder_slot_idx,
                client,
            });
        }

        let mut hls_packagers = Vec::new();
        if snap.enable_hls && !snap.hls_variants.is_empty() {
            let hls_dir = station_dir.join("hls");
            let master_list: Vec<(String, u16)> = snap
                .hls_variants
                .iter()
                .map(|v| (v.name.clone(), v.bitrate_kbps))
                .collect();
            let _ = write_hls_master_playlist(&hls_dir, &master_list);

            for v in &snap.hls_variants {
                if let Ok(p) = HlsVariantPackager::spawn(
                    &hls_dir,
                    &v.name,
                    v.bitrate_kbps,
                    snap.hls_segment_length_sec,
                    snap.hls_segments_in_playlist,
                    snap.hls_segments_overhead,
                ) {
                    hls_packagers.push(p);
                }
            }
        }

        Self {
            encoder_slots,
            mounts,
            hls_packagers,
        }
    }

    #[cfg(test)]
    fn unique_encoder_slot_count(&self) -> usize {
        self.encoder_slots.len()
    }

    fn announce_label(&self, label: &str) {
        for m in &self.mounts {
            let _ = m.client.update_metadata(label);
        }
    }

    fn push_pcm_quantum(&mut self, pcm_48k_stereo: &[f32]) {
        // 1. Encode each unique EncoderSlot once per 24 ms quantum!
        for slot in &mut self.encoder_slots {
            slot.encoded_packet.clear();
            if let Some(ref mut enc) = slot.encoder {
                let _ = enc.encode_interleaved_f32(pcm_48k_stereo, &mut slot.encoded_packet);
            }
        }

        // 2. Fan out encoded bytes to every attached Icecast mount consumer!
        for m in &mut self.mounts {
            let pkt = &self.encoder_slots[m.encoder_slot_idx].encoded_packet;
            if !pkt.is_empty() {
                let _ = m.client.send_bytes(pkt);
            }
        }

        for hls in &mut self.hls_packagers {
            let _ = hls.write_pcm_48k_stereo(pcm_48k_stereo);
        }
    }
}

/// Attempts to load the next playable track within `unit` starting at `start_idx`.
/// Applies sample-accurate `cue_in_frames_48k` / `cue_out_frames_48k` trimming and returns
/// `(chosen_idx, trimmed_48k_stereo_samples, static_gain_linear, crossfade_samples_stereo)`.
/// Note: inside `BroadcastUnitKind::Album`, `crossfade_samples_stereo` is ALWAYS `0` so
/// classical movements and multi-disc operas play 100% gaplessly without crossfade damage.
fn load_next_playable_track_in_unit(
    snap: &StationSnapshot,
    unit: &BroadcastUnit,
    start_idx: usize,
) -> Option<(usize, Vec<f32>, f32, usize)> {
    let mut idx = start_idx;
    while idx < unit.tracks.len() {
        let candidate = &unit.tracks[idx];
        match evaluate_track_eligibility(
            candidate.is_encrypted,
            candidate.is_clipped,
            candidate.clipped_play_count,
        ) {
            TrackEligibility::SkipEncrypted | TrackEligibility::QuarantinedClipped => {
                idx += 1;
                continue;
            }
            TrackEligibility::Playable | TrackEligibility::PlayableClippedWarning { .. } => {}
        }

        if let Ok(decoded) = decode_file_to_48k_stereo(Path::new(&candidate.file_path)) {
            let total_frames = decoded.samples_48k_stereo.len() / ENGINE_CHANNELS;
            if total_frames > 0 {
                let start_frame = candidate
                    .cue_in_frames_48k
                    .map(|f| (f as usize).min(total_frames))
                    .unwrap_or(0);
                let end_frame = candidate
                    .cue_out_frames_48k
                    .map(|f| (f as usize).clamp(start_frame, total_frames))
                    .unwrap_or(total_frames);

                if end_frame > start_frame {
                    let trimmed =
                        decoded.samples_48k_stereo[start_frame * 2..end_frame * 2].to_vec();
                    let gain = compute_static_gain_linear(
                        snap.dsp_preset,
                        snap.target_lufs,
                        candidate.track_lufs,
                        candidate.album_lufs,
                    );
                    let xfade_samples = if unit.kind == BroadcastUnitKind::Track {
                        candidate
                            .crossfade_ms
                            .map(|ms| {
                                (((u64::from(ms) * u64::from(ENGINE_SAMPLE_RATE_HZ)) / 1000)
                                    as usize)
                                    * ENGINE_CHANNELS
                            })
                            .unwrap_or(0)
                    } else {
                        0
                    };
                    return Some((idx, trimmed, gain, xfade_samples));
                }
            }
        }
        idx += 1;
    }
    None
}

fn build_processor_for_snapshot(snap: &StationSnapshot) -> BroadcastProcessor {
    let cfg = snap
        .dsp_config
        .clone()
        .unwrap_or_else(|| BroadcastDspConfig::for_preset(snap.dsp_preset));
    BroadcastProcessor::new(cfg)
}

/// Runs the monotonic `48 kHz` real-time station render loop until `shutdown_requested` is set.
pub fn run_broadcast_loop(state: Arc<EngineSharedState>, max_quanta_for_test: Option<u64>) {
    let quantum_samples = RENDER_QUANTUM_FRAMES * ENGINE_CHANNELS;
    let quantum_duration = Duration::from_nanos(
        (RENDER_QUANTUM_FRAMES as u64 * 1_000_000_000) / u64::from(ENGINE_SAMPLE_RATE_HZ),
    );

    let mut active_rev: u64 = state.snapshot_revision.load(Ordering::Acquire);
    let mut snap = state.snapshot.lock().expect("snapshot lock").clone();
    let mut planned_units = snap.effective_units();
    let mut outputs = OutputGraph::build(&snap, &state.runtime_station_dir);
    let mut dsp_processor = build_processor_for_snapshot(&snap);
    let mut dj_crossfader = LiveDjCrossfader::new(snap.dj_crossfade_ms);

    let lua_worker = LuaAsyncWorker::spawn(snap.lua_hooks.clone(), LuaSandboxLimits::default());
    let mut metadata_lua =
        LuaStationRuntime::new(&snap.lua_hooks, LuaSandboxLimits::default()).ok();

    // Crash / reboot recovery: restore committed active BroadcastUnit (e.g. Act III of Aida) if present!
    let restored = load_persisted_cursor(&state.state_station_dir);
    let mut active_unit: Option<BroadcastUnit> = restored
        .as_ref()
        .and_then(|c| c.active_unit.clone())
        .filter(|u| !u.tracks.is_empty());
    let mut next_track_idx_in_unit: usize = restored
        .as_ref()
        .map(|c| c.track_index_in_unit)
        .unwrap_or(0);
    let mut unit_cursor: usize = restored.as_ref().map(|c| c.unit_cursor).unwrap_or(0);

    let mut current_pcm: Vec<f32> = Vec::new();
    let mut pcm_offset: usize = 0;
    let mut current_static_gain: f32 = 1.0;
    let mut outgoing_xfade_tail: Vec<f32> = Vec::new();
    let mut pause_samples_remaining: usize = 0;
    let mut was_live_dj = false;

    let initial_np =
        snap.build_now_playing(None, state.samples_rendered_48k.load(Ordering::Relaxed));
    let _ = write_atomic_json(
        &state.runtime_station_dir.join("public/nowplaying.json"),
        &initial_np,
        PUBLIC_FILE_MODE,
    );

    let clock_origin = Instant::now();
    let mut quanta_emitted: u64 = 0;

    while !state.shutdown_requested.load(Ordering::Acquire) {
        if let Some(limit) = max_quanta_for_test
            && quanta_emitted >= limit
        {
            break;
        }

        // Apply newly pushed snapshot while strictly preserving any active committed Album Unit!
        let latest_rev = state.snapshot_revision.load(Ordering::Acquire);
        if latest_rev != active_rev {
            active_rev = latest_rev;
            let new_snap = state.snapshot.lock().expect("snapshot lock").clone();
            if output_topology_changed(&snap, &new_snap) {
                outputs = OutputGraph::build(&new_snap, &state.runtime_station_dir);
            }
            if snap.dsp_preset != new_snap.dsp_preset || snap.dsp_config != new_snap.dsp_config {
                dsp_processor = build_processor_for_snapshot(&new_snap);
            }
            if snap.dj_crossfade_ms != new_snap.dj_crossfade_ms {
                dj_crossfader = LiveDjCrossfader::new(new_snap.dj_crossfade_ms);
            }
            if snap.lua_hooks != new_snap.lua_hooks {
                lua_worker
                    .notify_nonblocking(LuaWorkerEvent::ReloadHooks(new_snap.lua_hooks.clone()));
                if let Ok(new_lua) =
                    LuaStationRuntime::new(&new_snap.lua_hooks, LuaSandboxLimits::default())
                {
                    metadata_lua = Some(new_lua);
                }
            }
            snap = new_snap;
            planned_units = snap.effective_units();
            unit_cursor = 0;
        }

        // Explicit operator "Interrupt / Skip Album" aborts the entire active BroadcastUnit immediately.
        if state.skip_unit_requested.swap(false, Ordering::AcqRel) {
            current_pcm.clear();
            pcm_offset = 0;
            pause_samples_remaining = 0;
            active_unit = None;
            next_track_idx_in_unit = 0;
            persist_cursor(
                &state.state_station_dir,
                &PlaybackCursorState {
                    active_unit: None,
                    track_index_in_unit: 0,
                    unit_cursor,
                },
            );
        }

        if state.skip_track_requested.swap(false, Ordering::AcqRel) {
            current_pcm.clear();
            pcm_offset = 0;
        }

        // Assemble one 1152-frame (24 ms) stereo AutoDJ quantum with sample-accurate gapless stitching.
        let mut quantum = vec![0.0_f32; quantum_samples];
        let mut filled = 0;
        let mut empty_unit_attempts = 0;
        let max_attempts = planned_units.len().saturating_add(4);

        while filled < quantum_samples {
            if pause_samples_remaining > 0 {
                let take = pause_samples_remaining.min(quantum_samples - filled);
                filled += take;
                pause_samples_remaining -= take;
                continue;
            }

            if pcm_offset < current_pcm.len() {
                let avail = (current_pcm.len() - pcm_offset).min(quantum_samples - filled);
                for (dst, &src) in quantum[filled..filled + avail]
                    .iter_mut()
                    .zip(&current_pcm[pcm_offset..pcm_offset + avail])
                {
                    *dst = src * current_static_gain;
                }
                pcm_offset += avail;
                filled += avail;
                continue;
            }

            current_pcm.clear();
            pcm_offset = 0;

            if let Some(ref u) = active_unit.clone() {
                if let Some((chosen_idx, mut samples, gain, xfade_samples)) =
                    load_next_playable_track_in_unit(&snap, u, next_track_idx_in_unit)
                {
                    // Apply equal-power track-to-track crossfade if an outgoing Track tail was reserved!
                    if !outgoing_xfade_tail.is_empty() && u.kind == BroadcastUnitKind::Track {
                        let overlap = outgoing_xfade_tail.len().min(samples.len());
                        let overlap_frames = (overlap / 2).max(1);
                        for f_idx in 0..overlap_frames {
                            let pos = (f_idx as f32) / (overlap_frames as f32);
                            let theta = pos * std::f32::consts::FRAC_PI_2;
                            let g_out = theta.cos();
                            let g_in = theta.sin();
                            let s0 = f_idx * 2;
                            samples[s0] = (outgoing_xfade_tail[s0] * g_out
                                + samples[s0] * gain * g_in)
                                / gain.max(1e-6);
                            samples[s0 + 1] = (outgoing_xfade_tail[s0 + 1] * g_out
                                + samples[s0 + 1] * gain * g_in)
                                / gain.max(1e-6);
                        }
                        outgoing_xfade_tail.clear();
                    } else {
                        outgoing_xfade_tail.clear();
                    }

                    // Reserve tail samples for the *next* Track-unit crossfade when configured
                    if xfade_samples > 0 && samples.len() > xfade_samples * 2 {
                        let cut = samples.len() - xfade_samples;
                        outgoing_xfade_tail.clear();
                        outgoing_xfade_tail.extend(samples[cut..].iter().map(|&s| s * gain));
                        samples.truncate(cut);
                    }

                    let track = &u.tracks[chosen_idx];
                    next_track_idx_in_unit = chosen_idx + 1;
                    current_pcm = samples;
                    current_static_gain = gain;

                    persist_cursor(
                        &state.state_station_dir,
                        &PlaybackCursorState {
                            active_unit: Some(u.clone()),
                            track_index_in_unit: chosen_idx,
                            unit_cursor,
                        },
                    );

                    // Optional Lua 5.4 metadata transform + non-blocking worker event
                    let mut display_track = track.clone();
                    let lua_ctx = LuaTrackContext {
                        title: track.title.clone(),
                        artist: track.artist.clone(),
                        album: track.album.clone(),
                        playlist: u.playlist_name.clone(),
                    };
                    if let Some(ref rt) = metadata_lua {
                        let rewritten = rt.apply_on_metadata(&lua_ctx);
                        display_track.title = rewritten.title;
                        display_track.artist = rewritten.artist;
                        display_track.album = rewritten.album;
                    }
                    lua_worker.notify_nonblocking(LuaWorkerEvent::TrackStarted(lua_ctx));

                    if !was_live_dj {
                        let np = snap.build_now_playing_for_unit(
                            Some(u),
                            chosen_idx,
                            Some(&display_track),
                            state.samples_rendered_48k.load(Ordering::Relaxed),
                        );
                        let _ = write_atomic_json(
                            &state.runtime_station_dir.join("public/nowplaying.json"),
                            &np,
                            PUBLIC_FILE_MODE,
                        );
                        let label = if !display_track.artist.is_empty() {
                            format!("{} - {}", display_track.artist, display_track.title)
                        } else {
                            display_track.title.clone()
                        };
                        outputs.announce_label(&label);
                    }

                    state
                        .aired_track_titles_for_test
                        .lock()
                        .expect("aired titles lock")
                        .push(track.title.clone());
                    continue;
                }

                let pause_frames =
                    (u64::from(u.pause_after_ms) * u64::from(ENGINE_SAMPLE_RATE_HZ)) / 1000;
                pause_samples_remaining = (pause_frames as usize) * ENGINE_CHANNELS;
                active_unit = None;
                next_track_idx_in_unit = 0;
                persist_cursor(
                    &state.state_station_dir,
                    &PlaybackCursorState {
                        active_unit: None,
                        track_index_in_unit: 0,
                        unit_cursor,
                    },
                );
                if pause_samples_remaining > 0 {
                    continue;
                }
            }

            let manual_next = state
                .manual_next_units
                .lock()
                .expect("manual queue lock")
                .pop_front();
            if let Some(mu) = manual_next {
                active_unit = Some(mu);
                next_track_idx_in_unit = 0;
                continue;
            }

            if planned_units.is_empty() || empty_unit_attempts >= max_attempts {
                break;
            }
            let candidate_unit = planned_units[unit_cursor % planned_units.len()].clone();
            unit_cursor = unit_cursor.wrapping_add(1);
            empty_unit_attempts += 1;
            active_unit = Some(candidate_unit);
            next_track_idx_in_unit = 0;
        }

        // Smooth equal-power Live DJ crossfade takeover / return ahead of the station's master DSP!
        let (is_live_now, dj_name, show_title) = dj_crossfader.mix_quantum_in_place(
            &mut quantum,
            &state.dj_bridge,
            snap.dj_reconnect_grace_ms,
        );
        if is_live_now != was_live_dj {
            was_live_dj = is_live_now;
            if is_live_now {
                let mut np = snap
                    .build_now_playing(None, state.samples_rendered_48k.load(Ordering::Relaxed));
                np.is_live_dj = true;
                np.live_dj_name = dj_name.clone();
                np.now_playing_artist = dj_name.clone();
                np.now_playing_title = if show_title.is_empty() {
                    format!("Live Broadcast ({dj_name})")
                } else {
                    show_title.clone()
                };
                let _ = write_atomic_json(
                    &state.runtime_station_dir.join("public/nowplaying.json"),
                    &np,
                    PUBLIC_FILE_MODE,
                );
                outputs.announce_label(&format!(
                    "{} - {}",
                    np.now_playing_artist, np.now_playing_title
                ));
            }
        }

        // Master open broadcast DSP chain (Classical / GeneralRadio / TalkPodcast / Custom)
        dsp_processor.process_quantum_in_place(&mut quantum, 1.0);

        outputs.push_pcm_quantum(&quantum);
        quanta_emitted += 1;
        state
            .samples_rendered_48k
            .fetch_add(RENDER_QUANTUM_FRAMES as u64, Ordering::Relaxed);

        if max_quanta_for_test.is_none() {
            let target_time = clock_origin + quantum_duration.saturating_mul(quanta_emitted as u32);
            let now = Instant::now();
            if target_time > now {
                thread::sleep(target_time - now);
            }
        }
    }

    lua_worker.notify_nonblocking(LuaWorkerEvent::Shutdown);
}

fn handle_ipc_stream<S: Read + Write>(state: &EngineSharedState, mut stream: S) {
    while let Ok(raw) = read_frame(&mut stream) {
        let resp = match serde_json::from_slice::<JsonRpcRequest>(&raw) {
            Ok(req) => handle_rpc_request(state, req),
            Err(e) => JsonRpcResponse::err(None, -32700, format!("parse error: {e}")),
        };
        if let Ok(bytes) = serde_json::to_vec(&resp)
            && write_frame(&mut stream, &bytes).is_err()
        {
            break;
        }
        if state.shutdown_requested.load(Ordering::Acquire) {
            break;
        }
    }
}

#[cfg(unix)]
fn spawn_unix_ipc_listener(
    state: Arc<EngineSharedState>,
    sock_path: PathBuf,
) -> Result<(), String> {
    use std::os::unix::net::UnixListener;

    if let Some(parent) = sock_path.parent() {
        fs::create_dir_all(parent).map_err(|e| format!("mkdir {}: {e}", parent.display()))?;
    }
    let _ = fs::remove_file(&sock_path);
    let listener = UnixListener::bind(&sock_path)
        .map_err(|e| format!("bind unix socket {}: {e}", sock_path.display()))?;
    let _ = listener.set_nonblocking(true);

    thread::spawn(move || {
        while !state.shutdown_requested.load(Ordering::Acquire) {
            match listener.accept() {
                Ok((stream, _addr)) => {
                    let _ = stream.set_nonblocking(false);
                    let st = Arc::clone(&state);
                    thread::spawn(move || handle_ipc_stream(&st, stream));
                }
                Err(ref e) if e.kind() == std::io::ErrorKind::WouldBlock => {
                    thread::sleep(Duration::from_millis(25));
                }
                Err(_) => thread::sleep(Duration::from_millis(50)),
            }
        }
        let _ = fs::remove_file(&sock_path);
    });
    Ok(())
}

#[cfg(not(unix))]
fn spawn_unix_ipc_listener(
    _state: Arc<EngineSharedState>,
    _sock_path: PathBuf,
) -> Result<(), String> {
    let _ = handle_ipc_stream::<std::io::Cursor<Vec<u8>>>;
    Ok(())
}

fn default_standby_snapshot(slug: &str) -> StationSnapshot {
    StationSnapshot {
        station_slug: slug.into(),
        station_name: slug.into(),
        station_description: String::new(),
        station_genre: String::new(),
        public_host: "localhost".into(),
        icecast_loopback_port: 18000,
        dj_loopback_port: 0,
        icecast_source_user: "source".into(),
        icecast_source_password: "changeme".into(),
        dsp_preset: DspPreset::Classical,
        dsp_config: None,
        target_lufs: -18.0,
        share_encoders: false,
        dj_accounts: Vec::new(),
        dj_crossfade_ms: 1200,
        dj_reconnect_grace_ms: 3000,
        record_live_dj: false,
        recordings_dir: String::new(),
        lua_hooks: Vec::new(),
        mounts: Vec::new(),
        enable_hls: false,
        hls_segment_length_sec: 4,
        hls_segments_in_playlist: 5,
        hls_segments_overhead: 2,
        hls_variants: Vec::new(),
        units: Vec::new(),
        queue: Vec::new(),
    }
}

fn main() -> ExitCode {
    let args: Vec<String> = env::args().skip(1).collect();
    if args.iter().any(|a| a == "--version" || a == "-V") {
        println!(
            "shostakovich-engine {} (GPL-3.0-only, {} Hz {}ch, ipc v{}, lua 5.4, outputs={:?})",
            env!("CARGO_PKG_VERSION"),
            ENGINE_SAMPLE_RATE_HZ,
            ENGINE_CHANNELS,
            IPC_PROTOCOL_VERSION,
            [OutputCodec::Mp3, OutputCodec::OggVorbis, OutputCodec::AacLc]
        );
        return ExitCode::SUCCESS;
    }

    if args.iter().any(|a| a == "--help" || a == "-h") {
        println!("Usage:");
        println!(
            "  shostakovich-engine --station <slug> --runtime-dir <path> [--snapshot <file>] [--state-dir <path>]"
        );
        println!("  shostakovich-engine --analyze-library <media-dir>");
        println!("  shostakovich-engine --waveform <audio-file> [--buckets <16..2048>]");
        println!(
            "Defaults: preset={:?}, lua_max_mem={} MiB",
            DspPreset::Classical,
            LuaSandboxLimits::default().max_memory_bytes / (1024 * 1024)
        );
        return ExitCode::SUCCESS;
    }

    if let Some(pos) = args.iter().position(|a| a == "--waveform") {
        let Some(file_str) = args.get(pos + 1) else {
            eprintln!("shostakovich-engine error: --waveform requires an audio file path");
            return ExitCode::FAILURE;
        };
        let buckets = args
            .iter()
            .position(|a| a == "--buckets")
            .and_then(|p| args.get(p + 1))
            .and_then(|v| v.parse::<usize>().ok())
            .unwrap_or(200);
        match compute_file_waveform(Path::new(file_str), buckets) {
            Ok(rep) => match serde_json::to_string_pretty(&rep) {
                Ok(json) => {
                    println!("{json}");
                    return ExitCode::SUCCESS;
                }
                Err(e) => {
                    eprintln!("shostakovich-engine serialize error: {e}");
                    return ExitCode::FAILURE;
                }
            },
            Err(e) => {
                eprintln!("shostakovich-engine waveform error: {e}");
                return ExitCode::FAILURE;
            }
        }
    }

    if let Some(pos) = args.iter().position(|a| a == "--analyze-library") {
        let Some(dir_str) = args.get(pos + 1) else {
            eprintln!("shostakovich-engine error: --analyze-library requires a directory path");
            return ExitCode::FAILURE;
        };
        match analyze_library_directory(Path::new(dir_str)) {
            Ok(report) => match serde_json::to_string_pretty(&report) {
                Ok(json) => {
                    println!("{json}");
                    return ExitCode::SUCCESS;
                }
                Err(e) => {
                    eprintln!("shostakovich-engine serialize error: {e}");
                    return ExitCode::FAILURE;
                }
            },
            Err(e) => {
                eprintln!("shostakovich-engine analyze error: {e}");
                return ExitCode::FAILURE;
            }
        }
    }

    let mut station_slug = String::from("default");
    let mut runtime_dir = PathBuf::from("/var/run/shostakovich");
    let mut snapshot_arg: Option<PathBuf> = None;
    let mut state_dir_arg: Option<PathBuf> = None;

    let mut i = 0;
    while i < args.len() {
        match args[i].as_str() {
            "--station" if i + 1 < args.len() => {
                station_slug = args[i + 1].clone();
                i += 2;
            }
            "--runtime-dir" if i + 1 < args.len() => {
                runtime_dir = PathBuf::from(&args[i + 1]);
                i += 2;
            }
            "--snapshot" if i + 1 < args.len() => {
                snapshot_arg = Some(PathBuf::from(&args[i + 1]));
                i += 2;
            }
            "--state-dir" if i + 1 < args.len() => {
                state_dir_arg = Some(PathBuf::from(&args[i + 1]));
                i += 2;
            }
            _ => i += 1,
        }
    }

    let station_dir = runtime_dir.join("stations").join(&station_slug);
    let snap_path = snapshot_arg.unwrap_or_else(|| station_dir.join("snapshot.json"));
    let initial_snap = match fs::read(&snap_path) {
        Ok(b) => match serde_json::from_slice::<StationSnapshot>(&b) {
            Ok(s) => s,
            Err(e) => {
                eprintln!(
                    "shostakovich-engine warning: parse {} failed ({e}); using standby snapshot",
                    snap_path.display()
                );
                default_standby_snapshot(&station_slug)
            }
        },
        Err(_) => default_standby_snapshot(&station_slug),
    };

    let dj_port = initial_snap.dj_loopback_port;
    let dj_lua = LuaAsyncWorker::spawn(initial_snap.lua_hooks.clone(), LuaSandboxLimits::default());
    let state_station_dir = match &state_dir_arg {
        Some(dir) => dir.join("stations").join(&station_slug),
        None => station_dir.clone(),
    };
    // Carry an existing cursor over the first time --state-dir is used, so
    // upgrading does not lose the current album position.
    if state_station_dir != station_dir
        && !state_station_dir.join("cursor.json").exists()
        && let Some(old) = load_persisted_cursor(&station_dir)
    {
        persist_cursor(&state_station_dir, &old);
    }
    let state = Arc::new(
        EngineSharedState::new(initial_snap, station_dir.clone()).with_state_dir(state_station_dir),
    );

    if dj_port > 0 {
        let st_for_dj = Arc::clone(&state);
        let provider = Arc::new(move || {
            let s = st_for_dj.snapshot.lock().expect("snapshot lock").clone();
            let rec_dir = if s.recordings_dir.is_empty() {
                None
            } else {
                Some(PathBuf::from(&s.recordings_dir))
            };
            (s.dj_accounts.clone(), s.record_live_dj, rec_dir)
        });
        if let Err(e) = spawn_loopback_dj_listener(
            dj_port,
            Arc::clone(&state.dj_bridge),
            provider,
            dj_lua,
            Arc::clone(&state.shutdown_requested),
        ) {
            eprintln!("shostakovich-engine warning: {e}");
        }
    }

    if let Err(e) = spawn_unix_ipc_listener(Arc::clone(&state), station_dir.join("engine.sock")) {
        eprintln!("shostakovich-engine error: {e}");
        return ExitCode::FAILURE;
    }

    run_broadcast_loop(state, None);
    ExitCode::SUCCESS
}

#[cfg(test)]
mod tests {
    use super::*;
    use livedj::handle_dj_stream;
    use shostakovich_ipc::{DjAccountSnapshot, MountSnapshot, QueuedTrack};
    use std::net::{TcpListener, TcpStream};

    #[cfg(unix)]
    #[test]
    fn private_json_files_are_owner_only() {
        use std::os::unix::fs::PermissionsExt;
        let dir = env::temp_dir().join(format!("shost-mode-test-{}", std::process::id()));
        let _ = fs::remove_dir_all(&dir);
        let snap = dir.join("snapshot.json");
        let np = dir.join("nowplaying.json");
        write_atomic_json(
            &snap,
            &serde_json::json!({"icecast_source_password": "s"}),
            PRIVATE_FILE_MODE,
        )
        .unwrap();
        write_atomic_json(&np, &serde_json::json!({"title": "t"}), PUBLIC_FILE_MODE).unwrap();
        // Rewriting keeps the mode (the temp file is created fresh each time).
        write_atomic_json(
            &snap,
            &serde_json::json!({"icecast_source_password": "t"}),
            PRIVATE_FILE_MODE,
        )
        .unwrap();
        let mode = |p: &Path| fs::metadata(p).unwrap().permissions().mode() & 0o777;
        assert_eq!(mode(&snap), 0o600);
        assert_eq!(mode(&np), 0o644);
        let _ = fs::remove_dir_all(&dir);
    }

    fn build_wav_bytes_48k_stereo(frames: usize) -> Vec<u8> {
        let channels: u16 = 2;
        let sample_rate: u32 = 48_000;
        let bits_per_sample: u16 = 16;
        let data_len = (frames * usize::from(channels) * 2) as u32;
        let riff_len = 36 + data_len;

        let mut out = Vec::with_capacity(44 + data_len as usize);
        out.extend_from_slice(b"RIFF");
        out.extend_from_slice(&riff_len.to_le_bytes());
        out.extend_from_slice(b"WAVEfmt ");
        out.extend_from_slice(&16_u32.to_le_bytes());
        out.extend_from_slice(&1_u16.to_le_bytes());
        out.extend_from_slice(&channels.to_le_bytes());
        out.extend_from_slice(&sample_rate.to_le_bytes());
        let byte_rate = sample_rate * u32::from(channels) * 2;
        out.extend_from_slice(&byte_rate.to_le_bytes());
        let block_align = channels * (bits_per_sample / 8);
        out.extend_from_slice(&block_align.to_le_bytes());
        out.extend_from_slice(&bits_per_sample.to_le_bytes());
        out.extend_from_slice(b"data");
        out.extend_from_slice(&data_len.to_le_bytes());

        for n in 0..frames {
            let s = ((n as f32 * 0.05).sin() * 8000.0) as i16;
            out.extend_from_slice(&s.to_le_bytes());
            out.extend_from_slice(&s.to_le_bytes());
        }
        out
    }

    fn write_test_wav_48k_stereo(path: &Path, frames: usize) {
        fs::write(path, build_wav_bytes_48k_stereo(frames)).expect("write test wav");
    }

    #[test]
    fn executes_autonomous_render_quanta_and_writes_nowplaying_json() {
        let tmp_dir = env::temp_dir().join(format!("shost-engine-test-{}", std::process::id()));
        let _ = fs::remove_dir_all(&tmp_dir);

        let mut snap = default_standby_snapshot("classical");
        snap.public_host = "radio.local".into();

        let state = Arc::new(EngineSharedState::new(snap, tmp_dir.clone()));
        run_broadcast_loop(Arc::clone(&state), Some(4));

        assert_eq!(
            state.samples_rendered_48k.load(Ordering::Relaxed),
            4 * RENDER_QUANTUM_FRAMES as u64
        );
        let np_bytes =
            fs::read(tmp_dir.join("public/nowplaying.json")).expect("nowplaying.json written");
        let np_str = String::from_utf8_lossy(&np_bytes);
        assert!(np_str.contains("\"station_slug\": \"classical\""));

        let ping_resp = handle_rpc_request(
            &state,
            JsonRpcRequest {
                jsonrpc: "2.0".into(),
                protocol_version: 1,
                method: "engine.ping".into(),
                params: serde_json::Value::Null,
                id: Some(serde_json::json!(42)),
            },
        );
        assert!(ping_resp.error.is_none());

        let _ = fs::remove_dir_all(&tmp_dir);
    }

    #[test]
    fn output_graph_deduplicates_encoders_when_share_encoders_enabled() {
        let tmp_dir = env::temp_dir().join(format!("shost-share-enc-{}", std::process::id()));
        let mut snap = default_standby_snapshot("radio");
        snap.mounts = vec![
            MountSnapshot {
                mount_path: "/main.mp3".into(),
                display_name: "Main 128k".into(),
                format: OutputCodec::Mp3,
                mp3_encoder: Mp3EncoderBackend::RustyMp3,
                bitrate_kbps: 128,
                is_default: true,
                is_public: false,
                enable_autodj: true,
            },
            MountSnapshot {
                mount_path: "/relay.mp3".into(),
                display_name: "Relay 128k".into(),
                format: OutputCodec::Mp3,
                mp3_encoder: Mp3EncoderBackend::RustyMp3,
                bitrate_kbps: 128,
                is_default: false,
                is_public: false,
                enable_autodj: true,
            },
            MountSnapshot {
                mount_path: "/classical.mp3".into(),
                display_name: "Classical 128k (mp3lame-rs)".into(),
                format: OutputCodec::Mp3,
                mp3_encoder: Mp3EncoderBackend::Mp3LameRs,
                bitrate_kbps: 128,
                is_default: false,
                is_public: false,
                enable_autodj: true,
            },
        ];

        snap.share_encoders = false;
        let isolated = OutputGraph::build(&snap, &tmp_dir);
        assert_eq!(isolated.unique_encoder_slot_count(), 3);

        snap.share_encoders = true;
        let shared = OutputGraph::build(&snap, &tmp_dir);
        assert_eq!(shared.unique_encoder_slot_count(), 2);

        let _ = fs::remove_dir_all(&tmp_dir);
    }

    #[test]
    fn live_dj_source_put_takeover_records_mp3_and_crossfades_cleanly() {
        let tmp_dir = env::temp_dir().join(format!("shost-livedj-test-{}", std::process::id()));
        let _ = fs::remove_dir_all(&tmp_dir);
        let rec_dir = tmp_dir.join("recordings");
        fs::create_dir_all(&rec_dir).expect("mkdir recordings");

        let mut snap = default_standby_snapshot("classical");
        snap.dj_crossfade_ms = 48; // 2 quanta crossfade
        snap.dj_reconnect_grace_ms = 50;
        snap.record_live_dj = true;
        snap.recordings_dir = rec_dir.to_string_lossy().into_owned();
        snap.dj_accounts = vec![DjAccountSnapshot {
            username: "anne".into(),
            password: "symphony5".into(),
            display_name: "DJ Anne".into(),
        }];

        let state = Arc::new(EngineSharedState::new(snap.clone(), tmp_dir.clone()));

        // Stream 12 quanta of live WAV audio over a real loopback socket using Icecast SOURCE handshake!
        // Base64("anne:symphony5") == "YW5uZTpzeW1waG9ueTU="
        let ln = TcpListener::bind("127.0.0.1:0").expect("bind ephemeral loopback");
        let addr = ln.local_addr().unwrap();
        let bridge_srv = Arc::clone(&state.dj_bridge);
        let accts_srv = snap.dj_accounts.clone();
        let rec_srv = rec_dir.clone();
        let sd_srv = Arc::clone(&state.shutdown_requested);

        let srv_handle = thread::spawn(move || {
            let (sock, _) = ln.accept().expect("accept DJ");
            handle_dj_stream(
                sock,
                &bridge_srv,
                &accts_srv,
                None,
                true,
                Some(&rec_srv),
                &sd_srv,
            )
            .expect("DJ stream handled");
        });

        let mut cli = TcpStream::connect(addr).expect("connect DJ");
        cli.write_all(
            b"SOURCE /live.wav ICE/1.0\r\nAuthorization: Basic YW5uZTpzeW1waG9ueTU=\r\nContent-Type: audio/wav\r\nice-name: Evening Mahler Live\r\n\r\n",
        )
        .expect("send headers");
        let wav_payload = build_wav_bytes_48k_stereo(RENDER_QUANTUM_FRAMES * 12);
        cli.write_all(&wav_payload).expect("send live wav audio");
        let _ = cli.shutdown(std::net::Shutdown::Write);
        let mut ack = Vec::new();
        let _ = cli.read_to_end(&mut ack);
        drop(cli);
        srv_handle.join().expect("server thread joined");

        // Run 4 quanta of the broadcast loop: preroll (12 >= 6 quanta) is satisfied -> DJ Anne is LIVE on air!
        run_broadcast_loop(Arc::clone(&state), Some(4));

        let np_raw = fs::read_to_string(tmp_dir.join("public/nowplaying.json"))
            .expect("read nowplaying.json");
        assert!(
            np_raw.contains("\"is_live_dj\": true")
                && np_raw.contains("DJ Anne")
                && np_raw.contains("Evening Mahler Live"),
            "expected nowplaying.json to reflect Live DJ takeover, got: {np_raw}"
        );

        // Verify live DJ MP3 recording file was created with non-zero encoded MP3 audio!
        let rec_files: Vec<_> = fs::read_dir(&rec_dir)
            .expect("read rec_dir")
            .flatten()
            .collect();
        assert_eq!(rec_files.len(), 1);
        assert!(
            rec_files[0].metadata().unwrap().len() > 512,
            "expected non-empty live MP3 recording"
        );

        let _ = fs::remove_dir_all(&tmp_dir);
    }

    #[test]
    fn analyzes_library_directory_with_bs1770_album_and_track_lufs() {
        let tmp_dir = env::temp_dir().join(format!("shost-analyze-lib-{}", std::process::id()));
        let _ = fs::remove_dir_all(&tmp_dir);
        let album_dir = tmp_dir.join("Verdi").join("Aida");
        fs::create_dir_all(&album_dir).expect("mkdir album");

        write_test_wav_48k_stereo(&album_dir.join("1 - 01 Prelude.wav"), 48_000);
        write_test_wav_48k_stereo(&album_dir.join("2-01 O patria mia.wav"), 48_000);

        let report = analyze_library_directory(&tmp_dir).expect("analyze library");
        assert_eq!(report.albums.len(), 1);
        assert_eq!(report.albums[0].relative_dir, "Verdi/Aida");
        assert!(report.albums[0].album_integrated_lufs.is_some());
        assert_eq!(report.albums[0].tracks.len(), 2);
        assert!(report.albums[0].tracks[0].integrated_lufs.is_some());

        let _ = fs::remove_dir_all(&tmp_dir);
    }

    #[test]
    fn preserves_sacred_album_completion_on_schedule_change_and_resumes_mid_album_after_crash() {
        let tmp_dir =
            env::temp_dir().join(format!("shost-album-resume-test-{}", std::process::id()));
        let _ = fs::remove_dir_all(&tmp_dir);
        fs::create_dir_all(&tmp_dir).expect("mkdir");

        let aida_1 = tmp_dir.join("1 - 01 Prelude.wav");
        let aida_2 = tmp_dir.join("1 - 02 Celeste Aida.wav");
        let aida_3 = tmp_dir.join("2-01 O patria mia.wav");
        let jazz_1 = tmp_dir.join("01 Blue in Green.wav");
        for p in [&aida_1, &aida_2, &aida_3, &jazz_1] {
            write_test_wav_48k_stereo(p, RENDER_QUANTUM_FRAMES * 2);
        }

        let mk_track =
            |id: u64, path: &Path, title: &str, artist: &str, album: &str, disc: u16, trk: u32| {
                QueuedTrack {
                    media_id: id,
                    file_path: path.to_string_lossy().into_owned(),
                    title: title.into(),
                    artist: artist.into(),
                    album: album.into(),
                    disc_number: disc,
                    track_number: trk,
                    track_lufs: Some(-18.0),
                    album_lufs: Some(-18.0),
                    is_encrypted: false,
                    is_clipped: false,
                    clipped_play_count: 0,
                    cue_in_frames_48k: None,
                    cue_out_frames_48k: None,
                    crossfade_ms: None,
                }
            };

        let aida_unit = BroadcastUnit {
            unit_id: "album:main:Verdi/Aida".into(),
            kind: BroadcastUnitKind::Album,
            playlist_id: 1,
            playlist_name: "Opera Matinee".into(),
            album_key: "main:Verdi/Aida".into(),
            artist_key: "verdi".into(),
            composer_key: "verdi".into(),
            pause_after_ms: 48,
            allow_mid_unit_intermissions: false,
            tracks: vec![
                mk_track(1, &aida_1, "Prelude", "Verdi", "Aida", 1, 1),
                mk_track(2, &aida_2, "Celeste Aida", "Verdi", "Aida", 1, 2),
                mk_track(3, &aida_3, "O patria mia", "Verdi", "Aida", 2, 1),
            ],
        };
        let jazz_unit = BroadcastUnit {
            unit_id: "album:main:Miles Davis/Kind of Blue".into(),
            kind: BroadcastUnitKind::Album,
            playlist_id: 2,
            playlist_name: "Evening Jazz".into(),
            album_key: "main:Miles Davis/Kind of Blue".into(),
            artist_key: "miles davis".into(),
            composer_key: String::new(),
            pause_after_ms: 0,
            allow_mid_unit_intermissions: false,
            tracks: vec![mk_track(
                4,
                &jazz_1,
                "Blue in Green",
                "Miles Davis",
                "Kind of Blue",
                1,
                1,
            )],
        };

        let mut initial_snap = default_standby_snapshot("classical");
        initial_snap.units = vec![aida_unit];
        // The cursor lives in a separate state folder (--state-dir), as in
        // production where the runtime folder is wiped at boot.
        let state_dir = tmp_dir.join("persistent-state");
        let state_before_crash = Arc::new(
            EngineSharedState::new(initial_snap, tmp_dir.clone()).with_state_dir(state_dir.clone()),
        );
        run_broadcast_loop(Arc::clone(&state_before_crash), Some(3));

        assert_eq!(
            *state_before_crash
                .aired_track_titles_for_test
                .lock()
                .unwrap(),
            vec!["Prelude", "Celeste Aida"]
        );

        let saved_cursor = load_persisted_cursor(&state_dir).expect("cursor.json persisted");
        assert!(
            !tmp_dir.join("cursor.json").exists(),
            "cursor must not be written to the runtime folder when a state dir is set"
        );
        assert_eq!(saved_cursor.track_index_in_unit, 1);

        let mut post_2200_snap = default_standby_snapshot("classical");
        post_2200_snap.units = vec![jazz_unit];
        let state_after_reboot = Arc::new(
            EngineSharedState::new(post_2200_snap, tmp_dir.clone())
                .with_state_dir(state_dir.clone()),
        );

        run_broadcast_loop(Arc::clone(&state_after_reboot), Some(7));

        assert_eq!(
            *state_after_reboot
                .aired_track_titles_for_test
                .lock()
                .unwrap(),
            vec!["Celeste Aida", "O patria mia", "Blue in Green"]
        );

        let _ = fs::remove_dir_all(&tmp_dir);
    }

    #[test]
    fn trims_sample_accurate_cue_points_and_generates_waveform_peaks() {
        let tmp_dir = env::temp_dir().join(format!("shost-cue-wf-test-{}", std::process::id()));
        let _ = fs::remove_dir_all(&tmp_dir);
        fs::create_dir_all(&tmp_dir).expect("mkdir");

        let track_path = tmp_dir.join("01 Cue Test.wav");
        // Write 10 quanta (11,520 frames) of audio
        write_test_wav_48k_stereo(&track_path, RENDER_QUANTUM_FRAMES * 10);

        let wf = compute_file_waveform(&track_path, 64).expect("waveform envelope");
        assert_eq!(wf.buckets, 64);
        assert_eq!(wf.duration_frames_48k, (RENDER_QUANTUM_FRAMES * 10) as u64);
        assert!(wf.peaks.iter().any(|&p| p > 0.1));

        // Trim cue_in = 2 quanta, cue_out = 4 quanta -> exact 2 quanta playable!
        let unit = BroadcastUnit {
            unit_id: "track:1".into(),
            kind: BroadcastUnitKind::Track,
            playlist_id: 1,
            playlist_name: "Singles".into(),
            album_key: String::new(),
            artist_key: String::new(),
            composer_key: String::new(),
            pause_after_ms: 0,
            allow_mid_unit_intermissions: true,
            tracks: vec![QueuedTrack {
                media_id: 1,
                file_path: track_path.to_string_lossy().into_owned(),
                title: "Cue Test".into(),
                artist: "Test".into(),
                album: String::new(),
                disc_number: 1,
                track_number: 1,
                track_lufs: Some(-18.0),
                album_lufs: None,
                is_encrypted: false,
                is_clipped: false,
                clipped_play_count: 0,
                cue_in_frames_48k: Some((RENDER_QUANTUM_FRAMES * 2) as u64),
                cue_out_frames_48k: Some((RENDER_QUANTUM_FRAMES * 4) as u64),
                crossfade_ms: Some(24),
            }],
        };

        let snap = default_standby_snapshot("singles");
        let (_, trimmed, _, xfade) =
            load_next_playable_track_in_unit(&snap, &unit, 0).expect("loaded trimmed track");
        assert_eq!(trimmed.len(), RENDER_QUANTUM_FRAMES * 2 * ENGINE_CHANNELS);
        assert!(xfade > 0);

        let _ = fs::remove_dir_all(&tmp_dir);
    }
}
