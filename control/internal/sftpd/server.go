// SPDX-License-Identifier: GPL-3.0-only

// Package sftpd embeds a station-scoped SSH/SFTP server inside shostakovich-control
// for bulk Artist -> Album -> Track management without requiring OS-level shell
// accounts inside the FreeBSD jail or Linux chroot.
package sftpd

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// AuthResult describes the chrooted station root granted after SSH authentication.
type AuthResult struct {
	StationSlug string
	RootDir     string
	ReadOnly    bool
}

// Authenticator validates an SSH login (`<station_slug>:<email>` + password) and
// returns the isolated filesystem root for that station.
type Authenticator func(stationSlug, email, password string) (*AuthResult, error)

// MutationHook is invoked whenever an SFTP session finishes uploading, renaming,
// or deleting media inside a station's root so an immediate library scan can be queued.
type MutationHook func(stationSlug string)

// Server runs an embedded SSH2 SFTP subsystem listener.
type Server struct {
	hostSigner   ssh.Signer
	hostAuthLine string
	auth         Authenticator
	onMutation   MutationHook

	mu       sync.Mutex
	listener net.Listener
}

// NewServer loads or generates the persistent Ed25519 SSH host key in `hostKeyPath`
// and prepares the embedded SFTP server.
func NewServer(hostKeyPath string, auth Authenticator, onMutation MutationHook) (*Server, error) {
	signer, err := loadOrCreateEd25519HostKey(hostKeyPath)
	if err != nil {
		return nil, err
	}
	authLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
	return &Server{
		hostSigner:   signer,
		hostAuthLine: authLine,
		auth:         auth,
		onMutation:   onMutation,
	}, nil
}

// HostAuthorizedKeyLine returns the public `ssh-ed25519 ...` line for client verification.
func (s *Server) HostAuthorizedKeyLine() string {
	return s.hostAuthLine
}

// ListenAndServe binds `listenAddr` (e.g. `127.0.0.1:2022` or `:2022`) and serves SFTP until ctx is cancelled.
func (s *Server) ListenAndServe(ctx context.Context, listenAddr string) error {
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return err
	}
	return s.ServeListener(ctx, ln)
}

// ServeListener accepts SSH/SFTP connections on `ln` until ctx is cancelled or Close is called.
func (s *Server) ServeListener(ctx context.Context, ln net.Listener) error {
	s.mu.Lock()
	s.listener = ln
	s.mu.Unlock()

	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			continue
		}
		go s.handleConn(conn)
	}
}

func (s *Server) handleConn(rawConn net.Conn) {
	defer rawConn.Close()

	var granted *AuthResult
	sshCfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			slug, email, ok := splitStationLogin(c.User())
			if !ok {
				return nil, errors.New("sftpd: username must be <station_slug>:<email>")
			}
			res, err := s.auth(slug, email, string(pass))
			if err != nil {
				return nil, err
			}
			granted = res
			return &ssh.Permissions{}, nil
		},
	}
	sshCfg.AddHostKey(s.hostSigner)

	sshConn, chans, reqs, err := ssh.NewServerConn(rawConn, sshCfg)
	if err != nil || granted == nil {
		return
	}
	defer sshConn.Close()
	go ssh.DiscardRequests(reqs)

	fsHandler := &chrootHandler{
		stationSlug: granted.StationSlug,
		rootDir:     filepath.Clean(granted.RootDir),
		readOnly:    granted.ReadOnly,
		onMutation:  s.onMutation,
	}
	handlers := sftp.Handlers{
		FileGet:  fsHandler,
		FilePut:  fsHandler,
		FileCmd:  fsHandler,
		FileList: fsHandler,
	}

	for newChan := range chans {
		if newChan.ChannelType() != "session" {
			_ = newChan.Reject(ssh.UnknownChannelType, "only session channels permitted")
			continue
		}
		channel, requests, err := newChan.Accept()
		if err != nil {
			continue
		}
		go s.serveSessionChannel(channel, requests, handlers)
	}
}

