// SPDX-License-Identifier: GPL-3.0-only

// Command shostakovich-control runs the loopback/UDS-only management web UI,
// REST API, PostgreSQL job workers, and embedded bulk SFTP server.
// It never sits on the public listener audio path (owned exclusively by nginx).
package main

import (
	"flag"
	"fmt"
	"os"
)

const version = "0.1.0"

func main() {
	listenAddr := flag.String("listen", "127.0.0.1:9080", "Loopback or Unix socket address behind nginx")
	runtimeDir := flag.String("runtime-dir", "/var/run/shostakovich", "Runtime socket and station state directory")
	showVersion := flag.Bool("version", false, "Print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Printf("shostakovich-control %s (GPL-3.0-only)\n", version)
		os.Exit(0)
	}

	fmt.Printf("shostakovich-control %s starting on %s (runtime=%s, loopback-only behind nginx)\n",
		version, *listenAddr, *runtimeDir)
}
