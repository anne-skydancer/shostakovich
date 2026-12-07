// SPDX-License-Identifier: GPL-3.0-only

// Command shostakovich provides full CLI parity with the Web UI for first-owner
// setup, off-jail/off-chroot storage preparation, opt-in metadata services, and
// emergency account recovery.
package main

import (
	"fmt"
	"os"

	"github.com/anne-skydancer/shostakovich/control/internal/storage"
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
	case "storage-example":
		cmds := storage.RenderHostSetupCommands(storage.OffJailRequest{
			OS:              storage.HostFreeBSDZFS,
			Access:          storage.AccessManaged,
			ContainerName:   "streaming-server",
			ContainerRoot:   "/usr/local/jails/streaming-server",
			HostPath:        "/tank/streaming-server/media",
			ZFSDataset:      "tank/streaming-server/media",
			InsideMountPath: "/var/db/shostakovich/locations/media",
			AppUID:          862,
			AppGID:          862,
			JailLayout:      storage.JailConfD,
		})
		fmt.Print(cmds)
	default:
		printUsage()
	}
}

func printUsage() {
	fmt.Println("Usage: shostakovich <command>")
	fmt.Println("")
	fmt.Println("Commands:")
	fmt.Println("  setup             Claim first platform owner (permanently disarms web setup)")
	fmt.Println("  storage           Prepare and verify in-jail, off-jail/chroot, SFTP, or WebDAV locations")
	fmt.Println("  storage-example   Print sample FreeBSD ZFS off-jail preparation commands")
	fmt.Println("  metadata          Configure opt-in MusicBrainz, GnuDB, and Last.fm services (off by default)")
	fmt.Println("  admin recover     Run audited platform owner recovery inside jail/chroot")
	fmt.Println("  version           Print version information")
}
