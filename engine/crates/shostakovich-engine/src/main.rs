// SPDX-License-Identifier: GPL-3.0-only

#![forbid(unsafe_code)]

//! `shostakovich-engine` — Per-station real-time `48 kHz` audio broadcast daemon.
//!
//! Runs autonomously from `<runtime-dir>/stations/<slug>/snapshot.json` while
//! accepting live control updates (`engine.ping`, `engine.apply_snapshot`,
//! `engine.skip_track`, `engine.shutdown_graceful`) over `<runtime-dir>/stations/<slug>/engine.sock`.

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
    IPC_PROTOCOL_VERSION, JsonRpcRequest, JsonRpcResponse, QueuedTrack, StationSnapshot,
    read_frame, write_frame,
};
use shostakovich_lua::LuaSandboxLimits;
use std::env;
use std::fs;
use std::io::{Read, Write};
use std::path::{Path, PathBuf};
use std::process::ExitCode;
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::thread;
use std::time::{Duration, Instant};

/// Shared lock-free/low-contention control bridge between the Unix-socket IPC thread
/// and the real-time `48 kHz` render loop.
pub struct EngineSharedState {
    pub snapshot: Mutex<Arc<StationSnapshot>>,
    pub snapshot_revision: AtomicU64,
    pub samples_rendered_48k: AtomicU64,
    pub skip_requested: AtomicBool,
    pub shutdown_requested: AtomicBool,
    pub runtime_station_dir: PathBuf,
}

impl EngineSharedState {
    pub fn new(initial: StationSnapshot, runtime_station_dir: PathBuf) -> Self {
        Self {
            snapshot: Mutex::new(Arc::new(initial)),
            snapshot_revision: AtomicU64::new(1),
            samples_rendered_48k: AtomicU64::new(0),
            skip_requested: AtomicBool::new(false),
            shutdown_requested: AtomicBool::new(false),
            runtime_station_dir,
        }
    }
}