func (s *Server) serveSessionChannel(channel ssh.Channel, requests <-chan *ssh.Request, handlers sftp.Handlers) {
	defer channel.Close()

	sftpStarted := make(chan struct{})
	var once sync.Once

	go func() {
		for req := range requests {
			accepted := false
			if req.Type == "subsystem" && len(req.Payload) >= 4 && string(req.Payload[4:]) == "sftp" {
				accepted = true
				once.Do(func() { close(sftpStarted) })
			}
			if req.WantReply {
				_ = req.Reply(accepted, nil)
			}
		}
	}()

	<-sftpStarted
	reqSrv := sftp.NewRequestServer(channel, handlers)
	if err := reqSrv.Serve(); errors.Is(err, io.EOF) {
		_ = reqSrv.Close()
	}
}

// splitStationLogin parses `<station_slug>:<email>` (e.g. `classical:anne@skydancer.net`).
func splitStationLogin(user string) (stationSlug, email string, ok bool) {
	idx := strings.IndexByte(user, ':')
	if idx <= 0 || idx >= len(user)-1 {
		return "", "", false
	}
	slug := strings.TrimSpace(user[:idx])
	em := strings.TrimSpace(user[idx+1:])
	if slug == "" || em == "" {
		return "", "", false
	}
	return slug, em, true
}

type chrootHandler struct {
	stationSlug string
	rootDir     string
	readOnly    bool
	onMutation  MutationHook
}

// resolve strictly confines virtual SFTP paths inside h.rootDir and rejects symlinks
// escaping outside h.rootDir.
func (h *chrootHandler) resolve(virtualPath string) (string, error) {
	cleanVirt := filepath.FromSlash("/" + strings.TrimLeft(strings.ReplaceAll(virtualPath, "\\", "/"), "/"))
	candidate := filepath.Clean(filepath.Join(h.rootDir, cleanVirt))
	if candidate != h.rootDir && !strings.HasPrefix(candidate, h.rootDir+string(os.PathSeparator)) {
		return "", sftp.ErrSSHFxPermissionDenied
	}

	// Prevent hidden mount-sentinel tampering over SFTP
	if strings.EqualFold(filepath.Base(candidate), ".shostakovich-sentinel") {
		return "", sftp.ErrSSHFxPermissionDenied
	}

	// Verify existing ancestor path does not traverse symlinks outside h.rootDir
	realRoot, err := filepath.EvalSymlinks(h.rootDir)
	if err != nil {
		return "", sftp.ErrSSHFxFailure
	}
	checkDir := candidate
	if _, statErr := os.Lstat(checkDir); statErr != nil {
		checkDir = filepath.Dir(candidate)
	}
	if realCheck, err := filepath.EvalSymlinks(checkDir); err == nil {
		if realCheck != realRoot && !strings.HasPrefix(realCheck, realRoot+string(os.PathSeparator)) {
			return "", sftp.ErrSSHFxPermissionDenied
		}
	}
	return candidate, nil
}

func (h *chrootHandler) Fileread(r *sftp.Request) (io.ReaderAt, error) {
	realPath, err := h.resolve(r.Filepath)
	if err != nil {
		return nil, err
	}
	return os.Open(realPath)
}

func (h *chrootHandler) Filewrite(r *sftp.Request) (io.WriterAt, error) {
	if h.readOnly {
		return nil, sftp.ErrSSHFxPermissionDenied
	}
	realPath, err := h.resolve(r.Filepath)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(realPath), 0o750); err != nil {
		return nil, err
	}
	flags := os.O_WRONLY | os.O_CREATE
	pflags := r.Pflags()
	if pflags.Trunc {
		flags |= os.O_TRUNC
	}
	if pflags.Excl {
		flags |= os.O_EXCL
	}
	f, err := os.OpenFile(realPath, flags, 0o640)
	if err != nil {
		return nil, err
	}
	return &notifyingFileWriter{
		File:        f,
		stationSlug: h.stationSlug,
		onMutation:  h.onMutation,
	}, nil
}

