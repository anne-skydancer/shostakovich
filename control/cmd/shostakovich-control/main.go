// SPDX-License-Identifier: GPL-3.0-only

// Command shostakovich-control runs the loopback-only management web UI/REST API,
// the PostgreSQL-backed transactional background job worker (replacing Redis + Supervisor),
// and the embedded station-scoped bulk SFTP server. It never sits on the public
// listener audio path (owned exclusively by stock nginx + Icecast/HLS).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/anne-skydancer/shostakovich/control/internal/db"
	"github.com/anne-skydancer/shostakovich/control/internal/sandbox"
	"github.com/anne-skydancer/shostakovich/control/internal/sftpd"
	"github.com/anne-skydancer/shostakovich/control/internal/state"
	"github.com/anne-skydancer/shostakovich/control/internal/web"
)

const version = "0.1.0"

func main() {
	listenAddr := flag.String("listen", "127.0.0.1:9080", "Loopback HTTP bind address behind nginx")
	sftpListen := flag.String("sftp-listen", "127.0.0.1:2022", "Embedded station-scoped SFTP bind address (empty to disable)")
	engineBin := flag.String("engine-bin", "shostakovich-engine", "Path to shostakovich-engine binary for offline BS.1770 loudness analysis")
	postgresDSN := flag.String("postgres-dsn", os.Getenv("SHOSTAKOVICH_POSTGRES_DSN"), "Optional PostgreSQL DSN (e.g. host=/tmp dbname=shostakovich sslmode=disable)")
	dataDir := flag.String("data-dir", "/var/db/shostakovich", "Persistent platform state and storage root")
	runtimeDir := flag.String("runtime-dir", "/var/run/shostakovich", "Runtime socket, HLS, and Icecast config directory")
	publicHost := flag.String("public-host", "localhost", "Default public hostname for initial setup")
	showVersion := flag.Bool("version", false, "Print version and exit")
	maxUploadMB := flag.Int64("max-upload-mb", web.DefaultMaxUploadBytes>>20, "Largest media upload accepted in one web request, in MiB")
	flag.Parse()

	if *showVersion {
		fmt.Printf("shostakovich-control %s (GPL-3.0-only)\n", version)
		os.Exit(0)
	}

	// Self-apply init-neutral Linux kernel hardening (PR_SET_NO_NEW_PRIVS, non-dumpable).
	sbReport := sandbox.ApplySelfSandbox(sandbox.Policy{})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	store, err := state.Open(*dataDir, *publicHost)
	if err != nil {
		fmt.Fprintf(os.Stderr, "shostakovich-control fatal state error: %v\n", err)
		os.Exit(1)
	}

	var jobBackend db.JobBackend
	if *postgresDSN != "" {
		pgConn, err := db.OpenPostgres(ctx, *postgresDSN)
		if err != nil {
			fmt.Fprintf(os.Stderr, "shostakovich-control postgres connect error: %v\n", err)
			os.Exit(1)
		}
		defer pgConn.Close()

		applied, err := db.ApplyMigrations(ctx, pgConn)
		if err != nil {
			fmt.Fprintf(os.Stderr, "shostakovich-control postgres migration error: %v\n", err)
			os.Exit(1)
		}
		if len(applied) > 0 {
			fmt.Printf("Applied PostgreSQL migrations: %v\n", applied)
		}
		if err := store.AttachPostgres(ctx, pgConn); err != nil {
			fmt.Fprintf(os.Stderr, "shostakovich-control postgres state sync error: %v\n", err)
			os.Exit(1)
		}
		jobBackend = db.NewPostgresJobBackend(pgConn)
	} else {
		localJobs, err := db.OpenLocalJobBackend(*dataDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "shostakovich-control job queue error: %v\n", err)
			os.Exit(1)
		}
		jobBackend = localJobs
	}

	// Background job worker processing library scans and storage verification.
	worker := db.NewWorker(jobBackend, "default")
	worker.Register(db.JobKindLibraryScan, func(_ context.Context, payload json.RawMessage) error {
		var p struct {
			Station string `json:"station"`
		}
		_ = json.Unmarshal(payload, &p)
		if p.Station == "" {
			return nil
		}
		st, err := store.GetStation(p.Station)
		if err != nil {
			return err
		}
		// Best-effort offline ITU-R BS.1770-4 track + album loudness & clipping scan before snapshot materialization.
		_, _, _, _ = web.RunEngineLibraryAnalysis(store, *st, *runtimeDir, *engineBin)
		st, err = store.GetStation(p.Station)
		if err != nil {
			return err
		}
		return web.MaterializeAndPushStation(store, *st, *runtimeDir)
	})
	worker.Register(db.JobKindStorageVerify, func(jobCtx context.Context, _ json.RawMessage) error {
		store.VerifyAllStorageLocations(jobCtx)
		return nil
	})
	go worker.RunLoop(ctx, 500*time.Millisecond)

	// One pending scan per station: bursts of uploads (an album over SFTP
	// closes one file per track) coalesce into a single scan that starts a
	// few seconds after the last change.
	enqueueScan := func(stationSlug string) {
		if _, err := jobBackend.EnqueueCoalesced(ctx, "default", db.JobKindLibraryScan,
			map[string]string{"station": stationSlug}, time.Now().UTC().Add(5*time.Second), 3); err != nil {
			fmt.Fprintf(os.Stderr, "warning: queue library scan for %s: %v\n", stationSlug, err)
		}
	}

	webSrv := web.NewServer(store, *runtimeDir)
	webSrv.SetMaxUploadBytes(*maxUploadMB << 20)
	// Web uploads trigger scans whether or not SFTP is enabled.
	webSrv.SetMediaChangedHook(enqueueScan)

	// Embedded unified-account SFTP server (normal Shostakovich user account + per-user `can_use_sftp` toggle)
	if *sftpListen != "" {
		sftpSrv, err := sftpd.NewUnifiedServer(
			filepath.Join(*dataDir, "sftp_host_ed25519.pem"),
			store.AuthenticateSFTPPassword,
			store.AuthenticateSFTPPublicKey,
			enqueueScan,
		)
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: embedded SFTP init failed: %v\n", err)
		} else {
			sftpPort := 2022
			if _, portStr, splitErr := net.SplitHostPort(*sftpListen); splitErr == nil {
				if p, convErr := strconv.Atoi(portStr); convErr == nil && p > 0 {
					sftpPort = p
				}
			}
			webSrv.ConfigureSFTPInfo(web.SFTPEndpointInfo{
				Enabled: true,
				Port:    sftpPort,
				HostKey: sftpSrv.HostAuthorizedKeyLine(),
			})

			go func() {
				fmt.Printf("Embedded unified-account SFTP server listening on %s (hostkey: %s)\n",
					*sftpListen, sftpSrv.HostAuthorizedKeyLine())
				if err := sftpSrv.ListenAndServe(ctx, *sftpListen); err != nil {
					fmt.Fprintf(os.Stderr, "warning: embedded SFTP listener stopped: %v\n", err)
				}
			}()
		}
	}

	for _, st := range store.ListStations() {
		if err := web.MaterializeStationArtifacts(store, st, *runtimeDir); err != nil {
			fmt.Fprintf(os.Stderr, "warning: materialize station %s: %v\n", st.Slug, err)
		}
	}

	srv := &http.Server{
		Addr:              *listenAddr,
		Handler:           webSrv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		// Body read deadlines are set per route (uploads get longer);
		// WriteTimeout stays unset because the WebDJ WebSocket is long-lived.
		IdleTimeout:    120 * time.Second,
		MaxHeaderBytes: 64 << 10,
	}

	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	fmt.Printf("shostakovich-control %s listening on %s (data=%s, runtime=%s, sandbox=%s, unclaimed=%v)\n",
		version, *listenAddr, *dataDir, *runtimeDir, sbReport.Platform, store.IsUnclaimed())
	if store.IsUnclaimed() {
		fmt.Printf("One-time claim token file: %s (or run `shostakovich setup` inside jail/chroot)\n", store.ClaimTokenPath())
	}

	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintf(os.Stderr, "shostakovich-control http error: %v\n", err)
		os.Exit(1)
	}
}
