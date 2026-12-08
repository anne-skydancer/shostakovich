// SPDX-License-Identifier: GPL-3.0-only

package web

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

const rfc6455GUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// Streaming 48 kHz 16-bit stereo RIFF/WAVE header (`data` length = 0x7FFFFFFF)
// allowing continuous live browser WebAudio PCM frames to decode smoothly in shostakovich-engine.
func buildStreamingWavHeader48kStereo() []byte {
	const (
		channels      = uint16(2)
		sampleRate    = uint32(48_000)
		bitsPerSample = uint16(16)
		streamDataLen = uint32(0x7FFF_FFFF)
	)
	hdr := make([]byte, 44)
	copy(hdr[0:4], "RIFF")
	binary.LittleEndian.PutUint32(hdr[4:8], streamDataLen+36)
	copy(hdr[8:16], "WAVEfmt ")
	binary.LittleEndian.PutUint32(hdr[16:20], 16)
	binary.LittleEndian.PutUint16(hdr[20:22], 1) // PCM
	binary.LittleEndian.PutUint16(hdr[22:24], channels)
	binary.LittleEndian.PutUint32(hdr[24:28], sampleRate)
	binary.LittleEndian.PutUint32(hdr[28:32], sampleRate*uint32(channels)*2)
	binary.LittleEndian.PutUint16(hdr[32:34], channels*(bitsPerSample/8))
	binary.LittleEndian.PutUint16(hdr[34:36], bitsPerSample)
	copy(hdr[36:40], "data")
	binary.LittleEndian.PutUint32(hdr[40:44], streamDataLen)
	return hdr
}

// upgradeWebSocket performs a zero-dependency RFC 6455 server handshake over net/http Hijacker.
func upgradeWebSocket(w http.ResponseWriter, r *http.Request) (net.Conn, *bufio.ReadWriter, error) {
	if !strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade") ||
		!strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return nil, nil, errors.New("webdj: expected WebSocket Upgrade headers")
	}
	wsKey := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if wsKey == "" {
		return nil, nil, errors.New("webdj: missing Sec-WebSocket-Key")
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("webdj: HTTP server does not support connection hijacking")
	}

	sum := sha1.Sum([]byte(wsKey + rfc6455GUID))
	acceptVal := base64.StdEncoding.EncodeToString(sum[:])

	conn, rw, err := hj.Hijack()
	if err != nil {
		return nil, nil, err
	}

	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + acceptVal + "\r\n\r\n"
	if _, err := rw.WriteString(resp); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	if err := rw.Flush(); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	return conn, rw, nil
}

// readWebSocketFrame reads one RFC 6455 client-to-server frame (unmasking payload in place).
func readWebSocketFrame(r io.Reader) (opcode byte, payload []byte, err error) {
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	opcode = hdr[0] & 0x0F
	masked := (hdr[1] & 0x80) != 0
	length := uint64(hdr[1] & 0x7F)

	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	if length > 1024*1024 {
		return 0, nil, errors.New("webdj: frame exceeds 1 MiB limit")
	}

	var maskKey [4]byte
	if masked {
		if _, err := io.ReadFull(r, maskKey[:]); err != nil {
			return 0, nil, err
		}
	}

	payload = make([]byte, length)
	if length > 0 {
		if _, err := io.ReadFull(r, payload); err != nil {
			return 0, nil, err
		}
		if masked {
			for i := range payload {
				payload[i] ^= maskKey[i%4]
			}
		}
	}
	return opcode, payload, nil
}

func writeWebSocketControlFrame(w io.Writer, opcode byte, payload []byte) error {
	if len(payload) > 125 {
		payload = payload[:125]
	}
	frame := make([]byte, 2+len(payload))
	frame[0] = 0x80 | (opcode & 0x0F) // FIN=1
	frame[1] = byte(len(payload))
	copy(frame[2:], payload)
	_, err := w.Write(frame)
	return err
}

// RelayBrowserWebDJ upgrades an authenticated browser WebDJ connection to RFC 6455 WebSocket
// and bridges incoming 48 kHz 16-bit stereo PCM frames directly into the station's loopback
// `LiveDjBridge` (`SOURCE /webdj.wav ICE/1.0`) for preroll, equal-power crossfade takeover,
// open broadcast DSP, and optional live MP3 recording.
func RelayBrowserWebDJ(
	w http.ResponseWriter,
	r *http.Request,
	djLoopbackAddr string,
	djUsername string,
	djPassword string,
	showTitle string,
) error {
	djConn, err := net.DialTimeout("tcp", djLoopbackAddr, 3*time.Second)
	if err != nil {
		return fmt.Errorf("connect station live DJ ingress (%s): %w", djLoopbackAddr, err)
	}
	defer djConn.Close()

	basicAuth := base64.StdEncoding.EncodeToString([]byte(djUsername + ":" + djPassword))
	cleanTitle := strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' {
			return ' '
		}
		return r
	}, strings.TrimSpace(showTitle))
	if cleanTitle == "" {
		cleanTitle = "Live Browser WebDJ"
	}

	sourceReq := fmt.Sprintf(
		"SOURCE /webdj.wav ICE/1.0\r\nAuthorization: Basic %s\r\nContent-Type: audio/wav\r\nice-name: %s\r\n\r\n",
		basicAuth, cleanTitle,
	)
	if _, err := io.WriteString(djConn, sourceReq); err != nil {
		return fmt.Errorf("send live DJ SOURCE handshake: %w", err)
	}

	// Read 1-line HTTP/1.0 200 OK response from shostakovich-engine LiveDjBridge
	_ = djConn.SetReadDeadline(time.Now().Add(3 * time.Second))
	djReader := bufio.NewReader(djConn)
	statusLine, err := djReader.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "200") {
		return fmt.Errorf("live DJ ingress rejected session (%s)", strings.TrimSpace(statusLine))
	}
	for {
		line, err := djReader.ReadString('\n')
		if err != nil || line == "\r\n" || line == "\n" {
			break
		}
	}
	_ = djConn.SetReadDeadline(time.Time{})

	wsConn, wsRW, err := upgradeWebSocket(w, r)
	if err != nil {
		return err
	}
	defer wsConn.Close()

	if _, err := djConn.Write(buildStreamingWavHeader48kStereo()); err != nil {
		return err
	}

	for {
		_ = wsConn.SetReadDeadline(time.Now().Add(30 * time.Second))
		op, payload, err := readWebSocketFrame(wsRW)
		if err != nil {
			return nil
		}
		switch op {
		case 0x2, 0x0: // Binary PCM audio frame or continuation
			if len(payload) > 0 {
				if _, wErr := djConn.Write(payload); wErr != nil {
					return nil
				}
			}
		case 0x8: // Close
			_ = writeWebSocketControlFrame(wsRW, 0x8, nil)
			_ = wsRW.Flush()
			return nil
		case 0x9: // Ping -> Pong
			_ = writeWebSocketControlFrame(wsRW, 0xA, payload)
			_ = wsRW.Flush()
		}
	}
}
