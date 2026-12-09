// SPDX-License-Identifier: GPL-3.0-only

//! Live DJ ingress (`SOURCE /mount ICE/1.0` and HTTP `PUT /mount`), preroll buffering,
//! smooth equal-power crossfade takeover/return, reconnect grace window, and optional
//! live broadcast MP3 recording.

use shostakovich_codecs::AudioEncoder;
use shostakovich_codecs::decoder::stream_decode_reader_to_48k_stereo;
use shostakovich_codecs::encoders::RustyMp3StreamEncoder;
use shostakovich_dsp::{ENGINE_CHANNELS, ENGINE_SAMPLE_RATE_HZ, RENDER_QUANTUM_FRAMES};
use shostakovich_ipc::DjAccountSnapshot;
use shostakovich_lua::{LuaAsyncWorker, LuaWorkerEvent};
use std::collections::VecDeque;
use std::f32::consts::FRAC_PI_2;
use std::fs::{self, File};
use std::io::{BufRead, BufReader, Read, Write};
use std::net::TcpListener;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};
use std::thread;
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

/// Maximum buffered live DJ audio (6 seconds at 48 kHz stereo) to bound glass-to-glass latency.
const MAX_DJ_RING_SAMPLES: usize = (ENGINE_SAMPLE_RATE_HZ as usize) * ENGINE_CHANNELS * 6;

/// Preroll threshold (6 render quanta = ~144 ms at 48 kHz) verifying stable audio before takeover.
const PREROLL_SAMPLES: usize = RENDER_QUANTUM_FRAMES * ENGINE_CHANNELS * 6;

/// Shared state between the live DJ TCP listener/decoder and the `48 kHz` real-time mixer.
pub struct LiveDjBridge {
    inner: Mutex<LiveDjInner>,
}

struct LiveDjInner {
    ring: VecDeque<f32>,
    connected: bool,
    preroll_satisfied: bool,
    dj_username: String,
    dj_display_name: String,
    show_title: String,
    disconnected_at: Option<Instant>,
}

impl Default for LiveDjBridge {
    fn default() -> Self {
        Self::new()
    }
}

impl LiveDjBridge {
    pub fn new() -> Self {
        Self {
            inner: Mutex::new(LiveDjInner {
                ring: VecDeque::with_capacity(PREROLL_SAMPLES * 2),
                connected: false,
                preroll_satisfied: false,
                dj_username: String::new(),
                dj_display_name: String::new(),
                show_title: String::new(),
                disconnected_at: None,
            }),
        }
    }

    /// Claims the single-active-DJ slot if currently free (or within reconnect grace by the same DJ).
    pub fn try_begin_session(&self, username: &str, display_name: &str, show_title: &str) -> bool {
        let mut g = self.inner.lock().expect("dj bridge lock");
        if g.connected {
            return false;
        }
        g.connected = true;
        g.preroll_satisfied = g.ring.len() >= PREROLL_SAMPLES;
        g.dj_username = username.to_string();
        g.dj_display_name = if display_name.trim().is_empty() {
            username.to_string()
        } else {
            display_name.to_string()
        };
        g.show_title = show_title.to_string();
        g.disconnected_at = None;
        true
    }

    /// Pushes decoded `48 kHz` stereo samples into the bounded live DJ ring buffer.
    pub fn push_pcm_48k_stereo(&self, samples: &[f32]) {
        let mut g = self.inner.lock().expect("dj bridge lock");
        if g.ring.len() + samples.len() > MAX_DJ_RING_SAMPLES {
            let drop_n = (g.ring.len() + samples.len()) - MAX_DJ_RING_SAMPLES;
            let even_drop = drop_n - (drop_n % 2);
            for _ in 0..even_drop.min(g.ring.len()) {
                let _ = g.ring.pop_front();
            }
        }
        g.ring.extend(samples.iter().copied());
        if g.ring.len() >= PREROLL_SAMPLES {
            g.preroll_satisfied = true;
        }
    }

    pub fn end_session(&self) {
        let mut g = self.inner.lock().expect("dj bridge lock");
        g.connected = false;
        g.disconnected_at = Some(Instant::now());
    }

