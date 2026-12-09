// SPDX-License-Identifier: GPL-3.0-only

// Command shostakovich-nginx-reload is the small privilege-separated helper
// that installs the nginx config rendered by the unprivileged control plane.
//
// It validates the candidate snippet, copies it to the active include, runs
// `nginx -t` (rolling back to the last good config on failure) and issues
// `nginx -s reload`.
//
// With --watch it runs as a root service: it reloads once at start, then
// whenever shostakovich-control touches <runtime-dir>/nginx/reload.request,
// and publishes the outcome in <runtime-dir>/nginx/reload.status.
// Without --watch it performs a single reload and exits.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/anne-skydancer/shostakovich/control/internal/edge"
)

func main() {
	runtimeDir := flag.String("runtime-dir", "/var/run/shostakovich", "Shostakovich runtime folder (watch mode)")
	candidate := flag.String("candidate", "", "Candidate nginx snippet (one-shot mode; default <runtime-dir>/nginx/shostakovich.conf)")
	active := flag.String("active", "/usr/local/etc/nginx/conf.d/shostakovich.conf", "Active nginx include destination")
	nginxBin := flag.String("nginx-bin", "nginx", "Path to the nginx executable")
	watch := flag.Bool("watch", false, "Run as a service, reloading whenever the control plane requests it")
	interval := flag.Duration("interval", time.Second, "Poll interval in watch mode")
	flag.Parse()

	if *watch {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		w := &edge.ReloadWatcher{
			RuntimeDir: *runtimeDir,
			ActivePath: *active,
			NginxBin:   *nginxBin,
			Interval:   *interval,
			Logf: func(format string, args ...any) {
				fmt.Fprintf(os.Stderr, "shostakovich-nginx-reload: "+format+"\n", args...)
			},
		}
		fmt.Fprintf(os.Stderr, "shostakovich-nginx-reload: watching %s\n", filepath.Join(*runtimeDir, "nginx", edge.ReloadRequestName))
		w.Run(ctx)
		return
	}

	cand := *candidate
	if cand == "" {
		cand = filepath.Join(*runtimeDir, "nginx", edge.CandidateConfName)
	}
	if err := edge.StageValidateAndReloadNginx(context.Background(), cand, *active, *nginxBin); err != nil {
		fmt.Fprintf(os.Stderr, "shostakovich-nginx-reload error: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("shostakovich-nginx-reload: nginx -t passed and nginx reloaded cleanly.")
}