type notifyingFileWriter struct {
	*os.File
	stationSlug string
	onMutation  MutationHook
}

func (w *notifyingFileWriter) Close() error {
	err := w.File.Close()
	if err == nil && w.onMutation != nil {
		w.onMutation(w.stationSlug)
	}
	return err
}

func (h *chrootHandler) Filecmd(r *sftp.Request) error {
	if h.readOnly {
		return sftp.ErrSSHFxPermissionDenied
	}
	realPath, err := h.resolve(r.Filepath)
	if err != nil {
		return err
	}

	switch r.Method {
	case "Setstat":
		return nil
	case "Mkdir":
		return os.MkdirAll(realPath, 0o750)
	case "Rmdir", "Remove":
		if realPath == h.rootDir {
			return sftp.ErrSSHFxPermissionDenied
		}
		if err := os.Remove(realPath); err != nil {
			return err
		}
		if h.onMutation != nil {
			h.onMutation(h.stationSlug)
		}
		return nil
	case "Rename":
		realTarget, err := h.resolve(r.Target)
		if err != nil {
			return err
		}
		if realPath == h.rootDir || realTarget == h.rootDir {
			return sftp.ErrSSHFxPermissionDenied
		}
		if err := os.MkdirAll(filepath.Dir(realTarget), 0o750); err != nil {
			return err
		}
		if err := os.Rename(realPath, realTarget); err != nil {
			return err
		}
		if h.onMutation != nil {
			h.onMutation(h.stationSlug)
		}
		return nil
	case "Symlink":
		// Symlinks over SFTP are strictly prohibited to prevent chroot escape.
		return sftp.ErrSSHFxPermissionDenied
	default:
		return sftp.ErrSSHFxOpUnsupported
	}
}

type listerAt []os.FileInfo

func (l listerAt) ListAt(ls []os.FileInfo, offset int64) (int, error) {
	if offset >= int64(len(l)) {
		return 0, io.EOF
	}
	n := copy(ls, l[offset:])
	if n < len(ls) {
		return n, io.EOF
	}
	return n, nil
}

func (h *chrootHandler) Filelist(r *sftp.Request) (sftp.ListerAt, error) {
	realPath, err := h.resolve(r.Filepath)
	if err != nil {
		return nil, err
	}

	switch r.Method {
	case "List":
		entries, err := os.ReadDir(realPath)
		if err != nil {
			return nil, err
		}
		infos := make([]os.FileInfo, 0, len(entries))
		for _, e := range entries {
			if strings.EqualFold(e.Name(), ".shostakovich-sentinel") {
				continue
			}
			if info, err := e.Info(); err == nil {
				infos = append(infos, info)
			}
		}
		return listerAt(infos), nil

	case "Stat", "Lstat":
		info, err := os.Lstat(realPath)
		if err != nil {
			return nil, err
		}
		return listerAt{info}, nil

	default:
		return nil, sftp.ErrSSHFxOpUnsupported
	}
}

func loadOrCreateEd25519HostKey(hostKeyPath string) (ssh.Signer, error) {
	if raw, err := os.ReadFile(hostKeyPath); err == nil {
		if signer, err := ssh.ParsePrivateKey(raw); err == nil {
			return signer, nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(hostKeyPath), 0o750); err != nil {
		return nil, err
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	pemBlock, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		return nil, err
	}
	pemBytes := pem.EncodeToMemory(pemBlock)
	if err := os.WriteFile(hostKeyPath, pemBytes, 0o600); err != nil {
		return nil, fmt.Errorf("persist sftp host key: %w", err)
	}
	return ssh.ParsePrivateKey(pemBytes)
}
