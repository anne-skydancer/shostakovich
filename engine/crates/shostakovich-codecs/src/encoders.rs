// SPDX-License-Identifier: GPL-3.0-only

//! Live streaming encoders implementing [`crate::AudioEncoder`]:
//! - [`RustyMp3StreamEncoder`]: high-speed general-music pure-Rust MP3 (`rusty_mp3::Mp3Encode`).
//! - [`Mp3LameRsStreamEncoder`]: classical/orchestral pure-Rust `libmp3lame 3.100` encoder slot (`mp3lame-rs`).
//! - [`OxiVorbisStreamEncoder`]: pure-Rust Ogg Vorbis (`oxivorbis`, bit-identical to `libvorbis 1.3.7`).
//! - [`FfmpegAacAdtsStreamEncoder`] & [`HlsVariantPackager`]: isolated persistent `ffmpeg` subprocesses
//!   for AAC-LC Icecast `.m4a` mounts and independent multi-bitrate `MPEG-TS` HLS outputs.

use crate::{AudioEncoder, EncodingKey, Mp3EncoderBackend, OutputCodec};
use mp3lame_rs::{
    ChannelMode as LameChannelMode, EncoderConfig as LameEncoderConfig, LameEncoder,
    RateMode as LameRateMode,
};
use oxivorbis::{Bitrate, BitrateMode, Channels, Encoder as VorbisEnc, Options, SampleRate};
use rusty_mp3::Mp3Encode;
use rusty_mp3::frame::ChannelMode as Mp3ChannelMode;
use rusty_mp3::header::{FrameHeader, MpegVersion};
use shostakovich_dsp::ENGINE_SAMPLE_RATE_HZ;
use std::fs;
use std::io::{Read, Write};
use std::path::{Path, PathBuf};
use std::process::{Child, Command, Stdio};
use std::sync::{Arc, Mutex};
use std::thread;

const MP3_FRAME_SAMPLES: usize = 1152;
const VALID_MPEG1_CBR_KBPS: [u16; 14] = [
    32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320,
];

fn nearest_valid_mpeg1_kbps(requested: u16) -> u16 {
    VALID_MPEG1_CBR_KBPS
        .iter()
        .copied()
        .min_by_key(|&b| (i32::from(b) - i32::from(requested)).abs())
        .unwrap_or(128)
}

/// Real-time continuous `48 kHz` stereo MP3 encoder backed by `rusty_mp3::Mp3Encode`.
/// Emits each 24 ms (`1152`-sample) MPEG-1 Layer III frame immediately with bounded memory.
pub struct RustyMp3StreamEncoder {
    key: EncodingKey,
    header: FrameHeader,
    inner: Mp3Encode,
    left_stage: Vec<f32>,
    right_stage: Vec<f32>,
}

impl RustyMp3StreamEncoder {
    /// Creates a continuous `48 kHz` joint-stereo MP3 encoder at the requested CBR bitrate.
    pub fn new(bitrate_kbps: u16) -> Self {
        let kbps = nearest_valid_mpeg1_kbps(bitrate_kbps);
        let header = FrameHeader {
            version: MpegVersion::V1,
            crc_protected: false,
            bitrate_kbps: u32::from(kbps),
            sample_rate: ENGINE_SAMPLE_RATE_HZ,
            padding: false,
            channel_mode: Mp3ChannelMode::Stereo,
            copyright: false,
            original: true,
            emphasis: 0,
        };
        Self {
            key: EncodingKey {
                codec: OutputCodec::Mp3,
                mp3_encoder: Mp3EncoderBackend::RustyMp3,
                sample_rate_hz: ENGINE_SAMPLE_RATE_HZ,
                bitrate_kbps: kbps,
            },
            header,
            inner: Mp3Encode::new(),
            left_stage: Vec::with_capacity(MP3_FRAME_SAMPLES * 2),
            right_stage: Vec::with_capacity(MP3_FRAME_SAMPLES * 2),
        }
    }
}

