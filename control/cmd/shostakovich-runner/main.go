// SPDX-License-Identifier: GPL-3.0-only

// Command shostakovich-runner is the init-agnostic supervisor for per-station
// processes ({shostakovich-engine, icecast}). It works identically under
// FreeBSD rc.d, s6, dinit, OpenRC, systemd, and direct launch on WSL2.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/anne-skydancer/shostakovich/control/internal/runner"
	"github.com/anne-skydancer/shostakovich/control/internal/sandbox"
)

const version = "0.1.0"

func main() {
	runtimeDir := flag.String("runtime-dir", "/var/run/shostakovich", "Runtime directory for station sockets and snapshots")
	engineBin := flag.String("engine-bin", "shostakovich-engine", "Path to shostakovich-engine executable")
	icecastBin := flag.String("icecast-bin", "icecast", "Path to icecast executable")
	showVersion := flag.Bool("version", false, "Print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Printf("shostakovich-runner %s (GPL-3.0-only)\n", version)
		os.Exit(0)
	}

	_ = sandbox.ApplySelfSandbox(sandbox.Policy{})

	sup := runner.NewSupervisor(runner.Config{
		RuntimeDir: *runtimeDir,
		EngineBin:  *engineBin,
		IcecastBin: *icecastBin,
	})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	fmt.Printf("shostakovich-runner %s supervising stations in %s\n", version, *runtimeDir)
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	_ = sup.ReconcileOnce(ctx, true)
	for {
		select {
		case <-ctx.Done():
			sup.Shutdown()
			return
		case <-ticker.C:
			_ = sup.ReconcileOnce(ctx, true)
		}
	}
}
