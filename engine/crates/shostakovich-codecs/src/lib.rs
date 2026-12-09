// SPDX-License-Identifier: GPL-3.0-only

#![forbid(unsafe_code)]

//! Pluggable codec abstractions, `Symphonia` decoding, pure-Rust `rusty_mp3` +
//! `oxivorbis` streaming encoders, `FFmpeg` AAC-LC/HLS packaging, and Icecast 2.5
//! source delivery.

pub mod decoder;
pub mod encoders;
pub mod icecast;

use serde::{Deserialize, Serialize};

/// Supported output stream codecs.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum OutputCodec {
    /// MPEG Layer III (`rusty_mp3` or `mp3lame-rs`, selected via [`Mp3EncoderBackend`]).
    Mp3,
    /// Ogg Vorbis (`oxivorbis`, bit-identical with `libvorbis 1.3.7`).
    #[serde(alias = "vorbis")]
    OggVorbis,
    /// Low-Complexity AAC (`FFmpeg` native `aac`, ADTS for Icecast or MPEG-TS for HLS).
    AacLc,
}

/// Selectable pure-Rust MP3 encoder engine for [`OutputCodec::Mp3`] mounts.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize, Default)]
#[serde(rename_all = "snake_case")]
pub enum Mp3EncoderBackend {
    /// High-speed general-music pure-Rust MP3 encoder (`rusty_mp3`).
    #[default]
    #[serde(alias = "rusty", alias = "fast", alias = "")]
    RustyMp3,
    /// Classical & orchestral psychoacoustic pure-Rust port of `libmp3lame 3.100` (`mp3lame-rs`).
    #[serde(
        rename = "mp3lame_rs",
        alias = "mp3_lame_rs",
        alias = "mp3lame-rs",
        alias = "lame",
        alias = "classical"
    )]
    Mp3LameRs,
}

/// Unique key identifying a shareable encoded bitstream when `share_encoders = true`.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
pub struct EncodingKey {
    pub codec: OutputCodec,
    #[serde(default)]
    pub mp3_encoder: Mp3EncoderBackend,
    pub sample_rate_hz: u32,
    pub bitrate_kbps: u16,
}

/// Destination sink kind for a configured station output.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(tag = "kind", rename_all = "snake_case")]
pub enum OutputTarget {
    /// Local Icecast mount (reachable externally via both `nginx` `/listen/*` and direct Icecast URL).
    IcecastMount { mount_path: String },
    /// Remote Icecast push relay.
    RemoteRelay { name: String },
    /// Independent HLS bitrate variant written to station runtime disk for `nginx`.
    HlsVariant { variant_name: String },
}

/// Configured station output descriptor.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct OutputSpec {
    pub id: String,
    pub key: EncodingKey,
    pub target: OutputTarget,
}

/// Trait implemented by pluggable stream encoders (`rusty_mp3`, `mp3lame-rs`, `oxivorbis`, `aac_lc`).
pub trait AudioEncoder: Send {
    /// Returns the codec and bitrate produced by this encoder.
    fn encoding_key(&self) -> EncodingKey;

    /// Encodes interleaved stereo `48 kHz f32` PCM frames, appending encoded bytes to `out`.
    fn encode_interleaved_f32(
        &mut self,
        pcm_48k_stereo: &[f32],
        out: &mut Vec<u8>,
    ) -> Result<(), String>;

    /// Flushes any buffered tail packets on clean stream shutdown.
    fn flush(&mut self, out: &mut Vec<u8>) -> Result<(), String>;
}