/// Processes a single JSON-RPC 2.0 control request from `shostakovich-runner`.
pub fn handle_rpc_request(state: &EngineSharedState, req: JsonRpcRequest) -> JsonRpcResponse {
    match req.method.as_str() {
        "engine.ping" => {
            let snap = state.snapshot.lock().expect("snapshot lock").clone();
            JsonRpcResponse::ok(
                req.id,
                serde_json::json!({
                    "station_slug": snap.station_slug,
                    "samples_rendered_48k": state.samples_rendered_48k.load(Ordering::Relaxed),
                    "dsp_preset": snap.dsp_preset,
                    "mounts": snap.mounts.len(),
                    "enable_hls": snap.enable_hls,
                }),
            )
        }
        "engine.apply_snapshot" => match serde_json::from_value::<StationSnapshot>(req.params) {
            Ok(new_snap) => {
                // Persist autonomous snapshot atomically before activating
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
        "engine.skip_track" => {
            state.skip_requested.store(true, Ordering::Release);
            JsonRpcResponse::ok(req.id, serde_json::json!({ "skipped": true }))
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

struct ActiveMountOutput {
    codec: OutputCodec,
    bitrate_kbps: u16,
    encoder: Option<Box<dyn AudioEncoder>>,
    client: IcecastSourceClient,
}

/// Active output pipeline for a single station revision.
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
                OutputCodec::AacLc => None, // Uses isolated ffmpeg ADTS chunk helper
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
                // Non-fatal: a temporarily restarting local Icecast never stalls the sample clock.
                let _ = m.client.send_bytes(&encoded_buf);
            }
        }

        for hls in &mut self.hls_packagers {
            let _ = hls.write_pcm_48k_stereo(pcm_48k_stereo);
        }
    }
}

/// Runs the monotonic `48 kHz` real-time station render loop until `shutdown_requested` is set.
pub fn run_broadcast_loop(state: Arc<EngineSharedState>, max_quanta_for_test: Option<u64>) {
    let quantum_samples = RENDER_QUANTUM_FRAMES * ENGINE_CHANNELS;
    let quantum_duration =
        Duration::from_nanos((RENDER_QUANTUM_FRAMES as u64 * 1_000_000_000) / u64::from(ENGINE_SAMPLE_RATE_HZ));

    let mut active_rev: u64 = 0;
    let mut snap = state.snapshot.lock().expect("snapshot lock").clone();
    let mut outputs = OutputGraph::build(&snap, &state.runtime_station_dir);
    let mut queue_cursor: usize = 0;

    let mut current_pcm: Vec<f32> = Vec::new();
    let mut pcm_offset: usize = 0;
    let mut current_gain: f32 = 1.0;

    let clock_origin = Instant::now();
    let mut quanta_emitted: u64 = 0;

    while !state.shutdown_requested.load(Ordering::Acquire) {
        if let Some(limit) = max_quanta_for_test {
            if quanta_emitted >= limit {
                break;
            }
        }

        let latest_rev = state.snapshot_revision.load(Ordering::Acquire);
        if latest_rev != active_rev {
            active_rev = latest_rev;
            snap = state.snapshot.lock().expect("snapshot lock").clone();
            outputs = OutputGraph::build(&snap, &state.runtime_station_dir);
            let np = snap.build_now_playing(
                None,
                state.samples_rendered_48k.load(Ordering::Relaxed),
            );
            let _ = write_atomic_json(
                &state.runtime_station_dir.join("public/nowplaying.json"),
                &np,
            );
        }

        if state.skip_requested.swap(false, Ordering::AcqRel) {
            current_pcm.clear();
            pcm_offset = 0;
        }

        // Load next eligible track when current track buffer is exhausted
        if pcm_offset >= current_pcm.len() && !snap.queue.is_empty() {
            current_pcm.clear();
            pcm_offset = 0;

            for _ in 0..snap.queue.len() {
                let candidate = &snap.queue[queue_cursor % snap.queue.len()];
                queue_cursor = queue_cursor.wrapping_add(1);

                match evaluate_track_eligibility(
                    candidate.is_encrypted,
                    candidate.is_clipped,
                    candidate.clipped_play_count,
                ) {
                    TrackEligibility::SkipEncrypted | TrackEligibility::QuarantinedClipped => {
                        continue;
                    }
                    TrackEligibility::Playable
                    | TrackEligibility::PlayableClippedWarning { .. } => {}
                }

                if let Ok(decoded) = decode_file_to_48k_stereo(Path::new(&candidate.file_path)) {
                    if !decoded.samples_48k_stereo.is_empty() {
                        current_gain = compute_static_gain_linear(
                            snap.dsp_preset,
                            snap.target_lufs,
                            candidate.track_lufs,
                            candidate.album_lufs,
                        );
                        current_pcm = decoded.samples_48k_stereo;
                        let np = snap.build_now_playing(
                            Some(candidate),
                            state.samples_rendered_48k.load(Ordering::Relaxed),
                        );
                        let _ = write_atomic_json(
                            &state.runtime_station_dir.join("public/nowplaying.json"),
                            &np,
                        );
                        outputs.announce_track(Some(candidate));
                        break;
                    }
                }
            }
        }

        // Assemble one 1152-frame (24 ms) stereo quantum
        let mut quantum = vec![0.0_f32; quantum_samples];
        if pcm_offset < current_pcm.len() {
            let avail = (current_pcm.len() - pcm_offset).min(quantum_samples);
            quantum[..avail].copy_from_slice(&current_pcm[pcm_offset..pcm_offset + avail]);
            pcm_offset += avail;
            apply_gain_and_ceiling_in_place(&mut quantum, current_gain, 0.9885); // -0.1 dBFS true ceiling
        }

        outputs.push_pcm_quantum(&quantum);
        quanta_emitted += 1;
        state
            .samples_rendered_48k
            .fetch_add(RENDER_QUANTUM_FRAMES as u64, Ordering::Relaxed);

        // Pace strictly to monotonic wall clock when running live (skip sleep in unit tests)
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
        let np_bytes = fs::read(tmp_dir.join("public/nowplaying.json")).expect("nowplaying.json written");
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
}
