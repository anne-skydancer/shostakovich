// SPDX-License-Identifier: GPL-3.0-only

// Package runner implements the init-agnostic per-station process supervisor.
// It owns {icecast, shostakovich-engine} per station and pushes live snapshot
// updates over <station>/engine.sock so control-plane restarts never drop listeners.
package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/anne-skydancer/shostakovich/control/internal/ipc"
)

type Config struct {
	RuntimeDir string
	// StateDir holds per-station state that must survive a reboot (the
	// engine's crash-resume cursor). Empty keeps it in RuntimeDir.
	StateDir   string
	EngineBin  string
	IcecastBin string
}

// ResolveIcecastBin finds the Icecast executable. An explicit path is used
// as given. A bare name (or empty) is looked up on PATH, falling back from
// "icecast" (FreeBSD, Arch, Fedora) to "icecast2" (Debian, Ubuntu).
func ResolveIcecastBin(configured string) (string, error) {
	if configured != "" && filepath.Base(configured) != configured {
		return configured, nil
	}
	candidates := []string{"icecast", "icecast2"}
	if configured != "" && configured != "icecast" && configured != "icecast2" {
		candidates = []string{configured}
	}
	for _, name := range candidates {
		if p, err := exec.LookPath(name); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("runner: no Icecast executable found on PATH (tried %v); pass --icecast-bin", candidates)
}

type managedStation struct {
	slug        string
	stationDir  string
	lastSnapMod time.Time
	cancel      context.CancelFunc
	done        chan struct{}
}

type Supervisor struct {
	cfg      Config
	mu       sync.Mutex
	stations map[string]*managedStation
}

func NewSupervisor(cfg Config) *Supervisor {
	if cfg.EngineBin == "" {
		cfg.EngineBin = "shostakovich-engine"
	}
	if cfg.IcecastBin == "" || filepath.Base(cfg.IcecastBin) == cfg.IcecastBin {
		if p, err := ResolveIcecastBin(cfg.IcecastBin); err == nil {
			cfg.IcecastBin = p
			fmt.Fprintf(os.Stderr, "shostakovich-runner: using Icecast at %s\n", p)
		} else {
			fmt.Fprintf(os.Stderr, "shostakovich-runner: %v\n", err)
			if cfg.IcecastBin == "" {
				cfg.IcecastBin = "icecast"
			}
		}
	}
	return &Supervisor{
		cfg:      cfg,
		stations: make(map[string]*managedStation),
	}
}

// ReconcileOnce scans <RuntimeDir>/stations/*, spawns supervisors for newly
// materialized stations, and pushes live engine.apply_snapshot RPCs when
// snapshot.json changes on disk.
func (s *Supervisor) ReconcileOnce(parentCtx context.Context, spawnProcs bool) error {
	stationsRoot := filepath.Join(s.cfg.RuntimeDir, "stations")
	entries, err := os.ReadDir(stationsRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		slug := ent.Name()
		stDir := filepath.Join(stationsRoot, slug)
		snapPath := filepath.Join(stDir, "snapshot.json")
		icePath := filepath.Join(stDir, "icecast.xml")

		snapInfo, errSnap := os.Stat(snapPath)
		_, errIce := os.Stat(icePath)
		if errSnap != nil || errIce != nil {
			continue
		}

		existing, ok := s.stations[slug]
		if !ok {
			_ = os.MkdirAll(filepath.Join(stDir, "icecast-logs"), 0o750)
			_ = os.MkdirAll(filepath.Join(stDir, "icecast-web"), 0o755)
			_ = os.MkdirAll(filepath.Join(stDir, "icecast-admin"), 0o755)
			_ = os.MkdirAll(filepath.Join(stDir, "public"), 0o755)
			_ = os.MkdirAll(filepath.Join(stDir, "hls"), 0o755)

			stCtx, cancel := context.WithCancel(parentCtx)
			ms := &managedStation{
				slug:        slug,
				stationDir:  stDir,
				lastSnapMod: snapInfo.ModTime(),
				cancel:      cancel,
				done:        make(chan struct{}),
			}
			s.stations[slug] = ms
			if spawnProcs {
				go s.runStationWorkers(stCtx, ms)
			} else {
				close(ms.done)
			}
			continue
		}

		if snapInfo.ModTime().After(existing.lastSnapMod) {
			existing.lastSnapMod = snapInfo.ModTime()
			_ = PushSnapshotOverSocket(filepath.Join(stDir, "engine.sock"), snapPath)
		}
	}
	return nil
}

// Shutdown stops all supervised station processes cleanly.
func (s *Supervisor) Shutdown() {
	s.mu.Lock()
	list := make([]*managedStation, 0, len(s.stations))
	for _, ms := range s.stations {
		ms.cancel()
		list = append(list, ms)
	}
	s.mu.Unlock()

	for _, ms := range list {
		<-ms.done
	}
}

func (s *Supervisor) ActiveStationSlugs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.stations))
	for slug := range s.stations {
		out = append(out, slug)
	}
	return out
}

