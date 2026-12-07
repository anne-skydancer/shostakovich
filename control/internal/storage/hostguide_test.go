// SPDX-License-Identifier: GPL-3.0-only

package storage

import (
	"strings"
	"testing"
)

func TestRenderFreeBSDZFSSharedLibrary(t *testing.T) {
	out := RenderHostSetupCommands(OffJailRequest{
		OS:              HostFreeBSDZFS,
		Access:          AccessExistingSharedRW,
		ContainerName:   "streaming-server",
		ContainerRoot:   "/usr/local/jails/streaming-server",
		HostPath:        "/tank/music",
		ZFSDataset:      "tank/music",
		InsideMountPath: "/var/db/shostakovich/locations/music",
		SharedGroupName: "music",
		SharedGID:       1001,
		JailLayout:      JailConfD,
	})
	for _, mustContain := range []string{
		"aclmode=passthrough aclinherit=passthrough tank/music",
		"chmod 2775",
		"jexec streaming-server pw groupadd music -g 1001 -M shostakovich",
		"/etc/jail.conf.d/streaming-server.conf",
		"jexec streaming-server service shostakovich restart",
	} {
		if !strings.Contains(out, mustContain) {
			t.Fatalf("missing %q in output:\n%s", mustContain, out)
		}
	}
}
