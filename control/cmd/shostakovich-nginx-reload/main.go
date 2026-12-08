// SPDX-License-Identifier: GPL-3.0-only

// Command shostakovich-nginx-reload is the minimal privilege-separated edge reload
// helper invoked after shostakovich-control renders a new station virtual-host file.
// Its sole action is validating the candidate snippet, running `nginx -t` (with
// automatic rollback to last-known-good on failure), and issuing `nginx -s reload`.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/anne-skydancer/shostakovich/control/internal/edge"
)

func main() {
	candidate := flag.String("candidate", "/var/run/shostakovich/nginx/shostakovich.conf", "Candidate generated nginx vhost snippet")
	active := flag.String("active", "/usr/local/etc/nginx/conf.d/shostakovich.conf", "Active nginx included config destination")
	nginxBin := flag.String("nginx-bin", "nginx", "Path to stock nginx executable")
	flag.Parse()

	if err := edge.StageValidateAndReloadNginx(context.Background(), *candidate, *active, *nginxBin); err != nil {
		fmt.Fprintf(os.Stderr, "shostakovich-nginx-reload error: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("shostakovich-nginx-reload: nginx -t passed and nginx reloaded cleanly.")
}
