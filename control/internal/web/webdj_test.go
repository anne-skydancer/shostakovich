// SPDX-License-Identifier: GPL-3.0-only

package web

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRelayBrowserWebDJStreamsMaskedBinaryPCMIntoLoopbackDJPort(t *testing.T) {
	// 1. Mock loopback shostakovich-engine DJ listener verifying SOURCE handshake + WAV header + PCM bytes
	djLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer djLn.Close()

	receivedAudio := make(chan []byte, 1)
	go func() {
		conn, err := djLn.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		br := bufio.NewReader(conn)
		reqLine, _ := br.ReadString('\n')
		if !strings.HasPrefix(reqLine, "SOURCE /webdj.wav ICE/1.0") {
			return
		}
		for {
			l, err := br.ReadString('\n')
			if err != nil || l == "\r\n" {
				break
			}
		}
		_, _ = io.WriteString(conn, "HTTP/1.0 200 OK\r\n\r\n")
		body, _ := io.ReadAll(br)
		receivedAudio <- body
	}()

	// 2. HTTP test server invoking RelayBrowserWebDJ
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = RelayBrowserWebDJ(w, r, djLn.Addr().String(), "webdj_auto", "secret1234", "Live Studio Mic")
	}))
	defer srv.Close()

	// 3. Raw TCP client performing RFC 6455 WebSocket upgrade and sending a masked binary PCM frame
	wsAddr := strings.TrimPrefix(srv.URL, "http://")
	cli, err := net.Dial("tcp", wsAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()

	handshake := "GET /webdj HTTP/1.1\r\n" +
		"Host: " + wsAddr + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n" +
		"Sec-WebSocket-Version: 13\r\n\r\n"
	if _, err := io.WriteString(cli, handshake); err != nil {
		t.Fatal(err)
	}
	cliReader := bufio.NewReader(cli)
	status, _ := cliReader.ReadString('\n')
	if !strings.Contains(status, "101") {
		t.Fatalf("expected 101 Switching Protocols, got %q", status)
	}
	for {
		l, _ := cliReader.ReadString('\n')
		if l == "\r\n" || l == "" {
			break
		}
	}

	// Build masked RFC 6455 binary frame (opcode 0x2) carrying 8 bytes of stereo 16-bit PCM
	pcmPayload := []byte{0x10, 0x20, 0x30, 0x40, 0x50, 0x60, 0x70, 0x7F}
	maskKey := [4]byte{0xAA, 0xBB, 0xCC, 0xDD}
	var frame bytes.Buffer
	frame.WriteByte(0x82) // FIN=1, Binary=0x2
	frame.WriteByte(0x80 | byte(len(pcmPayload)))
	frame.Write(maskKey[:])
	for i, b := range pcmPayload {
		frame.WriteByte(b ^ maskKey[i%4])
	}
	// Follow with masked Close frame (opcode 0x8)
	frame.Write([]byte{0x88, 0x80, 1, 2, 3, 4})
	_, _ = cli.Write(frame.Bytes())

	got := <-receivedAudio
	// 44-byte WAV header ("RIFF"..."WAVEfmt "..."data") + 8-byte unmasked PCM payload = 52 bytes!
	if len(got) != 52 || string(got[0:4]) != "RIFF" || !bytes.Equal(got[44:], pcmPayload) {
		t.Fatalf("unexpected relayed WAV+PCM stream (len=%d): %x", len(got), binary.LittleEndian.Uint16(got[20:22]))
	}
}
