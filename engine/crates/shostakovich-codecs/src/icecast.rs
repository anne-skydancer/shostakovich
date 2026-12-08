// SPDX-License-Identifier: GPL-3.0-only

//! Persistent Icecast 2.5 source feeder (`PUT` / `SOURCE`) and live track-title
//! metadata updater. Connects over local TCP (`127.0.0.1:<icecast_port>`) while
//! Icecast itself can serve both `nginx` (`/listen/*`) and direct external listeners
//! (`http://<host>:<icecast_port>/<mount>`).

use crate::OutputCodec;
use std::io::{Read, Write};
use std::net::{SocketAddr, TcpStream};
use std::time::Duration;

/// Connection settings for feeding one Icecast mount point.
#[derive(Debug, Clone)]
pub struct IcecastMountConfig {
    pub host: String,
    pub port: u16,
    pub mount_path: String,
    pub source_user: String,
    pub source_password: String,
    pub station_name: String,
    pub station_description: String,
    pub station_genre: String,
    pub station_url: String,
    pub is_public: bool,
    pub codec: OutputCodec,
    pub bitrate_kbps: u16,
}

impl IcecastMountConfig {
    /// MIME Content-Type expected by Icecast 2.4 / 2.5 for this mount's codec.
    pub const fn content_type(&self) -> &'static str {
        match self.codec {
            OutputCodec::Mp3 => "audio/mpeg",
            OutputCodec::OggVorbis => "application/ogg",
            OutputCodec::AacLc => "audio/aac",
        }
    }
}

/// Active TCP source connection to an Icecast mount.
pub struct IcecastSourceClient {
    cfg: IcecastMountConfig,
    stream: Option<TcpStream>,
}

impl IcecastSourceClient {
    /// Creates a disconnected Icecast source client (connects lazily or on [`Self::connect`]).
    pub fn new(cfg: IcecastMountConfig) -> Self {
        Self { cfg, stream: None }
    }

    /// Establishes the HTTP `PUT` / `SOURCE` source stream handshake with Icecast.
    pub fn connect(&mut self) -> Result<(), String> {
        let addr_str = format!("{}:{}", self.cfg.host, self.cfg.port);
        let addr: SocketAddr = addr_str
            .parse()
            .map_err(|e| format!("invalid Icecast socket address {addr_str}: {e}"))?;

        let mut tcp = TcpStream::connect_timeout(&addr, Duration::from_secs(3))
            .map_err(|e| format!("connect Icecast {addr}: {e}"))?;
        let _ = tcp.set_write_timeout(Some(Duration::from_secs(5)));
        let _ = tcp.set_read_timeout(Some(Duration::from_secs(5)));
        let _ = tcp.set_nodelay(true);

        let auth = base64_encode(
            format!("{}:{}", self.cfg.source_user, self.cfg.source_password).as_bytes(),
        );
        let mount = if self.cfg.mount_path.starts_with('/') {
            self.cfg.mount_path.clone()
        } else {
            format!("/{}", self.cfg.mount_path)
        };

        // `SOURCE <mount> HTTP/1.0` is universally supported by Icecast 2.0, 2.3, 2.4, and 2.5:
        // Icecast immediately replies `HTTP/1.0 200 OK\r\n\r\n` and reads continuous unframed
        // audio packets until TCP EOF (avoiding Icecast 2.5's RFC 7230 `Content-Length: 0`
        // behavior on unchunked HTTP/1.1 `PUT` requests).
        let req = format!(
            "SOURCE {mount} HTTP/1.0\r\n\
             Host: {host}:{port}\r\n\
             Authorization: Basic {auth}\r\n\
             User-Agent: Shostakovich/0.1\r\n\
             Content-Type: {ctype}\r\n\
             ice-public: {pub_flag}\r\n\
             ice-name: {name}\r\n\
             ice-description: {desc}\r\n\
             ice-genre: {genre}\r\n\
             ice-audio-info: ice-samplerate=48000;ice-bitrate={br};ice-channels=2\r\n\r\n",
            host = self.cfg.host,
            port = self.cfg.port,
            ctype = self.cfg.content_type(),
            pub_flag = if self.cfg.is_public { "1" } else { "0" },
            name = sanitize_header(&self.cfg.station_name),
            desc = sanitize_header(&self.cfg.station_description),
            genre = sanitize_header(&self.cfg.station_genre),
            br = self.cfg.bitrate_kbps,
        );

        tcp.write_all(req.as_bytes())
            .map_err(|e| format!("write Icecast SOURCE handshake: {e}"))?;

        let mut resp_buf = [0_u8; 512];
        let n = tcp
            .read(&mut resp_buf)
            .map_err(|e| format!("read Icecast SOURCE response: {e}"))?;
        let resp = String::from_utf8_lossy(&resp_buf[..n]);
        if !resp.starts_with("HTTP/1.1 100")
            && !resp.starts_with("HTTP/1.0 200")
            && !resp.starts_with("HTTP/1.1 200")
        {
            return Err(format!(
                "Icecast rejected mount {}: {}",
                mount,
                resp.lines().next().unwrap_or("empty response")
            ));
        }

        self.stream = Some(tcp);
        Ok(())
    }

