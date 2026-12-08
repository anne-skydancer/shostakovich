// SPDX-License-Identifier: GPL-3.0-only

#![forbid(unsafe_code)]

//! `shostakovich-engine` — Per-station real-time `48 kHz` audio broadcast daemon.
//!
//! Runs autonomously from `<runtime-dir>/stations/<slug>/snapshot.json` and
//! crash-resilient `<runtime-dir>/stations/<slug>/cursor.json` while accepting live
//! control updates (`engine.ping`, `engine.apply_snapshot`, `engine.queue_next`,
//! `engine.skip_track`, `engine.skip_unit`, `engine.shutdown_graceful`) over
//! `<runtime-dir>/stations/<slug>/engine.sock`.

use shostakovich_codecs::decoder::decode_file_to_48k_stereo;
use shostakovich_codecs::encoders::{
    HlsVariantPackager, OxiVorbisStreamEncoder, RustyMp3StreamEncoder,
    encode_aac_adts_chunk_via_ffmpeg, write_hls_master_playlist,
};
use shostakovich_codecs::icecast::{IcecastMountConfig, IcecastSourceClient};
use shostakovich_codecs::{AudioEncoder, OutputCodec};
use shostakovich_dsp::{
    DspPreset, ENGINE_CHANNELS, ENGINE_SAMPLE_RATE_HZ, RENDER_QUANTUM_FRAMES, TrackEligibility,
    apply_gain_and_ceiling_in_place, compute_static_gain_linear, evaluate_track_eligibility,
};
use shostakovich_ipc::{
    BroadcastUnit, IPC_PROTOCOL_VERSION, JsonRpcRequest, JsonRpcResponse, PlaybackCursorState,
    QueuedTrack, StationSnapshot, read_frame, write_frame,
};
use shostakovich_lua::LuaSandboxLimits;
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

/// Shared control bridge between the Unix-socket IPC thread and the real-time `48 kHz` render loop.
pub struct EngineSharedState {
    pub snapshot: Mutex<Arc<StationSnapshot>>,
    pub manual_next_units: Mutex<VecDeque<BroadcastUnit>>,
    pub aired_track_titles_for_test: Mutex<Vec<String>>,
    pub snapshot_revision: AtomicU64,
    pub samples_rendered_48k: AtomicU64,
    pub skip_track_requested: AtomicBool,
    pub skip_unit_requested: AtomicBool,
    pub shutdown_requested: AtomicBool,
    pub runtime_station_dir: PathBuf,
}

