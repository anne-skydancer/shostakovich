// SPDX-License-Identifier: GPL-3.0-only

//! Pure-Rust audio decoding via `Symphonia` 0.6 (`FLAC`, `WAV`, `AIFF`, `MP3`,
//! `Ogg Vorbis`, `ALAC`, `M4A`/`AAC-LC`, `MKV`, `CAF`) with gapless trimming,
//! DRM/FairPlay copy-protection detection, and conversion to `48 kHz` stereo `f32`.

use shostakovich_dsp::{
    ENGINE_SAMPLE_RATE_HZ, StereoResampler, analyze_peak_and_clipping, upmix_or_downmix_to_stereo,
};
use std::fmt;
use std::fs::File;
use std::io::{Cursor, Read};
use std::path::Path;
use symphonia::core::codecs::audio::AudioDecoderOptions;
use symphonia::core::errors::Error as SymphoniaError;
use symphonia::core::formats::{FormatOptions, probe::Hint};
use symphonia::core::io::{MediaSource, MediaSourceStream, ReadOnlySource};
use symphonia::core::meta::MetadataOptions;

/// Decoded `48 kHz` interleaved stereo `f32` audio buffer with extracted source hygiene metadata.
#[derive(Debug, Clone)]
pub struct DecodedTrack48k {
    /// Interleaved `(L, R)` samples at `48_000` Hz.
    pub samples_48k_stereo: Vec<f32>,
    /// Original container sample rate in Hz.
    pub source_sample_rate_hz: u32,
    /// Original container channel count.
    pub source_channels: usize,
    /// Peak amplitude in dBFS prior to station gain.
    pub peak_dbfs: f32,
    /// `true` if severe digital clipping runs were detected (`<= 2` airings rule applies).
    pub is_clipped: bool,
}

/// Errors encountered while probing or decoding an input audio file.
#[derive(Debug)]
pub enum DecodeError {
    /// File is locked with DRM / FairPlay encryption (`"encrypted, cannot play"`).
    Encrypted(String),
    /// Filesystem I/O failure.
    Io(std::io::Error),
    /// Unsupported or malformed container/bitstream.
    Format(String),
}

impl fmt::Display for DecodeError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::Encrypted(msg) => write!(f, "encrypted, cannot play: {msg}"),
            Self::Io(err) => write!(f, "audio I/O error: {err}"),
            Self::Format(msg) => write!(f, "audio decode error: {msg}"),
        }
    }
}

impl std::error::Error for DecodeError {}

impl From<std::io::Error> for DecodeError {
    fn from(err: std::io::Error) -> Self {
        Self::Io(err)
    }
}

/// Inspects the leading container header bytes of an MP4/M4A/M4P file for FairPlay
/// or ISO CENC DRM sample-entry boxes (`drms`, `enca`, `sinf`, `schm`).
pub fn looks_drm_encrypted(ext_hint: Option<&str>, header_prefix: &[u8]) -> bool {
    if let Some(ext) = ext_hint
        && ext.eq_ignore_ascii_case("m4p")
    {
        return true;
    }
    // Check ISO BMFF `ftyp` + protection atoms (`drms` = Apple FairPlay audio, `enca` = encrypted audio)
    let is_isobmff = header_prefix.windows(4).any(|w| w == b"ftyp");
    if is_isobmff {
        for marker in [b"drms", b"enca", b"frma"] {
            if header_prefix.windows(4).any(|w| w == marker) {
                return true;
            }
        }
    }
    false
}

/// Decodes an audio file on disk into `48 kHz` stereo `f32` PCM, checking for DRM first.
pub fn decode_file_to_48k_stereo(path: &Path) -> Result<DecodedTrack48k, DecodeError> {
    let ext = path.extension().and_then(|e| e.to_str());
    let mut header_probe = vec![0_u8; 64 * 1024];
    {
        let mut f = File::open(path)?;
        let n = f.read(&mut header_probe)?;
        header_probe.truncate(n);
    }
    if looks_drm_encrypted(ext, &header_probe) {
        return Err(DecodeError::Encrypted(format!(
            "DRM protection atoms found in {}",
            path.display()
        )));
    }

    let file = File::open(path)?;
    let mut hint = Hint::new();
    if let Some(e) = ext {
        hint.with_extension(e);
    }
    decode_media_source_to_48k_stereo(Box::new(file), &hint)
}