    /// Sends encoded audio bytes to the connected Icecast mount, reconnecting once on broken pipe.
    pub fn send_bytes(&mut self, bytes: &[u8]) -> Result<(), String> {
        if bytes.is_empty() {
            return Ok(());
        }
        if self.stream.is_none() {
            self.connect()?;
        }
        if let Some(ref mut s) = self.stream {
            if let Err(_err) = s.write_all(bytes) {
                self.stream = None;
                self.connect()?;
                if let Some(ref mut retry_s) = self.stream {
                    retry_s
                        .write_all(bytes)
                        .map_err(|e| format!("Icecast write after reconnect failed: {e}"))?;
                }
            }
        }
        Ok(())
    }

    /// Updates in-band ICY track metadata (`Artist - Title`) via Icecast `/admin/metadata`.
    pub fn update_metadata(&self, song_title: &str) -> Result<(), String> {
        let addr_str = format!("{}:{}", self.cfg.host, self.cfg.port);
        let addr: SocketAddr = addr_str
            .parse()
            .map_err(|e| format!("invalid Icecast addr: {e}"))?;
        let mut tcp = TcpStream::connect_timeout(&addr, Duration::from_secs(2))
            .map_err(|e| format!("connect Icecast admin: {e}"))?;
        let _ = tcp.set_write_timeout(Some(Duration::from_secs(2)));
        let _ = tcp.set_read_timeout(Some(Duration::from_secs(2)));

        let auth = base64_encode(
            format!("{}:{}", self.cfg.source_user, self.cfg.source_password).as_bytes(),
        );
        let mount = percent_encode(&self.cfg.mount_path);
        let song = percent_encode(song_title);
        let req = format!(
            "GET /admin/metadata?mode=updinfo&mount={mount}&song={song} HTTP/1.0\r\n\
             Host: {host}:{port}\r\n\
             Authorization: Basic {auth}\r\n\
             User-Agent: Shostakovich/0.1\r\n\r\n",
            host = self.cfg.host,
            port = self.cfg.port,
        );
        tcp.write_all(req.as_bytes())
            .map_err(|e| format!("write metadata update: {e}"))?;
        Ok(())
    }
}

fn sanitize_header(s: &str) -> String {
    s.chars()
        .filter(|&c| c != '\r' && c != '\n')
        .collect::<String>()
}

fn percent_encode(input: &str) -> String {
    let mut out = String::with_capacity(input.len() * 2);
    for b in input.bytes() {
        if b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_' | b'.' | b'~') {
            out.push(b as char);
        } else {
            out.push_str(&format!("%{b:02X}"));
        }
    }
    out
}

fn base64_encode(input: &[u8]) -> String {
    const TABLE: &[u8; 64] = b"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
    let mut out = String::with_capacity(input.len().div_ceil(3) * 4);
    for chunk in input.chunks(3) {
        let b0 = chunk[0];
        let b1 = if chunk.len() > 1 { chunk[1] } else { 0 };
        let b2 = if chunk.len() > 2 { chunk[2] } else { 0 };

        out.push(TABLE[(b0 >> 2) as usize] as char);
        out.push(TABLE[(((b0 & 0x03) << 4) | (b1 >> 4)) as usize] as char);
        if chunk.len() > 1 {
            out.push(TABLE[(((b1 & 0x0f) << 2) | (b2 >> 6)) as usize] as char);
        } else {
            out.push('=');
        }
        if chunk.len() > 2 {
            out.push(TABLE[(b2 & 0x3f) as usize] as char);
        } else {
            out.push('=');
        }
    }
    out
}
