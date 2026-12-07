// SPDX-License-Identifier: GPL-3.0-only

#![forbid(unsafe_code)]

//! Pluggable codec abstractions for Shostakovich outputs (`MP3`, `Ogg Vorbis`,
//! `AAC-LC` Icecast mounts, and independent multi-bitrate `HLS` `MPEG-TS` streams)
//! plus AzuraCast-equivalent optional encoder sharing.
//!
//! MP3 encoding sits behind [`AudioEncoder`] so pure-Rust `rusty_mp3` runs today
//! and [`mp3lame-rs`](https://github.com/anne-skydancer/mp3lame-rs) swaps in
//! seamlessly once qualified.

/// Supported output stream codecs.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum OutputCodec {
    /// MPEG Layer III (`rusty_mp3`, transitioning to `mp3lame-rs`).
    Mp3,
    /// Ogg Vorbis (`oxivorbis`, bit-exact with `libvorbis 1.3.7`).
    OggVorbis,
    /// Low-Complexity AAC (`FFmpeg` native `aac`, ADTS for Icecast or MPEG-TS for HLS).
    AacLc,
}

/// Unique key identifying a shareable encoded bitstream when `share_encoders = true`.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub struct EncodingKey {
    pub codec: OutputCodec,
    pub sample_rate_hz: u32,
    pub bitrate_kbps: u16,
}

/// Destination sink kind for a configured station output.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum OutputTarget {
    /// Local loopback Icecast mount (e.g. `/stream.mp3`, `/stream.ogg`, `/stream.m4a`).
    IcecastMount { mount_path: String },
    /// Remote Icecast push relay.
    RemoteRelay { name: String },
    /// Independent HLS bitrate variant written to station runtime disk for `nginx`.
    HlsVariant { variant_name: String },
}

/// Configured station output descriptor.
#[derive(Debug, Clone, PartialEq, Eq)]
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
    fn encode_interleaved_f32(&mut self, pcm_48k_stereo: &[f32], out: &mut Vec<u8>) -> Result<(), String>;

    /// Flushes any buffered tail packets on clean stream shutdown.
    fn flush(&mut self, out: &mut Vec<u8>) -> Result<(), String>;
}

/// Groups station outputs into encoder pipelines according to the station's
/// `share_encoders` setting (off by default, matching AzuraCast).
pub fn plan_encoder_groups(outputs: &[OutputSpec], share_encoders: bool) -> Vec<(EncodingKey, Vec<String>)> {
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

    fn sample_outputs() -> Vec<OutputSpec> {
        let aac128 = EncodingKey {
            codec: OutputCodec::AacLc,
            sample_rate_hz: 48_000,
            bitrate_kbps: 128,
        };
        let mp3_128 = EncodingKey {
            codec: OutputCodec::Mp3,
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
}