/// Decodes an in-memory byte slice into `48 kHz` stereo `f32` PCM.
pub fn decode_bytes_to_48k_stereo(
    bytes: Vec<u8>,
    ext_hint: Option<&str>,
) -> Result<DecodedTrack48k, DecodeError> {
    let prefix_len = bytes.len().min(64 * 1024);
    if looks_drm_encrypted(ext_hint, &bytes[..prefix_len]) {
        return Err(DecodeError::Encrypted(
            "DRM protection atoms found in stream".into(),
        ));
    }
    let mut hint = Hint::new();
    if let Some(e) = ext_hint {
        hint.with_extension(e);
    }
    decode_media_source_to_48k_stereo(Box::new(Cursor::new(bytes)), &hint)
}

/// Continuously decodes a non-seekable live audio stream (e.g. an Icecast `SOURCE` or HTTP `PUT`
/// live DJ feed carrying MP3, Ogg Vorbis, FLAC, or WAV) packet-by-packet to `48 kHz` stereo `f32`,
/// invoking `on_pcm_chunk` as frames arrive until EOF or `on_pcm_chunk` returns `false`.
pub fn stream_decode_reader_to_48k_stereo<R, F>(
    reader: R,
    ext_hint: Option<&str>,
    mut on_pcm_chunk: F,
) -> Result<(), DecodeError>
where
    R: Read + Send + Sync + 'static,
    F: FnMut(&[f32]) -> bool,
{
    let mut hint = Hint::new();
    if let Some(e) = ext_hint {
        hint.with_extension(e);
    }
    let source = ReadOnlySource::new(reader);
    let mss = MediaSourceStream::new(Box::new(source), Default::default());

    let mut format = symphonia::default::get_probe()
        .probe(
            &hint,
            mss,
            FormatOptions::default(),
            MetadataOptions::default(),
        )
        .map_err(|e| DecodeError::Format(e.to_string()))?;

    let (track_id, audio_params) = format
        .tracks()
        .iter()
        .find_map(|t| {
            t.codec_params
                .as_ref()
                .and_then(|cp| cp.audio().cloned())
                .map(|ap| (t.id, ap))
        })
        .ok_or_else(|| DecodeError::Format("no decodable audio track in live stream".into()))?;

    let mut decoder = symphonia::default::get_codecs()
        .make_audio_decoder(&audio_params, &AudioDecoderOptions::default())
        .map_err(|e| DecodeError::Format(e.to_string()))?;

    let mut resampler: Option<StereoResampler> = None;
    let mut raw_interleaved: Vec<f32> = Vec::new();
    let mut stereo_scratch: Vec<f32> = Vec::new();
    let mut out_chunk_48k: Vec<f32> = Vec::new();

    loop {
        let packet = match format.next_packet() {
            Ok(Some(pkt)) => pkt,
            Ok(None) => break,
            Err(SymphoniaError::IoError(ref io_err))
                if matches!(
                    io_err.kind(),
                    std::io::ErrorKind::UnexpectedEof
                        | std::io::ErrorKind::ConnectionReset
                        | std::io::ErrorKind::ConnectionAborted
                        | std::io::ErrorKind::BrokenPipe
                ) =>
            {
                break;
            }
            Err(SymphoniaError::ResetRequired) => {
                decoder.reset();
                resampler = None;
                continue;
            }
            Err(e) => return Err(DecodeError::Format(e.to_string())),
        };

        if packet.track_id != track_id {
            continue;
        }

        match decoder.decode(&packet) {
            Ok(decoded) => {
                if decoded.is_empty() {
                    continue;
                }
                let pkt_rate = decoded.spec().rate();
                let pkt_ch = decoded.num_planes().max(1);
                let rs = resampler
                    .get_or_insert_with(|| StereoResampler::new(pkt_rate, ENGINE_SAMPLE_RATE_HZ));

                raw_interleaved.clear();
                decoded.copy_to_vec_interleaved::<f32>(&mut raw_interleaved);
                upmix_or_downmix_to_stereo(&raw_interleaved, pkt_ch, &mut stereo_scratch);

                out_chunk_48k.clear();
                rs.process(&stereo_scratch, &mut out_chunk_48k);
                if !out_chunk_48k.is_empty() && !on_pcm_chunk(&out_chunk_48k) {
                    break;
                }
            }
            Err(SymphoniaError::DecodeError(_)) => continue,
            Err(SymphoniaError::ResetRequired) => {
                decoder.reset();
                resampler = None;
                continue;
            }
            Err(e) => return Err(DecodeError::Format(e.to_string())),
        }
    }

    Ok(())
}

