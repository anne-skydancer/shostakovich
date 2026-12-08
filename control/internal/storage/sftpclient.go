// SPDX-License-Identifier: GPL-3.0-only

package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"path"
	"strings"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// SFTPClient implements RemoteBackend over pure-Go SSH/SFTP (`golang.org/x/crypto/ssh` + `pkg/sftp`).
type SFTPClient struct {
	addr       string
	basePath   string
	sshConfig  *ssh.ClientConfig
}

func NewSFTPClient(cfg RemoteConfig) (*SFTPClient, error) {
	host := strings.TrimSpace(cfg.EndpointOrHost)
	if host == "" {
		return nil, errors.New("sftp: host is required")
	}
	port := cfg.Port
	if port <= 0 {
		port = 22
	}

	var authMethods []ssh.AuthMethod
	if strings.TrimSpace(cfg.PrivateKeyPEM) != "" {
		signer, err := ssh.ParsePrivateKey([]byte(cfg.PrivateKeyPEM))
		if err != nil {
			return nil, fmt.Errorf("sftp: parse private key: %w", err)
		}
		authMethods = append(authMethods, ssh.PublicKeys(signer))
	}
	if cfg.Password != "" {
		authMethods = append(authMethods, ssh.Password(cfg.Password))
	}
	if len(authMethods) == 0 {
		return nil, errors.New("sftp: password or private key required")
	}

	var hostKeyCb ssh.HostKeyCallback
	switch {
	case strings.TrimSpace(cfg.HostKeyAuthorizedLine) != "" && !cfg.AllowInsecureHostKey:
		pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(cfg.HostKeyAuthorizedLine))
		if err != nil {
			return nil, fmt.Errorf("sftp: invalid host_key_authorized_line: %w", err)
		}
		hostKeyCb = ssh.FixedHostKey(pub)
	case cfg.AllowInsecureHostKey:
		hostKeyCb = ssh.InsecureIgnoreHostKey()
	default:
		return nil, errors.New("sftp: provide host_key_authorized_line (e.g. ssh-ed25519 ...) or explicitly opt in to allow_insecure_host_key")
	}

	basePath := strings.TrimSpace(cfg.RemoteBasePath)
	if basePath == "" {
		basePath = "/"
	}

	return &SFTPClient{
		addr:     net.JoinHostPort(host, fmt.Sprintf("%d", port)),
		basePath: basePath,
		sshConfig: &ssh.ClientConfig{
			User:            cfg.Username,
			Auth:            authMethods,
			HostKeyCallback: hostKeyCb,
			Timeout:         10 * time.Second,
		},
	}, nil
}

func (s *SFTPClient) connect(ctx context.Context) (*ssh.Client, *sftp.Client, error) {
	var d net.Dialer
	rawConn, err := d.DialContext(ctx, "tcp", s.addr)
	if err != nil {
		return nil, nil, fmt.Errorf("sftp dial %s: %w", s.addr, err)
	}
	sshConn, chans, reqs, err := ssh.NewClientConn(rawConn, s.addr, s.sshConfig)
	if err != nil {
		_ = rawConn.Close()
		return nil, nil, fmt.Errorf("sftp ssh handshake %s: %w", s.addr, err)
	}
	sshClient := ssh.NewClient(sshConn, chans, reqs)
	sftpClient, err := sftp.NewClient(sshClient)
	if err != nil {
		_ = sshClient.Close()
		return nil, nil, fmt.Errorf("sftp subsystem open: %w", err)
	}
	return sshClient, sftpClient, nil
}

func (s *SFTPClient) VerifyConnection(ctx context.Context) error {
	sshCli, sftpCli, err := s.connect(ctx)
	if err != nil {
		return err
	}
	defer sshCli.Close()
	defer sftpCli.Close()

	_, err = sftpCli.Stat(s.basePath)
	return err
}

func (s *SFTPClient) ListFiles(ctx context.Context) ([]RemoteObject, error) {
	sshCli, sftpCli, err := s.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer sshCli.Close()
	defer sftpCli.Close()

	cleanBase := path.Clean(s.basePath)
	walker := sftpCli.Walk(cleanBase)
	var out []RemoteObject
	for walker.Step() {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if walker.Err() != nil {
			continue
		}
		st := walker.Stat()
		if st == nil || st.IsDir() {
			continue
		}
		full := path.Clean(walker.Path())
		rel := strings.TrimLeft(strings.TrimPrefix(full, cleanBase), "/")
		if rel == "" {
			continue
		}
		out = append(out, RemoteObject{
			RelativePath: rel,
			SizeBytes:    st.Size(),
			ModTime:      st.ModTime(),
		})
	}
	return out, nil
}

func (s *SFTPClient) Download(ctx context.Context, remoteRelPath string, dst io.Writer) (int64, error) {
	sshCli, sftpCli, err := s.connect(ctx)
	if err != nil {
		return 0, err
	}
	defer sshCli.Close()
	defer sftpCli.Close()

	target := path.Join(s.basePath, strings.TrimLeft(strings.ReplaceAll(remoteRelPath, "\\", "/"), "/"))
	f, err := sftpCli.Open(target)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	return io.Copy(dst, f)
}

func (s *SFTPClient) Upload(ctx context.Context, remoteRelPath string, src io.Reader) error {
	sshCli, sftpCli, err := s.connect(ctx)
	if err != nil {
		return err
	}
	defer sshCli.Close()
	defer sftpCli.Close()

	cleanRel := strings.TrimLeft(strings.ReplaceAll(remoteRelPath, "\\", "/"), "/")
	target := path.Join(s.basePath, cleanRel)
	if dir := path.Dir(target); dir != "." && dir != "/" {
		if err := sftpCli.MkdirAll(dir); err != nil {
			return fmt.Errorf("sftp mkdirall %s: %w", dir, err)
		}
	}
	f, err := sftpCli.Create(target)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(f, src)
	closeErr := f.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}
