// SPDX-License-Identifier: GPL-3.0-only

// Command shostakovich-runner is the init-agnostic supervisor for per-station
// processes ({shostakovich-engine, icecast}). It works identically under
// FreeBSD rc.d, s6, dinit, OpenRC, systemd, and direct launch on WSL2.
package main

import (
	"flag"
	"fmt"
	"os"
)

const version = "0.1.0"

func main() {
	runtimeDir := flag.String("runtime-dir", "/var/run/shostakovich", "Runtime directory for station sockets and snapshots")
	showVersion := flag.Bool("version", false, "Print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Printf("shostakovich-runner %s (GPL-3.0-only)\n", version)
		os.Exit(0)
	}

	fmt.Printf("shostakovich-runner %s supervising stations (runtime=%s)\n", version, *runtimeDir)
}
