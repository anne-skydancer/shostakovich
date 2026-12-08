// SPDX-License-Identifier: GPL-3.0-only

// Command shostakovich-control runs the loopback-only management web UI and REST API.
// It never sits on the public listener audio path (owned exclusively by nginx + Icecast/HLS).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/anne-skydancer/shostakovich/control/internal/state"
	"github.com/anne-skydancer/shostakovich/control/internal/web"
)

const version = "0.1.0"

func main() {
	listenAddr := flag.String("listen", "127.0.0.1:9080", "Loopback HTTP bind address behind nginx")
	dataDir := flag.String("data-dir", "/var/db/shostakovich", "Persistent platform state and storage root")
	runtimeDir := flag.String("runtime-dir", "/var/run/shostakovich", "Runtime socket, HLS, and Icecast config directory")
	publicHost := flag.String("public-host", "localhost", "Default public hostname for initial setup")
	showVersion := flag.Bool("version", false, "Print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Printf("shostakovich-control %s (GPL-3.0-only)\n", version)
		os.Exit(0)
	}

	store, err := state.Open(*dataDir, *publicHost)
	if err != nil {
		fmt.Fprintf(os.Stderr, "shostakovich-control fatal state error: %v\n", err)
		os.Exit(1)
	}

	for _, st := range store.ListStations() {
		if err := web.MaterializeStationArtifacts(store, st, *runtimeDir); err != nil {
			fmt.Fprintf(os.Stderr, "warning: materialize station %s: %v\n", st.Slug, err)
		}
	}

	srv := &http.Server{
		Addr:              *listenAddr,
		Handler:           web.NewServer(store, *runtimeDir).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	fmt.Printf("shostakovich-control %s listening on %s (data=%s, runtime=%s, unclaimed=%v)\n",
		version, *listenAddr, *dataDir, *runtimeDir, store.IsUnclaimed())
	if store.IsUnclaimed() {
		fmt.Printf("One-time claim token file: %s (or run `shostakovich setup` inside jail/chroot)\n", store.ClaimTokenPath())
	}

	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintf(os.Stderr, "shostakovich-control http error: %v\n", err)
		os.Exit(1)
	}
}
