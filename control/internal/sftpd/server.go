// SPDX-License-Identifier: GPL-3.0-only

// Package sftpd embeds a unified-account SSH/SFTP server inside shostakovich-control
// for bulk Artist -> Album -> Track file management.
//
// Unlike AzuraCast (which forces operators to create separate per-station SFTP user
// accounts), Shostakovich authenticates regular Shostakovich users directly (`email` +
// normal password or SSH public key on their user profile) whenever their per-user
// `can_use_sftp` toggle ("Allow file operations via SFTP") is enabled, presenting a
// virtual multi-station directory tree (`/<station_slug>/Artist/Album/Track`) scoped
// strictly to the stations that user is permitted to manage.
package sftpd

import (
	"bytes"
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
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// StationMount maps one station slug into the user's virtual SFTP root (`/<StationSlug>/...`).
type StationMount struct {
	StationSlug string
	RootDir     string
	ReadOnly    bool
}

// SessionGrant describes the stations accessible to an authenticated Shostakovich user over SFTP.
// If PinnedStation is non-empty (e.g. when logging in via optional `<station>:<email>` shortcut),
// `/` maps directly to that single station; otherwise `/` is a virtual directory listing each
// station in `Mounts` as `/<station_slug>/`.
type SessionGrant struct {
	Email         string
	PinnedStation string
	Mounts        map[string]StationMount
}

// PasswordAuthenticator authenticates an SFTP login by normal user email (or optional
// `<station>:<email>`) and normal Shostakovich password, enforcing `user.CanUseSFTP`.
type PasswordAuthenticator func(loginUser, password string) (*SessionGrant, error)

// PublicKeyAuthenticator authenticates an SFTP login by normal user email (or optional
// `<station>:<email>`) and SSH public key attached to their user profile, enforcing `user.CanUseSFTP`.
type PublicKeyAuthenticator func(loginUser string, pubKey ssh.PublicKey) (*SessionGrant, error)

// MutationHook is invoked whenever an SFTP session finishes uploading, renaming,
// or deleting media inside a station's root so an immediate library & BS.1770 scan is queued.
type MutationHook func(stationSlug string)

// Server runs an embedded SSH-2 SFTP-only subsystem listener (no shell, no exec, no port forwarding).
type Server struct {
	hostSigner   ssh.Signer
	hostAuthLine string
	passAuth     PasswordAuthenticator
	pubKeyAuth   PublicKeyAuthenticator
	onMutation   MutationHook

	mu           sync.Mutex
	listener     net.Listener
	failedByHost map[string]failWindow

	// handshakeTimeout bounds the SSH handshake and authentication; zero
	// means the package default.
	handshakeTimeout time.Duration
}

type failWindow struct {
	count       int
	blockedTill time.Time
	lastFail    time.Time
}

// Brute-force throttling and handshake limits.
const (
	maxPasswordFailures = 8                // failures before a host is blocked
	blockDuration       = 2 * time.Minute  // how long a host stays blocked
	failureMemory       = 15 * time.Minute // failures older than this are forgotten
	maxTrackedHosts     = 10_000           // bound on failedByHost
	handshakeTimeout    = 30 * time.Second // SSH handshake + authentication deadline
)

// NewUnifiedServer loads or generates the persistent Ed25519 SSH host key in `hostKeyPath`
// and prepares the unified-account SFTP server with password + public-key auth and brute-force throttling.
func NewUnifiedServer(
	hostKeyPath string,
	passAuth PasswordAuthenticator,
	pubKeyAuth PublicKeyAuthenticator,
	onMutation MutationHook,
) (*Server, error) {
	signer, err := loadOrCreateEd25519HostKey(hostKeyPath)
	if err != nil {
		return nil, err
	}
	authLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
	return &Server{
		hostSigner:   signer,
		hostAuthLine: authLine,
		passAuth:     passAuth,
		pubKeyAuth:   pubKeyAuth,
		onMutation:   onMutation,
		failedByHost: make(map[string]failWindow),
	}, nil
}

// SplitOptionalStationLogin parses either a direct email login (`anne@skydancer.net` ->
// station="", email="anne@skydancer.net") or an optional `<station_slug>:<email>` shortcut.
func SplitOptionalStationLogin(login string) (stationSlug, email string) {
	login = strings.TrimSpace(login)
	if idx := strings.IndexByte(login, ':'); idx > 0 && idx < len(login)-1 {
		return strings.ToLower(strings.TrimSpace(login[:idx])), strings.TrimSpace(login[idx+1:])
	}
	return "", login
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

// ServeListener accepts SSH/SFTP connections on `ln` until ctx is cancelled.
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

func (s *Server) isRateLimited(remoteHost string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, ok := s.failedByHost[remoteHost]
	if !ok {
		return false
	}
	now := time.Now()
	if w.count >= maxPasswordFailures {
		if now.Before(w.blockedTill) {
			return true
		}
		delete(s.failedByHost, remoteHost)
		return false
	}
	if now.Sub(w.lastFail) > failureMemory {
		delete(s.failedByHost, remoteHost)
	}
	return false
}

// recordPasswordFailure counts a failed password attempt for remoteHost.
// Public-key misses are not counted: clients routinely offer several keys,
// and a key cannot be guessed the way a password can.
func (s *Server) recordPasswordFailure(remoteHost string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if len(s.failedByHost) >= maxTrackedHosts {
		s.pruneLocked(now)
	}
	w := s.failedByHost[remoteHost]
	if now.Sub(w.lastFail) > failureMemory && w.count < maxPasswordFailures {
		w = failWindow{}
	}
	w.count++
	w.lastFail = now
	if w.count >= maxPasswordFailures {
		w.blockedTill = now.Add(blockDuration)
	}
	if _, tracked := s.failedByHost[remoteHost]; tracked || len(s.failedByHost) < maxTrackedHosts {
		s.failedByHost[remoteHost] = w
	}
}

// recordSuccess clears remoteHost's failures. Called only once the SSH
// handshake has fully completed, never from inside an auth callback (a
// public-key query without a signature also reaches the callback).
func (s *Server) recordSuccess(remoteHost string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.failedByHost, remoteHost)
}

// pruneLocked drops expired blocks and forgotten failures.
func (s *Server) pruneLocked(now time.Time) {
	for host, w := range s.failedByHost {
		if (w.count >= maxPasswordFailures && now.After(w.blockedTill)) ||
			(w.count < maxPasswordFailures && now.Sub(w.lastFail) > failureMemory) {
			delete(s.failedByHost, host)
		}
	}
}

const grantExtension = "shostakovich-grant"

func (s *Server) handleConn(rawConn net.Conn) {
	defer rawConn.Close()

	remoteHost, _, _ := net.SplitHostPort(rawConn.RemoteAddr().String())
	if s.isRateLimited(remoteHost) {
		return
	}

	// Grants are keyed by an opaque id carried in ssh.Permissions, so the
	// session uses exactly the identity that completed authentication, not
	// whatever a callback saw last (e.g. an unsigned public-key query).
	var (
		grantsMu sync.Mutex
		grants   = map[string]*SessionGrant{}
		nextID   int
	)
	remember := func(g *SessionGrant) *ssh.Permissions {
		grantsMu.Lock()
		defer grantsMu.Unlock()
		nextID++
		id := fmt.Sprintf("%d", nextID)
		grants[id] = g
		return &ssh.Permissions{Extensions: map[string]string{grantExtension: id}}
	}

	sshCfg := &ssh.ServerConfig{
		MaxAuthTries: 4,
		PasswordCallback: func(c ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if s.passAuth == nil || s.isRateLimited(remoteHost) {
				return nil, errors.New("sftpd: password authentication unavailable")
			}
			res, err := s.passAuth(c.User(), string(pass))
			if err != nil {
				s.recordPasswordFailure(remoteHost)
				return nil, err
			}
			return remember(res), nil
		},
	}
	if s.pubKeyAuth != nil {
		sshCfg.PublicKeyCallback = func(c ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if s.isRateLimited(remoteHost) {
				return nil, errors.New("sftpd: rate limited")
			}
			res, err := s.pubKeyAuth(c.User(), key)
			if err != nil {
				return nil, err
			}
			return remember(res), nil
		}
	}
	sshCfg.AddHostKey(s.hostSigner)

	// A client that connects and then stalls must not hold a goroutine and
	// socket forever: the whole handshake, authentication included, has a
	// deadline. It is cleared once the session is established.
	hsTimeout := s.handshakeTimeout
	if hsTimeout <= 0 {
		hsTimeout = handshakeTimeout
	}
	_ = rawConn.SetDeadline(time.Now().Add(hsTimeout))
	sshConn, chans, reqs, err := ssh.NewServerConn(rawConn, sshCfg)
	if err != nil {
		return
	}
	defer sshConn.Close()
	_ = rawConn.SetDeadline(time.Time{})

	var granted *SessionGrant
	if sshConn.Permissions != nil {
		grantsMu.Lock()
		granted = grants[sshConn.Permissions.Extensions[grantExtension]]
		grantsMu.Unlock()
	}
	if granted == nil {
		return
	}
	s.recordSuccess(remoteHost)
	go ssh.DiscardRequests(reqs)

	fsHandler := newVirtualHandler(*granted, s.onMutation)
	handlers := sftp.Handlers{
		FileGet:  fsHandler,
		FilePut:  fsHandler,
		FileCmd:  fsHandler,
		FileList: fsHandler,
	}

	for newChan := range chans {
		// Reject tcpip-forward, direct-tcpip, x11, etc. — ONLY session channel for SFTP subsystem is allowed.
		if newChan.ChannelType() != "session" {
			_ = newChan.Reject(ssh.UnknownChannelType, "only sftp session channels permitted")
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
			// Strictly reject "shell", "exec", "pty-req" — ONLY subsystem "sftp" is accepted!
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

	select {
	case <-sftpStarted:
	case <-time.After(10 * time.Second):
		return
	}

	reqSrv := sftp.NewRequestServer(channel, handlers)
	if err := reqSrv.Serve(); errors.Is(err, io.EOF) {
		_ = reqSrv.Close()
	}
}

type virtualHandler struct {
	pinnedStation string
	mounts        map[string]StationMount
	onMutation    MutationHook
}

func newVirtualHandler(grant SessionGrant, onMutation MutationHook) *virtualHandler {
	cleanMounts := make(map[string]StationMount, len(grant.Mounts))
	for k, m := range grant.Mounts {
		m.RootDir = filepath.Clean(m.RootDir)
		cleanMounts[strings.ToLower(k)] = m
	}
	return &virtualHandler{
		pinnedStation: strings.ToLower(strings.TrimSpace(grant.PinnedStation)),
		mounts:        cleanMounts,
		onMutation:    onMutation,
	}
}

type resolvedTarget struct {
	isVirtualRoot bool
	mount         StationMount
	realPath      string
}

func (h *virtualHandler) resolve(virtualPath string) (resolvedTarget, error) {
	slashPath := "/" + strings.TrimLeft(strings.ReplaceAll(virtualPath, "\\", "/"), "/")
	cleanSlash := filepath.ToSlash(filepath.Clean(filepath.FromSlash(slashPath)))
	if cleanSlash == "." {
		cleanSlash = "/"
	}

	if h.pinnedStation != "" {
		m, ok := h.mounts[h.pinnedStation]
		if !ok {
			return resolvedTarget{}, sftp.ErrSSHFxPermissionDenied
		}
		realPath, err := confineInsideRoot(m.RootDir, cleanSlash)
		if err != nil {
			return resolvedTarget{}, err
		}
		return resolvedTarget{mount: m, realPath: realPath}, nil
	}

	if cleanSlash == "/" {
		return resolvedTarget{isVirtualRoot: true}, nil
	}

	trimmed := strings.TrimPrefix(cleanSlash, "/")
	var slug, subRel string
	if idx := strings.IndexByte(trimmed, '/'); idx >= 0 {
		slug = strings.ToLower(trimmed[:idx])
		subRel = trimmed[idx:]
	} else {
		slug = strings.ToLower(trimmed)
		subRel = "/"
	}

	m, ok := h.mounts[slug]
	if !ok {
		return resolvedTarget{}, sftp.ErrSSHFxNoSuchFile
	}
	realPath, err := confineInsideRoot(m.RootDir, subRel)
	if err != nil {
		return resolvedTarget{}, err
	}
	return resolvedTarget{mount: m, realPath: realPath}, nil
}

func confineInsideRoot(rootDir string, relSlash string) (string, error) {
	candidate := filepath.Clean(filepath.Join(rootDir, filepath.FromSlash(relSlash)))
	if candidate != rootDir && !strings.HasPrefix(candidate, rootDir+string(os.PathSeparator)) {
		return "", sftp.ErrSSHFxPermissionDenied
	}
	if strings.EqualFold(filepath.Base(candidate), ".shostakovich-sentinel") {
		return "", sftp.ErrSSHFxPermissionDenied
	}

	realRoot, err := filepath.EvalSymlinks(rootDir)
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

func (h *virtualHandler) Fileread(r *sftp.Request) (io.ReaderAt, error) {
	t, err := h.resolve(r.Filepath)
	if err != nil {
		return nil, err
	}
	if t.isVirtualRoot {
		return nil, sftp.ErrSSHFxPermissionDenied
	}
	return os.Open(t.realPath)
}

func (h *virtualHandler) Filewrite(r *sftp.Request) (io.WriterAt, error) {
	t, err := h.resolve(r.Filepath)
	if err != nil {
		return nil, err
	}
	if t.isVirtualRoot || t.mount.ReadOnly {
		return nil, sftp.ErrSSHFxPermissionDenied
	}
	if err := os.MkdirAll(filepath.Dir(t.realPath), 0o750); err != nil {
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
	f, err := os.OpenFile(t.realPath, flags, 0o640)
	if err != nil {
		return nil, err
	}
	return &notifyingFileWriter{
		File:        f,
		stationSlug: t.mount.StationSlug,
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

func (h *virtualHandler) Filecmd(r *sftp.Request) error {
	t, err := h.resolve(r.Filepath)
	if err != nil {
		return err
	}
	if t.isVirtualRoot || t.mount.ReadOnly {
		return sftp.ErrSSHFxPermissionDenied
	}

	switch r.Method {
	case "Setstat":
		return nil
	case "Mkdir":
		return os.MkdirAll(t.realPath, 0o750)
	case "Rmdir", "Remove":
		if t.realPath == t.mount.RootDir {
			return sftp.ErrSSHFxPermissionDenied
		}
		if err := os.Remove(t.realPath); err != nil {
			return err
		}
		if h.onMutation != nil {
			h.onMutation(t.mount.StationSlug)
		}
		return nil
	case "Rename":
		dst, err := h.resolve(r.Target)
		if err != nil {
			return err
		}
		if dst.isVirtualRoot || dst.mount.ReadOnly || dst.mount.StationSlug != t.mount.StationSlug {
			return sftp.ErrSSHFxPermissionDenied
		}
		if t.realPath == t.mount.RootDir || dst.realPath == dst.mount.RootDir {
			return sftp.ErrSSHFxPermissionDenied
		}
		if err := os.MkdirAll(filepath.Dir(dst.realPath), 0o750); err != nil {
			return err
		}
		if err := os.Rename(t.realPath, dst.realPath); err != nil {
			return err
		}
		if h.onMutation != nil {
			h.onMutation(t.mount.StationSlug)
		}
		return nil
	case "Symlink":
		return sftp.ErrSSHFxPermissionDenied
	default:
		return sftp.ErrSSHFxOpUnsupported
	}
}

type virtualDirInfo struct {
	name    string
	modTime time.Time
}

func (v virtualDirInfo) Name() string       { return v.name }
func (v virtualDirInfo) Size() int64        { return 0 }
func (v virtualDirInfo) Mode() os.FileMode  { return os.ModeDir | 0o755 }
func (v virtualDirInfo) ModTime() time.Time { return v.modTime }
func (v virtualDirInfo) IsDir() bool        { return true }
func (v virtualDirInfo) Sys() any           { return nil }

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

func (h *virtualHandler) Filelist(r *sftp.Request) (sftp.ListerAt, error) {
	t, err := h.resolve(r.Filepath)
	if err != nil {
		return nil, err
	}

	if t.isVirtualRoot {
		now := time.Now().UTC()
		switch r.Method {
		case "Stat", "Lstat":
			return listerAt{virtualDirInfo{name: "/", modTime: now}}, nil
		case "List":
			slugs := make([]string, 0, len(h.mounts))
			for slug := range h.mounts {
				slugs = append(slugs, slug)
			}
			sort.Strings(slugs)
			infos := make([]os.FileInfo, 0, len(slugs))
			for _, slug := range slugs {
				mtime := now
				if st, err := os.Stat(h.mounts[slug].RootDir); err == nil {
					mtime = st.ModTime()
				}
				infos = append(infos, virtualDirInfo{name: slug, modTime: mtime})
			}
			return listerAt(infos), nil
		default:
			return nil, sftp.ErrSSHFxOpUnsupported
		}
	}

	switch r.Method {
	case "List":
		entries, err := os.ReadDir(t.realPath)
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
		info, err := os.Lstat(t.realPath)
		if err != nil {
			return nil, err
		}
		return listerAt{info}, nil

	default:
		return nil, sftp.ErrSSHFxOpUnsupported
	}
}

// PublicKeysEqual compares an incoming SSH public key against an authorized_keys line.
func PublicKeysEqual(candidate ssh.PublicKey, authorizedKeyLine string) bool {
	parsed, _, _, _, err := ssh.ParseAuthorizedKey([]byte(strings.TrimSpace(authorizedKeyLine)))
	if err != nil {
		return false
	}
	return bytes.Equal(candidate.Marshal(), parsed.Marshal())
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