impl AudioEncoder for RustyMp3StreamEncoder {
    fn encoding_key(&self) -> EncodingKey {
        self.key
    }

    fn encode_interleaved_f32(
        &mut self,
        pcm_48k_stereo: &[f32],
        out: &mut Vec<u8>,
    ) -> Result<(), String> {
        for frame in pcm_48k_stereo.chunks_exact(2) {
            self.left_stage.push(frame[0]);
            self.right_stage.push(frame[1]);
        }

        while self.left_stage.len() >= MP3_FRAME_SAMPLES {
            let pkt = self
                .inner
                .encode_frame(
                    &self.header,
                    &[
                        &self.left_stage[..MP3_FRAME_SAMPLES],
                        &self.right_stage[..MP3_FRAME_SAMPLES],
                    ],
                    None,
                )
                .map_err(|e| format!("mp3 frame encode failed: {e:?}"))?;
            out.extend_from_slice(&pkt);
            self.left_stage.drain(..MP3_FRAME_SAMPLES);
            self.right_stage.drain(..MP3_FRAME_SAMPLES);
        }
        Ok(())
    }

    fn flush(&mut self, out: &mut Vec<u8>) -> Result<(), String> {
        if !self.left_stage.is_empty() {
            self.left_stage.resize(MP3_FRAME_SAMPLES, 0.0);
            self.right_stage.resize(MP3_FRAME_SAMPLES, 0.0);
            let pkt = self
                .inner
                .encode_frame(
                    &self.header,
                    &[
                        &self.left_stage[..MP3_FRAME_SAMPLES],
                        &self.right_stage[..MP3_FRAME_SAMPLES],
                    ],
                    None,
                )
                .map_err(|e| format!("mp3 flush encode failed: {e:?}"))?;
            out.extend_from_slice(&pkt);
            self.left_stage.clear();
            self.right_stage.clear();
        }
        Ok(())
    }
}

/// Classical & acoustic reference MP3 encoder (`mp3lame-rs`, 100% safe pure-Rust port of `libmp3lame`).
/// Runs LAME's `nspsytune` / `vbrpsy` psychoacoustic masking, `fs/4` transient short-block pre-echo
/// protection, Johnston-Ferreira Mid/Side joint stereo, and Layer III bit reservoir at `48 kHz`.
pub struct Mp3LameRsStreamEncoder {
    key: EncodingKey,
    inner: LameEncoder,
}

impl Mp3LameRsStreamEncoder {
    /// Creates a `48 kHz` joint-stereo `mp3lame-rs` stream encoder at `bitrate_kbps` (`quality = 2`).
    pub fn new(bitrate_kbps: u16) -> Self {
        let kbps = nearest_valid_mpeg1_kbps(bitrate_kbps);
        let inner = LameEncoder::new(LameEncoderConfig {
            sample_rate_hz: ENGINE_SAMPLE_RATE_HZ,
            channel_mode: LameChannelMode::JointStereo,
            rate_mode: LameRateMode::Cbr { kbps },
            quality: 2,
            write_xing_lame_tag: false,
        })
        .expect("validated 48 kHz MPEG-1 CBR bitrate");
        Self {
            key: EncodingKey {
                codec: OutputCodec::Mp3,
                mp3_encoder: Mp3EncoderBackend::Mp3LameRs,
                sample_rate_hz: ENGINE_SAMPLE_RATE_HZ,
                bitrate_kbps: kbps,
            },
            inner,
        }
    }
}

impl AudioEncoder for Mp3LameRsStreamEncoder {
    fn encoding_key(&self) -> EncodingKey {
        self.key
    }

    fn encode_interleaved_f32(
        &mut self,
        pcm_48k_stereo: &[f32],
        out: &mut Vec<u8>,
    ) -> Result<(), String> {
        self.inner
            .encode_interleaved_f32(pcm_48k_stereo, out)
            .map(|_| ())
            .map_err(|e| format!("mp3lame-rs frame encode failed: {e}"))
    }