func (s *Supervisor) runStationWorkers(ctx context.Context, ms *managedStation) {
	defer close(ms.done)
	var wg sync.WaitGroup
	wg.Add(2)

	// 1. Loopback Icecast supervisor
	go func() {
		defer wg.Done()
		keepAliveLoop(ctx, s.cfg.IcecastBin, []string{"-c", filepath.Join(ms.stationDir, "icecast.xml")})
	}()

	// 2. Per-station Rust audio engine supervisor
	go func() {
		defer wg.Done()
		engineArgs := []string{
			"--station", ms.slug,
			"--runtime-dir", s.cfg.RuntimeDir,
			"--snapshot", filepath.Join(ms.stationDir, "snapshot.json"),
		}
		if s.cfg.StateDir != "" {
			engineArgs = append(engineArgs, "--state-dir", s.cfg.StateDir)
		}
		keepAliveLoop(ctx, s.cfg.EngineBin, engineArgs)
	}()

	wg.Wait()
}

// keepAliveLoop runs bin until ctx ends, restarting it when it exits. Every
// failure is logged with its cause, and restarts back off from 1.5 s to 60 s
// so a missing binary or a crash loop does not spin; the delay resets once a
// process has stayed up for five minutes.
func keepAliveLoop(ctx context.Context, bin string, args []string) {
	const (
		minBackoff = 1500 * time.Millisecond
		maxBackoff = 60 * time.Second
		stableRun  = 5 * time.Minute
	)
	backoff := minBackoff
	name := filepath.Base(bin)
	for {
		if ctx.Err() != nil {
			return
		}
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		started := time.Now()
		err := cmd.Run()
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) >= stableRun {
			backoff = minBackoff
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "shostakovich-runner: %s exited after %s: %v; restarting in %s\n",
				name, time.Since(started).Round(time.Millisecond), err, backoff)
		} else {
			fmt.Fprintf(os.Stderr, "shostakovich-runner: %s exited cleanly after %s; restarting in %s\n",
				name, time.Since(started).Round(time.Millisecond), backoff)
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

// CallEngineRPC sends a u32be-framed JSON-RPC 2.0 request over the station's
// Unix Domain Socket (`engine.sock`) and returns the raw JSON response frame.
func CallEngineRPC(sockPath string, method string, params any) (json.RawMessage, error) {
	reqPayload, err := json.Marshal(map[string]any{
		"jsonrpc":          "2.0",
		"protocol_version": ipc.ProtocolVersion,
		"method":           method,
		"params":           params,
		"id":               1,
	})
	if err != nil {
		return nil, err
	}

	conn, err := net.DialTimeout("unix", sockPath, 2*time.Second)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", sockPath, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))

	if err := ipc.WriteFrame(conn, reqPayload); err != nil {
		return nil, err
	}
	resp, err := ipc.ReadFrame(conn)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(resp), nil
}

// PushSnapshotOverSocket sends an engine.apply_snapshot JSON-RPC 2.0 command
// over the station's Unix Domain Socket using u32be framing.
func PushSnapshotOverSocket(sockPath, snapPath string) error {
	snapRaw, err := os.ReadFile(snapPath)
	if err != nil {
		return err
	}
	_, err = CallEngineRPC(sockPath, "engine.apply_snapshot", json.RawMessage(snapRaw))
	return err
}
