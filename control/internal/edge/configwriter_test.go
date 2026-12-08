// SPDX-License-Identifier: GPL-3.0-only

package edge

import (
	"strings"
	"testing"

	"github.com/anne-skydancer/shostakovich/control/internal/state"
)

func TestRenderPortlessStationStreamNginxAndLoopbackIcecast(t *testing.T) {
	st := state.Station{
		Slug:                  "symphony",
		Name:                  "Symphony Hall",
		IcecastLoopbackPort:   18000,
		IcecastSourcePassword: "src-secret",
		IcecastAdminPassword:  "adm-secret",
		Mounts: []state.MountConfig{
			{MountPath: "/radio.mp3", DisplayName: "192k MP3", Format: "mp3", BitrateKbps: 192},
		},
	}

	xml := RenderIcecastXML(st, "radio.skydancer.net", "/var/run/shostakovich/stations/symphony")
	if !strings.Contains(xml, "<bind-address>127.0.0.1</bind-address>") {
		t.Fatalf("expected loopback bind in icecast.xml:\n%s", xml)
	}

	ngx, err := RenderNginxConfig(NginxPlatformInput{
		PublicHost:  "radio.skydancer.net",
		TLSCertPath: "/usr/local/etc/ssl/fullchain.pem",
		TLSKeyPath:  "/usr/local/etc/ssl/privkey.pem",
		RuntimeDir:  "/var/run/shostakovich",
		Stations:    []state.Station{st},
	})
	if err != nil {
		t.Fatalf("RenderNginxConfig: %v", err)
	}

	for _, must := range []string{
		"location /symphony/stream/",
		"proxy_pass http://127.0.0.1:18000/;",
		"proxy_buffering off;",
		"Icy-MetaData $http_icy_metadata;",
		"return 301 https://$host$request_uri;",
	} {
		if !strings.Contains(ngx, must) {
			t.Fatalf("missing %q in nginx config:\n%s", must, ngx)
		}
	}
}