    fn flush(&mut self, out: &mut Vec<u8>) -> Result<(), String> {
        self.inner
            .flush(out)
            .map(|_| ())
            .map_err(|e| format!("mp3lame-rs flush failed: {e}"))
    }
}

/// Constructs the station mount's selected pure-Rust MP3 stream encoder (`rusty_mp3` or `mp3lame-rs`).
pub fn new_mp3_stream_encoder(
    backend: Mp3EncoderBackend,
    bitrate_kbps: u16,
) -> Box<dyn AudioEncoder> {
    match backend {
        Mp3EncoderBackend::RustyMp3 => Box::new(RustyMp3StreamEncoder::new(bitrate_kbps)),
        Mp3EncoderBackend::Mp3LameRs => Box::new(Mp3LameRsStreamEncoder::new(bitrate_kbps)),
    }
}

/// Real-time continuous `48 kHz` stereo Ogg Vorbis encoder backed by `oxivorbis`
/// (bit-identical to `libvorbis 1.3.7`).
pub struct OxiVorbisStreamEncoder {
    key: EncodingKey,
    inner: Option<VorbisEnc>,
}

impl OxiVorbisStreamEncoder {
    /// Creates a `48 kHz` stereo Ogg Vorbis stream encoder at `bitrate_kbps` (clamped to `libvorbis`'s `48 kHz` stereo managed range `64..=320`).
    pub fn new(bitrate_kbps: u16) -> Result<Self, String> {
        let kbps = bitrate_kbps.clamp(64, 320);
        let br = Bitrate::new(BitrateMode::average(u32::from(kbps)));
        let opts = Options::default().with_comment("ENCODER", "Shostakovich (oxivorbis)");
        let enc = VorbisEnc::with_bitrate(SampleRate::HZ_48000, Channels::STEREO, &opts, &br)
            .map_err(|e| format!("vorbis init failed: {e}"))?;
        Ok(Self {
            key: EncodingKey {
                codec: OutputCodec::OggVorbis,
                mp3_encoder: Mp3EncoderBackend::default(),
                sample_rate_hz: ENGINE_SAMPLE_RATE_HZ,
                bitrate_kbps: kbps,
            },
            inner: Some(enc),
        })
    }
}

impl AudioEncoder for OxiVorbisStreamEncoder {
    fn encoding_key(&self) -> EncodingKey {
        self.key
    }

    fn encode_interleaved_f32(
        &mut self,
        pcm_48k_stereo: &[f32],
        out: &mut Vec<u8>,
    ) -> Result<(), String> {
        if let Some(ref mut enc) = self.inner {
            out.extend_from_slice(enc.write_f32(pcm_48k_stereo));
        }
        Ok(())
    }

    fn flush(&mut self, out: &mut Vec<u8>) -> Result<(), String> {
        if let Some(enc) = self.inner.take() {
            out.extend_from_slice(&enc.finish());
        }
        Ok(())
    }
}

/// Independent HLS variant packager driving an isolated `ffmpeg` subprocess to produce
/// `AAC-LC` `MPEG-TS` segments and atomic `.m3u8` playlists served directly by `nginx`.
pub struct HlsVariantPackager {
    variant_name: String,
    bitrate_kbps: u16,
    child: Child,
    pcm_byte_scratch: Vec<u8>,
}

