// SPDX-License-Identifier: GPL-3.0-only

#![forbid(unsafe_code)]

//! Wire framing (`u32be` length-prefixed JSON-RPC 2.0 payloads), autonomous
//! [`StationSnapshot`] schema, and static [`NowPlayingStatus`] payload for
//! `shostakovich-runner` ↔ `shostakovich-engine`.

use serde::{Deserialize, Serialize};
use shostakovich_codecs::OutputCodec;
use shostakovich_dsp::DspPreset;
use std::io::{self, Read, Write};

/// Current IPC wire protocol version.
pub const IPC_PROTOCOL_VERSION: u32 = 1;

/// Hard 4 MiB ceiling per IPC frame to prevent unbounded allocations.
pub const MAX_IPC_FRAME_BYTES: usize = 4 * 1024 * 1024;

/// Configured Icecast mount inside [`StationSnapshot`].
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct MountSnapshot {
    /// Mount path starting with `/` (e.g. `/radio.mp3`, `/radio.ogg`, `/radio.m4a`).
    pub mount_path: String,
    pub display_name: String,
    pub format: OutputCodec,
    pub bitrate_kbps: u16,
    pub is_default: bool,
    pub is_public: bool,
    pub enable_autodj: bool,
}

/// Configured independent HLS variant inside [`StationSnapshot`].
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct HlsVariantSnapshot {
    pub name: String,
    pub bitrate_kbps: u16,
}

/// Materialized track entry in a station's autonomous playback queue.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct QueuedTrack {
    pub media_id: u64,
    pub file_path: String,
    pub title: String,
    pub artist: String,
    pub album: String,
    pub track_lufs: Option<f32>,
    pub album_lufs: Option<f32>,
    #[serde(default)]
    pub is_encrypted: bool,
    #[serde(default)]
    pub is_clipped: bool,
    #[serde(default)]
    pub clipped_play_count: u16,
}

/// Autonomous station snapshot persisted to `<run>/stations/<slug>/snapshot.json`.
/// Enables uninterrupted station playback even when `shostakovich-control` or PostgreSQL restarts.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct StationSnapshot {
    pub station_slug: String,
    pub station_name: String,
    #[serde(default)]
    pub station_description: String,
    #[serde(default)]
    pub station_genre: String,
    /// Shared platform host or station hostname used to construct portless stream URLs
    /// (`http://<public_host>/<station_slug>/stream/<mount>`).
    pub public_host: String,
    pub icecast_loopback_port: u16,
    pub icecast_source_user: String,
    pub icecast_source_password: String,
    #[serde(default)]
    pub dsp_preset: DspPreset,
    #[serde(default = "default_target_lufs")]
    pub target_lufs: f32,
    #[serde(default)]
    pub share_encoders: bool,
    #[serde(default)]
    pub mounts: Vec<MountSnapshot>,
    #[serde(default)]
    pub enable_hls: bool,
    #[serde(default = "default_hls_seg_len")]
    pub hls_segment_length_sec: u16,
    #[serde(default = "default_hls_window")]
    pub hls_segments_in_playlist: u16,
    #[serde(default = "default_hls_overhead")]
    pub hls_segments_overhead: u16,
    #[serde(default)]
    pub hls_variants: Vec<HlsVariantSnapshot>,
    #[serde(default)]
    pub queue: Vec<QueuedTrack>,
}

const fn default_target_lufs() -> f32 {
    -18.0
}
const fn default_hls_seg_len() -> u16 {
    4
}
const fn default_hls_window() -> u16 {
    5
}
const fn default_hls_overhead() -> u16 {
    2
}

/// Public mount descriptor written inside `nowplaying.json` with portless HTTP & HTTPS URLs.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct PublicMountUrl {
    pub mount_path: String,
    pub display_name: String,
    pub format: OutputCodec,
    pub bitrate_kbps: u16,
    pub is_default: bool,
    /// Plain HTTP portless URL (`http://<host>/<station>/stream/<mount>`) for legacy/external apps.
    pub listen_url_http: String,
    /// HTTPS portless URL (`https://<host>/<station>/stream/<mount>`).
    pub listen_url_https: String,
}

/// Static Now-Playing JSON atomically written to `<run>/stations/<slug>/public/nowplaying.json`
/// and served directly by stock `nginx`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct NowPlayingStatus {
    pub station_slug: String,
    pub station_name: String,
    pub now_playing_title: String,
    pub now_playing_artist: String,
    pub now_playing_album: String,
    pub is_live_dj: bool,
    pub samples_rendered_48k: u64,
    pub mounts: Vec<PublicMountUrl>,
    pub hls_url_http: Option<String>,
    pub hls_url_https: Option<String>,
}

impl StationSnapshot {
    /// Builds the portless public stream URLs (`http://<host>/<station>/stream/<mount>` and `https://...`)
    /// for `nowplaying.json`.
    pub fn build_now_playing(
        &self,
        track: Option<&QueuedTrack>,
        samples_rendered_48k: u64,
    ) -> NowPlayingStatus {
        let host = self.public_host.trim_end_matches('/');
        let slug = &self.station_slug;

        let mounts = self
            .mounts
            .iter()
            .map(|m| {
                let clean_mount = m.mount_path.trim_start_matches('/');
                PublicMountUrl {
                    mount_path: m.mount_path.clone(),
                    display_name: m.display_name.clone(),
                    format: m.format,
                    bitrate_kbps: m.bitrate_kbps,
                    is_default: m.is_default,
                    listen_url_http: format!("http://{host}/{slug}/stream/{clean_mount}"),
                    listen_url_https: format!("https://{host}/{slug}/stream/{clean_mount}"),
                }
            })
            .collect();

        let (hls_http, hls_https) = if self.enable_hls && !self.hls_variants.is_empty() {
            (
                Some(format!("http://{host}/{slug}/hls/live.m3u8")),
                Some(format!("https://{host}/{slug}/hls/live.m3u8")),
            )
        } else {
            (None, None)
        };

        let (title, artist, album) = match track {
            Some(t) => (t.title.clone(), t.artist.clone(), t.album.clone()),
            None => ("Station Standby".into(), self.station_name.clone(), String::new()),
        };

        NowPlayingStatus {
            station_slug: self.station_slug.clone(),
            station_name: self.station_name.clone(),
            now_playing_title: title,
            now_playing_artist: artist,
            now_playing_album: album,
            is_live_dj: false,
            samples_rendered_48k,
            mounts,
            hls_url_http: hls_http,
            hls_url_https: hls_https,
        }
    }
}