impl EngineSharedState {
    pub fn new(initial: StationSnapshot, runtime_station_dir: PathBuf) -> Self {
        Self {
            snapshot: Mutex::new(Arc::new(initial)),
            manual_next_units: Mutex::new(VecDeque::new()),
            aired_track_titles_for_test: Mutex::new(Vec::new()),
            snapshot_revision: AtomicU64::new(1),
            samples_rendered_48k: AtomicU64::new(0),
            skip_track_requested: AtomicBool::new(false),
            skip_unit_requested: AtomicBool::new(false),
            shutdown_requested: AtomicBool::new(false),
            runtime_station_dir,
        }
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
                    "mounts": snap.mounts.len(),
                    "enable_hls": snap.enable_hls,
                    "planned_units": snap.effective_units().len(),
                    "manual_next_units": manual_queued,
                }),
            )
        }
        "engine.apply_snapshot" => match serde_json::from_value::<StationSnapshot>(req.params) {
            Ok(new_snap) => {
                if let Err(e) = write_atomic_json(
                    &state.runtime_station_dir.join("snapshot.json"),
                    &new_snap,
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

fn write_atomic_json<T: serde::Serialize>(dst: &Path, value: &T) -> Result<(), String> {
    if let Some(parent) = dst.parent() {
        fs::create_dir_all(parent).map_err(|e| format!("mkdir {}: {e}", parent.display()))?;
    }
    let bytes = serde_json::to_vec_pretty(value).map_err(|e| format!("serialize json: {e}"))?;
    let tmp = dst.with_extension("json.tmp");
    fs::write(&tmp, &bytes).map_err(|e| format!("write {}: {e}", tmp.display()))?;
    fs::rename(&tmp, dst).map_err(|e| format!("rename {}: {e}", dst.display()))?;
    Ok(())
}

fn load_persisted_cursor(station_dir: &Path) -> Option<PlaybackCursorState> {
    let raw = fs::read(station_dir.join("cursor.json")).ok()?;
    serde_json::from_slice::<PlaybackCursorState>(&raw).ok()
}

fn persist_cursor(station_dir: &Path, cursor: &PlaybackCursorState) {
    let _ = write_atomic_json(&station_dir.join("cursor.json"), cursor);
}

fn output_topology_changed(old: &StationSnapshot, new: &StationSnapshot) -> bool {
    old.icecast_loopback_port != new.icecast_loopback_port
        || old.icecast_source_user != new.icecast_source_user
        || old.icecast_source_password != new.icecast_source_password
        || old.mounts != new.mounts
        || old.enable_hls != new.enable_hls
        || old.hls_segment_length_sec != new.hls_segment_length_sec
        || old.hls_segments_in_playlist != new.hls_segments_in_playlist
        || old.hls_segments_overhead != new.hls_segments_overhead
        || old.hls_variants != new.hls_variants
}

struct ActiveMountOutput {
    codec: OutputCodec,
    bitrate_kbps: u16,
    encoder: Option<Box<dyn AudioEncoder>>,
    client: IcecastSourceClient,
}

struct OutputGraph {
    mounts: Vec<ActiveMountOutput>,
    hls_packagers: Vec<HlsVariantPackager>,
}

impl OutputGraph {
    fn build(snap: &StationSnapshot, station_dir: &Path) -> Self {
        let mut mounts = Vec::new();
        for m in snap.mounts.iter().filter(|m| m.enable_autodj) {
            let encoder: Option<Box<dyn AudioEncoder>> = match m.format {
                OutputCodec::Mp3 => Some(Box::new(RustyMp3StreamEncoder::new(m.bitrate_kbps))),
                OutputCodec::OggVorbis => OxiVorbisStreamEncoder::new(m.bitrate_kbps)
                    .ok()
                    .map(|e| Box::new(e) as Box<dyn AudioEncoder>),
                OutputCodec::AacLc => None,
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

            mounts.push(ActiveMountOutput {
                codec: m.format,
                bitrate_kbps: m.bitrate_kbps,
                encoder,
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
            mounts,
            hls_packagers,
        }
    }

    fn announce_track(&self, track: Option<&QueuedTrack>) {
        let label = match track {
            Some(t) if !t.artist.is_empty() => format!("{} - {}", t.artist, t.title),
            Some(t) => t.title.clone(),
            None => "Station Standby".into(),
        };
        for m in &self.mounts {
            let _ = m.client.update_metadata(&label);
        }
    }

    fn push_pcm_quantum(&mut self, pcm_48k_stereo: &[f32]) {
        let mut encoded_buf = Vec::with_capacity(4096);
        for m in &mut self.mounts {
            encoded_buf.clear();
            let ok = match m.codec {
                OutputCodec::Mp3 | OutputCodec::OggVorbis => {
                    if let Some(ref mut enc) = m.encoder {
                        enc.encode_interleaved_f32(pcm_48k_stereo, &mut encoded_buf)
                            .is_ok()
                    } else {
                        false
                    }
                }
                OutputCodec::AacLc => {
                    match encode_aac_adts_chunk_via_ffmpeg(pcm_48k_stereo, m.bitrate_kbps) {
                        Ok(adts) => {
                            encoded_buf.extend_from_slice(&adts);
                            true
                        }
                        Err(_) => false,
                    }
                }
            };
            if ok && !encoded_buf.is_empty() {
                let _ = m.client.send_bytes(&encoded_buf);
            }
        }

        for hls in &mut self.hls_packagers {
            let _ = hls.write_pcm_48k_stereo(pcm_48k_stereo);
        }
    }
}

/// Attempts to load the next playable track within `unit` starting at `start_idx`.
/// Returns `(chosen_idx, gained_pcm_samples)` so intra-album transitions stitch
/// sample-accurately with zero inter-movement gap.
fn load_next_playable_track_in_unit(
    snap: &StationSnapshot,
    unit: &BroadcastUnit,
    start_idx: usize,
) -> Option<(usize, Vec<f32>)> {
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

        if let Ok(mut decoded) = decode_file_to_48k_stereo(Path::new(&candidate.file_path)) {
            if !decoded.samples_48k_stereo.is_empty() {
                let gain = compute_static_gain_linear(
                    snap.dsp_preset,
                    snap.target_lufs,
                    candidate.track_lufs,
                    candidate.album_lufs,
                );
                apply_gain_and_ceiling_in_place(&mut decoded.samples_48k_stereo, gain, 0.9885);
                return Some((idx, decoded.samples_48k_stereo));
            }
        }
        idx += 1;
    }
    None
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

    // Crash / reboot recovery: restore committed active BroadcastUnit (e.g. Act III of Aida) if present!
    let restored = load_persisted_cursor(&state.runtime_station_dir);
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
    let mut pause_samples_remaining: usize = 0;

    // Emit initial standby/status JSON immediately on boot
    let initial_np = snap.build_now_playing(
        None,
        state.samples_rendered_48k.load(Ordering::Relaxed),
    );
    let _ = write_atomic_json(
        &state.runtime_station_dir.join("public/nowplaying.json"),
        &initial_np,
    );

    let clock_origin = Instant::now();
    let mut quanta_emitted: u64 = 0;

    while !state.shutdown_requested.load(Ordering::Acquire) {
        if let Some(limit) = max_quanta_for_test {
            if quanta_emitted >= limit {
                break;
            }
        }

        // Apply newly pushed snapshot while strictly preserving any active committed Album Unit!
        let latest_rev = state.snapshot_revision.load(Ordering::Acquire);
        if latest_rev != active_rev {
            active_rev = latest_rev;
            let new_snap = state.snapshot.lock().expect("snapshot lock").clone();
            if output_topology_changed(&snap, &new_snap) {
                outputs = OutputGraph::build(&new_snap, &state.runtime_station_dir);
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
                &state.runtime_station_dir,
                &PlaybackCursorState {
                    active_unit: None,
                    track_index_in_unit: 0,
                    unit_cursor,
                },
            );
        }

        // Operator "Skip Track" advances to the next track inside the active unit.
        if state.skip_track_requested.swap(false, Ordering::AcqRel) {
            current_pcm.clear();
            pcm_offset = 0;
        }

        // Assemble one 1152-frame (24 ms) stereo quantum with sample-accurate gapless
        // intra-album stitching and configurable inter-album breathing-room silence.
        let mut quantum = vec![0.0_f32; quantum_samples];
        let mut filled = 0;
        let mut empty_unit_attempts = 0;
        let max_attempts = planned_units.len().saturating_add(4);

        while filled < quantum_samples {
            // 1. Drain any active inter-album breathing-room pause first.
            if pause_samples_remaining > 0 {
                let take = pause_samples_remaining.min(quantum_samples - filled);
                // quantum[filled..filled + take] is already 0.0_f32 silence
                filled += take;
                pause_samples_remaining -= take;
                continue;
            }

            // 2. Drain active decoded track samples.
            if pcm_offset < current_pcm.len() {
                let avail = (current_pcm.len() - pcm_offset).min(quantum_samples - filled);
                quantum[filled..filled + avail]
                    .copy_from_slice(&current_pcm[pcm_offset..pcm_offset + avail]);
                pcm_offset += avail;
                filled += avail;
                continue;
            }

            // 3. Current track finished -> advance to next track inside the committed BroadcastUnit!
            current_pcm.clear();
            pcm_offset = 0;

            if let Some(ref u) = active_unit.clone() {
                if let Some((chosen_idx, samples)) =
                    load_next_playable_track_in_unit(&snap, u, next_track_idx_in_unit)
                {
                    let track = &u.tracks[chosen_idx];
                    next_track_idx_in_unit = chosen_idx + 1;
                    current_pcm = samples;

                    // Persist active track index in cursor.json so a crash mid-track resumes cleanly at `chosen_idx`!
                    persist_cursor(
                        &state.runtime_station_dir,
                        &PlaybackCursorState {
                            active_unit: Some(u.clone()),
                            track_index_in_unit: chosen_idx,
                            unit_cursor,
                        },
                    );

                    let np = snap.build_now_playing_for_unit(
                        Some(u),
                        chosen_idx,
                        Some(track),
                        state.samples_rendered_48k.load(Ordering::Relaxed),
                    );
                    let _ = write_atomic_json(
                        &state.runtime_station_dir.join("public/nowplaying.json"),
                        &np,
                    );
                    outputs.announce_track(Some(track));
                    state
                        .aired_track_titles_for_test
                        .lock()
                        .expect("aired titles lock")
                        .push(track.title.clone());
                    continue;
                }

                // Final track of the committed BroadcastUnit has finished!
                let pause_frames =
                    (u64::from(u.pause_after_ms) * u64::from(ENGINE_SAMPLE_RATE_HZ)) / 1000;
                pause_samples_remaining = (pause_frames as usize) * ENGINE_CHANNELS;
                active_unit = None;
                next_track_idx_in_unit = 0;
                persist_cursor(
                    &state.runtime_station_dir,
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

            // 4. BroadcastUnit boundary: check manual operator "Queue Next" first, then planned rotation!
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
}

fn handle_ipc_stream<S: Read + Write>(state: &EngineSharedState, mut stream: S) {
    while let Ok(raw) = read_frame(&mut stream) {
        let resp = match serde_json::from_slice::<JsonRpcRequest>(&raw) {
            Ok(req) => handle_rpc_request(state, req),
            Err(e) => JsonRpcResponse::err(None, -32700, format!("parse error: {e}")),
        };
        if let Ok(bytes) = serde_json::to_vec(&resp) {
            if write_frame(&mut stream, &bytes).is_err() {
                break;
            }
        }
        if state.shutdown_requested.load(Ordering::Acquire) {
            break;
        }
    }
}

#[cfg(unix)]
fn spawn_unix_ipc_listener(state: Arc<EngineSharedState>, sock_path: PathBuf) -> Result<(), String> {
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
fn spawn_unix_ipc_listener(_state: Arc<EngineSharedState>, _sock_path: PathBuf) -> Result<(), String> {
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
        icecast_source_user: "source".into(),
        icecast_source_password: "changeme".into(),
        dsp_preset: DspPreset::Classical,
        target_lufs: -18.0,
        share_encoders: false,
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
            "shostakovich-engine {} (GPL-3.0-only, {} Hz {}ch, ipc v{}, outputs={:?})",
            env!("CARGO_PKG_VERSION"),
            ENGINE_SAMPLE_RATE_HZ,
            ENGINE_CHANNELS,
            IPC_PROTOCOL_VERSION,
            [OutputCodec::Mp3, OutputCodec::OggVorbis, OutputCodec::AacLc]
        );
        return ExitCode::SUCCESS;
    }

    if args.iter().any(|a| a == "--help" || a == "-h") {
        println!("Usage: shostakovich-engine --station <slug> --runtime-dir <path> [--snapshot <file>]");
        println!(
            "Defaults: preset={:?}, lua_max_mem={} MiB",
            DspPreset::Classical,
            LuaSandboxLimits::default().max_memory_bytes / (1024 * 1024)
        );
        return ExitCode::SUCCESS;
    }

    let mut station_slug = String::from("default");
    let mut runtime_dir = PathBuf::from("/var/run/shostakovich");
    let mut snapshot_arg: Option<PathBuf> = None;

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
            _ => i += 1,
        }
    }

    let station_dir = runtime_dir.join("stations").join(&station_slug);
    let snap_path = snapshot_arg.unwrap_or_else(|| station_dir.join("snapshot.json"));
    let initial_snap = fs::read(&snap_path)
        .ok()
        .and_then(|b| serde_json::from_slice::<StationSnapshot>(&b).ok())
        .unwrap_or_else(|| default_standby_snapshot(&station_slug));

    let state = Arc::new(EngineSharedState::new(initial_snap, station_dir.clone()));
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
    use shostakovich_ipc::BroadcastUnitKind;

    fn write_test_wav_48k_stereo(path: &Path, frames: usize) {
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
        out.extend_from_slice(&1_u16.to_le_bytes()); // PCM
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
        fs::write(path, out).expect("write test wav");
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
    fn preserves_sacred_album_completion_on_schedule_change_and_resumes_mid_album_after_crash() {
        let tmp_dir =
            env::temp_dir().join(format!("shost-album-resume-test-{}", std::process::id()));
        let _ = fs::remove_dir_all(&tmp_dir);
        fs::create_dir_all(&tmp_dir).expect("mkdir");

        // Create 3 short tracks (2 quanta = 2304 frames each) for Aida + 1 track for Evening Jazz
        let aida_1 = tmp_dir.join("1 - 01 Prelude.wav");
        let aida_2 = tmp_dir.join("1 - 02 Celeste Aida.wav");
        let aida_3 = tmp_dir.join("2-01 O patria mia.wav");
        let jazz_1 = tmp_dir.join("01 Blue in Green.wav");
        for p in [&aida_1, &aida_2, &aida_3, &jazz_1] {
            write_test_wav_48k_stereo(p, RENDER_QUANTUM_FRAMES * 2);
        }

        let mk_track = |id: u64, path: &Path, title: &str, artist: &str, album: &str, disc: u16, trk: u32| QueuedTrack {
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
        };

        let aida_unit = BroadcastUnit {
            unit_id: "album:main:Verdi/Aida".into(),
            kind: BroadcastUnitKind::Album,
            playlist_id: 1,
            playlist_name: "Opera Matinee".into(),
            album_key: "main:Verdi/Aida".into(),
            artist_key: "verdi".into(),
            composer_key: "verdi".into(),
            pause_after_ms: 48, // 2 quanta (48 ms = 2304 frames) of inter-album breathing silence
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

        // Phase A: Start Aida and run 3 quanta -> finishes Track 1 ("Prelude", 2 quanta)
        // and is halfway through Track 2 ("Celeste Aida", 1 quantum in) when simulated host reboot hits!
        let mut initial_snap = default_standby_snapshot("classical");
        initial_snap.units = vec![aida_unit];
        let state_before_crash = Arc::new(EngineSharedState::new(initial_snap, tmp_dir.clone()));
        run_broadcast_loop(Arc::clone(&state_before_crash), Some(3));

        assert_eq!(
            *state_before_crash
                .aired_track_titles_for_test
                .lock()
                .unwrap(),
            vec!["Prelude", "Celeste Aida"]
        );

        // Verify cursor.json persisted Track index 1 ("Celeste Aida") of Aida!
        let saved_cursor = load_persisted_cursor(&tmp_dir).expect("cursor.json persisted");
        assert_eq!(saved_cursor.track_index_in_unit, 1);

        // Phase B: Reboot happens AFTER 22:00 when the new schedule snapshot only contains "Evening Jazz"!
        // Because Aida was committed in cursor.json, the rebooted engine MUST resume at Track 2 ("Celeste Aida"),
        // play Track 3 ("O patria mia") gaplessly, wait the 2-quantum inter-album breathing pause, and ONLY THEN
        // switch to "Evening Jazz" ("Blue in Green")!
        let mut post_2200_snap = default_standby_snapshot("classical");
        post_2200_snap.units = vec![jazz_unit];
        let state_after_reboot = Arc::new(EngineSharedState::new(post_2200_snap, tmp_dir.clone()));

        // 2 quanta ("Celeste Aida") + 2 quanta ("O patria mia") + 2 quanta (48 ms inter-album pause) + 1 quantum ("Blue in Green") = 7 quanta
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
}
