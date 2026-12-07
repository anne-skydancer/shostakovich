// SPDX-License-Identifier: GPL-3.0-only

// Package ipc implements u32be length-prefixed JSON-RPC 2.0 framing over
// Unix Domain Sockets matching the Rust shostakovich-ipc crate.
package ipc

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// ProtocolVersion is the active wire protocol version.
const ProtocolVersion = 1

// MaxFrameBytes caps individual IPC payloads at 4 MiB.
const MaxFrameBytes = 4 * 1024 * 1024

var (
	ErrEmptyFrame     = errors.New("ipc: empty frame")
	ErrOversizedFrame = errors.New("ipc: frame exceeds 4 MiB limit")
)

// WriteFrame writes a single big-endian u32 length-prefixed payload.
func WriteFrame(w io.Writer, payload []byte) error {
	if len(payload) == 0 {
		return ErrEmptyFrame
	}
	if len(payload) > MaxFrameBytes {
		return ErrOversizedFrame
	}
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(payload)))
	if _, err := w.Write(hdr[:]); err != nil {
		return fmt.Errorf("ipc write header: %w", err)
	}
	if _, err := w.Write(payload); err != nil {
		return fmt.Errorf("ipc write payload: %w", err)
	}
	return nil
}

// ReadFrame reads a single big-endian u32 length-prefixed payload.
func ReadFrame(r io.Reader) ([]byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n == 0 {
		return nil, ErrEmptyFrame
	}
	if n > MaxFrameBytes {
		return nil, ErrOversizedFrame
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, fmt.Errorf("ipc read payload: %w", err)
	}
	return buf, nil
}