    /// Pulls up to `out.len()` stereo samples for the `48 kHz` render loop and reports whether
    /// the live DJ should remain on air (including preroll & reconnect grace window).
    pub fn pull_quantum(
        &self,
        out: &mut [f32],
        grace_duration: Duration,
    ) -> (bool, String, String) {
        out.fill(0.0);
        let mut g = self.inner.lock().expect("dj bridge lock");

        let within_grace = g
            .disconnected_at
            .is_some_and(|t| t.elapsed() <= grace_duration && !g.ring.is_empty());

        let should_air = (g.connected && g.preroll_satisfied)
            || (!g.connected && g.preroll_satisfied && (!g.ring.is_empty() || within_grace));

        if !should_air {
            if !g.connected
                && g.disconnected_at
                    .is_some_and(|t| t.elapsed() > grace_duration)
            {
                g.preroll_satisfied = false;
                g.ring.clear();
            }
            return (false, String::new(), String::new());
        }

        let take = out.len().min(g.ring.len());
        for slot in &mut out[..take] {
            if let Some(s) = g.ring.pop_front() {
                *slot = s;
            }
        }
        if !g.connected && g.ring.is_empty() {
            g.preroll_satisfied = false;
        }

        (true, g.dj_display_name.clone(), g.show_title.clone())
    }
}

/// Stateful equal-power crossfade mixer (`0.0` = 100% AutoDJ, `1.0` = 100% Live DJ).
pub struct LiveDjCrossfader {
    mix_pos: f32,
    step_per_frame: f32,
    dj_scratch: Vec<f32>,
}

impl LiveDjCrossfader {
    pub fn new(crossfade_ms: u32) -> Self {
        let fade_frames =
            ((u64::from(crossfade_ms.max(20)) * u64::from(ENGINE_SAMPLE_RATE_HZ)) / 1000).max(1);
        Self {
            mix_pos: 0.0,
            step_per_frame: 1.0 / (fade_frames as f32),
            dj_scratch: vec![0.0_f32; RENDER_QUANTUM_FRAMES * ENGINE_CHANNELS],
        }
    }

    /// Blends `autodj_quantum` with live DJ audio in place, returning `(is_live_dominant, dj_name, show_title)`.
    pub fn mix_quantum_in_place(
        &mut self,
        autodj_quantum: &mut [f32],
        bridge: &LiveDjBridge,
        grace_ms: u32,
    ) -> (bool, String, String) {
        if self.dj_scratch.len() != autodj_quantum.len() {
            self.dj_scratch.resize(autodj_quantum.len(), 0.0);
        }
        let (want_dj, dj_name, show_title) = bridge.pull_quantum(
            &mut self.dj_scratch,
            Duration::from_millis(u64::from(grace_ms)),
        );

        if !want_dj && self.mix_pos <= 0.0 {
            return (false, String::new(), String::new());
        }

        for (auto_frame, dj_frame) in autodj_quantum
            .as_chunks_mut::<2>()
            .0
            .iter_mut()
            .zip(self.dj_scratch.as_chunks::<2>().0.iter())
        {
            if want_dj {
                self.mix_pos = (self.mix_pos + self.step_per_frame).min(1.0);
            } else {
                self.mix_pos = (self.mix_pos - self.step_per_frame).max(0.0);
            }
            let theta = self.mix_pos * FRAC_PI_2;
            let g_auto = theta.cos();
            let g_dj = theta.sin();

            auto_frame[0] = auto_frame[0] * g_auto + dj_frame[0] * g_dj;
            auto_frame[1] = auto_frame[1] * g_auto + dj_frame[1] * g_dj;
        }

        (self.mix_pos >= 0.5, dj_name, show_title)
    }
}