impl HlsVariantPackager {
    /// Spawns an isolated `ffmpeg` AAC-LC HLS segmenter matching AzuraCast's defaults
    /// (e.g. `segment_sec = 4`, `playlist_window = 5`, `overhead = 2`).
    pub fn spawn(
        hls_dir: &Path,
        variant_name: &str,
        bitrate_kbps: u16,
        segment_sec: u16,
        playlist_window: u16,
        overhead: u16,
    ) -> Result<Self, String> {
        fs::create_dir_all(hls_dir)
            .map_err(|e| format!("create HLS dir {}: {e}", hls_dir.display()))?;

        let playlist_path = hls_dir.join(format!("{variant_name}.m3u8"));
        let seg_pattern = hls_dir.join(format!("{variant_name}_%06d.ts"));

        let child = Command::new("ffmpeg")
            .args([
                "-hide_banner",
                "-loglevel",
                "error",
                "-f",
                "f32le",
                "-ar",
                "48000",
                "-ac",
                "2",
                "-i",
                "pipe:0",
                "-c:a",
                "aac",
                "-profile:a",
                "aac_low",
                "-b:a",
                &format!("{bitrate_kbps}k"),
                "-f",
                "hls",
                "-hls_time",
                &segment_sec.max(1).to_string(),
                "-hls_list_size",
                &playlist_window.max(2).to_string(),
                "-hls_delete_threshold",
                &overhead.max(1).to_string(),
                "-hls_flags",
                "delete_segments+temp_file+independent_segments",
                "-hls_segment_type",
                "mpegts",
                "-hls_segment_filename",
            ])
            .arg(&seg_pattern)
            .arg(&playlist_path)
            .stdin(Stdio::piped())
            .stdout(Stdio::null())
            .stderr(Stdio::null())
            .spawn()
            .map_err(|e| format!("spawn ffmpeg HLS packager: {e}"))?;

        Ok(Self {
            variant_name: variant_name.to_string(),
            bitrate_kbps,
            child,
            pcm_byte_scratch: Vec::with_capacity(48_000 * 8),
        })
    }

    /// Feeds interleaved `48 kHz` stereo `f32` PCM samples into the `ffmpeg` HLS pipe.
    pub fn write_pcm_48k_stereo(&mut self, pcm: &[f32]) -> Result<(), String> {
        let Some(ref mut stdin) = self.child.stdin else {
            return Err("ffmpeg HLS stdin closed".into());
        };
        self.pcm_byte_scratch.clear();
        self.pcm_byte_scratch.reserve(pcm.len() * 4);
        for &s in pcm {
            self.pcm_byte_scratch.extend_from_slice(&s.to_le_bytes());
        }
        stdin
            .write_all(&self.pcm_byte_scratch)
            .map_err(|e| format!("write HLS variant {}: {e}", self.variant_name))
    }

    /// Variant name (e.g. `aac_128`).
    pub fn variant_name(&self) -> &str {
        &self.variant_name
    }

    /// Configured bitrate in kbps.
    pub const fn bitrate_kbps(&self) -> u16 {
        self.bitrate_kbps
    }
}

impl Drop for HlsVariantPackager {
    fn drop(&mut self) {
        let _ = self.child.stdin.take();
        let _ = self.child.kill();
        let _ = self.child.wait();
    }
}

/// Atomically writes the HLS master playlist (`live.m3u8` and `index.m3u8`) listing all variants.
pub fn write_hls_master_playlist(
    hls_dir: &Path,
    variants: &[(String, u16)],
) -> Result<PathBuf, String> {
    fs::create_dir_all(hls_dir)
        .map_err(|e| format!("create HLS dir {}: {e}", hls_dir.display()))?;

    let mut body = String::from("#EXTM3U\n#EXT-X-VERSION:3\n");
    for (name, kbps) in variants {
        let bps = u32::from(*kbps) * 1000;
        body.push_str(&format!(
            "#EXT-X-STREAM-INF:BANDWIDTH={bps},CODECS=\"mp4a.40.2\"\n{name}.m3u8\n"
        ));
    }

    for fname in ["live.m3u8", "index.m3u8"] {
        let tmp = hls_dir.join(format!(".{fname}.tmp"));
        let dst = hls_dir.join(fname);
        fs::write(&tmp, body.as_bytes()).map_err(|e| format!("write {}: {e}", tmp.display()))?;
        fs::rename(&tmp, &dst).map_err(|e| format!("rename {}: {e}", dst.display()))?;
    }
    Ok(hls_dir.join("live.m3u8"))
}

