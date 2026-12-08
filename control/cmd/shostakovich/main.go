// SPDX-License-Identifier: GPL-3.0-only

// Command shostakovich provides full CLI parity with the Web UI for first-owner
// setup, station creation, off-jail/off-chroot storage preparation, opt-in
// metadata services, and emergency account recovery.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/anne-skydancer/shostakovich/control/internal/state"
	"github.com/anne-skydancer/shostakovich/control/internal/storage"
	"github.com/anne-skydancer/shostakovich/control/internal/web"
)

const version = "0.1.0"

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(0)
	}

	switch os.Args[1] {
	case "version", "--version", "-V":
		fmt.Printf("shostakovich %s (GPL-3.0-only)\n", version)

	case "setup":
		fs := flag.NewFlagSet("setup", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		email := fs.String("email", "", "Initial owner email address")
		name := fs.String("name", "Platform Owner", "Owner display name")
		password := fs.String("password", "", "Initial owner password (min 10 chars)")
		host := fs.String("host", "localhost", "Public server hostname (used for http(s)://<host>/<station>/stream/<mount>)")
		_ = fs.Parse(os.Args[2:])

		store, err := state.Open(*dataDir, *host)
		if err != nil {
			fatal(err)
		}
		codes, err := store.ClaimInitialOwner("", true, *email, *name, *password, *host)
		if err != nil {
			fatal(err)
		}
		fmt.Println("Platform claimed! Web setup routes are now permanently disabled.")
		fmt.Println("Save these 8 one-time offline recovery codes in a safe place:")
		for i, c := range codes {
			fmt.Printf("  %d. %s\n", i+1, c)
		}

	case "station":
		runStationSubcommand(os.Args[2:])

	case "metadata":
		fs := flag.NewFlagSet("metadata", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		_ = fs.Parse(os.Args[2:])
		store, err := state.Open(*dataDir, "localhost")
		if err != nil {
			fatal(err)
		}
		for _, svc := range store.ListMetadataServices() {
			fmt.Printf("%-14s enabled=%-5v endpoint=%s\n", svc.ServiceKey, svc.Enabled, svc.EndpointURL)
		}

	case "storage-example":
		cmds := storage.RenderHostSetupCommands(storage.OffJailRequest{
			OS:              storage.HostFreeBSDZFS,
			Access:          storage.AccessManaged,
			ContainerName:   "streaming-server",
			ContainerRoot:   "/usr/local/jails/streaming-server",
			HostPath:        "/tank/streaming-server/media",
			ZFSDataset:      "tank/streaming-server/media",
			InsideMountPath: "/var/db/shostakovich/locations/media",
			AppUID:          747,
			AppGID:          747,
			JailLayout:      storage.JailConfD,
		})
		fmt.Print(cmds)

	default:
		printUsage()
	}
}

func runStationSubcommand(args []string) {
	if len(args) == 0 {
		fmt.Println("Usage: shostakovich station <create|list> [flags]")
		os.Exit(1)
	}

	switch args[0] {
	case "create":
		fs := flag.NewFlagSet("station create", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		runtimeDir := fs.String("runtime-dir", "/var/run/shostakovich", "Runtime directory")
		slug := fs.String("slug", "", "URL-safe station slug (e.g. classical)")
		name := fs.String("name", "", "Station display name")
		genre := fs.String("genre", "Classical", "Station genre")
		preset := fs.String("preset", "classical", "DSP preset (classical, general_radio, talk_podcast)")
		enableHLS := fs.Bool("hls", false, "Enable independent AAC-LC MPEG-TS HLS output")
		_ = fs.Parse(args[1:])

		store, err := state.Open(*dataDir, "localhost")
		if err != nil {
			fatal(err)
		}
		if store.IsUnclaimed() {
			fatal(fmt.Errorf("claim the platform first with `shostakovich setup`"))
		}
		st, err := store.CreateStation(state.CreateStationInput{
			Slug:      *slug,
			Name:      *name,
			Genre:     *genre,
			DSPPreset: *preset,
			EnableHLS: *enableHLS,
		})
		if err != nil {
			fatal(err)
		}
		if err := web.MaterializeStationArtifacts(store, *st, *runtimeDir); err != nil {
			fatal(err)
		}

		host := store.PublicHost()
		fmt.Printf("Created station %q (%s) — media folder: %s\n", st.Name, st.Slug, st.MediaDir)
		for _, m := range st.Mounts {
			clean := m.MountPath
			if len(clean) > 0 && clean[0] == '/' {
				clean = clean[1:]
			}
			fmt.Printf("  Stream URL (HTTP):  http://%s/%s/stream/%s\n", host, st.Slug, clean)
			fmt.Printf("  Stream URL (HTTPS): https://%s/%s/stream/%s\n", host, st.Slug, clean)
		}
		if st.EnableHLS {
			fmt.Printf("  HLS URL:            http://%s/%s/hls/live.m3u8\n", host, st.Slug)
		}

	case "list":
		fs := flag.NewFlagSet("station list", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		_ = fs.Parse(args[1:])

		store, err := state.Open(*dataDir, "localhost")
		if err != nil {
			fatal(err)
		}
		host := store.PublicHost()
		for _, st := range store.ListStations() {
			fmt.Printf("%s (%s) — preset=%s mounts=%d http://%s/%s/stream/radio.mp3\n",
				st.Slug, st.Name, st.DSPPreset, len(st.Mounts), host, st.Slug)
		}

	default:
		fmt.Println("Usage: shostakovich station <create|list> [flags]")
		os.Exit(1)
	}
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "shostakovich error: %v\n", err)
	os.Exit(1)
}

func printUsage() {
	fmt.Println("Usage: shostakovich <command>")
	fmt.Println("")
	fmt.Println("Commands:")
	fmt.Println("  setup             Claim first platform owner (permanently disarms web setup)")
	fmt.Println("  station create    Create a station and render portless nginx + loopback Icecast configs")
	fmt.Println("  station list      List configured stations and their portless stream URLs")
	fmt.Println("  metadata          List opt-in MusicBrainz, GnuDB, and Last.fm status (off by default)")
	fmt.Println("  storage-example   Print sample FreeBSD ZFS off-jail preparation commands")
	fmt.Println("  version           Print version information")
}