fn decode_media_source_to_48k_stereo(
    source: Box<dyn MediaSource>,
    hint: &Hint,
) -> Result<DecodedTrack48k, DecodeError> {
    let mss = MediaSourceStream::new(source, Default::default());
    let fmt_opts = FormatOptions::default();
    let meta_opts = MetadataOptions::default();

    let mut format = symphonia::default::get_probe()
        .probe(hint, mss, fmt_opts, meta_opts)
        .map_err(|e| DecodeError::Format(e.to_string()))?;

    let (track_id, audio_params) = format
        .tracks()
        .iter()
        .find_map(|t| {
            t.codec_params
                .as_ref()
                .and_then(|cp| cp.audio().cloned())
                .map(|ap| (t.id, ap))
        })
        .ok_or_else(|| DecodeError::Format("no decodable audio track in container".into()))?;

    let dec_opts = AudioDecoderOptions::default().gapless(true);
    let mut decoder = symphonia::default::get_codecs()
        .make_audio_decoder(&audio_params, &dec_opts)
        .map_err(|e| DecodeError::Format(e.to_string()))?;

    let mut source_rate: u32 = audio_params.sample_rate.unwrap_or(ENGINE_SAMPLE_RATE_HZ);
    let mut source_channels: usize = audio_params
        .channels
        .as_ref()
        .map_or(2, |c| c.count().max(1));

    let mut resampler: Option<StereoResampler> = None;
    let mut raw_interleaved: Vec<f32> = Vec::new();
    let mut stereo_scratch: Vec<f32> = Vec::new();
    let mut samples_48k_stereo: Vec<f32> = Vec::new();

    loop {
        let packet = match format.next_packet() {
            Ok(Some(pkt)) => pkt,
            Ok(None) => break,
            Err(SymphoniaError::IoError(ref io_err))
                if matches!(
                    io_err.kind(),
                    std::io::ErrorKind::UnexpectedEof
                        | std::io::ErrorKind::ConnectionReset
                        | std::io::ErrorKind::ConnectionAborted
                        | std::io::ErrorKind::BrokenPipe
                ) =>
            {
                break;
            }
            Err(SymphoniaError::ResetRequired) => {
                decoder.reset();
                continue;
            }
            Err(e) => return Err(DecodeError::Format(e.to_string())),
        };

        if packet.track_id != track_id {
            continue;
        }

        match decoder.decode(&packet) {
            Ok(decoded) => {
                if decoded.is_empty() {
                    continue;
                }
                let pkt_rate = decoded.spec().rate();
                let pkt_ch = decoded.num_planes().max(1);
                source_rate = pkt_rate;
                source_channels = pkt_ch;

                let rs = resampler
                    .get_or_insert_with(|| StereoResampler::new(pkt_rate, ENGINE_SAMPLE_RATE_HZ));

                raw_interleaved.clear();
                decoded.copy_to_vec_interleaved::<f32>(&mut raw_interleaved);
                upmix_or_downmix_to_stereo(&raw_interleaved, pkt_ch, &mut stereo_scratch);
                rs.process(&stereo_scratch, &mut samples_48k_stereo);
            }
            Err(SymphoniaError::DecodeError(_)) => {
                // Corrupt frame: discard and keep broadcast alive.
                continue;
            }
            Err(SymphoniaError::ResetRequired) => {
                decoder.reset();
                resampler = None;
                continue;
            }
            Err(e) => return Err(DecodeError::Format(e.to_string())),
        }
    }

    let (peak_dbfs, is_clipped) = analyze_peak_and_clipping(&samples_48k_stereo);

    Ok(DecodedTrack48k {
        samples_48k_stereo,
        source_sample_rate_hz: source_rate,
        source_channels,
        peak_dbfs,
        is_clipped,
    })
}
