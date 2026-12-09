// SPDX-License-Identifier: GPL-3.0-only

package edge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/anne-skydancer/shostakovich/control/internal/fsutil"
)

// File names inside <runtime-dir>/nginx/ shared by the unprivileged control
// plane and the root-owned reload helper.
const (
	CandidateConfName = "shostakovich.conf" // rendered by shostakovich-control
	ReloadRequestName = "reload.request"    // touched by shostakovich-control after each render
	ReloadStatusName  = "reload.status"     // written by shostakovich-nginx-reload
)

// maxCandidateBytes bounds how much the root helper will read from a file
// that an unprivileged process controls.
const maxCandidateBytes = 1 << 20

// ReloadStatus is the outcome of the most recent reload attempt, published
// as JSON in reload.status for the control plane and the UI.
type ReloadStatus struct {
	OK          bool      `json:"ok"`
	Error       string    `json:"error,omitempty"`
	RequestedAt time.Time `json:"requested_at,omitempty"`
	CompletedAt time.Time `json:"completed_at"`
}

// RequestNginxReload asks the reload helper to install and reload the
// candidate config. Called by the control plane after every render; it
// never needs privileges.
func RequestNginxReload(runtimeDir string) error {
	stamp := []byte(time.Now().UTC().Format(time.RFC3339Nano) + "\n")
	return fsutil.WriteFileAtomic(filepath.Join(runtimeDir, "nginx", ReloadRequestName), stamp, 0o640, 0o750)
}

// ReadReloadStatus returns the helper's last published status, or nil when
// no reload has run yet (or the helper is not installed).
func ReadReloadStatus(runtimeDir string) *ReloadStatus {
	raw, err := os.ReadFile(filepath.Join(runtimeDir, "nginx", ReloadStatusName))
	if err != nil {
		return nil
	}
	var st ReloadStatus
	if json.Unmarshal(raw, &st) != nil {
		return nil
	}
	return &st
}

// ReloadWatcher runs as root. It polls reload.request in the runtime nginx
// folder and, whenever the request changes, copies the candidate config into
// the active include, runs nginx -t (rolling back on failure) and reloads
// nginx. It also runs once at start, so a reboot that wiped the runtime
// folder still leaves nginx with the last good config.
type ReloadWatcher struct {
	RuntimeDir  string        // e.g. /var/run/shostakovich
	ActivePath  string        // e.g. /usr/local/etc/nginx/conf.d/shostakovich.conf
	NginxBin    string        // e.g. /usr/local/sbin/nginx
	Interval    time.Duration // poll interval; default 1 s
	Logf        func(format string, args ...any)
	lastRequest string
}

func (w *ReloadWatcher) logf(format string, args ...any) {
	if w.Logf != nil {
		w.Logf(format, args...)
	}
}

func (w *ReloadWatcher) nginxDir() string { return filepath.Join(w.RuntimeDir, "nginx") }

// Run blocks until ctx is cancelled.
func (w *ReloadWatcher) Run(ctx context.Context) {
	if w.Interval <= 0 {
		w.Interval = time.Second
	}
	w.handle(ctx, true)
	t := time.NewTicker(w.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.handle(ctx, false)
		}
	}
}

func (w *ReloadWatcher) handle(ctx context.Context, initial bool) {
	req, _ := os.ReadFile(filepath.Join(w.nginxDir(), ReloadRequestName))
	reqStr := string(req)
	if !initial && reqStr == w.lastRequest {
		return
	}
	w.lastRequest = reqStr
	if _, err := os.Lstat(filepath.Join(w.nginxDir(), CandidateConfName)); errors.Is(err, os.ErrNotExist) {
		return // nothing rendered yet
	}

	status := ReloadStatus{CompletedAt: time.Now().UTC()}
	if t, err := time.Parse(time.RFC3339Nano, trimNewline(reqStr)); err == nil {
		status.RequestedAt = t
	}
	if err := w.installAndReload(ctx); err != nil {
		status.Error = err.Error()
		w.logf("nginx reload failed: %v", err)
	} else {
		status.OK = true
		w.logf("nginx reloaded")
	}
	status.CompletedAt = time.Now().UTC()
	raw, _ := json.MarshalIndent(status, "", "  ")
	if err := fsutil.WriteFileAtomic(filepath.Join(w.nginxDir(), ReloadStatusName), raw, 0o644, 0o750); err != nil {
		w.logf("write %s: %v", ReloadStatusName, err)
	}
}

func (w *ReloadWatcher) installAndReload(ctx context.Context) error {
	candidate, err := readRegularFileNoFollow(filepath.Join(w.nginxDir(), CandidateConfName), maxCandidateBytes)
	if err != nil {
		return err
	}
	// StageValidateAndReloadNginx reads its candidate from a path; hand it a
	// private copy so the unprivileged writer cannot swap the file between
	// our checks and its read.
	// Not named *.conf, so nginx's conf.d/*.conf include never picks it up.
	tmp, err := os.CreateTemp(filepath.Dir(w.ActivePath), ".shostakovich-candidate-*.tmp")
	if err != nil {
		return fmt.Errorf("stage candidate: %w", err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(candidate); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return StageValidateAndReloadNginx(ctx, tmp.Name(), w.ActivePath, w.NginxBin)
}

// readRegularFileNoFollow reads path only if it is a regular file (not a
// symlink, device or FIFO), confirming the opened file is the one that was
// checked. This stops an unprivileged writer from pointing the root helper
// at /etc/master.passwd or similar through a symlink.
func readRegularFileNoFollow(path string, limit int64) ([]byte, error) {
	before, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, fmt.Errorf("edge: %s is not a regular file", path)
	}
	if before.Size() > limit {
		return nil, fmt.Errorf("edge: %s exceeds %d bytes", path, limit)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	after, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(before, after) {
		return nil, fmt.Errorf("edge: %s changed while being opened", path)
	}
	return io.ReadAll(io.LimitReader(f, limit))
}

func trimNewline(s string) string {
	for len(s) > 0 && (s[len(s)-1] == '\n' || s[len(s)-1] == '\r') {
		s = s[:len(s)-1]
	}
	return s
}