/// Incoming JSON-RPC 2.0 request envelope over `engine.sock`.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct JsonRpcRequest {
    pub jsonrpc: String,
    #[serde(default = "default_proto")]
    pub protocol_version: u32,
    pub method: String,
    #[serde(default)]
    pub params: serde_json::Value,
    pub id: Option<serde_json::Value>,
}

const fn default_proto() -> u32 {
    IPC_PROTOCOL_VERSION
}

/// Outgoing JSON-RPC 2.0 response envelope over `engine.sock`.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct JsonRpcResponse {
    pub jsonrpc: String,
    pub protocol_version: u32,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub result: Option<serde_json::Value>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub error: Option<JsonRpcError>,
    pub id: Option<serde_json::Value>,
}

/// Structured JSON-RPC 2.0 error object.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct JsonRpcError {
    pub code: i32,
    pub message: String,
}

impl JsonRpcResponse {
    pub fn ok(id: Option<serde_json::Value>, result: serde_json::Value) -> Self {
        Self {
            jsonrpc: "2.0".into(),
            protocol_version: IPC_PROTOCOL_VERSION,
            result: Some(result),
            error: None,
            id,
        }
    }

    pub fn err(id: Option<serde_json::Value>, code: i32, message: impl Into<String>) -> Self {
        Self {
            jsonrpc: "2.0".into(),
            protocol_version: IPC_PROTOCOL_VERSION,
            result: None,
            error: Some(JsonRpcError {
                code,
                message: message.into(),
            }),
            id,
        }
    }
}

/// Writes one `u32be`-framed UTF-8 payload to `writer`.
pub fn write_frame<W: Write>(writer: &mut W, payload: &[u8]) -> io::Result<()> {
    if payload.is_empty() || payload.len() > MAX_IPC_FRAME_BYTES {
        return Err(io::Error::new(
            io::ErrorKind::InvalidInput,
            "IPC frame size must be in 1..=4194304 bytes",
        ));
    }
    let len = u32::try_from(payload.len()).expect("checked <= 4 MiB");
    writer.write_all(&len.to_be_bytes())?;
    writer.write_all(payload)?;
    writer.flush()
}

/// Reads one `u32be`-framed UTF-8 payload from `reader`.
pub fn read_frame<R: Read>(reader: &mut R) -> io::Result<Vec<u8>> {
    let mut header = [0_u8; 4];
    reader.read_exact(&mut header)?;
    let len = u32::from_be_bytes(header) as usize;
    if len == 0 || len > MAX_IPC_FRAME_BYTES {
        return Err(io::Error::new(
            io::ErrorKind::InvalidData,
            "IPC frame size out of bounds (expected 1..=4194304)",
        ));
    }
    let mut buf = vec![0_u8; len];
    reader.read_exact(&mut buf)?;
    Ok(buf)
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::Cursor;

    #[test]
    fn round_trips_length_prefixed_ipc_frame() {
        let msg = br#"{"jsonrpc":"2.0","protocol_version":1,"method":"engine.ping","id":1}"#;
        let mut wire = Vec::new();
        write_frame(&mut wire, msg).expect("frame written");

        let mut cursor = Cursor::new(wire);
        let decoded = read_frame(&mut cursor).expect("frame read");
        assert_eq!(decoded, msg);
    }

    #[test]
    fn builds_portless_station_stream_mount_urls() {
        let snap = StationSnapshot {
            station_slug: "symphony".into(),
            station_name: "Symphony Hall".into(),
            station_description: String::new(),
            station_genre: "Classical".into(),
            public_host: "radio.skydancer.net".into(),
            icecast_loopback_port: 18000,
            icecast_source_user: "source".into(),
            icecast_source_password: "secret".into(),
            dsp_preset: DspPreset::Classical,
            target_lufs: -18.0,
            share_encoders: false,
            mounts: vec![MountSnapshot {
                mount_path: "/radio.mp3".into(),
                display_name: "192k MP3".into(),
                format: OutputCodec::Mp3,
                bitrate_kbps: 192,
                is_default: true,
                is_public: true,
                enable_autodj: true,
            }],
            enable_hls: true,
            hls_segment_length_sec: 4,
            hls_segments_in_playlist: 5,
            hls_segments_overhead: 2,
            hls_variants: vec![HlsVariantSnapshot {
                name: "aac_128".into(),
                bitrate_kbps: 128,
            }],
            queue: Vec::new(),
        };

        let np = snap.build_now_playing(None, 48_000);
        assert_eq!(
            np.mounts[0].listen_url_http,
            "http://radio.skydancer.net/symphony/stream/radio.mp3"
        );
        assert_eq!(
            np.mounts[0].listen_url_https,
            "https://radio.skydancer.net/symphony/stream/radio.mp3"
        );
        assert_eq!(
            np.hls_url_http.as_deref(),
            Some("http://radio.skydancer.net/symphony/hls/live.m3u8")
        );
    }
}