/// Persistent streaming `AAC-LC` ADTS encoder driving a single long-lived `ffmpeg` child pipe
/// for `.m4a` Icecast mounts without per-quantum subprocess spawning.
pub struct FfmpegAacAdtsStreamEncoder {
    key: EncodingKey,
    child: Child,
    pcm_byte_scratch: Vec<u8>,
    adts_sink: Arc<Mutex<Vec<u8>>>,
    reader_handle: Option<thread::JoinHandle<()>>,
}

impl FfmpegAacAdtsStreamEncoder {
    /// Spawns a continuous `48 kHz` stereo `AAC-LC` ADTS stream encoder at `bitrate_kbps`.
    pub fn spawn(bitrate_kbps: u16) -> Result<Self, String> {
        let kbps = bitrate_kbps.clamp(32, 320);
        let mut child = Command::new("ffmpeg")
            .args([
                "-hide_banner",
                "-loglevel",
                "error",
                "-f",
                "f32le",
                "-ar",
                "48000",
                "-ac",
                "2",
                "-i",
                "pipe:0",
                "-c:a",
                "aac",
                "-profile:a",
                "aac_low",
                "-b:a",
                &format!("{kbps}k"),
                "-f",
                "adts",
                "-flush_packets",
                "1",
                "pipe:1",
            ])
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::null())
            .spawn()
            .map_err(|e| format!("spawn ffmpeg ADTS stream encoder: {e}"))?;

        let adts_sink = Arc::new(Mutex::new(Vec::with_capacity(16 * 1024)));
        let reader_handle = child.stdout.take().map(|mut stdout| {
            let sink = Arc::clone(&adts_sink);
            thread::spawn(move || {
                let mut buf = [0_u8; 4096];
                while let Ok(n) = stdout.read(&mut buf) {
                    if n == 0 {
                        break;
                    }
                    if let Ok(mut guard) = sink.lock() {
                        if guard.len() < 2 * 1024 * 1024 {
                            guard.extend_from_slice(&buf[..n]);
                        }
                    }
                }
            })
        });

        Ok(Self {
            key: EncodingKey {
                codec: OutputCodec::AacLc,
                mp3_encoder: Mp3EncoderBackend::default(),
                sample_rate_hz: ENGINE_SAMPLE_RATE_HZ,
                bitrate_kbps: kbps,
            },
            child,
            pcm_byte_scratch: Vec::with_capacity(4096 * 4),
            adts_sink,
            reader_handle,
        })
    }
}

impl AudioEncoder for FfmpegAacAdtsStreamEncoder {
    fn encoding_key(&self) -> EncodingKey {
        self.key
    }

    fn encode_interleaved_f32(
        &mut self,
        pcm_48k_stereo: &[f32],
        out: &mut Vec<u8>,
    ) -> Result<(), String> {
        let Some(ref mut stdin) = self.child.stdin else {
            return Err("ffmpeg ADTS stdin closed".into());
        };
        self.pcm_byte_scratch.clear();
        self.pcm_byte_scratch.reserve(pcm_48k_stereo.len() * 4);
        for &s in pcm_48k_stereo {
            self.pcm_byte_scratch.extend_from_slice(&s.to_le_bytes());
        }
        stdin
            .write_all(&self.pcm_byte_scratch)
            .map_err(|e| format!("ffmpeg ADTS stdin write: {e}"))?;

        if let Ok(mut guard) = self.adts_sink.lock() {
            if !guard.is_empty() {
                out.extend_from_slice(&guard);
                guard.clear();
            }
        }
        Ok(())
    }

    fn flush(&mut self, out: &mut Vec<u8>) -> Result<(), String> {
        let _ = self.child.stdin.take();
        if let Some(h) = self.reader_handle.take() {
            let _ = h.join();
        }
        if let Ok(mut guard) = self.adts_sink.lock() {
            out.extend_from_slice(&guard);
            guard.clear();
        }
        Ok(())
    }
}

impl Drop for FfmpegAacAdtsStreamEncoder {
    fn drop(&mut self) {
        let _ = self.child.stdin.take();
        let _ = self.child.kill();
        let _ = self.child.wait();
        if let Some(h) = self.reader_handle.take() {
            let _ = h.join();
        }
    }
}