/// Groups station outputs into encoder pipelines according to the station's
/// `share_encoders` setting (off by default, matching AzuraCast).
pub fn plan_encoder_groups(
    outputs: &[OutputSpec],
    share_encoders: bool,
) -> Vec<(EncodingKey, Vec<String>)> {
    if !share_encoders {
        return outputs
            .iter()
            .map(|o| (o.key, vec![o.id.clone()]))
            .collect();
    }

    let mut groups: Vec<(EncodingKey, Vec<String>)> = Vec::new();
    for out in outputs {
        if let Some((_, ids)) = groups.iter_mut().find(|(k, _)| *k == out.key) {
            ids.push(out.id.clone());
        } else {
            groups.push((out.key, vec![out.id.clone()]));
        }
    }
    groups
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::decoder::{DecodeError, decode_bytes_to_48k_stereo};
    use crate::encoders::{Mp3LameRsStreamEncoder, OxiVorbisStreamEncoder, RustyMp3StreamEncoder};

    fn sample_outputs() -> Vec<OutputSpec> {
        let aac128 = EncodingKey {
            codec: OutputCodec::AacLc,
            mp3_encoder: Mp3EncoderBackend::default(),
            sample_rate_hz: 48_000,
            bitrate_kbps: 128,
        };
        let mp3_128 = EncodingKey {
            codec: OutputCodec::Mp3,
            mp3_encoder: Mp3EncoderBackend::RustyMp3,
            sample_rate_hz: 48_000,
            bitrate_kbps: 128,
        };
        vec![
            OutputSpec {
                id: "mount_mp3_main".into(),
                key: mp3_128,
                target: OutputTarget::IcecastMount {
                    mount_path: "/stream.mp3".into(),
                },
            },
            OutputSpec {
                id: "mount_aac".into(),
                key: aac128,
                target: OutputTarget::IcecastMount {
                    mount_path: "/stream.m4a".into(),
                },
            },
            OutputSpec {
                id: "hls_128".into(),
                key: aac128,
                target: OutputTarget::HlsVariant {
                    variant_name: "aac_128".into(),
                },
            },
        ]
    }

    /// Synthesizes a 16-bit 44.1 kHz stereo WAV buffer in memory.
    fn make_sine_wav_44k1_stereo(frames: usize) -> Vec<u8> {
        let data_bytes = (frames * 4) as u32;
        let riff_size = 36 + data_bytes;
        let mut wav = Vec::with_capacity(44 + data_bytes as usize);
        wav.extend_from_slice(b"RIFF");
        wav.extend_from_slice(&riff_size.to_le_bytes());
        wav.extend_from_slice(b"WAVEfmt ");
        wav.extend_from_slice(&16_u32.to_le_bytes());
        wav.extend_from_slice(&1_u16.to_le_bytes()); // PCM
        wav.extend_from_slice(&2_u16.to_le_bytes()); // stereo
        wav.extend_from_slice(&44_100_u32.to_le_bytes());
        wav.extend_from_slice(&(44_100_u32 * 4).to_le_bytes());
        wav.extend_from_slice(&4_u16.to_le_bytes());
        wav.extend_from_slice(&16_u16.to_le_bytes());
        wav.extend_from_slice(b"data");
        wav.extend_from_slice(&data_bytes.to_le_bytes());
        for i in 0..frames {
            let t = i as f32 / 44_100.0;
            let l = ((2.0 * std::f32::consts::PI * 440.0 * t).sin() * 12_000.0) as i16;
            let r = ((2.0 * std::f32::consts::PI * 660.0 * t).sin() * 12_000.0) as i16;
            wav.extend_from_slice(&l.to_le_bytes());
            wav.extend_from_slice(&r.to_le_bytes());
        }
        wav
    }

    #[test]
    fn keeps_encoders_isolated_when_share_encoders_is_off() {
        let groups = plan_encoder_groups(&sample_outputs(), false);
        assert_eq!(groups.len(), 3);
    }

    #[test]
    fn shares_identical_format_and_bitrate_across_mount_and_hls_when_enabled() {
        let groups = plan_encoder_groups(&sample_outputs(), true);
        assert_eq!(groups.len(), 2);
        assert_eq!(groups[1].1, vec!["mount_aac", "hls_128"]);
    }

    #[test]
    fn keeps_rusty_mp3_and_mp3lame_rs_separate_even_when_share_encoders_is_enabled() {
        let outputs = vec![
            OutputSpec {
                id: "pop_192".into(),
                key: EncodingKey {
                    codec: OutputCodec::Mp3,
                    mp3_encoder: Mp3EncoderBackend::RustyMp3,
                    sample_rate_hz: 48_000,
                    bitrate_kbps: 192,
                },
                target: OutputTarget::IcecastMount {
                    mount_path: "/pop.mp3".into(),
                },
            },
            OutputSpec {
                id: "classical_192".into(),
                key: EncodingKey {
                    codec: OutputCodec::Mp3,
                    mp3_encoder: Mp3EncoderBackend::Mp3LameRs,
                    sample_rate_hz: 48_000,
                    bitrate_kbps: 192,
                },
                target: OutputTarget::IcecastMount {
                    mount_path: "/classical.mp3".into(),
                },
            },
        ];
        let groups = plan_encoder_groups(&outputs, true);
        assert_eq!(groups.len(), 2);
    }

    #[test]
    fn end_to_end_wav_decode_to_48k_then_mp3_and_vorbis_roundtrip() {
        let wav = make_sine_wav_44k1_stereo(22_050); // 0.5 s at 44.1 kHz
        let decoded = decode_bytes_to_48k_stereo(wav, Some("wav")).expect("decode wav");
        assert_eq!(decoded.source_sample_rate_hz, 44_100);
        assert!(!decoded.is_clipped);
        assert!(decoded.samples_48k_stereo.len() > 40_000);

        // 1. Encode to MP3 via RustyMp3StreamEncoder and decode back via Symphonia
        let mut mp3_enc = RustyMp3StreamEncoder::new(192);
        let mut mp3_bytes = Vec::new();
        mp3_enc
            .encode_interleaved_f32(&decoded.samples_48k_stereo, &mut mp3_bytes)
            .expect("encode mp3");
        mp3_enc.flush(&mut mp3_bytes).expect("flush mp3");
        assert!(mp3_bytes.len() > 2_000);
        let mp3_roundtrip =
            decode_bytes_to_48k_stereo(mp3_bytes.clone(), Some("mp3")).expect("decode encoded mp3");
        assert!(mp3_roundtrip.samples_48k_stereo.len() > 30_000);

        // 1b. Encode to MP3 via Mp3LameRsStreamEncoder (pure-Rust libmp3lame) and decode back via Symphonia
        let mut lame_enc = Mp3LameRsStreamEncoder::new(192);
        let mut lame_bytes = Vec::new();
        lame_enc
            .encode_interleaved_f32(&decoded.samples_48k_stereo, &mut lame_bytes)
            .expect("encode mp3lame-rs");
        lame_enc.flush(&mut lame_bytes).expect("flush mp3lame-rs");
        assert!(lame_bytes.len() > 2_000);
        assert_eq!(
            lame_bytes.len() % 576,
            0,
            "48 kHz 192 kbps CBR frames are 576 B"
        );
        assert_ne!(
            lame_bytes, mp3_bytes,
            "Mp3LameRsStreamEncoder must run genuine LAME Joint-Stereo + reservoir engine"
        );
        let lame_roundtrip =
            decode_bytes_to_48k_stereo(lame_bytes, Some("mp3")).expect("decode mp3lame-rs mp3");
        assert!(lame_roundtrip.samples_48k_stereo.len() > 30_000);

        // 2. Encode to Ogg Vorbis via OxiVorbisStreamEncoder and decode back via Symphonia
        let mut ogg_enc = OxiVorbisStreamEncoder::new(128).expect("init vorbis");
        let mut ogg_bytes = Vec::new();
        ogg_enc
            .encode_interleaved_f32(&decoded.samples_48k_stereo, &mut ogg_bytes)
            .expect("encode vorbis");
        ogg_enc.flush(&mut ogg_bytes).expect("flush vorbis");
        assert_eq!(&ogg_bytes[..4], b"OggS");
        let ogg_roundtrip =
            decode_bytes_to_48k_stereo(ogg_bytes, Some("ogg")).expect("decode encoded ogg");
        assert!(ogg_roundtrip.samples_48k_stereo.len() > 30_000);
    }

    #[test]
    fn flags_drm_protected_isobmff_containers() {
        let mut fake_m4p = b"\x00\x00\x00\x18ftypM4P \x00\x00\x00\x00drms".to_vec();
        fake_m4p.resize(128, 0);
        let err = decode_bytes_to_48k_stereo(fake_m4p, Some("m4a")).unwrap_err();
        assert!(matches!(err, DecodeError::Encrypted(_)));
    }
}