/// Handles one incoming Icecast `SOURCE` or HTTP `PUT` stream over any `Read + Write` transport
/// (loopback TCP in production, in-memory/loopback sockets in unit tests).
pub fn handle_dj_stream<S>(
    stream: S,
    bridge: &LiveDjBridge,
    accounts: &[DjAccountSnapshot],
    lua_worker: Option<&LuaAsyncWorker>,
    record_live_dj: bool,
    recordings_dir: Option<&Path>,
    shutdown: &AtomicBool,
) -> Result<(), String>
where
    S: Read + Write + Send + Sync + 'static,
{
    let mut reader = BufReader::new(stream);
    let mut header_budget = MAX_DJ_HEADER_BYTES;
    let mut request_line = String::new();
    let n = match read_bounded_line(&mut reader, &mut request_line, &mut header_budget) {
        Ok(n) => n,
        Err(e) if e.kind() == std::io::ErrorKind::InvalidData => {
            let _ = reader
                .get_mut()
                .write_all(b"HTTP/1.1 431 Request Header Fields Too Large\r\n\r\n");
            return Err(format!("read request line: {e}"));
        }
        Err(e) => return Err(format!("read request line: {e}")),
    };
    if n == 0 {
        return Ok(());
    }

    let parts: Vec<&str> = request_line.split_whitespace().collect();
    if parts.len() < 2 {
        return Err("malformed DJ request line".into());
    }
    let method = parts[0].to_ascii_uppercase();
    let mount_path = parts[1].to_string();
    if method != "SOURCE" && method != "PUT" {
        let _ = reader
            .get_mut()
            .write_all(b"HTTP/1.1 405 Method Not Allowed\r\n\r\n");
        return Err(format!("unsupported DJ method {method}"));
    }

    let mut auth_header = String::new();
    let mut content_type = String::new();
    let mut expect_continue = false;
    let mut show_title = String::new();

    loop {
        let mut line = String::new();
        let read_n = match read_bounded_line(&mut reader, &mut line, &mut header_budget) {
            Ok(n) => n,
            Err(e) if e.kind() == std::io::ErrorKind::InvalidData => {
                let _ = reader
                    .get_mut()
                    .write_all(b"HTTP/1.1 431 Request Header Fields Too Large\r\n\r\n");
                return Err(format!("read header: {e}"));
            }
            Err(e) => return Err(format!("read header: {e}")),
        };
        if read_n == 0 || line == "\r\n" || line == "\n" {
            break;
        }
        if let Some((k, v)) = line.split_once(':') {
            let key = k.trim().to_ascii_lowercase();
            let val = v.trim();
            match key.as_str() {
                "authorization" => auth_header = val.to_string(),
                "content-type" => content_type = val.to_ascii_lowercase(),
                "expect" if val.eq_ignore_ascii_case("100-continue") => expect_continue = true,
                "ice-name" | "icy-name" | "x-audiocast-name" if show_title.is_empty() => {
                    show_title = val.to_string();
                }
                _ => {}
            }
        }
    }

    let Some(acct) = authenticate_dj_basic(&auth_header, accounts) else {
        let _ = reader.get_mut().write_all(
            b"HTTP/1.1 401 Unauthorized\r\nWWW-Authenticate: Basic realm=\"Shostakovich Live DJ\"\r\n\r\n",
        );
        return Err("DJ authentication failed".into());
    };

    if !bridge.try_begin_session(&acct.username, &acct.display_name, &show_title) {
        let _ = reader
            .get_mut()
            .write_all(b"HTTP/1.1 409 Conflict\r\n\r\nAnother DJ is already on air\r\n");
        return Err("another DJ is already active".into());
    }

    // Respond according to SOURCE vs HTTP/1.1 PUT handshake rules
    let handshake_resp: &[u8] = if method == "SOURCE" || !expect_continue {
        b"HTTP/1.0 200 OK\r\nServer: Shostakovich-DJ\r\n\r\n"
    } else {
        b"HTTP/1.1 100 Continue\r\n\r\n"
    };
    if let Err(e) = reader.get_mut().write_all(handshake_resp) {
        bridge.end_session();
        return Err(format!("write DJ handshake: {e}"));
    }
    let _ = reader.get_mut().flush();

    if let Some(w) = lua_worker {
        w.notify_nonblocking(LuaWorkerEvent::DjConnected(acct.username.clone()));
    }

    // Optional live broadcast MP3 recorder
    let mut recorder = if record_live_dj {
        recordings_dir.and_then(|dir| open_live_recorder(dir, &acct.username).ok())
    } else {
        None
    };

    let ext_hint = infer_stream_ext_hint(&content_type, &mount_path);
    let decode_res = stream_decode_reader_to_48k_stereo(reader, ext_hint, |pcm_48k| {
        if shutdown.load(Ordering::Acquire) {
            return false;
        }
        bridge.push_pcm_48k_stereo(pcm_48k);
        if let Some((ref mut enc, ref mut rec_file, ref mut scratch)) = recorder {
            scratch.clear();
            if enc.encode_interleaved_f32(pcm_48k, scratch).is_ok() && !scratch.is_empty() {
                let _ = rec_file.write_all(scratch);
            }
        }
        true
    });

    if let Some((mut enc, mut rec_file, mut scratch)) = recorder {
        scratch.clear();
        if enc.flush(&mut scratch).is_ok() && !scratch.is_empty() {
            let _ = rec_file.write_all(&scratch);
        }
        let _ = rec_file.flush();
    }

    bridge.end_session();
    if let Some(w) = lua_worker {
        w.notify_nonblocking(LuaWorkerEvent::DjDisconnected(acct.username));
    }

    decode_res.map_err(|e| e.to_string())
}

