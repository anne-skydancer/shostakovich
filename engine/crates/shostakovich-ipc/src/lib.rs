// SPDX-License-Identifier: GPL-3.0-only

#![forbid(unsafe_code)]

//! Wire framing (`u32be` length-prefixed JSON-RPC 2.0 payloads) for local Unix
//! Domain Socket IPC between `shostakovich-runner` and `shostakovich-engine`.

use std::io::{self, Read, Write};

/// Current IPC wire protocol version.
pub const IPC_PROTOCOL_VERSION: u32 = 1;

/// Hard 4 MiB ceiling per IPC frame to prevent unbounded allocations.
pub const MAX_IPC_FRAME_BYTES: usize = 4 * 1024 * 1024;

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
    fn rejects_empty_and_oversized_headers() {
        let mut empty_wire = Vec::new();
        assert!(write_frame(&mut empty_wire, b"").is_err());

        let oversized_hdr = ((MAX_IPC_FRAME_BYTES as u32) + 1).to_be_bytes();
        let mut cursor = Cursor::new(oversized_hdr);
        assert!(read_frame(&mut cursor).is_err());
    }
}
