// SPDX-License-Identifier: GPL-3.0-only

#![forbid(unsafe_code)]

//! Wire framing (`u32be` length-prefixed JSON-RPC 2.0 payloads), autonomous
//! [`StationSnapshot`] & [`BroadcastUnit`] schema, crash-resilient [`PlaybackCursorState`],
//! and static [`NowPlayingStatus`] payload for `shostakovich-runner` ↔ `shostakovich-engine`.

use serde::{Deserialize, Serialize};
use shostakovich_codecs::{Mp3EncoderBackend, OutputCodec};
use shostakovich_dsp::DspPreset;
use shostakovich_dsp::processor::BroadcastDspConfig;
use shostakovich_lua::LuaHookScript;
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
    #[serde(default)]
    pub mp3_encoder: Mp3EncoderBackend,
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

/// Materialized track entry inside a [`BroadcastUnit`] or legacy flat queue.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct QueuedTrack {
    pub media_id: u64,
    pub file_path: String,
    pub title: String,
    pub artist: String,
    pub album: String,
    #[serde(default = "default_disc_no")]
    pub disc_number: u16,
    #[serde(default)]
    pub track_number: u32,
    pub track_lufs: Option<f32>,
    pub album_lufs: Option<f32>,
    #[serde(default)]
    pub is_encrypted: bool,
    #[serde(default)]
    pub is_clipped: bool,
    #[serde(default)]
    pub clipped_play_count: u16,
    #[serde(default)]
    pub cue_in_frames_48k: Option<u64>,
    #[serde(default)]
    pub cue_out_frames_48k: Option<u64>,
    #[serde(default)]
    pub crossfade_ms: Option<u32>,
}

const fn default_disc_no() -> u16 {
    1
}

fn null_as_default<'de, D, T>(deserializer: D) -> Result<T, D::Error>
where
    D: serde::Deserializer<'de>,
    T: Deserialize<'de> + Default,
{
    Ok(Option::<T>::deserialize(deserializer)?.unwrap_or_default())
}

/// Granularity of an indivisible [`BroadcastUnit`].
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, Default)]
#[serde(rename_all = "snake_case")]
pub enum BroadcastUnitKind {
    #[default]
    Track,
    Album,
    Intermission,
}

/// An indivisible Broadcast Unit: either a single track (`Track`), an entire multi-movement
/// or multi-disc album folder played front-to-back (`Album`), or a between-unit station ID
/// (`Intermission`). Schedule transitions, manual queue-next items, and intermissions only
/// occur at Broadcast Unit boundaries—never cutting off a started album mid-work.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct BroadcastUnit {
    pub unit_id: String,
    #[serde(default)]
    pub kind: BroadcastUnitKind,
    #[serde(default)]
    pub playlist_id: i64,
    #[serde(default)]
    pub playlist_name: String,
    #[serde(default)]
    pub album_key: String,
    #[serde(default)]
    pub artist_key: String,
    #[serde(default)]
    pub composer_key: String,
    /// Breathing-room silence rendered *after* the final track of this unit (`0 ms` inside the unit).
    #[serde(default)]
    pub pause_after_ms: u32,
    #[serde(default)]
    pub allow_mid_unit_intermissions: bool,
    #[serde(default, deserialize_with = "null_as_default")]
    pub tracks: Vec<QueuedTrack>,
}

/// Authorized Live DJ streamer account inside [`StationSnapshot`].
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct DjAccountSnapshot {
    pub username: String,
    pub password: String,
    #[serde(default)]
    pub display_name: String,
}

/// Persisted active Broadcast-Unit cursor (`<run>/stations/<slug>/cursor.json`) enabling
/// seamless mid-album resume after a host reboot or engine restart (e.g., resuming Act III
/// Disc 2 Track 4 of *Aida* rather than dropping the opera or restarting Act I).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct PlaybackCursorState {
    pub active_unit: Option<BroadcastUnit>,
    pub track_index_in_unit: usize,
    pub unit_cursor: usize,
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
    #[serde(default)]
    pub dj_loopback_port: u16,
    pub icecast_source_user: String,
    pub icecast_source_password: String,
    #[serde(default)]
    pub dsp_preset: DspPreset,
    #[serde(default)]
    pub dsp_config: Option<BroadcastDspConfig>,
    #[serde(default = "default_target_lufs")]
    pub target_lufs: f32,
    #[serde(default)]
    pub share_encoders: bool,
    #[serde(default, deserialize_with = "null_as_default")]
    pub dj_accounts: Vec<DjAccountSnapshot>,
    #[serde(default = "default_dj_crossfade_ms")]
    pub dj_crossfade_ms: u32,
    #[serde(default = "default_dj_grace_ms")]
    pub dj_reconnect_grace_ms: u32,
    #[serde(default)]
    pub record_live_dj: bool,
    #[serde(default)]
    pub recordings_dir: String,
    #[serde(default, deserialize_with = "null_as_default")]
    pub lua_hooks: Vec<LuaHookScript>,
    #[serde(default, deserialize_with = "null_as_default")]
    pub mounts: Vec<MountSnapshot>,
    #[serde(default)]
    pub enable_hls: bool,
    #[serde(default = "default_hls_seg_len")]
    pub hls_segment_length_sec: u16,
    #[serde(default = "default_hls_window")]
    pub hls_segments_in_playlist: u16,
    #[serde(default = "default_hls_overhead")]
    pub hls_segments_overhead: u16,
    #[serde(default, deserialize_with = "null_as_default")]
    pub hls_variants: Vec<HlsVariantSnapshot>,
    /// Primary Broadcast-Unit rotation plan (`Track`, `Album`, `Intermission`).
    #[serde(default, deserialize_with = "null_as_default")]
    pub units: Vec<BroadcastUnit>,
    /// Legacy/simple flat track queue fallback (each track treated as a 1-track `BroadcastUnit` when `units` is empty).
    #[serde(default, deserialize_with = "null_as_default")]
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
const fn default_dj_crossfade_ms() -> u32 {
    1200
}
const fn default_dj_grace_ms() -> u32 {
    3000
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
    #[serde(default)]
    pub now_playing_playlist: String,
    #[serde(default)]
    pub active_unit_kind: Option<BroadcastUnitKind>,
    #[serde(default)]
    pub unit_track_index: usize,
    #[serde(default)]
    pub unit_track_total: usize,
    pub is_live_dj: bool,
    #[serde(default)]
    pub live_dj_name: String,
    pub samples_rendered_48k: u64,
    pub mounts: Vec<PublicMountUrl>,
    pub hls_url_http: Option<String>,
    pub hls_url_https: Option<String>,
}