/// Supplies the current DJ accounts, the record-live-DJ flag, and the recordings folder.
pub type DjAccountsProvider =
    Arc<dyn Fn() -> (Vec<DjAccountSnapshot>, bool, Option<PathBuf>) + Send + Sync>;

/// Upper bound on the request line plus all headers of a DJ connection.
pub const MAX_DJ_HEADER_BYTES: usize = 8 * 1024;

/// Concurrent DJ connections accepted at once (authenticated or not). Only
/// one DJ can be on air; the rest covers reconnects and a few stray clients.
pub const MAX_DJ_CONNECTIONS: usize = 4;

/// Reads one line, charging it against `budget`. Fails with `InvalidData`
/// once the budget is exhausted, so a client cannot make us buffer an
/// unbounded header.
fn read_bounded_line<R: BufRead>(
    reader: &mut R,
    buf: &mut String,
    budget: &mut usize,
) -> std::io::Result<usize> {
    let limit = (*budget as u64).saturating_add(1);
    let n = reader.by_ref().take(limit).read_line(buf)?;
    if n > *budget {
        return Err(std::io::Error::new(
            std::io::ErrorKind::InvalidData,
            format!("request headers exceed {MAX_DJ_HEADER_BYTES} bytes"),
        ));
    }
    *budget -= n;
    Ok(n)
}

/// Decrements the live connection count when a DJ connection thread ends.
struct ConnectionSlot(Arc<AtomicUsize>);

impl Drop for ConnectionSlot {
    fn drop(&mut self) {
        self.0.fetch_sub(1, Ordering::AcqRel);
    }
}

/// Claims a connection slot, or returns `None` when `max` are already in use.
fn try_claim_slot(active: &Arc<AtomicUsize>, max: usize) -> Option<ConnectionSlot> {
    let mut current = active.load(Ordering::Acquire);
    loop {
        if current >= max {
            return None;
        }
        match active.compare_exchange_weak(
            current,
            current + 1,
            Ordering::AcqRel,
            Ordering::Acquire,
        ) {
            Ok(_) => return Some(ConnectionSlot(Arc::clone(active))),
            Err(actual) => current = actual,
        }
    }
}

