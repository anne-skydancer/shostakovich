// SPDX-License-Identifier: GPL-3.0-only

package sftpd

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// unsignableSigner presents a public key but cannot sign, so the client only
// sends the unsigned "would this key be acceptable?" query.
type unsignableSigner struct{ ssh.Signer }

func (unsignableSigner) Sign(io.Reader, []byte) (*ssh.Signature, error) {
	return nil, errors.New("no private key")
}

func newHardeningServer(t *testing.T, knownKey ssh.PublicKey) (*Server, string) {
	t.Helper()
	srv, err := NewUnifiedServer(
		filepath.Join(t.TempDir(), "host.pem"),
		func(user, pass string) (*SessionGrant, error) {
			if pass == "right-password" {
				return &SessionGrant{Email: user, Mounts: map[string]StationMount{}}, nil
			}
			return nil, errors.New("invalid credentials")
		},
		func(user string, key ssh.PublicKey) (*SessionGrant, error) {
			if knownKey != nil && string(key.Marshal()) == string(knownKey.Marshal()) {
				return &SessionGrant{Email: user, Mounts: map[string]StationMount{}}, nil
			}
			return nil, errors.New("unknown key")
		},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	srv.handshakeTimeout = 300 * time.Millisecond
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = srv.ServeListener(ctx, ln) }()
	return srv, ln.Addr().String()
}

func failures(srv *Server) int {
	srv.mu.Lock()
	defer srv.mu.Unlock()
	return srv.failedByHost["127.0.0.1"].count
}

func dial(addr string, auth ...ssh.AuthMethod) error {
	c, err := ssh.Dial("tcp", addr, &ssh.ClientConfig{
		User:            "anne@example.org",
		Auth:            auth,
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
	if err == nil {
		_ = c.Close()
	}
	return err
}

// Offering a known public key without proving possession used to count as a
// successful login and wipe the host's password failures, letting an
// attacker who knows a user's public key guess passwords without lockout.
func TestUnsignedPublicKeyQueryDoesNotResetLockout(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(priv)
	sshPub, _ := ssh.NewPublicKey(pub)
	srv, addr := newHardeningServer(t, sshPub)

	for range 3 {
		if dial(addr, ssh.Password("wrong")) == nil {
			t.Fatal("wrong password accepted")
		}
	}
	before := failures(srv)
	if before == 0 {
		t.Fatal("password failures were not counted")
	}

	// Known key offered, but the client cannot sign; then a wrong password.
	err := dial(addr,
		ssh.PublicKeys(unsignableSigner{signer}),
		ssh.Password("wrong"),
	)
	if err == nil {
		t.Fatal("login succeeded without a signature or the right password")
	}
	if got := failures(srv); got <= before {
		t.Fatalf("failures went from %d to %d: the unsigned key query reset the lockout", before, got)
	}

	// A real key login does clear the record.
	if err := dial(addr, ssh.PublicKeys(signer)); err != nil {
		t.Fatalf("signed key login failed: %v", err)
	}
	if got := failures(srv); got != 0 {
		t.Fatalf("failures after successful login = %d, want 0", got)
	}
}

func TestStalledClientIsDisconnectedAfterHandshakeTimeout(t *testing.T) {
	_, addr := newHardeningServer(t, nil)
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// Send nothing. The server writes its version banner and must then hang
	// up once the handshake deadline passes.
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	start := time.Now()
	if _, err := io.Copy(io.Discard, conn); err != nil {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			t.Fatal("server kept a stalled connection open past its handshake deadline")
		}
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("server closed after %s, want about 300ms", elapsed)
	}
}

func TestFailuresAreForgottenAndMapIsBounded(t *testing.T) {
	srv := &Server{failedByHost: map[string]failWindow{}}
	srv.recordPasswordFailure("198.51.100.1")
	srv.mu.Lock()
	w := srv.failedByHost["198.51.100.1"]
	w.lastFail = time.Now().Add(-2 * failureMemory)
	srv.failedByHost["198.51.100.1"] = w
	srv.mu.Unlock()
	if srv.isRateLimited("198.51.100.1") {
		t.Fatal("unexpected block")
	}
	srv.mu.Lock()
	_, still := srv.failedByHost["198.51.100.1"]
	srv.mu.Unlock()
	if still {
		t.Fatal("stale failure entry was not forgotten")
	}

	for i := range maxTrackedHosts + 500 {
		srv.recordPasswordFailure(net.IPv4(10, byte(i>>16), byte(i>>8), byte(i)).String())
	}
	srv.mu.Lock()
	n := len(srv.failedByHost)
	srv.mu.Unlock()
	if n > maxTrackedHosts {
		t.Fatalf("failedByHost grew to %d entries, cap is %d", n, maxTrackedHosts)
	}
}