impl StationSnapshot {
    /// Returns the station's planned [`BroadcastUnit`]s, automatically wrapping legacy flat
    /// `queue` tracks as 1-track units when `units` is empty.
    pub fn effective_units(&self) -> Vec<BroadcastUnit> {
        if !self.units.is_empty() {
            return self.units.clone();
        }
        self.queue
            .iter()
            .map(|t| BroadcastUnit {
                unit_id: format!("track:{}", t.media_id),
                kind: BroadcastUnitKind::Track,
                playlist_id: 0,
                playlist_name: String::from("General Rotation"),
                album_key: t.album.clone(),
                artist_key: t.artist.to_lowercase(),
                composer_key: String::new(),
                pause_after_ms: 0,
                allow_mid_unit_intermissions: true,
                tracks: vec![t.clone()],
            })
            .collect()
    }

    /// Builds the portless public stream URLs (`http://<host>/<station>/stream/<mount>` and `https://...`)
    /// for `nowplaying.json`.
    pub fn build_now_playing(
        &self,
        track: Option<&QueuedTrack>,
        samples_rendered_48k: u64,
    ) -> NowPlayingStatus {
        self.build_now_playing_for_unit(None, 0, track, samples_rendered_48k)
    }

    /// Builds `nowplaying.json` enriched with active [`BroadcastUnit`] metadata (playlist name,
    /// unit kind, and `1`-based track position within a multi-track album/opera).
    pub fn build_now_playing_for_unit(
        &self,
        unit: Option<&BroadcastUnit>,
        track_idx_zero_based: usize,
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
            None => (
                "Station Standby".into(),
                self.station_name.clone(),
                String::new(),
            ),
        };

        let (playlist_name, unit_kind, unit_pos, unit_total) = match unit {
            Some(u) => (
                u.playlist_name.clone(),
                Some(u.kind),
                if track.is_some() {
                    track_idx_zero_based + 1
                } else {
                    0
                },
                u.tracks.len(),
            ),
            None => (String::new(), None, 0, 0),
        };

        NowPlayingStatus {
            station_slug: self.station_slug.clone(),
            station_name: self.station_name.clone(),
            now_playing_title: title,
            now_playing_artist: artist,
            now_playing_album: album,
            now_playing_playlist: playlist_name,
            active_unit_kind: unit_kind,
            unit_track_index: unit_pos,
            unit_track_total: unit_total,
            is_live_dj: false,
            live_dj_name: String::new(),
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
            dj_loopback_port: 18005,
            icecast_source_user: "source".into(),
            icecast_source_password: "secret".into(),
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
            mounts: vec![MountSnapshot {
                mount_path: "/radio.mp3".into(),
                display_name: "192k MP3".into(),
                format: OutputCodec::Mp3,
                mp3_encoder: Mp3EncoderBackend::Mp3LameRs,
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
            units: Vec::new(),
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

    #[test]
    fn deserializes_go_nil_slice_nulls_cleanly() {
        let go_json = r#"{
            "station_slug": "verdi",
            "station_name": "All-Verdi Opera House",
            "public_host": "127.0.0.1",
            "icecast_loopback_port": 18000,
            "dj_loopback_port": 18005,
            "icecast_source_user": "source",
            "icecast_source_password": "secret",
            "dsp_preset": "classical",
            "dj_accounts": null,
            "lua_hooks": null,
            "mounts": [
                {
                    "mount_path": "/classical.mp3",
                    "display_name": "192k Classical",
                    "format": "mp3",
                    "mp3_encoder": "mp3lame_rs",
                    "bitrate_kbps": 192,
                    "is_default": true,
                    "is_public": false,
                    "enable_autodj": true
                }
            ],
            "hls_variants": null,
            "units": null,
            "queue": null
        }"#;
        let snap: StationSnapshot =
            serde_json::from_str(go_json).expect("deserialize Go null slices cleanly");
        assert_eq!(snap.mounts.len(), 1);
        assert_eq!(snap.mounts[0].mp3_encoder, Mp3EncoderBackend::Mp3LameRs);
    }
}