/// Spawns a non-blocking loopback TCP listener on `127.0.0.1:<port>` for Live DJ connections.
pub fn spawn_loopback_dj_listener(
    port: u16,
    bridge: Arc<LiveDjBridge>,
    accounts_provider: DjAccountsProvider,
    lua_worker: LuaAsyncWorker,
    shutdown: Arc<AtomicBool>,
) -> Result<(), String> {
    if port == 0 {
        return Ok(());
    }
    let listener = TcpListener::bind(("127.0.0.1", port))
        .map_err(|e| format!("bind DJ loopback 127.0.0.1:{port}: {e}"))?;
    let _ = listener.set_nonblocking(true);

    thread::spawn(move || {
        let active = Arc::new(AtomicUsize::new(0));
        while !shutdown.load(Ordering::Acquire) {
            match listener.accept() {
                Ok((mut stream, _peer)) => {
                    // Refuse before allocating a thread or any buffers.
                    let Some(slot) = try_claim_slot(&active, MAX_DJ_CONNECTIONS) else {
                        let _ = stream.set_nonblocking(false);
                        let _ = stream.set_write_timeout(Some(Duration::from_secs(2)));
                        let _ = stream.write_all(b"HTTP/1.1 503 Service Unavailable\r\n\r\n");
                        continue;
                    };
                    let _ = stream.set_nonblocking(false);
                    let _ = stream.set_read_timeout(Some(Duration::from_secs(15)));
                    let br = Arc::clone(&bridge);
                    let (accts, rec_on, rec_dir) = accounts_provider();
                    let lw = lua_worker.clone();
                    let sd = Arc::clone(&shutdown);
                    thread::spawn(move || {
                        let _slot = slot;
                        let _ = handle_dj_stream(
                            stream,
                            &br,
                            &accts,
                            Some(&lw),
                            rec_on,
                            rec_dir.as_deref(),
                            &sd,
                        );
                    });
                }
                Err(ref e) if e.kind() == std::io::ErrorKind::WouldBlock => {
                    thread::sleep(Duration::from_millis(40));
                }
                Err(_) => thread::sleep(Duration::from_millis(100)),
            }
        }
    });
    Ok(())
}

fn open_live_recorder(
    dir: &Path,
    dj_user: &str,
) -> Result<(RustyMp3StreamEncoder, File, Vec<u8>), std::io::Error> {
    fs::create_dir_all(dir)?;
    let ts = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap_or_default()
        .as_secs();
    let safe_user: String = dj_user
        .chars()
        .map(|c| if c.is_ascii_alphanumeric() { c } else { '_' })
        .collect();
    let file_path = dir.join(format!("live-{ts}-{safe_user}.mp3"));
    let file = File::create(file_path)?;
    Ok((
        RustyMp3StreamEncoder::new(192),
        file,
        Vec::with_capacity(4096),
    ))
}

fn infer_stream_ext_hint(content_type: &str, mount_path: &str) -> Option<&'static str> {
    if content_type.contains("mpeg") || content_type.contains("mp3") {
        return Some("mp3");
    }
    if content_type.contains("ogg") || content_type.contains("vorbis") {
        return Some("ogg");
    }
    if content_type.contains("flac") {
        return Some("flac");
    }
    if content_type.contains("wav") {
        return Some("wav");
    }
    if content_type.contains("aac") {
        return Some("aac");
    }
    let lower = mount_path.to_ascii_lowercase();
    if lower.ends_with(".ogg") {
        Some("ogg")
    } else if lower.ends_with(".flac") {
        Some("flac")
    } else if lower.ends_with(".wav") {
        Some("wav")
    } else {
        Some("mp3")
    }
}

fn authenticate_dj_basic(
    header: &str,
    accounts: &[DjAccountSnapshot],
) -> Option<DjAccountSnapshot> {
    let encoded = header
        .strip_prefix("Basic ")
        .or_else(|| header.strip_prefix("basic "))?
        .trim();
    let decoded_bytes = decode_base64(encoded)?;
    let cred = String::from_utf8(decoded_bytes).ok()?;

    // Support both `<dj_user>:<dj_pass>` and legacy Icecast `source:<dj_user>:<dj_pass>`!
    let (user_cand, pass_cand) = if let Some(rest) = cred.strip_prefix("source:") {
        if let Some((u, p)) = rest.split_once(':') {
            (u, p)
        } else {
            ("source", rest)
        }
    } else {
        cred.split_once(':')?
    };

    for acct in accounts {
        if constant_time_eq(acct.username.as_bytes(), user_cand.as_bytes())
            && constant_time_eq(acct.password.as_bytes(), pass_cand.as_bytes())
        {
            return Some(acct.clone());
        }
    }
    None
}

fn constant_time_eq(a: &[u8], b: &[u8]) -> bool {
    if a.len() != b.len() {
        return false;
    }
    let mut diff = 0_u8;
    for (&x, &y) in a.iter().zip(b.iter()) {
        diff |= x ^ y;
    }
    diff == 0
}

fn decode_base64(input: &str) -> Option<Vec<u8>> {
    let mut out = Vec::with_capacity((input.len() * 3) / 4);
    let mut buf: u32 = 0;
    let mut bits: u8 = 0;

    for ch in input.bytes() {
        if ch == b'=' {
            break;
        }
        if ch.is_ascii_whitespace() {
            continue;
        }
        let val = match ch {
            b'A'..=b'Z' => ch - b'A',
            b'a'..=b'z' => ch - b'a' + 26,
            b'0'..=b'9' => ch - b'0' + 52,
            b'+' => 62,
            b'/' => 63,
            _ => return None,
        };
        buf = (buf << 6) | u32::from(val);
        bits += 6;
        if bits >= 8 {
            bits -= 8;
            out.push(((buf >> bits) & 0xFF) as u8);
        }
    }
    Some(out)
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::Cursor;

    /// In-memory transport: reads from `input`, collects writes in `output`.
    struct MemStream {
        input: Cursor<Vec<u8>>,
        output: Arc<Mutex<Vec<u8>>>,
    }

    impl Read for MemStream {
        fn read(&mut self, buf: &mut [u8]) -> std::io::Result<usize> {
            self.input.read(buf)
        }
    }

    impl Write for MemStream {
        fn write(&mut self, buf: &[u8]) -> std::io::Result<usize> {
            self.output.lock().unwrap().extend_from_slice(buf);
            Ok(buf.len())
        }
        fn flush(&mut self) -> std::io::Result<()> {
            Ok(())
        }
    }

    fn run(input: Vec<u8>) -> (Result<(), String>, String) {
        let output = Arc::new(Mutex::new(Vec::new()));
        let stream = MemStream {
            input: Cursor::new(input),
            output: Arc::clone(&output),
        };
        let bridge = LiveDjBridge::new();
        let res = handle_dj_stream(
            stream,
            &bridge,
            &[],
            None,
            false,
            None,
            &AtomicBool::new(false),
        );
        let out = String::from_utf8_lossy(&output.lock().unwrap()).into_owned();
        (res, out)
    }

    #[test]
    fn oversized_request_line_is_rejected_with_431() {
        let mut req = b"SOURCE /".to_vec();
        req.extend(std::iter::repeat_n(b'a', MAX_DJ_HEADER_BYTES * 4));
        let (res, out) = run(req);
        assert!(res.is_err());
        assert!(out.starts_with("HTTP/1.1 431"), "got {out:?}");
    }

    #[test]
    fn oversized_headers_are_rejected_with_431() {
        let mut req = b"SOURCE /live.mp3 ICE/1.0\r\n".to_vec();
        // Many small headers that together exceed the budget.
        for i in 0..2_000 {
            req.extend_from_slice(format!("X-Pad-{i}: aaaaaaaa\r\n").as_bytes());
        }
        req.extend_from_slice(b"\r\n");
        let (res, out) = run(req);
        assert!(res.is_err());
        assert!(out.starts_with("HTTP/1.1 431"), "got {out:?}");
    }

    #[test]
    fn normal_headers_still_reach_authentication() {
        let req = b"SOURCE /live.mp3 ICE/1.0\r\nAuthorization: Basic Zm9vOmJhcg==\r\n\r\n".to_vec();
        let (res, out) = run(req);
        assert_eq!(res.unwrap_err(), "DJ authentication failed");
        assert!(out.starts_with("HTTP/1.1 401"), "got {out:?}");
    }

    #[test]
    fn connection_slots_are_capped_and_released() {
        let active = Arc::new(AtomicUsize::new(0));
        let slots: Vec<_> = (0..MAX_DJ_CONNECTIONS)
            .map(|_| try_claim_slot(&active, MAX_DJ_CONNECTIONS).expect("slot available"))
            .collect();
        assert!(try_claim_slot(&active, MAX_DJ_CONNECTIONS).is_none());
        drop(slots);
        assert_eq!(active.load(Ordering::Acquire), 0);
        assert!(try_claim_slot(&active, MAX_DJ_CONNECTIONS).is_some());
    }
}
